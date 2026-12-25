//go:build loadtest

package gantry

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

// This profile runs the example PromQL and the real hub decision protocol.
// Only traffic generation, Kubernetes operations and their confirmations are
// simulated. No simulation hooks are linked into the release binary.
type metricLoad struct {
	urls                               []string
	policy                             string
	feeds                              []chan metricSource
	maxGapMs, maxPublishMs             atomic.Int64
	rounds                             chan struct{}
	byCluster                          map[string]chan struct{}
	maxRoundWaitMs                     atomic.Int64
	queries, missing, writes           atomic.Int64
	stale, rechecked                   atomic.Int64
	transportErrors, statusErrors      atomic.Int64
	cancelled, timeouts, fresh, reused atomic.Int64
	admission, query, decision         roundLatency
}
type metricSource struct {
	cluster, release, lease string
	stop                    bool
}
type metricReport struct {
	Queries           int64        `json:"queries"`
	StaleChecks       int64        `json:"staleChecks"`
	RepeatLiveWindows int64        `json:"repeatLiveWindows"`
	Unavailable       int64        `json:"unavailable"`
	TransportErrors   int64        `json:"queryTransportErrors"`
	StatusErrors      int64        `json:"queryStatusErrors"`
	CounterBatches    int64        `json:"counterBatches"`
	CounterGapMs      int64        `json:"maxCounterIntervalMs"`
	PublishMs         int64        `json:"maxCounterPublishMs"`
	RoundWaitMs       int64        `json:"maxObservationWaitMs,omitempty"`
	QueryCancelled    int64        `json:"queryCancelled"`
	QueryTimeouts     int64        `json:"queryTimeouts"`
	Fresh             int64        `json:"newQueryConnections"`
	Reused            int64        `json:"reusedQueryConnections"`
	Admission         roundSummary `json:"admission"`
	Query             roundSummary `json:"query"`
	Decision          roundSummary `json:"decision"`
	ExpectedRollbacks int          `json:"expectedRollbacks"`
	RollbackMs        *milestones  `json:"rollbackMs,omitempty"`
}

func (l *loadRun) metricPolicy(t *testing.T) string {
	t.Helper()
	var hub hubConfig
	raw, err := os.ReadFile("../../examples/rollout/hub.yaml")
	require.NoError(t, err)
	require.NoError(t, yaml.Unmarshal(raw, &hub))
	require.NotNil(t, hub.Applications["parcel"])
	policy := hub.Applications["parcel"].Rollout
	require.NotNil(t, policy)
	policy.Strategy = l.Strategy
	if l.Fast {
		policy.InitialDelay, policy.Interval = 5*time.Second, time.Second
		policy.DrainDelay, policy.Timeout = 7*time.Second, 40*time.Second
		for i := range policy.Triggers {
			m := &policy.Triggers[i].Metadata
			m.Query = strings.ReplaceAll(m.Query, "[2m]", "[5s]")
		}
	}
	require.NoError(t, policy.validate())
	data, err := yaml.Marshal(policy)
	require.NoError(t, err)
	return strings.ReplaceAll(strings.TrimSpace(string(data)), "\n", "\n      ")
}

