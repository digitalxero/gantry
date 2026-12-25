//go:build loadtest

package gantry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
)

type loadSample struct {
	stages                   *stageTiming
	wait, readback           int64
	app, site, release, code string
	claim, ack               time.Time
	began, ended             time.Time
	ok                       bool
}
type loadReceipt struct {
	app      string
	r        receipt
	sent, at time.Time
	err      error
}
type loadChange struct {
	Application   string        `json:"application"`
	Release       string        `json:"release"`
	PushStartedMs *int64        `json:"pushStartedMs"`
	PushMs        int64         `json:"pushResponseMs"`
	PushToLastMs  *int64        `json:"pushToLastMs"`
	ValidatedMs   milestones    `json:"confirmedMs"`
	Error         string        `json:"error,omitempty"`
	View          *deliveryView `json:"hub,omitempty"`
}
type parallelism struct {
	Min  int `json:"minSitePeak"`
	Max  int `json:"maxSitePeak"`
	Full int `json:"sitesAtFullOverlap"`
}

type loadReport struct {
	ControllerRequests map[string]requestReport `json:"controllerRequests"`
	Database           *loadDatabase            `json:"database,omitempty"`
	Sites              []siteResult             `json:"sites"`
	Services           serviceResults           `json:"services"`
	Parallel           parallelism              `json:"parallelism"`
	BinarySHA256       string                   `json:"hubSHA256"`
	Go                 string                   `json:"go"`
	Threads            int                      `json:"logicalCPUs"`
	Inventory          int                      `json:"inventoryChecked,omitempty"`
	GitUpdateMs        *int64                   `json:"gitUpdateMs,omitempty"`
	Stages             map[string]milestones    `json:"stageMs,omitempty"`
	Options            loadOptions              `json:"options"`
	Started            time.Time                `json:"started"`
	Installations      int                      `json:"installations"`
	Expected           int                      `json:"expected"`
	Succeeded          int                      `json:"succeeded"`
	Failed             int                      `json:"failed"`
	Unconfirmed        int                      `json:"unconfirmed"`
	Retried            int                      `json:"retried"`
	ReceiptRetries     int64                    `json:"receiptRetries"`
	RequestErrors      int64                    `json:"requestErrors"`
	Complete           bool                     `json:"complete"`
	ClaimMs            milestones               `json:"firstLeaseObservedMs"`
	ValidatedMs        milestones               `json:"confirmedMs"`
	TerminalMs         milestones               `json:"terminalMs"`
	Changes            []*loadChange            `json:"changes"`
	Metrics            *metricReport            `json:"metrics,omitempty"`
	Failures           map[string]int           `json:"failures,omitempty"`
}

