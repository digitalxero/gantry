//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Both replicas receive the same confirmed plan while its cluster is idle.
// One creates the release. The loser must return that release's receipt.
func (h *harness) simultaneousApprovals(path, id string) {
	t := h.t
	t.Helper()
	type response struct {
		body document
		err  error
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	start, replies := make(chan struct{}), make(chan response, 2)
	for _, hub := range []string{h.primary, h.secondary} {
		req, err := http.NewRequestWithContext(ctx, "POST", hub+"/api/v1/"+path, strings.NewReader(`{"confirmProduction":true}`))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+h.operator)
		req.Header.Set("Content-Type", "application/json")
		go func() {
			<-start
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				replies <- response{err: err}
				return
			}
			defer func() { _ = res.Body.Close() }()
			var body document
			err = json.NewDecoder(res.Body).Decode(&body)
			if err == nil && res.StatusCode != http.StatusOK {
				err = fmt.Errorf("approval returned %d: %v", res.StatusCode, body["error"])
			}
			replies <- response{body, err}
		}()
	}
	close(start)
	var flags []bool
	for range 2 {
		r := <-replies
		require.NoError(t, r.err)
		assert.Equal(t, id, r.body["release"])
		assert.Equal(t, []any{"live-0"}, r.body["clusters"])
		flags = append(flags, r.body["duplicate"].(bool))
	}
	assert.ElementsMatch(t, []bool{true, false}, flags)
	require.Equal(t, float64(1), h.cluster("live-0")["queued"])
	t.Log("simultaneous approval on two replicas committed exactly one release")
}

func (h *harness) checkTakeover() {
	t := h.t
	before := h.primary
	request := document{"application": "tracking", "revision": strings.Repeat("5", 40), "selector": "selector: {environment: dev}"}
	plan := h.post("plans", request, 200)
	cfg := file(t, filepath.Join(h.dir, "hub.yaml"))
	updated := strings.Replace(cfg, "revision: 1", "revision: 2", 1)
	require.NotEqual(t, cfg, updated)
	next := origin(t)
	h.start("hub", write(t, filepath.Join(h.dir, "next.yaml"), updated), next, h.env...)
	h.do("GET", before+"/readyz", "", nil, nil, 503)
	h.control(before, "live-0", "next", document{"register": true, "version": "0.1.0"}, 503)
	h.control(next, "live-0", "next", document{"register": true, "version": "0.1.0"}, 200)
	h.do("GET", before+"/api/v1/fleet", h.operator, nil, nil, 503)
	h.do("POST", before+"/api/v1/plans", h.operator, request, nil, 503)
	h.primary = next
	h.post("plans/"+plan["id"].(string)+"/approve", document{}, 409)
	assert.NotEmpty(t, h.cluster("dev-0")["installed"])
	t.Log("a newer hub revision fenced the prior replica and its unapproved plan")
}