func (l *loadRun) setupMetrics(t *testing.T) {
	t.Helper()
	m := &metricLoad{policy: l.metricPolicy(t)}
	if l.PromWorkers > 0 {
		m.rounds = make(chan struct{}, l.PromWorkers)
	}
	if l.SiteWorkers > 0 {
		m.byCluster = make(map[string]chan struct{}, l.Clusters)
		for i := range l.Clusters {
			m.byCluster[loadID(i)] = make(chan struct{}, l.SiteWorkers)
		}
	}
	// Stagger groups of sites across the configured scrape period. A slow
	// ingest must never prevent another group or server from publishing.
	feedCount := min(l.Clusters, l.PromServers*l.ScrapeSeconds)
	for range feedCount {
		m.feeds = append(m.feeds, make(chan metricSource, 2*((l.Clusters+feedCount-1)/feedCount)*l.Changes))
	}
	l.metrics = m

	var binary string
	if l.PromLocal {
		// Opt-in native execution avoids a userspace port forwarder per
		// connection on rootless hosts. Use the exact same pinned image.
		id, err := exec.CommandContext(t.Context(), "docker", "create", "--network", "none", promImage).Output()
		require.NoError(t, err)
		name := strings.TrimSpace(string(id))
		require.Regexp(t, "^[a-f0-9]{64}$", name)
		defer func() { assert.NoError(t, exec.Command("docker", "rm", "--force", name).Run()) }()
		binary = filepath.Join(l.dir, "prometheus")
		require.NoError(t, exec.CommandContext(t.Context(), "docker", "cp", name+":/bin/prometheus", binary).Run())
		require.NoError(t, os.Chmod(binary, 0700))
	}
	for range l.PromServers {
		addr := startMetricServer(t, binary, l.PromCPUs)
		require.Eventually(t, func() bool {
			res, err := l.api.Get(addr + "/-/ready")
			if err != nil {
				return false
			}
			defer closeResource(res.Body)
			return res.StatusCode == http.StatusOK
		}, 30*time.Second, 250*time.Millisecond)
		m.urls = append(m.urls, addr)
	}
}

const promImage = "docker.io/prom/prometheus@sha256:82bb24e3e06c60145789c95653b187f9b73fe7012489a756a0c4fa490a7829f6"

func startMetricServer(t *testing.T, binary string, cpus int) string {
	t.Helper()
	if binary != "" {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "prom.yml"), []byte("scrape_configs: []\n"), 0600))
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		require.NoError(t, err)
		addr := listener.Addr().String()
		require.NoError(t, listener.Close())
		cmd := exec.Command(binary, "--config.file=prom.yml", "--storage.tsdb.path=data", "--web.listen-address="+addr, "--web.enable-otlp-receiver")
		cmd.Dir = dir
		cmd.Env = []string{"HOME=" + dir, "GOMAXPROCS=" + strconv.Itoa(cpus)}
		var logs bytes.Buffer
		cmd.Stderr = &logs
		require.NoError(t, cmd.Start())
		t.Cleanup(func() {
			wait := make(chan error, 1)
			go func() { wait <- cmd.Wait() }()
			_ = cmd.Process.Signal(os.Interrupt)
			select {
			case err := <-wait:
				if !assert.NoError(t, err) {
					t.Log(logs.String())
				}
			case <-time.After(12 * time.Second):
				_ = cmd.Process.Kill()
				<-wait
				t.Error("Prometheus did not stop")
			}
		})
		return "http://" + addr
	}
	id, err := exec.CommandContext(t.Context(), "docker", "run", "--rm", "-d", "-p", "127.0.0.1::9090", promImage,
		"--config.file=/etc/prometheus/prometheus.yml", "--storage.tsdb.path=/tmp/gantry", "--web.enable-otlp-receiver").Output()
	require.NoError(t, err)
	name := strings.TrimSpace(string(id))
	require.Regexp(t, "^[a-f0-9]{64}$", name)
	t.Cleanup(func() { assert.NoError(t, exec.Command("docker", "rm", "--force", name).Run()) })
	port, err := exec.CommandContext(t.Context(), "docker", "port", name, "9090/tcp").Output()
	require.NoError(t, err)
	addr := strings.TrimSpace(string(port))
	require.Regexp(t, `^127\.0\.0\.1:[0-9]+$`, addr)
	return "http://" + addr
}

// Observe actual transport and HTTP failures separately from empty or
// unusable samples. The controller still decides how to interpret each query.
type loadQueries struct {
	*http.Transport
	metrics *metricLoad
}

func (r *loadQueries) RoundTrip(req *http.Request) (*http.Response, error) {
	trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		if info.Reused {
			r.metrics.reused.Add(1)
		} else {
			r.metrics.fresh.Add(1)
		}
	}}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
	resp, err := r.Transport.RoundTrip(req)
	if err != nil {
		r.metrics.transportErrors.Add(1)
		switch {
		case errors.Is(req.Context().Err(), context.Canceled):
			r.metrics.cancelled.Add(1)
		case errors.Is(req.Context().Err(), context.DeadlineExceeded), errors.Is(err, context.DeadlineExceeded):
			r.metrics.timeouts.Add(1)
		}
	} else if resp.StatusCode != http.StatusOK {
		r.metrics.statusErrors.Add(1)
	}
	return resp, err
}

