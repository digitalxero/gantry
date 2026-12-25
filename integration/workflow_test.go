//go:build integration

package integration_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestWorkflow(t *testing.T) {
	h := newHarness(t)
	h.checkMTLS()
	h.accessAndReview()
	h.do("GET", h.primary+"/api/v1/updates", "", nil, nil, 401)
	updates, _ := h.do("GET", h.primary+"/api/v1/updates", h.observer, nil, nil, 200)
	assert.Equal(t, "disabled", updates["mode"])
	assert.Equal(t, false, updates["allowed"])
	assert.NotEmpty(t, updates["current"])
	assert.NotContains(t, updates, "workload")
	h.do("POST", h.primary+"/api/v1/updates/hub", h.partial, document{}, nil, 403)
	h.serviceScheduling()
	t.Log("shared sessions, OIDC, SAML, access, stale reviews, lease isolation and production confirmation passed")
	y := h.newYard()
	first := y.commit("Initial tracking chart")
	for _, id := range []string{"dev-0", "dev-0", "dev-1", "dev-2"} {
		y.agent(id)
	}
	y.awaitConnections()
	zero := strings.Repeat("0", 40)
	h.push(zero, first, key(), "one", 401)
	start := time.Now()
	sent := h.push(zero, first, h.secret, "one", 200)
	require.Equal(t, []any{"dev-0", "dev-1", "dev-2"}, sent["clusters"])
	again := h.push(zero, first, h.secret, "second-envelope", 200)
	assert.Equal(t, sent["release"], again["release"])
	assert.Equal(t, true, again["duplicate"])
	h.push(zero, strings.Repeat("f", 40), h.secret, "out-of-order", 409)
	jobs := y.settle(sent, "deploy")
	require.Less(t, time.Since(start), 18*time.Second, "controllers should wake before long wait timeout")
	for _, j := range jobs {
		assert.Equal(t, float64(1), j["attempts"])
	}
	for _, id := range []string{"dev-0", "dev-1", "dev-2"} {
		cm, err := y.kube.CoreV1().ConfigMaps(id).Get(t.Context(), "tracking", metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, "Parcel ready for delivery", cm.Data["message"])
		assert.Equal(t, "dev", cm.Data["environment"])
		assert.Equal(t, id, cm.Labels["gantry.dev/cluster"])
		assert.Equal(t, first, h.cluster(id)["installed"].(document)["tracking"].(document)["revision"])
	}
	endpoint := h.secondary + "/api/v1/releases/" + sent["release"].(string)
	// Seeing one selected target must not disclose totals for the others.
	h.do("GET", endpoint+"?cluster=dev-0", h.partial, nil, nil, 404)
	h.do("GET", endpoint+"?targets=true", h.partial, nil, nil, 404)
	view, _ := h.do("GET", endpoint+"?targets=true", h.observer, nil, nil, 200)
	require.EqualValues(t, 3, view["total"])
	assert.EqualValues(t, 3, view["succeeded"])
	assert.NotNil(t, view["validatedMs"].(document)["all"])
	assert.NotNil(t, view["claimMs"].(document)["all"])
	require.Len(t, view["targets"], 3)
	for _, row := range view["targets"].([]any) {
		target := row.(document)
		assert.Equal(t, "applied", target["code"])
		assert.Contains(t, target["timing"], "renderMs")
		assert.GreaterOrEqual(t, target["firstClaim"].(float64), view["created"].(float64))
	}
	oneTarget, _ := h.do("GET", endpoint+"?cluster=dev-1", h.operator, nil, nil, 200)
	assert.EqualValues(t, 3, oneTarget["total"])
	require.Len(t, oneTarget["targets"], 1)
	assert.Equal(t, "dev-1", oneTarget["targets"].([]any)[0].(document)["cluster"])
	h.do("GET", endpoint, "", nil, nil, 401)
	t.Log("signed push delivered once per cluster, including a pair of competing controllers")
	gateway := h.post("plans", document{"application": "gateway", "revision": first, "selector": "selector: {cluster: dev-0}"}, 200)
	y.settle(h.post("plans/"+gateway["id"].(string)+"/approve", document{}, 200), "deploy")
	require.Len(t, h.cluster("dev-0")["installed"], 2)
	h.do("POST", h.primary+"/api/v1/clusters/dev-0/previews", h.partial, document{"candidate": "0.3.0"}, nil, 403)
	preview := func() document {
		job := h.post("clusters/dev-0/previews", document{"candidate": "0.3.0"}, 200)
		return y.settle(job, "preview")[0]
	}
	review := preview()
	report := review["result"].(document)["report"].(document)
	require.Len(t, report["hashes"], 2)
	assert.Contains(t, report["hashes"], "gateway")
	assert.Contains(t, report["hashes"], "tracking")
	limited, _ := h.do("GET", h.primary+"/api/v1/fleet", h.partial, nil, nil, 200)
	restricted, err := json.Marshal(limited)
	require.NoError(t, err)
	assert.NotContains(t, string(restricted), "gateway")
	assert.NotContains(t, string(restricted), "preview")
	raw, err := json.Marshal(review["result"])
	require.NoError(t, err)
	assert.Contains(t, string(raw), "SERVER_PORT")
	assert.Contains(t, string(raw), "removed")
	assert.NotContains(t, string(raw), "8080")
	h.post("clusters/dev-0/upgrades", document{"preview": review["seq"], "confirmCluster": "dev-0"}, 409)
	d, err := y.kube.AppsV1().Deployments("control").Get(t.Context(), "gantry", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, y.oldImage, d.Spec.Template.Spec.Containers[0].Image)
	t.Log("candidate render exposed removed SERVER_PORT and blocked rollout")
	if strings.HasPrefix(os.Getenv("GANTRY_TEST_DB"), "postgres:") {
		h.testConsole(first, "--preview")
	}
	delayed := y.checkApplyRecovery(first)
	write(t, filepath.Join(y.source, "workload.yaml"), "workload:\n  enabled: true\n  pinPort: true\n")
	write(t, filepath.Join(y.source, "environments/dev.yaml"), "environment: dev\nmessage: Parcel received\n")
	second := y.commit("Pin port and update message")
	p := h.post("plans", document{"application": "tracking", "revision": second, "selector": "selector: {cluster: dev-0}"}, 200)
	single := h.post("plans/"+p["id"].(string)+"/approve", document{}, 200)
	require.Equal(t, []any{"dev-0"}, single["clusters"])
	y.settle(single, "deploy")
	require.Empty(t, h.cluster("dev-0")["incomplete"])
	cm, err := y.kube.CoreV1().ConfigMaps("dev-0").Get(t.Context(), "tracking", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "Parcel received", cm.Data["message"])
	review = preview()
	require.Equal(t, "unchanged", review["result"].(document)["code"])
	body := document{"preview": review["seq"], "confirmCluster": "dev-0"}
	h.post("clusters/dev-1/upgrades", body, 400)
	h.do("POST", h.primary+"/api/v1/clusters/dev-0/upgrades", h.observer, body, nil, 403)
	h.do("POST", h.primary+"/api/v1/clusters/dev-0/upgrades", h.partial, body, nil, 403)
	// Membership edits invalidate a clean review.
	h.do("PATCH", h.primary+"/api/v1/clusters/dev-0/labels", h.operator, document{"labelVersion": h.cluster("dev-0")["labelVersion"], "changes": document{"region": "west"}}, nil, 200)
	h.post("clusters/dev-0/upgrades", body, 409)
	review = preview()
	body["preview"] = review["seq"]
	// An independent Deployment change races approval after a clean review.
	current, err := y.kube.AppsV1().Deployments("control").Get(t.Context(), "gantry", metav1.GetOptions{})
	require.NoError(t, err)
	*current.Spec.Replicas = 3
	current, err = y.kube.AppsV1().Deployments("control").Update(t.Context(), current, metav1.UpdateOptions{})
	require.NoError(t, err)
	y.setReady(t.Context(), current)
	y.expectFailure(h.post("clusters/dev-0/upgrades", body, 200), "comparison_changed")
	review = preview()
	body["preview"] = review["seq"]
	y.verifyRollback(body)
	review = preview()
	body["preview"] = review["seq"]
	upgrade := h.post("clusters/dev-0/upgrades", body, 200)
	y.settle(upgrade, "upgrade")
	d, err = y.kube.AppsV1().Deployments("control").Get(t.Context(), "gantry", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, y.newImage, d.Spec.Template.Spec.Containers[0].Image)
	for _, id := range []string{"dev-1", "dev-2"} {
		c := h.cluster(id)
		assert.Equal(t, first, c["installed"].(document)["tracking"].(document)["revision"])
		assert.Equal(t, float64(1), c["queued"])
	}
	t.Log("clean preview, one-cluster image patch and supplied readiness status passed")
	y.checkGitSafety(first, delayed, second)
	h.verifyAnalysis(t)
	if strings.HasPrefix(os.Getenv("GANTRY_TEST_DB"), "postgres:") {
		h.testConsole(second)
		h.recoverAfterLoss()
	}
	h.checkTakeover()
	y.checkManaged()
}

func (h *harness) testConsole(revision string, flags ...string) {
	h.t.Helper()
	cmd := exec.Command("node", append([]string{"console.mjs"}, flags...)...)
	cmd.Env = append(os.Environ(), "GANTRY_TEST_ORIGIN="+h.primary, "GANTRY_TEST_OIDC="+h.oidcURL, "GANTRY_TEST_OPERATOR="+h.operator, "GANTRY_TEST_OBSERVER="+h.observer, "GANTRY_TEST_COMMIT="+revision)
	out, err := cmd.CombinedOutput()
	require.NoError(h.t, err, string(out))
	h.t.Log(string(out))
}
