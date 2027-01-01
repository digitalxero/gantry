package gantry

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"gantry/internal/testpki"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// A rolling update stops a hub while receipts and renewals are in flight.
// They must be able to commit and answer inside the drain period.
func TestStopSignalLetsAcceptedRequestsFinish(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	accepted, release := make(chan struct{}), make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(accepted)
		<-release
		if r.Context().Err() != nil {
			http.Error(w, "cancelled by the stop signal", http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, "committed")
	})
	served := make(chan error, 1)
	go func() { served <- serveListener(ctx, listener, handler, nil) }()
	type reply struct {
		status int
		body   string
		err    error
	}
	answered := make(chan reply, 1)
	go func() {
		resp, err := http.Get("http://" + listener.Addr().String())
		if err != nil {
			answered <- reply{err: err}
			return
		}
		defer closeResource(resp.Body)
		body, err := io.ReadAll(resp.Body)
		answered <- reply{resp.StatusCode, string(body), err}
	}()
	<-accepted
	stop()
	require.Eventually(t, func() bool {
		conn, err := net.DialTimeout("tcp", listener.Addr().String(), time.Second)
		if err == nil {
			_ = conn.Close()
		}
		return err != nil
	}, 5*time.Second, 10*time.Millisecond, "the stop signal must close the listener to new work")
	close(release)
	got := <-answered
	require.NoError(t, got.err)
	assert.Equal(t, http.StatusOK, got.status)
	assert.Equal(t, "committed", got.body)
	assert.NoError(t, <-served)
}

// net/http answers 200 with an empty body when a handler writes nothing.
func TestCancelledRequestNeverLooksCommitted(t *testing.T) {
	h := &hub{}
	for name, failure := range map[string]error{"cancelled": context.Canceled, "wrapped": fmt.Errorf("begin transaction: %w", context.Canceled)} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			r := httptest.NewRequest("POST", "/api/v1/controller/ack", strings.NewReader("{}")).WithContext(ctx)
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			h.serveEndpoint(func(http.ResponseWriter, *http.Request) (any, error) { return nil, failure }, controllerAPI)(w, r)
			assert.Equal(t, http.StatusServiceUnavailable, w.Code)
			assert.JSONEq(t, `{"error":"request cancelled"}`, w.Body.String())
		})
	}
	// A definite refusal is still reported as such.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r := httptest.NewRequest("POST", "/api/v1/controller/ack", strings.NewReader("{}")).WithContext(ctx)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.serveEndpoint(func(http.ResponseWriter, *http.Request) (any, error) { return nil, problem(409, "lease lost") }, controllerAPI)(w, r)
	assert.Equal(t, http.StatusConflict, w.Code)
}

// An older hub can still stop mid-request and answer 200 with no body.
func TestControllerRequiresAConfirmedReply(t *testing.T) {
	body := ""
	a := &agent{config: &controllerConfig{Cluster: "west", HubURL: "https://hub.example.org"}}
	a.http = &http.Client{Transport: queueTransport(func(*http.Request) (*http.Response, error) { return queueReply(body), nil })}
	for _, op := range []string{"renew", "prepare", "progress", "samples", "ack"} {
		err := a.call(t.Context(), op, ticket{Seq: 1, Lease: "lease"}, nil)
		require.ErrorIs(t, err, errHubUnavailable, op)
	}
	assert.Zero(t, a.connected.Load(), "an unconfirmed reply is not a healthy connection")
	var item work
	require.NoError(t, a.call(t.Context(), "next", heartbeat{Version: "1.0.0"}, &item), "an idle receive has no body")
	assert.Zero(t, item.Seq)
	body = "true\n"
	require.NoError(t, a.call(t.Context(), "ack", ticket{Seq: 1, Lease: "lease"}, nil))
	var renewed renewedLeases
	body = `{"renewed":[4]}`
	require.NoError(t, a.call(t.Context(), "renew", leaseRequest{Tickets: []ticket{{Seq: 4, Lease: "lease"}}}, &renewed))
	assert.Equal(t, []int64{4}, renewed.Renewed)
}