// Keep per-request OTLP payloads bounded even for a 50,000-job burst.
// Each site publishes on a fixed cadence to the server that the agent queries.
// A superseded lease cannot remove the next attempt's counter stream.
type counterKey struct{ cluster, release string }

func (l *loadRun) publishMetrics(ctx context.Context, feed int, epoch time.Time) error {
	m := l.metrics
	events := m.feeds[feed]
	url := m.urls[feed%l.PromServers]
	active := map[counterKey]string{}
	interval := time.Duration(l.ScrapeSeconds) * time.Second
	offset := interval * time.Duration(feed+1) / time.Duration(len(m.feeds))
	timer := time.NewTimer(time.Until(epoch.Add(offset)))
	defer timer.Stop()
	var previous time.Time
	for {
		select {
		case <-ctx.Done():
			return nil
		case e := <-events:
			key := counterKey{e.cluster, e.release}
			if !e.stop {
				active[key] = e.lease
			} else if active[key] == e.lease {
				delete(active, key)
			}
		case <-timer.C:
			// Keep the real observation time. Never backdate or fill in
			// missing samples if the host cannot sustain the requested rate.
			at := time.Now()
			timer.Reset(interval)
			if len(active) == 0 {
				previous = time.Time{}
				continue
			}
			if !previous.IsZero() {
				recordMaximum(&m.maxGapMs, at.Sub(previous).Milliseconds())
			}
			previous = at
			if err := l.writeCounters(ctx, url, active, at, at.Sub(epoch)); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				return err
			}
			recordMaximum(&m.maxPublishMs, time.Since(at).Milliseconds())
		}
	}
}

func (l *loadRun) writeCounters(ctx context.Context, url string, active map[counterKey]string, at time.Time, elapsed time.Duration) error {
	const header = `{"resourceMetrics":[{"scopeMetrics":[{"metrics":[{"name":"http_requests","sum":{"aggregationTemporality":2,"isMonotonic":true,"dataPoints":[`
	var b bytes.Buffer
	flush := func() error {
		if b.Len() == 0 {
			return nil
		}
		b.Truncate(b.Len() - 1)
		b.WriteString(`]}}]}]}]}`)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url+"/api/v1/otlp/v1/metrics", bytes.NewReader(b.Bytes()))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := l.api.Do(req)
		if err != nil {
			return err
		}
		defer closeResource(resp.Body)
		if _, err = io.Copy(io.Discard, resp.Body); err != nil {
			return err
		}
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("OTLP ingest HTTP %d", resp.StatusCode)
		}
		l.metrics.writes.Add(1)
		b.Reset()
		return nil
	}
	firstHealthy := loadID(l.Unhealthy)
	for k := range active {
		if b.Len() == 0 {
			b.WriteString(header)
		}
		var bad int64
		if k.cluster < firstHealthy {
			bad = 10
		}
		for code, rate := range map[string]int64{"200": 100 - bad, "500": bad} {
			fmt.Fprintf(&b, `{"timeUnixNano":"%d","asInt":"%d","attributes":[{"key":"release","value":{"stringValue":%q}},{"key":"cluster","value":{"stringValue":%q}},{"key":"code","value":{"stringValue":%q}}]},`, at.UnixNano(), rate*elapsed.Milliseconds()/1000, k.release, k.cluster, code)
		}
		if b.Len() >= 512<<10 {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	return flush()
}

// Optionally share a fixed number of observation workers across the load
// generator. Limit only the query round. A lease, traffic change, interval
// timer or progress checkpoint never holds a slot. The hub clock keeps running.
func (m *metricLoad) sample(ctx context.Context, p *prometheusConfig, w work, wait *int64) []observation {
	slots := m.rounds
	if m.byCluster != nil {
		slots = m.byCluster[w.Cluster]
	}
	if slots != nil {
		start := time.Now()
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		case <-ctx.Done():
		}
		ms := time.Since(start).Milliseconds()
		recordMaximum(&m.maxRoundWaitMs, ms)
		*wait += ms
		if ctx.Err() != nil {
			return nil
		}
	}
	begin := time.Now()
	out := p.observe(ctx, w, w.Cluster)
	m.query.add(time.Since(begin))
	return out
}

