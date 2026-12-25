//go:build loadtest

package gantry

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Count outcomes outside the agent, before any retry or injected loss of an
// ACK. No URL, credential or request body belongs in a benchmark receipt.
type callCounters struct {
	requests, maxMs, slow, timeouts, transport, stale, rejected, unavailable atomic.Int64
}

type requestReport struct {
	Requests    int64 `json:"requests"`
	MaxMs       int64 `json:"maxMs"`
	Slow        int64 `json:"overFiveSeconds"`
	Timeouts    int64 `json:"timeouts"`
	Transport   int64 `json:"transportErrors"`
	Stale       int64 `json:"conflicts"`
	Rejected    int64 `json:"rejected"`
	Unavailable int64 `json:"serverErrors"`
}

type requestMonitor struct {
	http.RoundTripper
	t        *testing.T
	byMethod map[string]*callCounters
}

func recordMaximum(counter *atomic.Int64, value int64) {
	for n := counter.Load(); n < value && !counter.CompareAndSwap(n, value); n = counter.Load() {
	}
}

func (m *requestMonitor) RoundTrip(req *http.Request) (*http.Response, error) {
	op := strings.TrimPrefix(req.URL.Path, "/api/v1/controller/")
	c := m.byMethod[op]
	if c == nil {
		return m.RoundTripper.RoundTrip(req)
	}
	start := time.Now()
	resp, err := m.RoundTripper.RoundTrip(req)
	if err != nil && errors.Is(req.Context().Err(), context.Canceled) {
		return resp, err
	}
	elapsed := time.Since(start).Milliseconds()
	c.requests.Add(1)
	recordMaximum(&c.maxMs, elapsed)
	if elapsed > 5000 {
		c.slow.Add(1)
	}
	var counter *atomic.Int64
	reason := ""
	switch {
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(req.Context().Err(), context.DeadlineExceeded):
		counter, reason = &c.timeouts, "deadline"
	case err != nil:
		counter, reason = &c.transport, "transport"
	case resp.StatusCode == http.StatusConflict:
		counter, reason = &c.stale, "conflict"
	case resp.StatusCode >= 500:
		counter, reason = &c.unavailable, "server"
	case resp.StatusCode != http.StatusOK:
		counter, reason = &c.rejected, "rejected"
	}
	if counter != nil && counter.Add(1) == 1 {
		m.t.Logf("First %s %s error after %dms", op, reason, elapsed)
	}
	return resp, err
}

func (l *loadRun) requestStats() map[string]requestReport {
	out := map[string]requestReport{}
	for key, c := range l.calls {
		if c.requests.Load() == 0 {
			continue
		}
		out[key] = requestReport{Requests: c.requests.Load(), MaxMs: c.maxMs.Load(),
			Slow: c.slow.Load(), Timeouts: c.timeouts.Load(), Transport: c.transport.Load(), Stale: c.stale.Load(), Rejected: c.rejected.Load(), Unavailable: c.unavailable.Load()}
	}
	return out
}

// One run can attempt hundreds of thousands of query rounds. Retain bounded
// aggregates, including slow and incomplete observations, without query text.
type roundLatency struct {
	count, micros, maxMicros, overSecond, overInterval atomic.Int64
}

func (s *roundLatency) add(d time.Duration) {
	s.count.Add(1)
	s.micros.Add(d.Microseconds())
	recordMaximum(&s.maxMicros, d.Microseconds())
	if d >= time.Second {
		s.overSecond.Add(1)
	}
	if d >= 15*time.Second {
		s.overInterval.Add(1)
	}
}

type roundSummary struct {
	Count          int64 `json:"count"`
	MeanMicros     int64 `json:"meanMicros"`
	MaxMicros      int64 `json:"maxMicros"`
	OneSecond      int64 `json:"atLeastOneSecond"`
	FifteenSeconds int64 `json:"atLeastFifteenSeconds"`
}

func (s *roundLatency) summary() roundSummary {
	n := s.count.Load()
	return roundSummary{Count: n, MeanMicros: s.micros.Load() / max(1, n), MaxMicros: s.maxMicros.Load(), OneSecond: s.overSecond.Load(), FifteenSeconds: s.overInterval.Load()}
}
