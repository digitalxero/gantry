package gantry

import (
	"context"
	"errors"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// Retries only normal resize churn. A missing deployment, different UID,
// changed workload or different owner always remains an error. The analysis
// window and the job lease can both end the wait early.
func waitScaling(ctx context.Context, check func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	for {
		err := check(ctx)
		if !errors.Is(err, errScaling) && !apierrors.IsConflict(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(350 * time.Millisecond):
		}
	}
}

func (r *releaseRun) scaleBinding() (scaleBinding, error) {
	s, ok := r.scaleFor(r.item.Application)
	if !ok || r.item.Rollout == nil || s.namespace != r.deployment.GetNamespace() || s.name != r.deployment.GetName() || r.item.Rollout.Autoscaling == nil {
		return scaleBinding{}, errScaleBinding
	}
	return s, nil
}

// A fixed deployment can opt in only after its exact installed generation
// was verified. The pin survives the rollout even if the candidate fails.
func (r *releaseRun) prepareScale(ctx context.Context, req *progressRequest) error {
	s, err := r.scaleBinding()
	if err != nil {
		return err
	}
	maximum := r.item.Rollout.Autoscaling.MaxReplicas
	if err = s.checkWriters(ctx, maximum); err != nil {
		return err
	}
	t, err := s.target(ctx, "")
	if err != nil {
		return err
	}
	if t.demand > maximum {
		return errScaleLimit
	}
	req.ScaleUID = string(t.object.GetUID())
	old := r.item.Stable
	if old != nil {
		d, e := s.slot(ctx, *old)
		if e != nil {
			return e
		}
		if count(d, "spec", "replicas") > maximum {
			return errScaleLimit
		}
		if old.ScaleUID == "" {
			req.StableHash = workloadHash(d)
		} else if req.ScaleUID != old.ScaleUID || t.status.Plan == nil {
			return errScaleBinding
		}
	}
	if p := t.status.Plan; p != nil && (p.Phase != scaleSettled || !sameSlot(old, p.Stable) || p.Sequence >= r.item.Seq) {
		return errScaleBinding
	}
	return nil
}

func (r *releaseRun) setAllocation(ctx context.Context, phase string) error {
	if r.item.Rollout.Autoscaling == nil {
		return nil
	}
	s, err := r.scaleBinding()
	if err != nil {
		return err
	}
	p := r.p
	plan := scalePlan{Sequence: r.item.Seq, Release: r.item.Release, Policy: *r.item.Rollout.Autoscaling, Phase: phase, Stable: p.Stable}
	uid := p.Candidate.ScaleUID
	switch phase {
	case scaleStaging, scalePreview, scaleSwitch, scaleLive:
		if p.Candidate.UID != "" {
			plan.Candidate = &p.Candidate
		}
	case scaleSettled:
		if p.Phase == "retiring" || p.Phase == "promoted" {
			plan.Stable = &p.Candidate
		}
	}
	if phase == scaleSwitch || phase == scaleStaging || phase == scaleRestore {
		t, e := s.target(ctx, uid)
		if e != nil {
			return e
		}
		// A Service switch or a scale-down may have committed locally
		// just before the hub response was lost. Do not move backwards.
		if prior := t.status.Plan; prior != nil && prior.Sequence == plan.Sequence && prior.Release == plan.Release && prior.Policy == plan.Policy {
			switch {
			case phase == scaleRestore && prior.Phase == scaleSettled && sameSlot(prior.Stable, plan.Stable):
				return nil
			case phase == scaleStaging && prior.Phase == scalePreview && sameSlot(prior.Candidate, plan.Candidate):
				return nil
			case phase == scaleSwitch && prior.Phase == scaleLive && sameSlot(prior.Candidate, plan.Candidate):
				return nil
			}
		}
	}
	return s.publish(ctx, uid, plan)
}

// The watcher handles changes throughout the rollout, including between
// metric rounds. Reconcile synchronously at routing and health barriers as
// well, so a delayed watch cannot authorize an undersized cutover.
func (r *releaseRun) awaitCapacity(ctx context.Context) error {
	if r.item.Rollout.Autoscaling == nil {
		return nil
	}
	s, err := r.scaleBinding()
	if err != nil {
		return err
	}
	return waitScaling(ctx, func(ctx context.Context) error {
		target, err := s.target(ctx, r.p.Candidate.ScaleUID)
		if err != nil {
			return err
		}
		p := target.status.Plan
		if !p.matches(r) {
			return errScaleBinding
		}
		if target.demand > p.Policy.MaxReplicas && r.p.Phase != "reverting" {
			return errScaleLimit
		}
		pending, err := s.reconcile(ctx)
		if err != nil {
			return err
		}
		if pending {
			return errScaling
		}
		latest, err := s.target(ctx, r.p.Candidate.ScaleUID)
		if err != nil {
			return err
		}
		if latest.object.GetGeneration() != target.object.GetGeneration() || !latest.status.Plan.matches(r) ||
			latest.status.Plan.Phase != p.Phase || latest.status.Plan.Retain != p.Retain ||
			latest.status.ObservedGeneration != latest.object.GetGeneration() {
			return errScaling
		}
		r.scale = &scaleReading{Generation: latest.object.GetGeneration(), Demand: latest.demand,
			Stable: latest.status.StableReplicas, Candidate: latest.status.CandidateReplicas}
		return nil
	})
}

func (r *releaseRun) checkTrial(ctx context.Context, p *rolloutProgress) error {
	if r.item.Rollout.Autoscaling == nil {
		return r.trial(ctx, p)
	}
	return waitScaling(ctx, func(ctx context.Context) error {
		if err := r.awaitCapacity(ctx); err != nil {
			return err
		}
		return r.trial(ctx, p)
	})
}

func (r *releaseRun) prewarm(ctx context.Context) error {
	s, err := r.scaleBinding()
	if err != nil {
		return err
	}
	if err = s.checkWriters(ctx, r.item.Rollout.Autoscaling.MaxReplicas); err != nil {
		return err
	}
	mode := scaleSwitch
	if r.p.Phase == "routing_preview" {
		mode = scaleStaging
	}
	if err = r.setAllocation(ctx, mode); err != nil {
		return err
	}
	return r.awaitCapacity(ctx)
}

func (t traffic) verifyObjects(ctx context.Context, id slotIdentity, objs objects) error {
	if id.ScaleUID == "" {
		return t.apply(ctx, objs, verifyLive)
	}
	return waitScaling(ctx, func(ctx context.Context) error {
		return t.applyGuarded(ctx, objs, verifyScaled, func(old *unstructured.Unstructured) error {
			if old == nil || old.GetKind() == "Deployment" && !sameVersion(old, id) {
				return errChanged
			}
			return nil
		})
	})
}

func (t traffic) checkInstalledScale(ctx context.Context, id slotIdentity) error {
	if id.ScaleUID == "" {
		return nil
	}
	s, ok := t.scaleFor(t.deployment.GetLabels()[ownerKey])
	if !ok || s.namespace != t.deployment.GetNamespace() || s.name != t.deployment.GetName() {
		return errScaleBinding
	}
	return waitScaling(ctx, func(ctx context.Context) error {
		// Controller previews are read-only. Never resize an application
		// to make a drift check pass.
		target, err := s.target(ctx, id.ScaleUID)
		if err != nil {
			return err
		}
		p := target.status.Plan
		if p == nil || p.Phase != scaleSettled || !sameSlot(p.Stable, &id) || target.demand > p.Policy.MaxReplicas {
			return errScaleBinding
		}
		d, err := s.slot(ctx, id)
		if err != nil {
			return err
		}
		if count(d, "spec", "replicas") != target.demand || !ready(d) {
			return errScaling
		}
		return s.checkWriters(ctx, p.Policy.MaxReplicas)
	})
}
