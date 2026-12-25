package gantry

import (
	"context"
	"encoding/json"
	"errors"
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

// The production dispatcher and lease pump are private. Drive their actual
// HTTP protocol with a deterministic transport and a virtual clock.
type queueTransport func(*http.Request) (*http.Response, error)

func (fn queueTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer closeResource(req.Body)
	}
	return fn(req)
}

func queueReply(data string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(data))}
}

func TestServiceWorkersKeepIndependentLeases(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		const n = 50
		next := make(chan work, n)
		for i := range n {
			next <- work{ticket: ticket{Seq: int64(i + 1), Lease: fmt.Sprintf("lease-%d", i)}, Cluster: "west", Kind: "deploy", Application: fmt.Sprintf("service-%02d", i)}
		}
		batches := make(chan []int64, 4)
		a := &agent{config: &controllerConfig{Cluster: "west", HubURL: "https://hub.example.org"}}
		a.http = &http.Client{Transport: queueTransport(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/api/v1/controller/next":
				select {
				case <-r.Context().Done():
					return nil, r.Context().Err()
				case item := <-next:
					data, err := json.Marshal(item)
					return queueReply(string(data)), err
				}
			case "/api/v1/controller/renew":
				var req leaseRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					return nil, err
				}
				if req.Tickets == nil {
					return queueReply("true"), nil
				}
				var requested, alive []int64
				for _, t := range req.Tickets {
					requested = append(requested, t.Seq)
					if t.Seq != 7 {
						alive = append(alive, t.Seq)
					}
				}
				batches <- requested
				data, err := json.Marshal(renewedLeases{Renewed: alive})
				return queueReply(string(data)), err
			case "/api/v1/controller/ack":
				return queueReply("true"), nil
			default:
				return nil, errors.New("unexpected endpoint")
			}
		})}
		// Every service must enter execution before any one of them finishes.
		began := make(chan int64, n)
		interrupted := make(chan int64, n)
		completed := make(chan int64, n)
		finish := make(chan struct{})
		exit := make(chan error, 1)
		go func() {
			exit <- a.dispatch(ctx, func(ctx context.Context, w work) error {
				_, err := a.process(ctx, w, func(run context.Context, item work) result {
					began <- item.Seq
					select {
					case <-run.Done():
						interrupted <- item.Seq
					case <-finish:
					}
					return result{Code: "done", Success: true}
				})
				if err == nil {
					completed <- w.Seq
					return nil
				}
				if w.Seq == 7 && errors.Is(err, context.Canceled) {
					return nil
				}
				return err
			}, func(err error) { t.Errorf("unexpected disconnect %v", err) })
		}()
		synctest.Wait()
		require.Len(t, began, n)
		assert.Empty(t, interrupted)
		time.Sleep(leaseDuration / 4)
		synctest.Wait()
		require.NotEmpty(t, batches)
		assert.Len(t, <-batches, n)
		require.Len(t, interrupted, 1)
		assert.EqualValues(t, 7, <-interrupted)
		time.Sleep(leaseDuration / 4)
		synctest.Wait()
		require.NotEmpty(t, batches)
		surviving := <-batches
		assert.Len(t, surviving, n-1)
		assert.NotContains(t, surviving, int64(7))
		close(finish)
		synctest.Wait()
		require.Len(t, completed, n-1)
		stop()
		require.NoError(t, <-exit)
	})
}

func TestCheckpointBackpressureDoesNotStarveRenewals(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		entered := make(chan string, 3)
		a := &agent{config: &controllerConfig{HubURL: "https://hub.example.org"}, checkpoints: make(chan struct{}, 1)}
		a.http = &http.Client{Transport: queueTransport(func(req *http.Request) (*http.Response, error) {
			entered <- req.URL.Path
			if strings.HasSuffix(req.URL.Path, "/renew") {
				return queueReply("true"), nil
			}
			<-req.Context().Done()
			return nil, req.Context().Err()
		})}
		result := make(chan error, 2)
		go func() { result <- a.call(ctx, "prepare", ticket{}, nil) }()
		synctest.Wait()
		require.Len(t, entered, 1)
		go func() { result <- a.call(ctx, "progress", ticket{}, nil) }()
		synctest.Wait()
		assert.Len(t, entered, 1)
		require.NoError(t, a.call(ctx, "renew", ticket{}, nil))
		assert.Equal(t, "/api/v1/controller/prepare", <-entered)
		assert.Equal(t, "/api/v1/controller/renew", <-entered)
		cancel()
		for range 2 {
			assert.Error(t, <-result)
		}
		assert.Empty(t, a.checkpoints)
	})
}

