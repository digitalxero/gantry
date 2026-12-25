//go:build integration

package integration_test

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func (y *yard) deployOne(revision string) document {
	y.t.Helper()
	review := y.post("plans", document{"application": "tracking", "selector": "selector: {cluster: dev-0}", "revision": revision}, 200)
	return y.post("plans/"+review["id"].(string)+"/approve", document{}, 200)
}

func (y *yard) expectFailure(receipt document, code string) {
	y.t.Helper()
	ctx, cancel := context.WithTimeout(y.t.Context(), 30*time.Second)
	defer cancel()
	y.waitFor(ctx, func(v document) bool {
		for _, raw := range v["jobs"].([]any) {
			j := raw.(document)
			if j["release"] != receipt["release"] || j["finished"] == float64(0) {
				continue
			}
			require.Equal(y.t, "failed", j["status"])
			require.Equal(y.t, code, j["result"].(document)["code"])
			return true
		}
		return false
	})
}

func (y *yard) checkApplyRecovery(original string) string {
	t := y.t
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	// A dry-run create would succeed for a missing resource. It cannot prove
	// that the active controller is still managing the reviewed objects.
	maps := y.kube.CoreV1().ConfigMaps("dev-0")
	require.NoError(t, maps.Delete(ctx, "tracking", metav1.DeleteOptions{}))
	y.expectFailure(y.post("clusters/dev-0/previews", document{"candidate": "0.3.0"}, 200), "live_state_changed")

	write(t, filepath.Join(y.source, "environments/dev.yaml"), "environment: pending\nmessage: Waiting for readiness\n")
	partial := y.commit("Change workload configuration")
	receipt := y.deployOne(partial)
	workloads := y.kube.AppsV1().Deployments("dev-0")
	y.waitFor(ctx, func(_ document) bool {
		d, err := workloads.Get(ctx, "tracking", metav1.GetOptions{})
		require.NoError(t, err)
		if d.Generation == d.Status.ObservedGeneration {
			return false
		}
		d.Status = appsv1.DeploymentStatus{ObservedGeneration: d.Generation, Conditions: []appsv1.DeploymentCondition{
			{Type: appsv1.DeploymentProgressing, Status: "False", Reason: "ProgressDeadlineExceeded"},
		}}
		_, err = workloads.UpdateStatus(ctx, d, metav1.UpdateOptions{})
		require.NoError(t, err)
		return true
	})
	y.expectFailure(receipt, "readiness_failed")
	cm, err := maps.Get(ctx, "tracking", metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, "pending", cm.Data["environment"])
	cluster := y.cluster("dev-0")
	require.Equal(t, []any{"tracking"}, cluster["incomplete"])
	assert.Equal(t, original, cluster["installed"].(document)["tracking"].(document)["revision"])
	blocked := y.post("clusters/dev-0/previews", document{"candidate": "0.3.0"}, 409)
	assert.Contains(t, blocked["error"], "incomplete")
	t.Log("missing resource and incomplete apply both prevented a controller upgrade")
	return partial
}

func (y *yard) checkGitSafety(first, delayed, deployed string) {
	t := y.t
	// Limit this later push to the one controller that is already ahead.
	for _, id := range []string{"dev-1", "dev-2"} {
		y.setEnvironment(id, "qa")
	}
	y.expectFailure(y.push(first, delayed, y.secret, "delayed", 200), "source_failed")
	for _, id := range []string{"dev-1", "dev-2"} {
		y.setEnvironment(id, "dev")
	}
	y.git("switch", "--quiet", "-c", "unmerged")
	write(t, filepath.Join(y.source, "defaults.yaml"), "environment: unmerged\n")
	unmerged := y.commit("Unmerged changes")
	y.git("switch", "--quiet", "main")
	y.expectFailure(y.deployOne(unmerged), "source_failed")
	link := filepath.Join(y.source, "chart", "external-link")
	require.NoError(t, os.Symlink("../defaults.yaml", link))
	y.expectFailure(y.deployOne(y.commit("Disallow symbolic links")), "source_failed")
	require.NoError(t, os.Remove(link))
	write(t, filepath.Join(y.source, "chart", "templates", "wrong.yaml"), "kind: ConfigMap\napiVersion: v1\nmetadata:\n  name: outside\n  namespace: dev-1\n")
	y.expectFailure(y.deployOne(y.commit("Disallow cross-namespace changes")), "render_failed")
	require.NoError(t, os.Remove(filepath.Join(y.source, "chart", "templates", "wrong.yaml")))
	write(t, filepath.Join(y.source, "workload.yaml"), "workload:\n  enabled: false\n")
	y.expectFailure(y.deployOne(y.commit("Refuse automatic pruning")), "prune_requires_review")
	current := y.cluster("dev-0")
	require.Empty(t, current["incomplete"], "failures before a write leave no incomplete apply")
	assert.Equal(t, deployed, current["installed"].(document)["tracking"].(document)["revision"])
	t.Log("delayed push, unmerged commit, symbolic link, cross-namespace chart and implicit prune declined")
}

func (y *yard) setEnvironment(id, value string) {
	y.t.Helper()
	input := document{"labelVersion": y.cluster(id)["labelVersion"], "changes": document{"environment": value}}
	y.do("PATCH", y.primary+"/api/v1/clusters/"+id+"/labels", y.operator, input, nil, 200)
}
