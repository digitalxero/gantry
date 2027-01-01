package gantry

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type releaseRun struct {
	traffic
	item   work
	p      *rolloutProgress
	timing *stageTiming
	scale  *scaleReading
}

func (a *agent) deliver(ctx context.Context, item work, logical objects, hash string, timing *stageTiming) result {
	if item.Rollout.validate() != nil {
		return failed("invalid_rollout")
	}
	if a.config.Prometheus == nil && item.Progress == nil {
		return failed("prometheus_unconfigured")
	}
	plan, err := splitLayout(logical)
	if err != nil {
		return failed("unsupported_rollout_chart")
	}
	run := &releaseRun{traffic: traffic{a, plan}, item: item, p: item.Progress, timing: timing}
	candidate := slotIdentity{Slot: nextSlot(item.Stable), Release: item.Release, ServiceHash: plan.serviceHash}
	_, bound := a.scaleFor(item.Application)
	if bound != (item.Rollout.Autoscaling != nil) || item.Rollout.Autoscaling == nil && item.Stable != nil && item.Stable.ScaleUID != "" {
		if run.p != nil {
			return pendingRollout(item, errScaleBinding)
		}
		return failed("scale_target_mismatch")
	}
	ids := sortedKeys(plan.physical(candidate))
	if !containsAll(ids, item.Install.Objects) {
		return failed("prune_requires_review")
	}
	if item.Stable != nil && (item.Stable.ServiceHash != plan.serviceHash || !slices.Equal(ids, item.Install.Objects)) {
		return failed("layout_changed")
	}
	if run.p == nil {
		clock := time.Now()
		stage := progressRequest{Action: "stage", SelectorHash: selectorDigest(fieldLabels(plan.service, "spec", "selector")), ManifestHash: logical.hash(), InputHash: hash, ServiceHash: plan.serviceHash}
		if item.Rollout.Autoscaling != nil {
			if err = run.prepareScale(ctx, &stage); err != nil {
				return failed("scale_target_unavailable")
			}
			candidate.ScaleUID = stage.ScaleUID
		}
		if err = run.preflight(ctx, candidate); err != nil {
			return failed("rollout_preflight_failed")
		}
		if err = a.call(ctx, "prepare", intent{ticket: item.ticket, Objects: ids, Strategy: item.Rollout.Strategy, Autoscaling: item.Rollout.Autoscaling}, nil); err != nil {
			return failed("apply_unconfirmed")
		}
		err = run.record(ctx, stage)
		timing.PreflightMs = lap(&clock)
		if err != nil {
			return pendingRollout(item, err)
		}
	}
	if !sameScalePolicy(run.p.Autoscaling, item.Rollout.Autoscaling) || run.p.Candidate.Release != item.Release || run.p.Candidate.Slot != candidate.Slot ||
		run.p.ManifestHash != logical.hash() || run.p.InputHash != hash || run.p.Candidate.ServiceHash != plan.serviceHash {
		return pendingRollout(item, errChanged)
	}
	for ctx.Err() == nil {
		switch run.p.Phase {
		case "staging":
			err = run.stageCandidate(ctx)
		case "routing_preview", "routing_live":
			err = run.routeCandidate(ctx)
		case "preview", "live":
			entered := time.Now()
			err = run.analyze(ctx)
			timing.AnalysisMs += time.Since(entered).Milliseconds()
		case "retiring":
			err = run.complete(ctx)
		case "reverting":
			err = run.restore(ctx)
		case "promoted":
			if err = run.verifyInstalled(ctx, installation{Active: &run.p.Candidate, Objects: ids}); err != nil {
				return pendingRollout(item, err)
			}
			return result{Success: true, Code: "promoted", Objects: ids, ManifestHash: logical.hash(), InputHash: hash}
		case "rolled_back":
			return failed(run.p.Reason)
		default:
			return pendingRollout(item, errChanged)
		}
		if err != nil {
			return pendingRollout(item, err)
		}
	}
	return pendingRollout(item, ctx.Err())
}

