package gantry

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/util/flowcontrol"
)

func TestPrometheusResultShape(t *testing.T) {
	for name, input := range map[string]string{
		"scalar": `{"resultType":"scalar","result":[123.125,"1.25"]}`,
		"vector": `{"resultType":"vector","result":[{"metric":{"team":"shipping"},"value":[123.125,"1.25"]}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			sample := parseObservation([]byte(`{"status":"success","data":` + input + `}`))
			require.NotNil(t, sample.Value)
			assert.Equal(t, 1.25, *sample.Value)
			assert.Equal(t, int64(123125), sample.At)
		})
	}
	for _, input := range []string{
		`{}`, `no JSON`,
		`{"status":"error","data":{"resultType":"scalar","result":[123,"0"]}}`,
		`{"status":"success","warnings":["partial"],"data":{"resultType":"scalar","result":[123,"0"]}}`,
		`{"status":"success","data":{"resultType":"scalar","result":[123,"Inf"]}}`,
		`{"status":"success","data":{"resultType":"scalar","result":[123,"-Inf"]}}`,
		`{"status":"success","data":{"resultType":"scalar","result":[123,"NaN"]}}`,
		`{"status":"success","data":{"resultType":"scalar","result":[null,"0"]}}`,
		`{"status":"success","data":{"resultType":"scalar","result":[123,null]}}`,
		`{"status":"success","data":{"resultType":"matrix","result":[]}}`,
		`{"status":"success","data":{"resultType":"vector","result":[]}}`,
		`{"status":"success","data":{"resultType":"vector","result":[{"value":[123,"0"]},{"value":[123,"0"]}]}}`,
		`{"status":"success","data":{"resultType":"vector","result":[{"histogram":[123,{}]}]}}`,
	} {
		assert.Nil(t, parseObservation([]byte(input)).Value, input)
	}
}

func TestPrometheusTransport(t *testing.T) {
	var escaped atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { escaped.Store(true) }))
	defer other.Close()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer dedicated", r.Header.Get("Authorization"))
		assert.Equal(t, "POST", r.Method)
		assert.Equal(t, "/prom/api/v1/query", r.URL.Path)
		switch r.FormValue("query") {
		case "redirect":
			http.Redirect(w, r, other.URL, 307)
		case "large":
			_, _ = io.WriteString(w, strings.Repeat(" ", 1<<20)+`{"status":"success","data":{"resultType":"scalar","result":[1,"3"]}}`)
		case "failure":
			http.Error(w, "no", 503)
		case `sum(rate(errors{release="ABC",application="parcel",namespace="shipping",cluster="dev-0",revision="abcd"}[5m]))`:
			_, _ = io.WriteString(w, `{"status":"success","data":{"resultType":"scalar","result":[1,"0"]}}`)
		default:
			t.Error("unexpected query")
		}
	}))
	defer s.Close()
	t.Setenv("METRICS_TEST", "dedicated")
	p := &prometheusConfig{URL: s.URL + "/prom/", TokenEnv: "METRICS_TEST"}
	require.NoError(t, p.setup(&controllerConfig{}, true))
	defer p.client.CloseIdleConnections()
	q := expandQuery(`sum(rate(errors{release="{{candidate}}",application="{{application}}",namespace="{{namespace}}",cluster="{{cluster}}",revision="{{revision}}"}[5m]))`, work{Release: "ABC", Application: "parcel", Revision: "abcd", Cluster: "dev-0"}, "shipping")
	require.NotNil(t, p.query(t.Context(), q).Value)
	for _, bad := range []string{"redirect", "large", "failure"} {
		assert.Nil(t, p.query(t.Context(), bad).Value)
	}
	assert.False(t, escaped.Load())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	assert.Nil(t, p.query(ctx, q).Value)
}

func testWork(strategy string) work {
	return work{Release: "NEW", Stable: &slotIdentity{Slot: "blue", Release: "OLD", ServiceHash: strings.Repeat("a", 64)}, Rollout: &rolloutPolicy{
		Strategy: strategy, InitialDelay: time.Second, Interval: time.Second, DrainDelay: 4 * time.Second, Timeout: 10 * time.Second, SuccessThreshold: 2, FailureThreshold: 2,
		Triggers: []trigger{
			{Name: "errors", Type: "prometheus", Metadata: triggerMetadata{Query: `errors{release="{{candidate}}"}`, Operator: "lte", Threshold: "0.01"}},
			{Name: "requests", Type: "prometheus", Metadata: triggerMetadata{Query: `requests{release="{{candidate}}"}`, Operator: "gte", Threshold: "100"}},
		},
	}}
}

func window(t *testing.T, item work, now int64) *rolloutProgress {
	t.Helper()
	p := &rolloutProgress{}
	require.NoError(t, item.Rollout.validate())
	hash := strings.Repeat("a", 64)
	require.Error(t, p.transition(now, item, progressRequest{Action: "promote"}))
	require.NoError(t, p.transition(now, item, progressRequest{Action: "stage", SelectorHash: hash, ServiceHash: hash, ManifestHash: hash, InputHash: hash}))
	require.Error(t, p.transition(now, item, progressRequest{Action: "observe"}))
	require.NoError(t, p.transition(now, item, progressRequest{Action: "route", UID: "new", Generation: 1}))
	require.NoError(t, p.transition(now, item, progressRequest{Action: "observe"}))
	assert.Error(t, p.transition(now, item, progressRequest{Action: "sample"}))
	return p
}

func observeAt(now int64, errors, requests float64) progressRequest {
	return progressRequest{Action: "sample", Observations: []observation{{Value: &errors, At: now}, {Value: &requests, At: now}}}
}

func TestABEachWindowMustPassIndependently(t *testing.T) {
	item := testWork(ab)
	const start int64 = 99000
	p := window(t, item, start)
	assert.Equal(t, "preview", p.Phase)
	assert.Equal(t, "green", p.Candidate.Slot)
	require.Error(t, p.transition(start+1000, item, progressRequest{Action: "sample", Observations: []observation{{}}}))
	for i := int64(1); i <= 2; i++ {
		at := start + i*1000
		require.NoError(t, p.transition(at, item, observeAt(at, 0.01, 100)))
	}
	require.Equal(t, "routing_live", p.Phase)
	require.NoError(t, p.transition(start+2000, item, progressRequest{Action: "observe"}))
	assert.Zero(t, p.Live.Passes)
	for i := int64(3); i <= 6; i++ {
		at := start + i*1000
		require.Equal(t, "live", p.Phase, "must drain before retiring")
		require.NoError(t, p.transition(at, item, observeAt(at, 0, 500)))
	}
	require.Equal(t, "retiring", p.Phase)
	require.NoError(t, p.transition(start+6000, item, progressRequest{Action: "confirm"}))
	require.NoError(t, p.transition(start+6000, item, progressRequest{Action: "promote"}))
	assert.Equal(t, "promoted", p.Phase)
	assert.Error(t, p.transition(start+7000, item, progressRequest{Action: "abort", Reason: "routing_failed"}))
}

func TestInconclusiveDataCannotPromote(t *testing.T) {
	item := testWork(blueGreen)
	p := window(t, item, 100000)
	require.Equal(t, "live", p.Phase)
	require.NoError(t, p.transition(101000, item, observeAt(101000, 0, 200)))
	assert.Equal(t, 1, p.Live.Passes)
	for i, stamp := range []int64{101000, 50000, 120000} {
		at := int64(102000 + i*1000)
		require.NoError(t, p.transition(at, item, observeAt(stamp, 0, 200)))
		assert.Equal(t, "stale", p.Live.Checks[0].State)
		assert.Zero(t, p.Live.Passes)
	}
	require.NoError(t, p.transition(105000, item, progressRequest{Action: "sample", Observations: []observation{{}, {}}}))
	assert.Equal(t, "unavailable", p.Live.Checks[0].State)
	require.NoError(t, p.transition(106000, item, observeAt(101000, 0, 200)))
	assert.Zero(t, p.Live.Passes)
	require.NoError(t, p.transition(110000, item, observeAt(110000, 0, 200)))
	require.Equal(t, "reverting", p.Phase)
	assert.Equal(t, "analysis_timeout", p.Reason)
	require.Error(t, p.transition(111000, item, progressRequest{Action: "promote"}))
	require.NoError(t, p.transition(111000, item, progressRequest{Action: "restore"}))
	assert.Equal(t, "rolled_back", p.Phase)
}

func TestInsufficientTrafficAndHighErrorsStopPromotion(t *testing.T) {
	for _, tc := range [][2]float64{{0, 0}, {0.01, 99}, {0.02, 1000}} {
		t.Run(fmt.Sprint(tc), func(t *testing.T) {
			item := testWork(ab)
			p := window(t, item, 100000)
			for _, at := range []int64{101000, 102000} {
				require.NoError(t, p.transition(at, item, observeAt(at, tc[0], tc[1])))
			}
			assert.Equal(t, "reverting", p.Phase)
			assert.Equal(t, "threshold_failed", p.Reason)
			assert.Nil(t, p.Live)
		})
	}
}

func TestStageTimingUsesTheReportingAttemptsBudget(t *testing.T) {
	plain := work{Kind: "deploy"}
	gated := work{Kind: "deploy", Rollout: &rolloutPolicy{Strategy: ab}}
	require.Equal(t, 15*time.Minute, plain.attemptBudget())
	require.Equal(t, 25*time.Minute, gated.attemptBudget())

	s := stageTiming{RenderWaitMs: (19 * time.Minute).Milliseconds(), SourceMs: time.Minute.Milliseconds(),
		AnalysisMs: (5 * time.Minute).Milliseconds(), ObservationWaitMs: time.Minute.Milliseconds()}
	assert.True(t, s.validFor(gated), "observation wait must not be counted twice")
	assert.False(t, s.validFor(plain))
	s.ReadyMs++
	assert.False(t, s.validFor(gated), "the combined stages exceed the attempt budget")
	s.ReadyMs = 0
	s.ObservationWaitMs = s.AnalysisMs + 1
	assert.False(t, s.validFor(gated))
	assert.False(t, (stageTiming{ObservationWaitMs: -1}).validFor(gated))
	assert.False(t, (stageTiming{SourceMs: -1}).validFor(plain))
	assert.False(t, (stageTiming{}).validFor(work{Kind: "preview"}))
}

func TestFrozenDenominator(t *testing.T) {
	assert.Nil(t, reached(nil, 0).All)
	samples := make([]int64, 999)
	for i := range samples {
		samples[i] = int64(999 - i)
	}
	s := reached(samples, 1000)
	assert.EqualValues(t, 1, *s.First)
	assert.EqualValues(t, 500, *s.P50)
	assert.EqualValues(t, 950, *s.P95)
	assert.EqualValues(t, 990, *s.P99)
	assert.Nil(t, s.All)
	assert.Nil(t, reached(samples[:989], 1000).P99)
	assert.EqualValues(t, 1000, *reached(append(samples, 1000), 1000).All)
}

func TestAnalysisDeadlineWhileWaitingForKubernetes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		limiter := flowcontrol.NewTokenBucketRateLimiter(5, 1)
		defer limiter.Stop()
		require.True(t, limiter.TryAccept())
		const remaining = 50 * time.Millisecond
		start := time.Now()
		round, cancel := analysisRound(t.Context(), remaining)
		defer cancel()
		// The next API token arrives in 200 ms. The trial must end with
		// its window cancelled so the controller reports analysis_timeout.
		require.Error(t, limiter.Wait(round))
		assert.ErrorIs(t, round.Err(), context.Canceled)
		assert.ErrorIs(t, context.Cause(round), context.DeadlineExceeded)
		assert.Equal(t, remaining, time.Since(start))
	})
}

func TestLeaseRecoveryRespectsAnalysisDeadlines(t *testing.T) {
	item := testWork(blueGreen)
	p := window(t, item, 100000)
	require.NoError(t, p.transition(101000, item, observeAt(101000, 0, 500)))
	require.Equal(t, 1, p.Live.Passes)
	p.resume(102000, 1, item.Rollout)
	assert.Zero(t, p.Live.Passes)
	assert.EqualValues(t, 100000, p.Live.Started)
	p.resume(110000, 2, item.Rollout)
	assert.Equal(t, "reverting", p.Phase)
	assert.Equal(t, "analysis_timeout", p.Reason)
	p = window(t, item, 100000)
	p.resume(101000, 5, item.Rollout)
	assert.Equal(t, "lease_exhausted", p.Reason)
	require.Equal(t, "reverting", p.Phase)
	p = window(t, item, 100000)
	for at := int64(101000); at <= 104000; at += 1000 {
		require.NoError(t, p.transition(at, item, observeAt(at, 0, 100)))
	}
	require.Equal(t, "retiring", p.Phase)
	p.resume(134001, 6, item.Rollout)
	require.NoError(t, p.transition(134001, item, progressRequest{Action: "confirm"}))
	assert.Equal(t, "routing_live", p.Phase)
	assert.Nil(t, p.Live)
	assert.Zero(t, p.ApprovedAt)
	assert.Error(t, p.transition(134002, item, progressRequest{Action: "promote"}))
}

func TestPreviewEvidenceCannotAuthorizeLiveTraffic(t *testing.T) {
	item := testWork(ab)
	item.Rollout.SuccessThreshold = 1
	item.Rollout.DrainDelay = 0
	item.Rollout.Triggers[0].Metadata.Unit = "ratio"
	require.Equal(t, "ratio", item.Rollout.review().Checks[0].Unit)
	p := window(t, item, 100000)
	require.NoError(t, p.transition(101000, item, observeAt(101000, 0, 500)))
	require.Equal(t, "routing_live", p.Phase)
	t.Run("expired handoff", func(t *testing.T) {
		expired := *p
		expired.resume(131001, 1, item.Rollout)
		assert.Equal(t, "reverting", expired.Phase)
		assert.Equal(t, "analysis_timeout", expired.Reason)
	})
	require.NoError(t, p.transition(101010, item, progressRequest{Action: "observe"}))
	require.NoError(t, p.transition(102100, item, observeAt(101000, 0, 500)))
	require.Equal(t, "live", p.Phase)
	assert.Equal(t, "stale", p.Live.Checks[0].State)
	require.NoError(t, p.transition(103100, item, observeAt(103100, -0.2, 500)))
	require.Equal(t, "live", p.Phase)
	assert.Equal(t, "unavailable", p.Live.Checks[0].State)
	require.NoError(t, p.transition(104100, item, observeAt(104100, 0.01, 500)))
	assert.Equal(t, "retiring", p.Phase)
	assert.Equal(t, "ratio", p.Live.Checks[0].Unit)
}

func TestPrometheusReleasesConnectionsBetweenRounds(t *testing.T) {
	var open atomic.Int32
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"status":"success","data":{"resultType":"scalar","result":[1,"0"]}}`)
	}))
	s.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			open.Add(1)
		case http.StateClosed:
			open.Add(-1)
		}
	}
	s.Start()
	defer s.Close()
	p := prometheusConfig{URL: s.URL}
	require.NoError(t, p.setup(&controllerConfig{}, true))
	item := testWork(ab)
	for range 2 {
		values := p.observe(t.Context(), item, "shipping")
		require.Len(t, values, len(item.Rollout.Triggers))
		for _, v := range values {
			require.NotNil(t, v.Value)
		}
		assert.Eventually(t, func() bool { return open.Load() == 0 }, 500*time.Millisecond, 5*time.Millisecond)
	}
}

type metricTransport struct {
	queueTransport
	closed atomic.Int64
}

func (m *metricTransport) CloseIdleConnections() {
	m.closed.Add(1)
}

func TestPrometheusServicesShareConnectionsAcrossShortGaps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		blocked := make(chan struct{})
		tr := &metricTransport{queueTransport: func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.PostFormValue("query"), "SLOW") {
				<-blocked
			}
			return queueReply(`{"status":"success","data":{"resultType":"scalar","result":[1,"0"]}}`), nil
		}}
		p := prometheusConfig{URL: "http://metrics", client: &http.Client{Transport: tr}}
		slow := testWork(ab)
		slow.Release = "SLOW"
		done := make(chan []observation, 1)
		go func() { done <- p.observe(t.Context(), slow, "shipping") }()
		synctest.Wait()
		for range 2 {
			for _, v := range p.observe(t.Context(), testWork(ab), "shipping") {
				assert.NotNil(t, v.Value)
			}
			assert.Zero(t, tr.closed.Load(), "another service is still sampling")
		}
		close(blocked)
		require.Len(t, <-done, 2)
		assert.Zero(t, tr.closed.Load(), "the next service may be ready immediately after this round")
	})
}