// A silent hub must not cancel every job that still holds confirmed time.
func TestEmptyRenewalKeepsConfirmedLeases(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := &agent{config: &controllerConfig{Cluster: "west", HubURL: "https://hub.example.org"}}
		a.http = &http.Client{Transport: queueTransport(func(*http.Request) (*http.Response, error) { return queueReply(""), nil })}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		expiry := time.AfterFunc(localLeaseLimit, cancel)
		defer expiry.Stop()
		a.renewActive(t.Context(), []activeLease{{ticket: ticket{Seq: 1, Lease: "lease"}, ctx: ctx, cancel: cancel, expiry: expiry}})
		require.NoError(t, ctx.Err(), "no reply grants no time, but takes none away")
		time.Sleep(localLeaseLimit)
		synctest.Wait()
		require.ErrorIs(t, ctx.Err(), context.Canceled, "the original local deadline still applies")
	})
}

func TestHandshakeInterruptionIsNotAnIdentityFailure(t *testing.T) {
	reset := &net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")}
	for name, err := range map[string]error{
		"refused":      &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")},
		"reset":        reset,
		"wrapped":      fmt.Errorf("handshake: %w", reset),
		"closed":       io.EOF,
		"truncated":    io.ErrUnexpectedEOF,
		"timed out":    context.DeadlineExceeded,
		"io deadline":  os.ErrDeadlineExceeded,
		"write failed": &net.OpError{Op: "write", Net: "tcp", Err: errors.New("broken pipe")},
	} {
		assert.True(t, interruptedHandshake(err), name)
	}
	for name, err := range map[string]error{
		"rejected hub":     errControllerTLS,
		"untrusted issuer": &tls.CertificateVerificationError{Err: errors.New("unknown authority")},
		"protocol alert":   &net.OpError{Op: "remote error", Err: errors.New("tls: protocol version not supported")},
		"local alert":      &net.OpError{Op: "local error", Err: errors.New("tls: bad certificate")},
		"not TLS":          tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"},
	} {
		assert.False(t, interruptedHandshake(err), name)
	}
}

// The dialer itself must report a hub that drops the connection mid-handshake
// as unreachable. Every active lease would otherwise be cancelled at once.
func TestDroppedHandshakeReportsAnUnreachableHub(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, testpki.Issue(root, "127.0.0.1", []string{"dev-0"}, nil))
	dir := filepath.Join(root, "dev-0")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			// Read the ClientHello, then vanish like a restarting replica.
			_, _ = conn.Read(make([]byte, 1))
			_ = conn.Close()
		}
	}()
	credentials := &controllerCredentials{cluster: "dev-0", files: controllerTLSConfig{Mode: "external", TrustDomain: "fleet.example.org",
		CAFile: filepath.Join(dir, "ca.crt"), CertFile: filepath.Join(dir, "tls.crt"), KeyFile: filepath.Join(dir, "tls.key")}}
	a := &agent{config: &controllerConfig{Cluster: "dev-0", HubURL: "https://" + listener.Addr().String()}, http: credentials.client()}
	err = a.call(t.Context(), "renew", leaseRequest{Tickets: []ticket{{Seq: 1, Lease: "lease"}}}, &renewedLeases{})
	require.ErrorIs(t, err, errHubUnavailable)
	assert.NotErrorIs(t, err, errControllerTLS)
}

func TestUnansweredAPIRequestsAreNotWorkloadChanges(t *testing.T) {
	deployments := schema.GroupResource{Group: "apps", Resource: "deployments"}
	for name, err := range map[string]error{
		"write race":     apierrors.NewConflict(deployments, "web", errors.New("object was modified")),
		"request timed":  apierrors.NewTimeoutError("request did not complete", 1),
		"server timeout": apierrors.NewServerTimeout(deployments, "get", 1),
		"throttled":      apierrors.NewTooManyRequests("slow down", 1),
		"server error":   apierrors.NewInternalError(errors.New("etcd leader changed")),
		"unavailable":    apierrors.NewServiceUnavailable("apiserver starting"),
		"transport":      &url.Error{Op: "Get", URL: "https://10.0.0.1/apis", Err: context.DeadlineExceeded},
		"rate limiter":   fmt.Errorf("client rate limiter Wait returned an error: %w", errors.New("rate: Wait(n=1) would exceed context deadline")),
		"wrapped":        fmt.Errorf("read slot: %w", apierrors.NewServiceUnavailable("apiserver starting")),
	} {
		assert.True(t, unanswered(err), name)
	}
	for name, err := range map[string]error{
		"no error":         nil,
		"identity changed": errChanged,
		"wrapped change":   fmt.Errorf("slot: %w", errChanged),
		"scaling":          errScaling,
		"binding":          errScaleBinding,
		"limit":            errScaleLimit,
		"missing":          apierrors.NewNotFound(deployments, "web"),
		"forbidden":        apierrors.NewForbidden(deployments, "web", errors.New("rbac")),
		"invalid":          apierrors.NewInvalid(schema.GroupKind{Group: "apps", Kind: "Deployment"}, "web", nil),
		"drift":            errors.New("installed configuration has drifted"),
		"wait expired":     context.DeadlineExceeded,
	} {
		assert.False(t, unanswered(err), name)
	}
}