// Avoid a terminal failure receipt for an ambiguous write. The next lease
// resumes the durable phase and checks the live generation before acting.
func pendingRollout(item work, err error) result {
	slog.Warn("rollout needs recovery", "release", item.Release, "class", errorClass(err))
	return result{retry: true, Code: "rollout_pending"}
}

func errorClass(err error) string {
	switch {
	case errors.Is(err, errScaleBinding):
		return "scale_target_mismatch"
	case errors.Is(err, errScaleLimit):
		return "scale_limit_exceeded"
	case errors.Is(err, errChanged):
		return "state_changed"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, errHubUnavailable):
		return "hub_unavailable"
	default:
		return "request_failed"
	}
}

func (r *releaseRun) record(ctx context.Context, req progressRequest) error {
	req.ticket = r.item.ticket
	if req.Action == "sample" || req.Action == "confirm" || req.Action == "confirmPreview" {
		req.Scale = r.scale
	}
	var next rolloutProgress
	var err error
	if req.Action == "sample" && r.item.BatchSamples && r.samples != nil {
		err = r.reportSample(ctx, req, &next)
	} else {
		err = r.call(ctx, "progress", req, &next)
	}
	if err != nil {
		return err
	}
	if next.Candidate.Release != r.item.Release || next.Strategy != r.item.Rollout.Strategy || !sameScalePolicy(next.Autoscaling, r.item.Rollout.Autoscaling) {
		return errChanged
	}
	r.p = &next
	return nil
}

func (r *releaseRun) abort(ctx context.Context, reason string) error {
	return r.record(ctx, progressRequest{Action: "abort", Reason: reason})
}

func (r *releaseRun) preflight(ctx context.Context, id slotIdentity) error {
	if err := r.baseline(ctx, r.item.Stable); err != nil {
		return err
	}
	if err := r.stage(ctx, id, false, preflight); err != nil {
		return err
	}
	if r.item.Stable == nil {
		if err := r.stage(ctx, idleSlot(id), true, preflight); err != nil {
			return err
		}
	}
	p := &rolloutProgress{Candidate: id, Stable: r.item.Stable}
	for _, preview := range []bool{true, false} {
		if err := r.switchRoute(ctx, p, id, preview, preflight); err != nil {
			return err
		}
	}
	return nil
}

func (r *releaseRun) stageCandidate(ctx context.Context) error {
	clock := time.Now()
	id := r.p.Candidate
	if err := r.setAllocation(ctx, scaleStaging); err != nil {
		return err
	}
	if err := steady(ctx, apiPatience, func(ctx context.Context) error { return r.baseline(ctx, r.p.Stable) }); err != nil {
		return r.abort(ctx, "staging_failed")
	}
	if r.p.Stable == nil {
		if err := r.stage(ctx, idleSlot(id), true, commitApply); err != nil {
			return r.abort(ctx, "staging_failed")
		}
	}
	if err := r.stage(ctx, id, false, commitApply); err != nil {
		return r.abort(ctx, "staging_failed")
	}
	r.timing.ApplyMs = lap(&clock)
	obj := r.slot(id, false)
	err := r.waitForReady(ctx, objectSet(obj))
	r.timing.ReadyMs = lap(&clock)
	if err != nil {
		return r.abort(ctx, "readiness_failed")
	}
	var live *unstructured.Unstructured
	err = steady(ctx, apiPatience, func(ctx context.Context) error {
		var e error
		if live, e = r.read(ctx, obj); e != nil {
			return e
		}
		if !sameVersion(live, id) || !ready(live) {
			return errChanged
		}
		return r.verifyObjects(ctx, id, objectSet(obj))
	})
	if err != nil {
		return r.abort(ctx, "candidate_changed")
	}
	request := progressRequest{Action: "route", UID: string(live.GetUID()), Generation: live.GetGeneration()}
	if id.ScaleUID != "" {
		request.WorkloadHash = workloadHash(live)
	}
	return r.record(ctx, request)
}