func (m *metricLoad) simulate(ctx context.Context, a *agent, w work, wait *int64) (out result) {
	if w.Stable == nil || w.Rollout == nil || len(w.Install.Objects) != 4 {
		return failed("invalid_fixture")
	}
	r := releaseRun{traffic: traffic{agent: a}, item: w, p: w.Progress, timing: &stageTiming{}}
	ids := w.Install.Objects
	hash := digest([]byte(w.Cluster + w.Revision))
	if r.p == nil {
		req := intent{ticket: w.ticket, Objects: ids, Strategy: w.Rollout.Strategy}
		if err := a.call(ctx, "prepare", req, nil); err != nil {
			return result{retry: true}
		}
		if err := r.record(ctx, progressRequest{Action: "stage", ServiceHash: w.Stable.ServiceHash, SelectorHash: hash, ManifestHash: hash, InputHash: hash}); err != nil {
			return result{retry: true}
		}
	}
	site, err := strconv.Atoi(strings.TrimPrefix(w.Cluster, "site-"))
	if err != nil || site < 0 {
		return failed("invalid_fixture")
	}
	feed := m.feeds[site%len(m.feeds)]
	started := time.Now()
	change := func(stop bool) {
		select {
		case feed <- metricSource{w.Cluster, w.Release, w.Lease, stop}:
		case <-ctx.Done():
		}
	}
	change(false)
	defer change(true)
	defer func() {
		r.timing.AnalysisMs = time.Since(started).Milliseconds()
		out.Timing = r.timing
	}()
	for ctx.Err() == nil {
		var req progressRequest
		switch r.p.Phase {
		case "staging":
			req = progressRequest{Action: "route", UID: "simulated-" + w.Release, Generation: w.Seq + 1}
		case "routing_preview", "routing_live":
			req.Action = "observe"
		case "preview", "live":
			preview := r.p.Phase == "preview"
			before := r.timing.ObservationWaitMs
			previousWait := *wait
			var sampled time.Time
			err := r.analyzeWith(ctx, func(round context.Context) ([]observation, error) {
				values := m.sample(round, a.config.Prometheus, w, wait)
				m.queries.Add(int64(len(values)))
				for _, o := range values {
					if o.Value == nil {
						m.missing.Add(1)
					}
				}
				if round.Err() == nil {
					sampled = time.Now()
				}
				return values, nil
			})
			if !sampled.IsZero() {
				m.decision.add(time.Since(sampled))
			}
			*wait += r.timing.ObservationWaitMs - before
			recordMaximum(&m.maxRoundWaitMs, *wait-previousWait)
			m.admission.add(time.Duration(*wait-previousWait) * time.Millisecond)
			if err != nil {
				return result{retry: true}
			}
			window := r.p.Live
			if preview {
				window = r.p.Preview
			}
			if window != nil && r.p.Reason != "analysis_timeout" {
				for _, check := range window.Checks {
					if check.State == "stale" {
						m.stale.Add(1)
					}
				}
			}
			continue
		case "retiring":
			if err := r.record(ctx, progressRequest{Action: "confirm"}); err != nil {
				return result{retry: true}
			}
			if r.p.Phase != "retiring" {
				m.rechecked.Add(1)
				continue
			}
			req.Action = "promote"
		case "promoted":
			return result{Success: true, Code: "simulated", Objects: ids, ManifestHash: hash, InputHash: hash}
		case "reverting":
			req.Action = "restore"
		case "rolled_back":
			return failed(r.p.Reason)
		default:
			return failed("bad_phase")
		}
		if err := r.record(ctx, req); err != nil {
			return result{retry: true}
		}
	}
	return result{retry: true}
}
