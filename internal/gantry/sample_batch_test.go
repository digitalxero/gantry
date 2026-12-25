package gantry

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func sampleAgent(fn queueTransport) *agent {
	return &agent{
		config:    &controllerConfig{HubURL: "https://hub.example.org"},
		http:      &http.Client{Transport: fn},
		samples:   make(chan sampleCall, maxSamples),
		decisions: make(chan struct{}, 3),
	}
}

func submitReading(ctx context.Context, a *agent, seq int64) <-chan error {
	ch := make(chan error, 1)
	go func() {
		w := testWork(ab)
		w.ticket = ticket{Seq: seq, Lease: fmt.Sprintf("lease-%d", seq)}
		w.BatchSamples = true
		run := &releaseRun{traffic: traffic{agent: a}, item: w}
		err := run.record(ctx, observeAt(time.Now().UnixMilli(), float64(seq)/1000, 200))
		if err == nil && (run.p == nil || run.p.Updated != seq) {
			err = fmt.Errorf("received another worker's progress for %d", seq)
		}
		ch <- err
	}()
	synctest.Wait()
	return ch
}

func successfulReading(seq int64) *rolloutProgress {
	return &rolloutProgress{Updated: seq, Strategy: ab, Phase: "preview", Candidate: slotIdentity{Release: "NEW"}}
}

func TestSampleBatchCancellationAndConflicts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		resume := make(chan struct{})
		a := sampleAgent(func(r *http.Request) (*http.Response, error) {
			assert.Equal(t, "/api/v1/controller/samples", r.URL.Path)
			var batch sampleBatch
			if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
				return nil, err
			}
			assert.Len(t, batch.Samples, 5)
			var reply sampleDecisions
			for i, s := range batch.Samples {
				seq := int64(i + 1)
				assert.Equal(t, ticket{Seq: seq, Lease: fmt.Sprintf("lease-%d", seq)}, s.ticket)
				assert.Len(t, s.Observations, 2)
				assert.Equal(t, float64(seq)/1000, *s.Observations[0].Value)
				out := sampleDecision{Seq: seq, Progress: successfulReading(seq)}
				switch seq {
				case 2:
					out.Progress = nil // conflict
				case 3:
					out.Seq = 4 // mismatched response
				case 4:
					out.Progress.Candidate.Release = "wrong"
				}
				reply.Decisions = append(reply.Decisions, out)
			}
			<-resume
			assert.NoError(t, r.Context().Err())
			data, err := json.Marshal(reply)
			return queueReply(string(data)), err
		})
		drop, cancel := context.WithCancel(ctx)
		defer cancel()
		queued := submitReading(drop, a, 999)
		cancel()
		require.ErrorIs(t, <-queued, context.Canceled)
		first, abort := context.WithCancel(ctx)
		defer abort()
		jobs := []<-chan error{submitReading(first, a, 1)}
		for i := int64(2); i <= 5; i++ {
			jobs = append(jobs, submitReading(ctx, a, i))
		}
		go a.sendSamples(ctx)
		synctest.Wait()
		assert.Empty(t, a.samples)
		abort()
		require.ErrorIs(t, <-jobs[0], context.Canceled)
		close(resume)
		for i := 1; i <= 3; i++ {
			assert.ErrorIs(t, <-jobs[i], errChanged)
		}
		require.NoError(t, <-jobs[4])
		assert.Empty(t, a.decisions)
	})
}

func TestSampleBatchNeverReplaysAmbiguousWrites(t *testing.T) {
	for _, test := range []string{"old hub", "unavailable", "lost response", "truncated decisions", "singleton", "old offer"} {
		t.Run(test, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				calls := make(chan string, 12)
				a := sampleAgent(func(r *http.Request) (*http.Response, error) {
					if strings.HasSuffix(r.URL.Path, "/progress") {
						calls <- "single"
						var req progressRequest
						if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
							return nil, err
						}
						assert.Equal(t, "sample", req.Action)
						data, err := json.Marshal(successfulReading(req.Seq))
						return queueReply(string(data)), err
					}
					calls <- "batch"
					resp := queueReply(`{"decisions":[]}`)
					switch test {
					case "old hub":
						resp.StatusCode = http.StatusNotFound
					case "unavailable":
						resp.StatusCode = http.StatusServiceUnavailable
					case "lost response":
						return nil, io.ErrUnexpectedEOF
					}
					return resp, nil
				})
				begin := time.Now()
				var want []string
				switch test {
				case "old offer":
					r := releaseRun{traffic: traffic{agent: a}, item: testWork(ab)}
					require.NoError(t, r.record(ctx, observeAt(time.Now().UnixMilli(), 0.005, 200)))
					want = []string{"single"}
				case "singleton":
					go a.sendSamples(ctx)
					require.NoError(t, <-submitReading(ctx, a, 1))
					want = []string{"single"}
				default:
					one, two := submitReading(ctx, a, 1), submitReading(ctx, a, 2)
					go a.sendSamples(ctx)
					want = []string{"batch"}
					switch test {
					case "old hub":
						require.NoError(t, <-one)
						require.NoError(t, <-two)
						want = append(want, "single", "single")
					case "truncated decisions":
						require.ErrorIs(t, <-one, errChanged)
						require.ErrorIs(t, <-two, errChanged)
					default:
						require.ErrorIs(t, <-one, errHubUnavailable)
						require.ErrorIs(t, <-two, errHubUnavailable)
					}
				}
				synctest.Wait()
				assert.Zero(t, time.Since(begin), "do not wait for a batch to fill")
				var got []string
				for len(calls) > 0 {
					got = append(got, <-calls)
				}
				assert.Equal(t, want, got)
			})
		})
	}
}
