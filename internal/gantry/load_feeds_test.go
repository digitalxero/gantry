//go:build loadtest

package gantry

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
)

// Each feed owns its streams. Delay one upload across several ticks and
// verify that neither another server nor a different bucket falls behind.
func TestLoadCounterFeeds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		m := &metricLoad{urls: []string{"http://one", "http://two"}}
		for i := range 4 {
			feed := make(chan metricSource, 4)
			m.feeds = append(m.feeds, feed)
			if i == 3 {
				continue
			}
			event := metricSource{cluster: loadID(i), release: "abc", lease: "old"}
			feed <- event
			feed <- metricSource{cluster: event.cluster, release: "abc", lease: "new"}
			event.stop = true
			feed <- event
		}
		arrivals := make(chan string, 32)
		l := &loadRun{loadOptions: loadOptions{PromServers: 2, ScrapeSeconds: 2}, metrics: m, api: &http.Client{Transport: queueTransport(func(r *http.Request) (*http.Response, error) {
			data, err := io.ReadAll(r.Body)
			assert.NoError(t, err)
			text := string(data)
			for i := range 3 {
				if !strings.Contains(text, loadID(i)) {
					continue
				}
				assert.Equal(t, m.urls[i%2]+"/api/v1/otlp/v1/metrics", r.URL.String())
				arrivals <- loadID(i) + " " + time.Since(start).String()
				if i == 0 && time.Since(start) == 500*time.Millisecond {
					time.Sleep(8 * time.Second)
				}
				return queueReply(""), nil
			}
			t.Error("unrecognized stream")
			return queueReply(""), nil
		})}}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		g, ctx := errgroup.WithContext(ctx)
		for i := range m.feeds {
			g.Go(func() error { return l.publishMetrics(ctx, i, start) })
		}
		time.Sleep(9*time.Second + 100*time.Millisecond)
		synctest.Wait()
		for i, feed := range m.feeds {
			feed <- metricSource{cluster: loadID(i), release: "abc", lease: "new", stop: true}
		}
		synctest.Wait()
		time.Sleep(3 * time.Second)
		cancel()
		require.NoError(t, g.Wait())
		close(arrivals)
		var got []string
		for s := range arrivals {
			got = append(got, s)
		}
		assert.ElementsMatch(t, []string{
			"site-0000 500ms", "site-0000 8.5s",
			"site-0001 1s", "site-0001 3s", "site-0001 5s", "site-0001 7s", "site-0001 9s",
			"site-0002 1.5s", "site-0002 3.5s", "site-0002 5.5s", "site-0002 7.5s",
		}, got)
		assert.Equal(t, int64(8000), m.maxGapMs.Load())
		assert.Equal(t, int64(8000), m.maxPublishMs.Load())
	})
}

func TestLoadCounterRoundAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &metricLoad{rounds: make(chan struct{}, 1)}
		start := time.Now()
		times := make(chan time.Duration, 8)
		p := &prometheusConfig{URL: "http://metrics", client: &http.Client{Transport: queueTransport(func(r *http.Request) (*http.Response, error) {
			times <- time.Since(start)
			time.Sleep(time.Second)
			return queueReply(`{"status":"success","data":{"resultType":"scalar","result":[1,"1"]}}`), nil
		})}}
		w := testWork(ab)
		var g errgroup.Group
		var wait [3]int64
		for i := range 2 {
			g.Go(func() error {
				obs := m.sample(t.Context(), p, w, &wait[i])
				assert.Len(t, obs, 2)
				for _, v := range obs {
					assert.NotNil(t, v.Value)
				}
				return nil
			})
			synctest.Wait()
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()
		assert.Nil(t, m.sample(ctx, p, w, &wait[2]))
		require.NoError(t, g.Wait())
		close(times)
		var seen []time.Duration
		for ts := range times {
			seen = append(seen, ts)
		}
		assert.Equal(t, []time.Duration{0, 0, time.Second, time.Second}, seen)
		assert.Equal(t, [3]int64{0, 1000, 1}, wait, "a cancelled round still spent time waiting for admission")
		assert.Equal(t, int64(1000), m.maxRoundWaitMs.Load())
		assert.Empty(t, m.rounds)
	})
}

