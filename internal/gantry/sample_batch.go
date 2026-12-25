package gantry

import (
	"context"
	"errors"
	"net/http"

	"golang.org/x/sync/errgroup"
)

// Only independent, already collected readings share the transport. No
// traffic change, approval, acknowledgement or lease renewal waits to fill
// a batch. The number of in-flight rounds bounds the maximum batch size.
const maxSamples = 8

type sampleReading struct {
	Scale *scaleReading `json:"scale,omitempty"`
	ticket
	Observations []observation `json:"observations"`
}

type sampleBatch struct {
	Samples []sampleReading `json:"samples"`
}

type sampleDecision struct {
	Seq      int64            `json:"seq"`
	Progress *rolloutProgress `json:"progress"`
}

type sampleDecisions struct {
	Decisions []sampleDecision `json:"decisions"`
}

func (h *hub) samples(r *http.Request, cluster string) (any, error) {
	var req sampleBatch
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	if len(req.Samples) < 2 || len(req.Samples) > maxSamples {
		return nil, problem(400, "invalid observation batch size")
	}
	seen := map[int64]bool{}
	for _, s := range req.Samples {
		if s.Seq < 1 || seen[s.Seq] || s.Lease == "" || len(s.Lease) > 64 || len(s.Observations) < 1 || len(s.Observations) > 8 {
			return nil, problem(400, "invalid observation batch entry")
		}
		seen[s.Seq] = true
	}
	reply := sampleDecisions{Decisions: make([]sampleDecision, len(req.Samples))}
	var group errgroup.Group
	for i, s := range req.Samples {
		group.Go(func() error {
			p, err := h.checkpoint(r, cluster, progressRequest{ticket: s.ticket, Action: "sample", Observations: s.Observations, Scale: s.Scale})
			if err != nil {
				var issue *httpError
				if !errors.As(err, &issue) || issue.code != http.StatusConflict {
					return err
				}
				// An expired lease or wrong phase rejects only this entry.
				p = nil
			}
			reply.Decisions[i] = sampleDecision{Seq: s.Seq, Progress: p}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	return reply, nil
}

var errNoSamples = errors.New("hub does not support observation batches")

type sampleCall struct {
	ctx  context.Context
	req  progressRequest
	done chan sampleResult
}

type sampleResult struct {
	state *rolloutProgress
	err   error
}

func (a *agent) reportSample(ctx context.Context, req progressRequest, next *rolloutProgress) error {
	call := sampleCall{ctx: ctx, req: req, done: make(chan sampleResult, 1)}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case a.samples <- call:
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case out := <-call.done:
		// During a hub rollout an older peer can answer a newer offer.
		// Only a missing endpoint permits resubmission. A lost response
		// may already have committed, so recover from the durable phase.
		if errors.Is(out.err, errNoSamples) {
			return a.call(ctx, "progress", req, next)
		}
		if out.err != nil {
			return out.err
		}
		*next = *out.state
		return nil
	}
}

func (a *agent) sendSamples(ctx context.Context) {
	for {
		var batch []sampleCall
		select {
		case <-ctx.Done():
			return
		case first := <-a.samples:
			if first.ctx.Err() != nil {
				continue
			}
			batch = append(batch, first)
		}
		// Never add a timer to a service's analysis window. Drain only
		// observations that are ready while this sender is available.
	drain:
		for len(batch) < maxSamples {
			select {
			case call := <-a.samples:
				if call.ctx.Err() == nil {
					batch = append(batch, call)
				}
			default:
				break drain
			}
		}
		a.flushSamples(ctx, batch)
	}
}

func (a *agent) flushSamples(ctx context.Context, batch []sampleCall) {
	if len(batch) == 1 {
		call := batch[0]
		var p rolloutProgress
		err := a.call(call.ctx, "progress", call.req, &p)
		call.done <- sampleResult{&p, err}
		return
	}
	req := sampleBatch{Samples: make([]sampleReading, len(batch))}
	for i, call := range batch {
		req.Samples[i] = sampleReading{ticket: call.req.ticket, Observations: call.req.Observations, Scale: call.req.Scale}
	}
	// A single cancelled job must not cancel its neighbours. The replica's
	// context and a bounded request timeout still stop the entire send.
	guard, stop := context.WithTimeout(ctx, leaseDuration/2)
	defer stop()
	var reply sampleDecisions
	err := a.call(guard, "samples", req, &reply)
	for i, call := range batch {
		out := sampleResult{err: err}
		if err == nil {
			if len(reply.Decisions) != len(batch) || reply.Decisions[i].Seq != call.req.Seq || reply.Decisions[i].Progress == nil {
				out.err = errChanged
			} else {
				out.state = reply.Decisions[i].Progress
			}
		}
		call.done <- out
	}
}