func (r *releaseRun) bothHealthy(ctx context.Context, p *rolloutProgress) error {
	if err := r.healthy(ctx, p.Candidate); err != nil || p.Stable == nil {
		return err
	}
	return r.healthy(ctx, *p.Stable)
}

func (r *releaseRun) routeCandidate(ctx context.Context) error {
	p := r.p
	if r.config.Prometheus == nil {
		return r.abort(ctx, "analysis_unavailable")
	}
	if p.Candidate.ScaleUID != "" {
		if err := r.prewarm(ctx); err != nil {
			return r.abort(ctx, "readiness_failed")
		}
	}
	if err := steady(ctx, apiPatience, func(ctx context.Context) error { return r.bothHealthy(ctx, p) }); err != nil {
		return r.abort(ctx, "candidate_changed")
	}
	if err := r.call(ctx, "renew", r.item.ticket, nil); err != nil {
		return err
	}
	// A header-based cohort uses only the preview Service until its own
	// checks pass. Bootstrap has no previous version and starts on both.
	for _, preview := range []bool{true, false} {
		if !preview && p.Phase == "routing_preview" {
			break
		}
		// Pre-warming and endpoint convergence may have crossed another
		// HPA sync. Check the latest demand before moving either Service.
		if p.Candidate.ScaleUID != "" {
			if err := r.awaitCapacity(ctx); err != nil {
				return r.abort(ctx, "readiness_failed")
			}
			if !preview && p.Preview != nil && p.Live == nil {
				if err := r.record(ctx, progressRequest{Action: "confirmPreview"}); err != nil || r.p.Phase != "routing_live" {
					return err
				}
				p = r.p
			}
		}
		if err := r.switchRoute(ctx, p, p.Candidate, preview, commitApply); err != nil {
			return r.abort(ctx, "routing_failed")
		}
		if err := r.waitRoute(ctx, p.Candidate, preview); err != nil {
			return r.abort(ctx, "routing_failed")
		}
	}
	mode := scaleLive
	if p.Phase == "routing_preview" {
		mode = scalePreview
	}
	if err := r.setAllocation(ctx, mode); err != nil {
		return err
	}
	return r.record(ctx, progressRequest{Action: "observe"})
}

// client-go can reject an API token wait before a context deadline
// expires, while ctx.Err() is still nil. Cancel at the window boundary
// instead so a throttled check cannot be mistaken for workload drift.
// The enclosing job deadline and lease cancellation still apply.
func analysisRound(ctx context.Context, remaining time.Duration) (context.Context, context.CancelFunc) {
	round, cancel := context.WithCancelCause(ctx)
	timer := time.AfterFunc(remaining, func() { cancel(context.DeadlineExceeded) })
	return round, func() {
		timer.Stop()
		cancel(context.Canceled)
	}
}

func (r *releaseRun) analyze(ctx context.Context) error {
	if r.config.Prometheus == nil {
		return r.abort(ctx, "analysis_unavailable")
	}
	return r.analyzeWith(ctx, func(round context.Context) ([]observation, error) {
		if err := r.checkTrial(round, r.p); err != nil {
			return nil, err
		}
		return r.config.Prometheus.observe(round, r.item, r.service.GetNamespace()), nil
	})
}