func (l *loadRun) receive(ctx context.Context, a *agent, slots chan struct{}, samples chan<- loadSample) error {
	handle := func(ctx context.Context, w work) error {
		if w.Kind != "deploy" || w.Cluster != a.config.Cluster || w.Revision != l.commits[1] || w.Previous != l.commits[0] || w.Lease == "" || w.Install == nil || w.Install.Application != w.Application {
			return fmt.Errorf("incorrect work binding for %s", a.config.Cluster)
		}
		s := loadSample{app: w.Application, site: w.Cluster, release: w.Release, claim: time.Now()}
		select {
		case samples <- s:
		case <-ctx.Done():
			return nil
		}
		execute := func(ctx context.Context, w work) result {
			s.began = time.Now()
			defer func() { s.ended = time.Now() }()
			if l.kube != nil {
				stamp := s.began
				select {
				case slots <- struct{}{}:
					defer func() { <-slots }()
				case <-ctx.Done():
					return failed("cancelled")
				}
				s.wait = lap(&stamp)
				res := a.execute(ctx, w)
				if res.Success {
					stamp = time.Now()
					if l.kube.validate(ctx, w) != nil {
						return failed("readback_failed")
					}
					s.readback = lap(&stamp)
				}
				return res
			}
			if l.metrics != nil {
				return l.metrics.simulate(ctx, a, w, &s.wait)
			}
			// The protocol profile substitutes work between the real lease,
			// prepare and receipt exchanges. It cannot prove application health.
			ids := []string{"ConfigMap/" + w.Cluster + "/" + w.Application}
			if err := a.call(ctx, "prepare", intent{ticket: w.ticket, Objects: ids}, nil); err != nil {
				return failed("prepare_failed")
			}
			if l.DelayMs != 0 {
				select {
				case <-time.After(time.Duration(l.DelayMs) * time.Millisecond):
				case <-ctx.Done():
					return failed("cancelled")
				}
			}
			return result{Success: true, Code: "simulated", Objects: ids, ManifestHash: digest([]byte(w.Cluster + w.Revision)), InputHash: digest([]byte(w.Revision))}
		}
		res, err := a.process(ctx, w, execute)
		if err != nil {
			if ctx.Err() == nil {
				l.errCount.Add(1)
			}
			return nil
		}
		s.stages, s.code, s.ack, s.ok = res.Timing, res.Code, time.Now(), res.Success
		select {
		case samples <- s:
		case <-ctx.Done():
		}
		return nil
	}
	return a.dispatch(ctx, handle, func(error) { l.errCount.Add(1) })
}

// Count overlapping execution intervals, excluding time spent acknowledging
// completed work. Each test changes a service once per site. Include online
// sites with no completed work and keep deliberately offline sites separate.
func (l *loadRun) parallelism(done map[string]loadSample, sites []siteResult) parallelism {
	type event struct {
		at    time.Time
		delta int
	}
	events := map[string][]event{}
	for _, s := range done {
		if !s.began.IsZero() && s.began.Before(s.ended) {
			events[s.site] = append(events[s.site], event{s.began, 1}, event{s.ended, -1})
		}
	}
	out := parallelism{Min: l.Changes}
	for i := range l.Clusters - l.Offline {
		list := events[loadID(i)]
		slices.SortFunc(list, func(a, b event) int {
			if n := a.at.Compare(b.at); n != 0 {
				return n
			}
			return a.delta - b.delta
		})
		n, peak := 0, 0
		for _, e := range list {
			n += e.delta
			peak = max(n, peak)
		}
		sites[i].Peak = peak
		out.Min = min(peak, out.Min)
		out.Max = max(peak, out.Max)
		if peak == l.Changes {
			out.Full++
		}
	}
	return out
}

func (l *loadRun) summary(ctx context.Context, r receipt) (*deliveryView, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", "http://"+l.admin[l.Hubs-1]+"/api/v1/releases/"+r.Release, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+l.token)
	resp, err := l.api.Do(req)
	if err != nil {
		return nil, err
	}
	defer closeResource(resp.Body)
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("release summary HTTP %d", resp.StatusCode)
	}
	var view deliveryView
	if err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&view); err != nil {
		return nil, err
	}
	if view.Release != r.Release || view.Total != l.Clusters || view.Revision != l.commits[1] {
		return nil, errors.New("release identity mismatch")
	}
	return &view, nil
}