// A slow query at capacity in one cluster must not park a second cluster's
// rollout. The channel covers only this observation, never the analysis timer.
func TestLoadCounterClusterIsolation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, b := testWork(ab), testWork(ab)
		a.Cluster, b.Cluster = loadID(0), loadID(1)
		m := &metricLoad{byCluster: map[string]chan struct{}{
			a.Cluster: make(chan struct{}, 1), b.Cluster: make(chan struct{}, 1),
		}}
		m.byCluster[a.Cluster] <- struct{}{}
		p := &prometheusConfig{URL: "http://metrics", client: &http.Client{Transport: queueTransport(func(*http.Request) (*http.Response, error) {
			return queueReply(`{"status":"success","data":{"resultType":"scalar","result":[1,"1"]}}`), nil
		})}}
		var waitA, waitB int64
		observed := make(chan []observation, 1)
		go func() { observed <- m.sample(t.Context(), p, a, &waitA) }()
		synctest.Wait()
		assert.Empty(t, observed)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		got := m.sample(ctx, p, b, &waitB)
		assert.Len(t, got, 2)
		assert.NoError(t, ctx.Err())
		assert.Zero(t, waitB)
		assert.Empty(t, m.byCluster[b.Cluster])
		time.Sleep(time.Second)
		<-m.byCluster[a.Cluster]
		require.Len(t, <-observed, 2)
		assert.EqualValues(t, 1000, waitA)
		assert.Empty(t, m.byCluster[a.Cluster])
	})
}

func TestLoadBusySamplerHonorsAnalysisDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := testWork(ab)
		w.Cluster = loadID(0)
		start := time.Now()
		m := &metricLoad{byCluster: map[string]chan struct{}{w.Cluster: make(chan struct{}, 1)}}
		m.byCluster[w.Cluster] <- struct{}{}
		p := window(t, w, start.UnixMilli())
		a := &agent{config: &controllerConfig{HubURL: "https://hub.example.org"}}
		a.http = &http.Client{Transport: queueTransport(func(req *http.Request) (*http.Response, error) {
			var checkpoint progressRequest
			if err := json.NewDecoder(req.Body).Decode(&checkpoint); err != nil {
				return nil, err
			}
			assert.Equal(t, "abort", checkpoint.Action)
			assert.Equal(t, "analysis_timeout", checkpoint.Reason)
			assert.Empty(t, checkpoint.Observations)
			if err := p.transition(time.Now().UnixMilli(), w, checkpoint); err != nil {
				return nil, err
			}
			reply, err := json.Marshal(p)
			return queueReply(string(reply)), err
		})}
		run := releaseRun{traffic: traffic{agent: a}, item: w, p: p}
		var wait int64
		err := run.analyzeWith(t.Context(), func(ctx context.Context) ([]observation, error) {
			return m.sample(ctx, nil, w, &wait), nil
		})
		require.NoError(t, err)
		assert.Equal(t, "reverting", run.p.Phase)
		assert.Equal(t, w.Rollout.Timeout, time.Since(start))
		assert.Equal(t, (w.Rollout.Timeout - w.Rollout.InitialDelay).Milliseconds(), wait)
		assert.Equal(t, wait, m.maxRoundWaitMs.Load())
		assert.Equal(t, "OLD", run.p.Stable.Release)
	})
}

func TestLoadObservationTimings(t *testing.T) {
	var s roundLatency
	assert.Equal(t, roundSummary{}, s.summary())
	for _, duration := range []time.Duration{200 * time.Microsecond, time.Second, 15 * time.Second, 18 * time.Second} {
		s.add(duration)
	}
	assert.Equal(t, roundSummary{Count: 4, MeanMicros: 8500050, MaxMicros: 18000000, OneSecond: 3, FifteenSeconds: 2}, s.summary())
}

func TestLoadQueryResults(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.PostFormValue("query") == "unavailable" {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_, _ = io.WriteString(w, `{"status":"success","data":{"resultType":"scalar","result":[1,"0"]}}`)
	}))
	defer s.Close()
	m := &metricLoad{}
	p := &prometheusConfig{URL: s.URL}
	require.NoError(t, p.setup(&controllerConfig{}, true))
	p.client.Transport = &loadQueries{p.client.Transport.(*http.Transport), m}
	defer p.client.CloseIdleConnections()
	assert.NotNil(t, p.query(t.Context(), "success").Value)
	assert.Nil(t, p.query(t.Context(), "unavailable").Value)
	assert.EqualValues(t, 1, m.fresh.Load())
	assert.EqualValues(t, 1, m.reused.Load())
	assert.EqualValues(t, 1, m.statusErrors.Load())
	cancelled, cancel := context.WithCancelCause(t.Context())
	cancel(context.DeadlineExceeded)
	assert.Nil(t, p.query(cancelled, "cancelled").Value)
	expired, end := context.WithDeadline(t.Context(), time.Now().Add(-time.Minute))
	defer end()
	assert.Nil(t, p.query(expired, "expired").Value)
	assert.EqualValues(t, 2, m.transportErrors.Load())
	assert.EqualValues(t, 1, m.cancelled.Load())
	assert.EqualValues(t, 1, m.timeouts.Load())
}
