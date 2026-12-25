//go:build integration

package integration_test

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Run before starting the development controllers so each lease and its
// completion order can be controlled across replicas, on every backend.
func (h *harness) serviceScheduling() {
	t := h.t
	const site = "dev-0"
	candidate := document{"image": "registry.example.org/gantry@sha256:" + strings.Repeat("1", 64), "sha256": strings.Repeat("2", 64)}
	info := document{"version": "0.1.0", "candidates": document{"0.3.0": candidate}}
	plan := func(app, rev string) string {
		p := h.post("plans", document{"application": app, "revision": strings.Repeat(rev, 40), "selector": "selector: {cluster: dev-0}"}, 200)
		return "plans/" + p["id"].(string) + "/approve"
	}
	claim := func(host string) document {
		item, _ := h.control(host, site, "next", info, 200)
		require.NotNil(t, item)
		return item
	}
	ack := func(host string, job document, status int) {
		h.control(host, site, "ack", document{"seq": job["seq"], "lease": job["lease"], "result": document{"success": false, "code": "test_declined"}}, status)
	}
	// A controller operation is exclusive, even if deployments arrive later.
	info["register"] = true
	h.control(h.primary, site, "next", info, 200)
	delete(info, "register")
	h.post("clusters/"+site+"/previews", document{"candidate": "0.3.0"}, 200)
	preview := claim(h.secondary)
	require.Equal(t, "preview", preview["kind"])
	b := plan("gateway", "b")
	a := h.post(plan("tracking", "a"), document{}, 200)
	dir := h.identity(site)
	client := mtlsClient(clientTLS(t, dir, file(t, filepath.Join(dir, "ca.crt"))))
	client.Timeout = time.Second
	req, err := http.NewRequestWithContext(t.Context(), "POST", h.controlOrigins[h.primary]+"/api/v1/controller/next", strings.NewReader(`{"version":"0.1.0"}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+h.tokens[site])
	resp, err := client.Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.ErrorIs(t, err, context.DeadlineExceeded, "held receive cannot cross the controller preview")
	ack(h.primary, preview, 200)

	first := claim(h.primary)
	require.Equal(t, a["release"], first["release"])
	stale := plan("tracking", "d")
	later := h.post(plan("tracking", "c"), document{}, 200)
	h.post(stale, document{}, 409)
	// An unrelated deployment cannot invalidate the gateway review.
	gateway := h.post(b, document{}, 200)
	second := claim(h.secondary)
	require.Equal(t, gateway["release"], second["release"])
	require.Greater(t, second["seq"], first["seq"])
	leaseA := document{"seq": first["seq"], "lease": first["lease"]}
	leaseB := document{"seq": second["seq"], "lease": second["lease"]}
	renewals := document{"tickets": []document{leaseA, leaseB}}
	answer, _ := h.control(h.primary, site, "renew", renewals, 200)
	assert.ElementsMatch(t, []any{first["seq"], second["seq"]}, answer["renewed"])
	h.control(h.primary, site, "renew", document{"tickets": []document{leaseA, leaseA}}, 400)
	h.control(h.primary, site, "renew", document{"tickets": []document{leaseA}, "seq": first["seq"], "lease": first["lease"]}, 400)

	h.post("clusters/"+site+"/previews", document{"candidate": "0.3.0"}, 409)
	ack(h.primary, second, 200)
	ack(h.secondary, second, 409)
	answer, _ = h.control(h.secondary, site, "renew", renewals, 200)
	assert.Equal(t, []any{first["seq"]}, answer["renewed"], "completed leases must drop out without losing the other service")
	sameServiceStale := plan("tracking", "f")
	mid := h.cluster(site)
	assert.EqualValues(t, 4, mid["queued"])
	assert.EqualValues(t, 2, mid["completed"])
	before := plan("gateway", "e")
	ack(h.secondary, first, 200)
	h.post(sameServiceStale, document{}, 409)
	head := claim(h.primary)
	require.Equal(t, later["release"], head["release"])
	assert.Less(t, head["seq"], second["seq"])
	ack(h.secondary, head, 200)
	h.post(before, document{}, 200)
	last := claim(h.secondary)
	require.Equal(t, "gateway", last["application"])
	ack(h.primary, last, 200)
	drained := h.cluster(site)
	assert.Equal(t, drained["queued"], drained["completed"])
	t.Log("two hubs preserved same-service order, independent approvals, out-of-order completions and the maintenance barrier")

	// One older service must remain visible even if a burst fills the
	// console's entire recent history. Do not duplicate a recent head.
	short := h.post(plan("tracking", "a"), document{}, 200)
	for range 50 {
		h.post(plan("gateway", "b"), document{}, 200)
	}
	current := claim(h.secondary)
	require.Equal(t, short["release"], current["release"])
	visible := func() []document {
		var out []document
		for _, v := range h.get()["jobs"].([]any) {
			job := v.(document)
			if job["cluster"] == site {
				out = append(out, job)
			}
		}
		return out
	}
	all := visible()
	require.Len(t, all, 51)
	assert.Equal(t, current["release"], all[50]["release"])
	assert.Equal(t, "running", all[50]["status"])
	ack(h.primary, current, 200)
	for range 50 {
		item := claim(h.secondary)
		require.Equal(t, "gateway", item["application"])
		ack(h.primary, item, 200)
	}
	assert.Len(t, visible(), 50)
	t.Log("an active service remains visible through 50 later changes, then drops out of bounded history")
}
