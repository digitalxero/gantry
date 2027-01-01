package gantry

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

func testHubWorkload(t *testing.T) (*unstructured.Unstructured, hubUpdateConfig) {
	t.Helper()
	cfg := hubUpdateConfig{Mode: "kubernetes", Namespace: "system", StatefulSet: "fleet"}
	image := releaseImage + strings.Repeat("1", 64)
	data := strings.ReplaceAll(`{
      "apiVersion":"apps/v1","kind":"StatefulSet",
      "metadata":{"uid":"uid-1","generation":4,"resourceVersion":"22","name":"fleet","namespace":"system",
       "labels":{"app.kubernetes.io/name":"gantry","app.kubernetes.io/instance":"fleet","app.kubernetes.io/component":"hub"}},
      "spec":{"replicas":2,"updateStrategy":{"type":"RollingUpdate","rollingUpdate":{"partition":0}},
        "template":{"spec":{"containers":[{"name":"sidecar","image":"keep"},{"name":"hub","image":"$image"}],
          "initContainers":[{"name":"migrate","image":"$image"}]}}},
      "status":{"updatedReplicas":2,"readyReplicas":2,"replicas":2,"observedGeneration":4}
    }`, "$image", image)
	d := &unstructured.Unstructured{}
	require.NoError(t, d.UnmarshalJSON([]byte(data)))
	return d, cfg
}

func TestHubRolloutBindsStatefulSetAndMigrationImage(t *testing.T) {
	d, cfg := testHubWorkload(t)
	w, err := inspectHub(d, cfg)
	require.NoError(t, err)
	require.True(t, w.Healthy)
	req := hubApproval{UID: w.UID, Generation: w.Generation, BaseImage: w.Image, Image: releaseImage + strings.Repeat("a", 64)}
	require.True(t, w.matches(req))
	for _, edit := range []func(*hubApproval){
		func(r *hubApproval) { r.Generation++ }, func(r *hubApproval) { r.UID = "other" },
		func(r *hubApproval) { r.BaseImage = "other" }, func(r *hubApproval) { r.Image = r.BaseImage },
	} {
		changed := req
		edit(&changed)
		assert.False(t, w.matches(changed))
	}
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "PATCH", r.Method)
		assert.Equal(t, "/apis/apps/v1/namespaces/system/statefulsets/fleet", r.URL.Path)
		assert.Equal(t, "application/json-patch+json", r.Header.Get("Content-Type"))
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		var patch []map[string]any
		if !assert.NoError(t, json.Unmarshal(body, &patch)) || !assert.Len(t, patch, 7) {
			rw.WriteHeader(400)
			return
		}
		assert.Equal(t, map[string]any{"op": "test", "path": "/metadata/uid", "value": w.UID}, patch[0])
		assert.Equal(t, map[string]any{"op": "test", "path": "/metadata/resourceVersion", "value": "22"}, patch[1])
		assert.Equal(t, "/metadata/annotations", patch[2]["path"])
		for i, path := range []string{"/spec/template/spec/containers/1/image", "/spec/template/spec/initContainers/0/image"} {
			assert.Equal(t, map[string]any{"op": "test", "path": path, "value": w.Image}, patch[3+i*2])
			assert.Equal(t, map[string]any{"op": "replace", "path": path, "value": req.Image}, patch[4+i*2])
		}
		updated := d.DeepCopy()
		updated.SetGeneration(w.Generation + 1)
		data, err := updated.MarshalJSON()
		assert.NoError(t, err)
		rw.Header().Set("Content-Type", "application/json")
		_, _ = rw.Write(bytes.ReplaceAll(data, []byte(w.Image), []byte(req.Image)))
	}))
	defer server.Close()
	client, err := dynamic.NewForConfig(&rest.Config{Host: server.URL})
	require.NoError(t, err)
	h := &hub{config: &hubConfig{Updates: cfg}}
	h.updates.workload = client.Resource(supported["apps/v1/StatefulSet"]).Namespace(cfg.Namespace)
	require.NoError(t, h.patchHub(t.Context(), w, req, "request"))
}

func TestHubRejectsUnhealthyOrForeignWorkloads(t *testing.T) {
	for _, edit := range []func(*unstructured.Unstructured){
		func(d *unstructured.Unstructured) {
			d.SetLabels(map[string]string{"app.kubernetes.io/component": "controller"})
		},
		func(d *unstructured.Unstructured) { d.SetNamespace("other") },
		func(d *unstructured.Unstructured) { d.SetName("other") },
		func(d *unstructured.Unstructured) { d.SetGeneration(5) },
		func(d *unstructured.Unstructured) {
			require.NoError(t, unstructured.SetNestedField(d.Object, int64(1), "status", "readyReplicas"))
		},
		func(d *unstructured.Unstructured) {
			require.NoError(t, unstructured.SetNestedField(d.Object, int64(1), "spec", "updateStrategy", "rollingUpdate", "partition"))
		},
		func(d *unstructured.Unstructured) {
			require.NoError(t, unstructured.SetNestedField(d.Object, int64(2), "spec", "updateStrategy", "rollingUpdate", "maxUnavailable"))
		},
		func(d *unstructured.Unstructured) {
			require.NoError(t, unstructured.SetNestedField(d.Object, "OnDelete", "spec", "updateStrategy", "type"))
		},
	} {
		d, cfg := testHubWorkload(t)
		edit(d)
		w, err := inspectHub(d, cfg)
		assert.True(t, err != nil || !w.Healthy)
	}
}

func TestHubUpgradeRejectsInvalidRequestsBeforeAnyWrite(t *testing.T) {
	_, cfg := testHubWorkload(t)
	h := &hub{config: &hubConfig{Updates: cfg, Roles: map[string]*roleConfig{
		"operators": {Teams: []string{"ops"}, Actions: []string{"upgradeHub"}, Clusters: []string{"*"}, Applications: []string{"*"}},
		"delegated": {Teams: []string{"shipping"}, Actions: []string{"upgrade"}, Clusters: []string{"*"}, Applications: []string{"*"}},
	}}}
	_, _, rel := releaseFixture(t)
	h.updates.check.Store(&releaseCheck{at: time.Now(), verified: time.Now(), release: &rel})
	approval := hubApproval{Current: version, Image: rel.Image, Version: rel.Version, Confirm: "hub"}
	test := func(team string, req hubApproval, status int) {
		t.Helper()
		b, err := json.Marshal(req)
		require.NoError(t, err)
		r := httptest.NewRequest("POST", "/api/v1/updates/hub", bytes.NewReader(b))
		_, err = h.upgradeHub(r, identity{Teams: []string{team}})
		var problem *httpError
		require.ErrorAs(t, err, &problem)
		assert.Equal(t, status, problem.code)
	}
	test("shipping", approval, 403)
	changed := approval
	changed.Confirm = "dev-0"
	test("ops", changed, 400)
	changed = approval
	changed.Image = releaseImage + strings.Repeat("d", 64)
	test("ops", changed, 409)
	changed = approval
	changed.Version = "0.0.1"
	test("ops", changed, 409)
	h.updates.check.Store(nil)
	test("ops", approval, 409)
}