func (l *loadRun) measure(run context.Context, t *testing.T) loadReport {
	t.Helper()
	ctx, cancel := context.WithCancel(run)
	defer cancel()
	total := l.Clusters * l.Changes
	samples := make(chan loadSample, total)
	accepted := make(chan loadReceipt, l.Changes)
	slots := make(chan struct{}, l.Workers)
	g, ctx := errgroup.WithContext(ctx)
	if l.metrics != nil {
		epoch := time.Now()
		for feed := range l.metrics.feeds {
			g.Go(func() error { return l.publishMetrics(ctx, feed, epoch) })
		}
	}
	for _, a := range l.agents[:(l.Clusters-l.Offline)*l.Replicas] {
		g.Go(func() error { return l.receive(ctx, a, slots, samples) })
	}
	// Give the already registered controllers time to open their held receives.
	time.Sleep(2 * time.Second)
	report := loadReport{Options: l.loadOptions, Installations: l.Clusters * l.Apps, Expected: total, Failures: map[string]int{}, Started: time.Now().UTC()}
	start := time.Now()
	timeout := time.NewTimer(time.Duration(l.DeadlineSec) * time.Second)
	defer timeout.Stop()
	if l.kube != nil {
		if err := l.kube.publish(ctx, l.commits[0], l.commits[1]); err != nil {
			cancel()
			_ = g.Wait()
			t.Fatal(err)
		}
		ms := time.Since(start).Milliseconds()
		report.GitUpdateMs = &ms
	}
	// Start every change on the same clock. Bound only outstanding
	// Git-provider HTTP requests. Queueing here is part of the measurement.
	pending := make(chan int, l.Changes)
	for i := range l.Changes {
		pending <- i
	}
	close(pending)
	for range l.PushWorkers {
		g.Go(func() error {
			for i := range pending {
				if ctx.Err() != nil {
					return nil
				}
				sent := time.Now()
				receipt, err := l.push(ctx, i)
				accepted <- loadReceipt{app: loadApp(i), r: receipt, sent: sent, at: time.Now(), err: err}
			}
			return nil
		})
	}
	changes := map[string]loadReceipt{}
	done := map[string]loadSample{}
	firstClaims := map[string]int64{}
	remaining := (l.Clusters - l.Offline) * l.Changes
	logEvery := max(1, total/10)
	if l.metrics != nil {
		logEvery = min(logEvery, max(l.Clusters, total/50))
	}
collect:
	for len(done) < remaining || len(changes) < l.Changes {
		select {
		case r := <-accepted:
			changes[r.app] = r
			if total >= 1000 && len(changes) == l.Changes {
				t.Logf("Received all %d webhook responses in %s", l.Changes, time.Since(start).Round(time.Millisecond))
			}
			if r.err != nil {
				remaining -= l.Clusters - l.Offline
			}
		case s := <-samples:
			k := s.app + "/" + s.site
			if s.ack.IsZero() {
				ms := s.claim.Sub(start).Milliseconds()
				if old, ok := firstClaims[k]; !ok || ms < old {
					firstClaims[k] = ms
					if !ok && total >= 1000 && len(firstClaims)%(total/10) == 0 {
						t.Logf("First leases for %d of %d jobs in %s", len(firstClaims), total, time.Since(start).Round(time.Millisecond))
					}
				}
				continue
			}
			if _, duplicate := done[k]; duplicate {
				report.Failures["duplicate_receipt"]++
				continue
			}
			done[k] = s
			if total >= 1000 && len(done)%logEvery == 0 {
				t.Logf("Observed %d of %d receipts in %s", len(done), total, time.Since(start).Round(time.Millisecond))
			}
		case <-timeout.C:
			report.Failures["deadline_exceeded"]++
			break collect
		case <-ctx.Done():
			break collect
		}
	}
	cancel()
	if err := g.Wait(); err != nil {
		t.Error(err)
	}
	for _, a := range l.agents {
		report.ReceiptRetries += a.receiptRetries.Load()
	}
	report.RequestErrors = l.errCount.Load() + report.ReceiptRetries
	if m := l.metrics; m != nil {
		report.Metrics = &metricReport{Queries: m.queries.Load(), StaleChecks: m.stale.Load(), RepeatLiveWindows: m.rechecked.Load(), Unavailable: m.missing.Load(), CounterBatches: m.writes.Load(),
			CounterGapMs: m.maxGapMs.Load(), PublishMs: m.maxPublishMs.Load(), RoundWaitMs: m.maxRoundWaitMs.Load(),
			TransportErrors: m.transportErrors.Load(), StatusErrors: m.statusErrors.Load(),
			QueryCancelled: m.cancelled.Load(), QueryTimeouts: m.timeouts.Load(), Fresh: m.fresh.Load(), Reused: m.reused.Load(),
			Admission: m.admission.summary(), Query: m.query.summary(), Decision: m.decision.summary(), ExpectedRollbacks: l.Unhealthy * l.Changes}
	}
	report.Sites = l.bySite(start, done, firstClaims, changes)
	report.Parallel = l.parallelism(done, report.Sites)
	report.ControllerRequests = l.requestStats()
	var claims, successes, terminal, rollbacks []int64
	for _, ms := range firstClaims {
		claims = append(claims, ms)
	}
	byApp := map[string][]int64{}
	stages := map[string][]int64{}
	for _, s := range done {
		if s.release != changes[s.app].r.Release {
			report.Failures["release_mismatch"]++
			continue
		}
		elapsed := s.ack.Sub(start).Milliseconds()
		terminal = append(terminal, elapsed)
		bad := s.site < loadID(l.Unhealthy)
		if !s.ok {
			if bad && s.code == "threshold_failed" {
				rollbacks = append(rollbacks, elapsed)
			} else {
				report.Failures[s.code]++
			}
			report.Failed++
			continue
		}
		if bad {
			report.Failures["unexpected_promotion"]++
		}
		successes = append(successes, elapsed)
		byApp[s.app] = append(byApp[s.app], elapsed)
		if l.metrics != nil && s.stages != nil {
			stages["analysis"] = append(stages["analysis"], s.stages.AnalysisMs)
			stages["observationWait"] = append(stages["observationWait"], s.wait)
		}
		if l.kube != nil {
			if s.stages == nil {
				report.Failures["missing_timings"]++
				continue
			}
			for key, ms := range map[string]int64{"renderWait": s.stages.RenderWaitMs, "source": s.stages.SourceMs, "render": s.stages.RenderMs, "dryRunAndPrepare": s.stages.PreflightMs, "apply": s.stages.ApplyMs, "ready": s.stages.ReadyMs, "readback": s.readback, "executionSlotWait": s.wait} {
				stages[key] = append(stages[key], ms)
			}
		}
	}
	report.Stages = map[string]milestones{}
	for name, times := range stages {
		report.Stages[name] = reached(times, total)
	}
	report.Succeeded = len(successes)
	report.Unconfirmed = total - report.Succeeded - report.Failed
	report.ClaimMs = reached(claims, total)
	report.ValidatedMs = reached(successes, total)
	report.TerminalMs = reached(terminal, total)
	if m := report.Metrics; m != nil && m.ExpectedRollbacks != 0 {
		times := reached(rollbacks, m.ExpectedRollbacks)
		m.RollbackMs = &times
	}
	// A hub outage after the burst must not spend one full HTTP timeout
	// per change before we can persist the partial driver measurements.
	readback, stopReadback := context.WithTimeout(run, 2*time.Minute)
	defer stopReadback()
	for i := range l.Changes {
		name := loadApp(i)
		r, ok := changes[name]
		// Every application uses the same burst start, including wait time.
		c := &loadChange{Application: name, Release: r.r.Release, ValidatedMs: reached(byApp[name], l.Clusters)}
		report.Changes = append(report.Changes, c)
		if !ok {
			report.Failures["webhook_timeout"]++
			c.Error = "no webhook response"
			continue
		}
		sentMs := r.sent.Sub(start).Milliseconds()
		c.PushStartedMs = &sentMs
		c.PushMs = r.at.Sub(start).Milliseconds()
		if r.err != nil {
			report.Failures["webhook_error"]++
			report.RequestErrors++
			c.Error = r.err.Error()
			continue
		}
		if run.Err() != nil {
			c.Error = "interrupted"
			continue
		}
		view, err := l.summary(readback, r.r)
		if err != nil {
			c.Error = err.Error()
			report.Failures["summary_error"]++
			continue
		}
		c.View = view
		report.Retried += view.Retried
		if view.Application != name || (view.ValidatedMs.All != nil) != (view.Succeeded == l.Clusters) {
			report.Failures["summary_mismatch"]++
		}
	}
	report.Services = l.byService(report.Changes, changes, done)
	report.Complete = report.Succeeded == total && len(report.Failures) == 0
	for _, change := range report.Changes {
		if change.Error != "" || change.View == nil || change.View.Succeeded != l.Clusters || change.View.ValidatedMs.All == nil {
			report.Complete = false
		}
	}
	return report
}

