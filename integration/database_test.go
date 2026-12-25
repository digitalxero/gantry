//go:build integration

package integration_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Interrupt only the two test hubs' connections to a disposable local writer.
// The database and its contents survive. No database admin access is needed.
type connectionWindow struct {
	ctx   context.Context
	close context.CancelFunc
}

type databaseLink struct {
	window atomic.Pointer[connectionWindow]
}

func (l *databaseLink) reconnect(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	l.window.Store(&connectionWindow{ctx, cancel})
}

func (l *databaseLink) open(t *testing.T, raw string) string {
	t.Helper()
	target, err := url.Parse(raw)
	require.NoError(t, err)
	require.Equal(t, "127.0.0.1", target.Hostname(), "integration uses only the disposable databases from scripts/integration.sh")
	require.NotEmpty(t, target.Port())
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	upstream := target.Host
	target.Host = listener.Addr().String()
	l.reconnect(t.Context())
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go relay(l.window.Load().ctx, conn, upstream)
		}
	}()
	return target.String()
}

func relay(ctx context.Context, client net.Conn, upstream string) {
	defer func() { _ = client.Close() }()
	db, err := new(net.Dialer).DialContext(ctx, "tcp4", upstream)
	if err != nil {
		return
	}
	defer func() { _ = db.Close() }()
	stop := context.AfterFunc(ctx, func() {
		_ = client.Close()
		_ = db.Close()
	})
	defer stop()
	go func() {
		_, _ = io.Copy(db, client)
		_ = db.Close()
	}()
	_, _ = io.Copy(client, db)
}

func (h *harness) writerRecovery(path, release string) {
	t := h.t
	t.Helper()
	h.link.window.Load().close()
	hosts := []string{h.primary, h.secondary}
	for _, host := range hosts {
		h.do("GET", host+"/healthz", "", nil, nil, http.StatusOK)
		start := time.Now()
		h.do("GET", host+"/readyz", "", nil, nil, http.StatusServiceUnavailable)
		assert.Less(t, time.Since(start), 3*time.Second, "database outage exceeded Kubernetes readiness budget")
		h.do("POST", host+"/api/v1/"+path, h.operator, document{"confirmProduction": true}, nil, http.StatusServiceUnavailable)
	}
	h.link.reconnect(t.Context())
	client := &http.Client{Timeout: 2 * time.Second}
	for _, host := range hosts {
		require.Eventually(t, func() bool {
			resp, err := client.Get(host + "/readyz")
			if err != nil {
				return false
			}
			_ = resp.Body.Close()
			return resp.StatusCode == http.StatusOK
		}, 40*time.Second, 250*time.Millisecond)
		body, _ := h.do("POST", host+"/api/v1/"+path, h.operator, document{"confirmProduction": true}, nil, http.StatusOK)
		assert.Equal(t, true, body["duplicate"])
		assert.Equal(t, release, body["release"])
	}
	assert.Equal(t, float64(1), h.cluster("live-0")["queued"])
	t.Log("both hubs stayed alive, refused approval without the writer and recovered the same queued release")
}
