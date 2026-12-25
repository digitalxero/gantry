//go:build integration

package integration_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const analysisApp = `
  dispatch:
    repository: shipping/dispatch
    ref: refs/heads/main
    selector: {cluster: live-0}
    rollout:
      strategy: blueGreen
      autoscaling: {maxReplicas: 12}
      interval: 1s
      timeout: 30s
      failureThreshold: 1
      triggers:
        - name: error-ratio
          type: prometheus
          metadata:
            query: 'max(http_error_ratio{release="{{candidate}}"})'
            operator: lte
            unit: ratio
            threshold: "0.01"
`

// Exercise the real hub contract on every backend using a synthetic controller.
// The kind test separately checks actual Services, traffic and Prometheus.
func (h *harness) verifyAnalysis(t *testing.T) {
	t.Helper()
	plan := h.post("plans", document{"application": "dispatch", "revision": strings.Repeat("d", 40), "selector": "selector: {cluster: live-0}"}, 200)
	require.Equal(t, "blueGreen", plan["strategy"])
	scaling := plan["analysis"].(document)["autoscaling"].(document)
	require.EqualValues(t, 12, scaling["maxReplicas"])
	assert.NotContains(t, plan["analysis"].(document)["checks"].([]any)[0].(document), "query")
	receipt := h.post("plans/"+plan["id"].(string)+"/approve", document{"confirmProduction": true}, 200)
	job, _ := h.control(h.primary, "live-0", "next", document{"version": "0.1.0"}, 200)
	require.Equal(t, receipt["release"], job["release"])
	require.Equal(t, true, job["batchSamples"])
	// The gateway job reserved this name before failing. A different
	// service must not slip into it while the application is incomplete.
	h.control(h.secondary, "live-0", "prepare", document{"lease": job["lease"], "seq": job["seq"], "strategy": "blueGreen", "autoscaling": scaling,
		"objects": []string{"ConfigMap/live-0/gateway"}}, 409)
	ids := []string{"Deployment/shipping/dispatch-blue", "Deployment/shipping/dispatch-green", "Service/shipping/dispatch", "Service/shipping/dispatch-preview"}
	prepare := document{"seq": job["seq"], "lease": job["lease"], "objects": ids}
	h.control(h.secondary, "live-0", "prepare", prepare, 409)
	prepare["strategy"] = "blueGreen"
	// Older clients and mismatched ceilings cannot acknowledge the plan.
	h.control(h.secondary, "live-0", "prepare", prepare, 409)
	prepare["autoscaling"] = document{"maxReplicas": 10}
	h.control(h.secondary, "live-0", "prepare", prepare, 409)
	prepare["autoscaling"] = scaling
	h.control(h.secondary, "live-0", "prepare", prepare, 200)
	hash := strings.Repeat("a", 64)
	ack := document{"seq": job["seq"], "lease": job["lease"], "result": document{"code": "applied", "success": true, "objects": ids, "manifestHash": hash, "inputHash": hash}}
	h.control(h.primary, "live-0", "ack", ack, 409)
	step := func(action string, fields document, status int) document {
		fields["seq"], fields["lease"], fields["action"] = job["seq"], job["lease"], action
		reply, _ := h.control(h.secondary, "live-0", "progress", fields, status)
		return reply
	}
	// Progress must acquire the exact service lease before transitioning.
	h.control(h.primary, "live-0", "progress", document{"lease": "wrong", "seq": job["seq"], "action": "stage",
		"manifestHash": hash, "inputHash": hash, "serviceHash": hash, "selectorHash": hash}, 409)
	stage := document{"manifestHash": hash, "inputHash": hash, "serviceHash": hash, "selectorHash": hash}
	step("stage", stage, 409)
	stage["scaleUID"] = "test-scale"
	step("stage", stage, 200)
	step("promote", document{}, 409)
	step("route", document{"uid": "delivery-1", "generation": 1}, 409)
	step("route", document{"uid": "delivery-1", "generation": 1, "workloadHash": hash}, 200)
	step("observe", document{}, 200)
	step("sample", document{}, 409)
	scale := document{"generation": 2, "demand": 8, "stable": 0, "candidate": 8}
	reading := document{"seq": job["seq"], "lease": job["lease"], "scale": scale, "observations": []document{{"value": 0.08, "at": time.Now().UnixMilli()}}}
	stale := document{"seq": 9999999, "lease": "expired", "observations": []document{{}}}
	// Reject malformed input before applying any part. Once admitted,
	// an expired neighbour cannot prevent this service's own rollback.
	for _, entries := range [][]document{
		{reading}, {reading, reading}, {reading, {"seq": 11111, "lease": "x", "action": "promote"}},
		{reading, stale, stale, stale, stale, stale, stale, stale, stale},
	} {
		h.control(h.primary, "live-0", "samples", document{"samples": entries}, 400)
	}
	batch, _ := h.control(h.primary, "live-0", "samples", document{"samples": []document{stale, reading}}, 200)
	decisions := batch["decisions"].([]any)
	require.Len(t, decisions, 2)
	assert.EqualValues(t, 9999999, decisions[0].(document)["seq"])
	assert.Nil(t, decisions[0].(document)["progress"])
	require.Equal(t, job["seq"], decisions[1].(document)["seq"])
	bad := decisions[1].(document)["progress"].(document)
	require.Equal(t, "reverting", bad["phase"])
	assert.Equal(t, "threshold_failed", bad["reason"])
	step("promote", document{}, 409)
	h.control(h.primary, "live-0", "ack", ack, 409)
	ack["result"] = document{"success": false, "code": "threshold_failed"}
	h.control(h.secondary, "live-0", "ack", ack, 409)
	step("restore", document{}, 200)
	// A controller may have waited for rendering longer than the standard
	// deployment budget. A gated attempt has its own larger deadline.
	timing := document{"renderWaitMs": (16 * time.Minute).Milliseconds(), "analysisMs": 1000, "observationWaitMs": 1001}
	ack["result"].(document)["timing"] = timing
	h.control(h.secondary, "live-0", "ack", ack, 400)
	timing["observationWaitMs"] = 500
	h.control(h.primary, "live-0", "ack", ack, 200)
	step("restore", document{}, 409)
	view, _ := h.do("GET", h.primary+"/api/v1/releases/"+job["release"].(string)+"?targets=true", h.operator, nil, nil, 200)
	assert.EqualValues(t, 1, view["failed"])
	assert.Nil(t, view["validatedMs"].(document)["all"])
	target := view["targets"].([]any)[0].(document)
	assert.EqualValues(t, (16 * time.Minute).Milliseconds(), target["timing"].(document)["renderWaitMs"])
	assert.EqualValues(t, 500, target["timing"].(document)["observationWaitMs"])
	progress := target["progress"].(document)
	assert.Equal(t, "rolled_back", progress["phase"])
	assert.Equal(t, scaling, progress["autoscaling"])
	assert.Equal(t, "test-scale", progress["candidate"].(document)["scaleUID"])
	assert.EqualValues(t, 8, progress["live"].(document)["scale"].(document)["candidate"])
	assert.Equal(t, 0.08, progress["live"].(document)["checks"].([]any)[0].(document)["value"])
	t.Log("both hub replicas required the reviewed strategy, observations and rollback before completing a failed release")
}