func TestFleetLoad(t *testing.T) {
	l := newLoadRun(t)
	name := os.Getenv("GANTRY_LOAD_NAME")
	if name == "" {
		name = l.Profile
	}
	require.True(t, nameOK(name), "use a DNS label for GANTRY_LOAD_NAME")
	// Keep the test process alive for t.Cleanup on a graceful interruption.
	// Setup and cleanup retain the independent test context so a container
	// creation can finish registering its cleanup before we stop.
	run, stop := signal.NotifyContext(t.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	t.Logf("Preparing %d clusters with %d applications each using %s", l.Clusters, l.Apps, l.Profile)
	if l.Profile == "kubernetes" {
		l.setupKube(t)
	} else {
		l.commits = []string{strings.Repeat("1", 40), strings.Repeat("2", 40)}
	}
	bin, err := os.Open(l.bin)
	require.NoError(t, err)
	hash, err := fileHash(bin)
	require.NoError(t, bin.Close())
	require.NoError(t, err)
	if l.Profile == "prometheus" {
		l.setupMetrics(t)
	}
	require.NoError(t, run.Err())
	l.startHub(t)
	require.NoError(t, run.Err())
	l.seed(t)
	require.NoError(t, run.Err())
	t.Logf("Registered %d controller replicas and seeded %d installations", len(l.agents), l.Clusters*l.Apps)
	r := l.measure(run, t)
	r.BinarySHA256, r.Go, r.Threads = hash, runtime.Version(), runtime.NumCPU()
	if l.kube != nil && run.Err() == nil {
		r.Inventory, err = l.verifyInventory(run)
		if !assert.NoError(t, err) {
			r.Complete = false
			r.Failures["inventory_error"]++
		}
	}
	r.Database, err = l.databaseStats(t.Context())
	if run.Err() != nil {
		r.Complete = false
		r.Failures["interrupted"]++
	}
	stopped := r.Failures["interrupted"] != 0 || r.Failures["deadline_exceeded"] != 0
	if !assert.NoError(t, err) {
		r.Complete = false
		r.Failures["database_stats_error"]++
	} else if r.Database.Jobs["succeeded"] != r.Succeeded || r.Database.Jobs["failed"] != r.Failed ||
		(!stopped && (r.Database.Jobs["queued"] != l.Offline*l.Changes || r.Database.Jobs["running"] != 0)) ||
		(r.Metrics != nil && (r.Database.Phases["rollout.promoted"] != r.Succeeded || r.Database.Phases["rollout.rolled_back"] != r.Failed)) {
		r.Complete = false
		r.Failures["database_mismatch"]++
	}
	path := filepath.Join("../../dist", "load-"+name+".json")
	data, err := json.MarshalIndent(r, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, append(data, '\n'), 0600))
	latency, err := json.Marshal(r.ValidatedMs)
	require.NoError(t, err)
	t.Logf("%d/%d confirmed. Fleet milestones in ms %s, %d request errors, %d receipt retries, %d re-leased jobs. Report %s", r.Succeeded, r.Expected, latency, r.RequestErrors, r.ReceiptRetries, r.Retried, path)
	t.Logf("Per-site peak overlap %d to %d, %d sites ran all %d services concurrently", r.Parallel.Min, r.Parallel.Max, r.Parallel.Full, l.Changes)
	if stopped {
		t.Fatalf("stopped early with %d unconfirmed jobs: %v", r.Unconfirmed, r.Failures)
	}
	// Keep offline destinations and bad candidates in the denominator.
	require.Len(t, r.Sites, l.Clusters)
	var passed, failed, unconfirmed int
	for i, s := range r.Sites {
		passed += s.Succeeded
		failed += s.Failed
		unconfirmed += s.Unconfirmed
		assert.Equal(t, l.Changes, s.Succeeded+s.Failed+s.Unconfirmed, s.Cluster)
		assert.Equal(t, i >= l.Unhealthy && i < l.Clusters-l.Offline, s.ValidatedMs.All != nil, s.Cluster)
		assert.Equal(t, i < l.Clusters-l.Offline, s.TerminalMs.All != nil, s.Cluster)
	}
	assert.Equal(t, r.Succeeded, passed)
	assert.Equal(t, r.Failed, failed)
	assert.Equal(t, r.Unconfirmed, unconfirmed)
	assert.GreaterOrEqual(t, r.Parallel.Min, l.MinParallel)
	assert.Empty(t, r.Failures)
	assert.GreaterOrEqual(t, r.ReceiptRetries, int64(l.LostAcks))
	assert.Equal(t, l.Unhealthy*l.Changes, r.Failed)
	if r.Metrics != nil {
		assert.Positive(t, r.Metrics.CounterBatches)
		assert.Positive(t, r.Metrics.Queries)
		if l.Unhealthy > 0 {
			require.NotNil(t, r.Metrics.RollbackMs)
			assert.NotNil(t, r.Metrics.RollbackMs.All)
		} else {
			assert.Nil(t, r.Metrics.RollbackMs)
		}
	}
	assert.Equal(t, l.Offline*l.Changes, r.Unconfirmed)
	assert.Equal(t, l.Offline+l.Unhealthy == 0, r.Complete)
	if l.Offline+l.Unhealthy == 0 {
		assert.Equal(t, l.Changes, r.Services.Completed)
		assert.NotNil(t, r.Services.PushToLast.All)
		assert.Equal(t, r.ValidatedMs.All, r.Services.BurstToLast.All)
	} else {
		assert.Zero(t, r.Services.Completed)
		assert.Nil(t, r.Services.PushToLast.All)
		assert.Nil(t, r.Services.BurstToLast.All)
	}
	// Keep the individual discrepancies in the JSON. A large unhappy run
	// should produce one actionable failure instead of thousands of traces.
	var firstMismatch string
	mismatches := 0
	for _, change := range r.Changes {
		v := change.View
		if change.Error != "" || v == nil || v.Succeeded != l.Clusters-l.Offline-l.Unhealthy ||
			v.Failed != l.Unhealthy || v.Queued != l.Offline || v.Running != 0 ||
			r.Complete != (change.ValidatedMs.All != nil) {
			mismatches++
			if firstMismatch == "" {
				firstMismatch = change.Application
			}
		}
	}
	assert.Zerof(t, mismatches, "release summary discrepancies starting at %s, inspect %s", firstMismatch, path)
	if l.Offline == 0 {
		assert.NotNil(t, r.TerminalMs.All)
	} else {
		assert.Nil(t, r.TerminalMs.All)
	}
	if l.Offline+l.Unhealthy == 0 {
		assert.Equal(t, r.ValidatedMs, r.TerminalMs)
		assert.NotNil(t, r.ValidatedMs.All)
	} else {
		assert.Nil(t, r.ValidatedMs.All)
	}
	if budget := l.BudgetMs; budget > 0 {
		require.NotNil(t, r.ValidatedMs.All, "incomplete release missed the budget")
		assert.LessOrEqual(t, *r.ValidatedMs.All, int64(budget))
	}
}