func TestSteadyRepeatsOnlyOpenQuestions(t *testing.T) {
	busy := apierrors.NewServiceUnavailable("apiserver starting")
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		start := time.Now()
		err := steady(t.Context(), apiPatience, func(context.Context) error {
			if calls++; calls < 4 {
				return busy
			}
			return nil
		})
		require.NoError(t, err)
		assert.Equal(t, 4, calls)
		assert.Equal(t, 6*time.Second, time.Since(start))

		calls = 0
		require.ErrorIs(t, steady(t.Context(), apiPatience, func(context.Context) error { calls++; return errChanged }), errChanged)
		assert.Equal(t, 1, calls, "a changed workload is an answer")

		start = time.Now()
		require.ErrorIs(t, steady(t.Context(), apiPatience, func(context.Context) error { return busy }), busy)
		assert.Equal(t, apiPatience, time.Since(start), "patience bounds an outage outside an analysis window")

		round, cancel := analysisRound(t.Context(), 90*time.Second)
		defer cancel()
		start = time.Now()
		require.ErrorIs(t, steady(round, 0, func(context.Context) error { return busy }), busy)
		assert.Equal(t, 90*time.Second, time.Since(start), "inside a window only its deadline ends the wait")
		assert.ErrorIs(t, context.Cause(round), context.DeadlineExceeded)
	})
}

// One API timeout during analysis used to revert a healthy release.
func TestAnalysisSurvivesAnUnansweredRound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		item := testWork(blueGreen)
		item.ticket = ticket{Seq: 7, Lease: "lease"}
		p := window(t, item, 100000)
		var actions []string
		a := &agent{config: &controllerConfig{Cluster: "west", HubURL: "https://hub.example.org"}}
		a.http = &http.Client{Transport: queueTransport(func(r *http.Request) (*http.Response, error) {
			var req progressRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				return nil, err
			}
			actions = append(actions, req.Action+":"+req.Reason)
			reply := *p
			if req.Action == "abort" {
				reply.abort(req.Reason)
			}
			data, err := json.Marshal(reply)
			if err != nil {
				return nil, err
			}
			return queueReply(string(data)), nil
		})}
		run := &releaseRun{traffic: traffic{agent: a}, item: item, p: p}
		attempts := 0
		require.NoError(t, run.analyzeWith(t.Context(), func(context.Context) ([]observation, error) {
			if attempts++; attempts == 1 {
				return nil, apierrors.NewServerTimeout(schema.GroupResource{Group: "apps", Resource: "deployments"}, "get", 1)
			}
			return []observation{}, nil
		}))
		assert.Equal(t, 2, attempts)
		assert.Equal(t, []string{"sample:"}, actions, "the open question was asked again and never reported as drift")

		actions = nil
		require.NoError(t, run.analyzeWith(t.Context(), func(context.Context) ([]observation, error) { return nil, errChanged }))
		assert.Equal(t, []string{"abort:candidate_changed"}, actions)

		run.p, actions = window(t, item, 100000), nil
		require.NoError(t, run.analyzeWith(t.Context(), func(context.Context) ([]observation, error) {
			return nil, apierrors.NewServiceUnavailable("apiserver starting")
		}))
		assert.Equal(t, []string{"abort:analysis_timeout"}, actions, "an outage that outlasts the window is a timeout")
	})
}

func TestRemovedEmptyListIsAReportedChange(t *testing.T) {
	for _, key := range []string{"env", "containers", "initContainers"} {
		r := &report{Changes: []change{}}
		r.diff("tracking", "Deployment/dev/web", "/spec", map[string]any{key: []any{}, "kept": "same"}, map[string]any{"kept": "same"})
		assert.Equal(t, []change{{"tracking", "Deployment/dev/web", "/spec/" + key, "removed"}}, r.Changes, key)
	}
	r := &report{Changes: []change{}}
	r.diff("tracking", "Deployment/dev/web", "/spec", map[string]any{"env": []any{map[string]any{"name": "PORT", "value": "8080"}}}, map[string]any{})
	assert.Equal(t, []change{{"tracking", "Deployment/dev/web", "/spec/env/PORT", "removed"}}, r.Changes, "named entries are still reported one by one")
}