func TestOneActiveServiceKeepsHeartbeatPriority(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		requests := make(chan leaseRequest, 3)
		a := &agent{config: &controllerConfig{HubURL: "https://hub.example.org"}, leases: make(chan activeLease, 1)}
		a.http = &http.Client{Transport: queueTransport(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path != "/api/v1/controller/renew" {
				return nil, errors.New("unexpected operation")
			}
			var req leaseRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				return nil, err
			}
			requests <- req
			switch len(requests) {
			case 1:
				return queueReply("true"), nil
			case 2:
				return queueReply(`{"renewed":[9]}`), nil
			default:
				return queueReply(`{"renewed":[]}`), nil
			}
		})}
		job := work{ticket: ticket{Seq: 9, Lease: "first"}}
		finished := make(chan error, 1)
		go func() {
			_, err := a.process(ctx, job, func(run context.Context, _ work) result {
				<-run.Done()
				return result{}
			})
			finished <- err
		}()
		synctest.Wait()
		require.Len(t, a.leases, 1)
		active := <-a.leases
		a.renewActive(ctx, []activeLease{active})
		assert.NoError(t, active.ctx.Err())
		a.renewActive(ctx, []activeLease{active})
		synctest.Wait()
		require.ErrorIs(t, <-finished, context.Canceled)
		require.Len(t, requests, 3)
		assert.Equal(t, leaseRequest{ticket: job.ticket}, <-requests)
		for range 2 {
			assert.Equal(t, leaseRequest{Tickets: []ticket{job.ticket}}, <-requests)
		}
	})
}

func TestLeaseGuardUsesOnlyConfirmedTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		a := &agent{config: &controllerConfig{HubURL: "https://hub.example.org"}, leases: make(chan activeLease)}
		status := http.StatusServiceUnavailable
		a.http = &http.Client{Transport: queueTransport(func(r *http.Request) (*http.Response, error) {
			var req leaseRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				return nil, err
			}
			if req.Tickets == nil {
				return queueReply("true"), nil
			}
			res := queueReply(`{"renewed":[3]}`)
			res.StatusCode = status
			if status == http.StatusOK {
				time.Sleep(2 * time.Second)
			}
			return res, nil
		})}
		done := make(chan error, 1)
		go func() {
			_, err := a.process(ctx, work{ticket: ticket{Seq: 3, Lease: "held"}}, func(run context.Context, _ work) result {
				<-run.Done()
				return result{}
			})
			done <- err
		}()
		l := <-a.leases
		batch := []activeLease{l}
		time.Sleep(leaseDuration / 4)
		a.renewActive(ctx, batch)
		require.NoError(t, l.ctx.Err(), "a transient failure may use the remaining confirmed time")
		time.Sleep(leaseDuration / 4)
		status = http.StatusOK
		requested := time.Now()
		a.renewActive(ctx, batch)
		time.Sleep(leaseDuration / 4)
		require.NoError(t, l.ctx.Err(), "a confirmed heartbeat extended the initial local deadline")
		status = http.StatusServiceUnavailable
		a.renewActive(ctx, batch)
		time.Sleep(time.Until(requested.Add(localLeaseLimit)) - time.Millisecond)
		require.NoError(t, l.ctx.Err())
		time.Sleep(time.Millisecond)
		synctest.Wait()
		require.ErrorIs(t, l.ctx.Err(), context.Canceled, "neither transport time nor a failed round extends the lease")
		require.ErrorIs(t, <-done, context.Canceled)
		status = http.StatusOK
		a.renewActive(ctx, batch)
		assert.ErrorIs(t, l.ctx.Err(), context.Canceled)
		assert.False(t, l.expiry.Stop(), "a late response cannot restart an expired worker")
	})
}

func TestLeaseGuardWhileHeartbeatPumpIsBlocked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := &agent{config: &controllerConfig{HubURL: "https://hub.example.org"}, leases: make(chan activeLease)}
		a.http = &http.Client{Transport: queueTransport(func(*http.Request) (*http.Response, error) {
			time.Sleep(10 * time.Second)
			return queueReply("true"), nil
		})}
		started := time.Now()
		_, err := a.process(t.Context(), work{ticket: ticket{Seq: 1, Lease: "waiting"}}, func(context.Context, work) result {
			t.Error("a lease expired during registration")
			return result{}
		})
		assert.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, localLeaseLimit, time.Since(started))
	})
}