// The physical cluster and the load driver run the same deadline, evidence
// and checkpoint logic. Only the source of workload observations differs.
func (r *releaseRun) analyzeWith(ctx context.Context, sample func(context.Context) ([]observation, error)) error {
	// Both timestamps come from the hub. Waiting a relative duration avoids
	// relying on agreement between the controller and database clocks.
	window := r.p.Live
	if r.p.Phase == "preview" {
		window = r.p.Preview
	}
	deadline := window.Started + r.item.Rollout.Timeout.Milliseconds()
	if r.p.Updated >= deadline {
		return r.abort(ctx, "analysis_timeout")
	}
	round, stop := analysisRound(ctx, time.Duration(deadline-r.p.Updated)*time.Millisecond)
	defer stop()
	wait := time.Duration(max(0, r.p.Next-r.p.Updated)) * time.Millisecond
	select {
	case <-round.Done():
		return r.abort(ctx, "analysis_timeout")
	case <-time.After(wait):
	}
	if r.p.Next >= deadline {
		return r.abort(ctx, "analysis_timeout")
	}
	// Reserve room for one fresh observation through its durable write.
	// A queue of already collected samples can age past the hub's 30s
	// freshness check. The original window keeps running while we wait.
	if slots := r.evaluations; slots != nil {
		queued := time.Now()
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		case <-round.Done():
		}
		if r.timing != nil {
			r.timing.ObservationWaitMs += time.Since(queued).Milliseconds()
		}
		if round.Err() != nil {
			return r.abort(ctx, "analysis_timeout")
		}
	}
	// An API server that cannot answer has not reported drift. Keep asking
	// inside this window. Only the window itself can end an open question.
	var values []observation
	err := steady(round, 0, func(ctx context.Context) error {
		var e error
		values, e = sample(ctx)
		return e
	})
	if round.Err() != nil {
		return r.abort(ctx, "analysis_timeout")
	}
	if err != nil {
		return r.abort(ctx, "candidate_changed")
	}
	return r.record(ctx, progressRequest{Action: "sample", Observations: values})
}

func (r *releaseRun) complete(ctx context.Context) error {
	p := r.p
	if p.Stable != nil {
		old, err := r.read(ctx, r.slot(*p.Stable, false))
		if err != nil {
			return err
		}
		if count(old, "spec", "replicas") > 0 {
			if !sameVersion(old, *p.Stable) {
				return errChanged
			}
			if err = steady(ctx, apiPatience, func(ctx context.Context) error { return r.checkTrial(ctx, p) }); err != nil {
				return r.abort(ctx, "candidate_changed")
			}
			if err = r.awaitCapacity(ctx); err != nil {
				return err
			}
			if err = steady(ctx, apiPatience, func(ctx context.Context) error { return r.healthy(ctx, p.Candidate) }); err != nil {
				return r.abort(ctx, "candidate_changed")
			}
			// The approval must still be fresh AFTER the last resize.
			if err = r.record(ctx, progressRequest{Action: "confirm"}); err != nil || r.p.Phase != "retiring" {
				return err
			}
		}
		if err = r.retire(ctx, *p.Stable, false); err != nil {
			return err
		}
	}
	if err := r.healthy(ctx, p.Candidate); err != nil {
		return err
	}
	if err := r.verifyObjects(ctx, p.Candidate, r.activeObjects(p.Candidate)); err != nil {
		return err
	}
	if err := r.setAllocation(ctx, scaleSettled); err != nil {
		return err
	}
	return r.record(ctx, progressRequest{Action: "promote"})
}

func (r *releaseRun) restore(ctx context.Context) error {
	p := r.p
	to := idleSlot(p.Candidate)
	if err := r.setAllocation(ctx, scaleRestore); err != nil {
		return err
	}
	if err := r.awaitCapacity(ctx); err != nil {
		return err
	}
	if p.Stable != nil {
		to = *p.Stable
		if err := r.healthy(ctx, to); err != nil {
			return err
		}
	}
	if err := r.call(ctx, "renew", r.item.ticket, nil); err != nil {
		return err
	}
	for _, preview := range []bool{false, true} {
		if err := r.awaitCapacity(ctx); err != nil {
			return err
		}
		if err := r.restoreRoute(ctx, to, preview); err != nil {
			return err
		}
		if p.Stable != nil {
			if err := r.waitRoute(ctx, to, preview); err != nil {
				return err
			}
		}
	}
	if err := r.retire(ctx, p.Candidate, true); err != nil {
		return err
	}
	if err := r.setAllocation(ctx, scaleSettled); err != nil {
		return err
	}
	return r.record(ctx, progressRequest{Action: "restore"})
}