// Simulate a sustained burst of preparations. The hub's freshness rules
// still apply to observations. These calls have independent, bounded admission.
func TestDecisionsBypassStagingBacklog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := &agent{
			config:      &controllerConfig{HubURL: "https://hub.example.org"},
			checkpoints: make(chan struct{}, 1),
			decisions:   make(chan struct{}, 1),
		}
		a.http = &http.Client{Transport: queueTransport(func(*http.Request) (*http.Response, error) {
			return queueReply("true"), nil
		})}
		attempt := func(action string) error {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			return a.call(ctx, "progress", progressRequest{Action: action}, nil)
		}
		a.checkpoints <- struct{}{}
		assert.ErrorIs(t, attempt("stage"), context.DeadlineExceeded)
		for _, action := range []string{"sample", "confirm", "abort", "restore"} {
			require.NoError(t, attempt(action), action)
			assert.Empty(t, a.decisions)
		}
		a.decisions <- struct{}{}
		assert.ErrorIs(t, attempt("sample"), context.DeadlineExceeded)
		require.NoError(t, a.call(t.Context(), "renew", ticket{}, nil))
		<-a.checkpoints
		require.NoError(t, attempt("stage"))
		assert.Empty(t, a.checkpoints)
	})
}

// A service waits to sample until the previous owner has durably reported
// its evidence. The two jobs still have separate timers and lease tokens.
func TestBacklogWaitsBeforeCollectingEvidence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entered := make(chan int64, 2)
		release := make(chan struct{})
		a := &agent{config: &controllerConfig{HubURL: "https://hub.example.org"}, evaluations: make(chan struct{}, 1)}
		item := testWork(ab)
		now := time.Now()
		initRun := func(seq int64) *releaseRun {
			w := item
			w.Seq = seq
			w.Release = fmt.Sprintf("service-%d", seq)
			return &releaseRun{traffic: traffic{agent: a}, item: w, p: window(t, w, now.UnixMilli()), timing: &stageTiming{}}
		}
		jobs := []*releaseRun{initRun(1), initRun(2)}
		a.http = &http.Client{Transport: queueTransport(func(req *http.Request) (*http.Response, error) {
			var checkpoint progressRequest
			if err := json.NewDecoder(req.Body).Decode(&checkpoint); err != nil {
				return nil, err
			}
			assert.Equal(t, "sample", checkpoint.Action)
			entered <- checkpoint.Seq
			if checkpoint.Seq == 1 {
				<-release
			}
			job := jobs[checkpoint.Seq-1]
			next := *job.p
			if err := next.transition(time.Now().UnixMilli(), job.item, checkpoint); err != nil {
				return nil, err
			}
			raw, err := json.Marshal(next)
			return queueReply(string(raw)), err
		})}
		sampled := make(chan time.Duration, 2)
		finished := make(chan error, 2)
		run := func(job *releaseRun) {
			finished <- job.analyzeWith(t.Context(), func(context.Context) ([]observation, error) {
				sampled <- time.Since(now)
				return observeAt(time.Now().UnixMilli(), 0, 500).Observations, nil
			})
		}
		go run(jobs[0])
		require.EqualValues(t, 1, <-entered)
		assert.Equal(t, time.Second, <-sampled)
		go run(jobs[1])
		time.Sleep(4 * time.Second)
		synctest.Wait()
		assert.Empty(t, sampled, "second service has no cached evidence while waiting")
		assert.Empty(t, entered)
		close(release)
		for range jobs {
			require.NoError(t, <-finished)
		}
		assert.Equal(t, 5*time.Second, <-sampled)
		assert.EqualValues(t, 2, <-entered)
		assert.EqualValues(t, 3000, jobs[1].timing.ObservationWaitMs)
		assert.Empty(t, a.evaluations)
	})
}

func TestObservationCapacityConsumesWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := &agent{config: &controllerConfig{HubURL: "https://hub.example.org"}, evaluations: make(chan struct{}, 1)}
		a.evaluations <- struct{}{}
		w := testWork(blueGreen)
		start := time.Now()
		p := window(t, w, start.UnixMilli())
		r := &releaseRun{traffic: traffic{agent: a}, item: w, p: p, timing: &stageTiming{}}
		a.http = &http.Client{Transport: queueTransport(func(req *http.Request) (*http.Response, error) {
			var checkpoint progressRequest
			if err := json.NewDecoder(req.Body).Decode(&checkpoint); err != nil {
				return nil, err
			}
			assert.Equal(t, "abort", checkpoint.Action)
			assert.Equal(t, "analysis_timeout", checkpoint.Reason)
			if err := p.transition(time.Now().UnixMilli(), w, checkpoint); err != nil {
				return nil, err
			}
			raw, err := json.Marshal(p)
			return queueReply(string(raw)), err
		})}
		require.NoError(t, r.analyzeWith(t.Context(), func(context.Context) ([]observation, error) {
			t.Error("sampled after the window closed")
			return nil, nil
		}))
		assert.Equal(t, w.Rollout.Timeout, time.Since(start))
		assert.Equal(t, (w.Rollout.Timeout - w.Rollout.InitialDelay).Milliseconds(), r.timing.ObservationWaitMs)
		assert.Equal(t, "reverting", r.p.Phase)
		assert.Len(t, a.evaluations, 1)
	})
}
