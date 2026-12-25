package gantry

import (
	"context"
	"errors"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/util/retry"
)

type traffic struct {
	*agent
	*layout
}

func (t traffic) read(ctx context.Context, obj *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	live, err := t.resource(obj).Get(ctx, obj.GetName(), metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if live.GetDeletionTimestamp() != nil || live.GetLabels()[ownerKey] != obj.GetLabels()[ownerKey] || live.GetLabels()[clusterKey] != t.config.Cluster {
		return nil, errChanged
	}
	return live, nil
}

func (t traffic) healthy(ctx context.Context, id slotIdentity) error {
	check := func(ctx context.Context) error {
		live, err := t.read(ctx, t.deploymentRef(id))
		if err != nil {
			return err
		}
		if !sameVersion(live, id) || count(live, "spec", "replicas") < 1 {
			return errChanged
		}
		if !ready(live) {
			if id.ScaleUID != "" && !rolloutFailed(live) {
				return errScaling
			}
			return errChanged
		}
		return nil
	}
	if id.ScaleUID != "" {
		return waitScaling(ctx, check)
	}
	return check(ctx)
}

// A successful Service patch only confirms storage. Require ready endpoints
// whose actual target Pod UIDs and labels belong to the intended release.
func (t traffic) routed(ctx context.Context, id slotIdentity, preview bool) (bool, error) {
	s := t.route(id, preview)
	live, err := t.read(ctx, s)
	if err != nil {
		return false, err
	}
	if !sameRoute(live, s) {
		return false, errChanged
	}
	ns := s.GetNamespace()
	gvr := schema.GroupVersionResource{Group: "discovery.k8s.io", Version: "v1", Resource: "endpointslices"}
	list, err := t.kube.Resource(gvr).Namespace(ns).List(ctx, metav1.ListOptions{LabelSelector: "kubernetes.io/service-name=" + s.GetName()})
	if err != nil {
		return false, err
	}
	pods := t.kube.Resource(schema.GroupVersionResource{Version: "v1", Resource: "pods"}).Namespace(ns)
	found := false
	for _, part := range list.Items {
		ends, _, err := unstructured.NestedSlice(part.Object, "endpoints")
		if err != nil {
			return false, err
		}
		for _, raw := range ends {
			end, ok := raw.(map[string]any)
			if !ok {
				return false, errChanged
			}
			isReady, _, _ := unstructured.NestedBool(end, "conditions", "ready")
			if !isReady {
				continue
			}
			ref, _, _ := unstructured.NestedStringMap(end, "targetRef")
			if ref["kind"] != "Pod" || ref["namespace"] != ns || ref["uid"] == "" || ref["name"] == "" {
				return false, errChanged
			}
			pod, err := pods.Get(ctx, ref["name"], metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			if pod.GetDeletionTimestamp() != nil || string(pod.GetUID()) != ref["uid"] {
				return false, nil
			}
			for key, value := range fieldLabels(s, "spec", "selector") {
				if v, ok := pod.GetLabels()[key]; !ok || v != value {
					return false, nil
				}
			}
			found = true
		}
	}
	return found, nil
}

func (t traffic) waitRoute(ctx context.Context, id slotIdentity, preview bool) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		ok, err := t.routed(ctx, id, preview)
		if err != nil || ok {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (t traffic) switchRoute(ctx context.Context, p *rolloutProgress, to slotIdentity, preview bool, mode applyMode) error {
	target := t.route(to, preview)
	origin := idleSlot(p.Candidate)
	if p.Stable != nil {
		origin = *p.Stable
	}
	return t.applyGuarded(ctx, objectSet(target), mode, func(old *unstructured.Unstructured) error {
		if old == nil && p.Stable == nil {
			return nil
		}
		if sameRoute(old, t.route(origin, preview)) || sameRoute(old, t.route(p.Candidate, preview)) {
			return nil
		}
		return errChanged
	})
}

func (r *releaseRun) stage(ctx context.Context, id slotIdentity, standby bool, mode applyMode) error {
	t := r.traffic
	obj := t.slot(id, standby)
	if !standby && r.item.Rollout.Autoscaling != nil {
		s, err := r.scaleBinding()
		if err != nil {
			return err
		}
		current, err := s.target(ctx, id.ScaleUID)
		if err != nil {
			return err
		}
		p := scalePlan{Policy: *r.item.Rollout.Autoscaling, Phase: scaleStaging, Stable: r.item.Stable}
		c, err := p.allocate(current.demand)
		if err != nil {
			return err
		}
		if err = unstructured.SetNestedField(obj.Object, c.candidate, "spec", "replicas"); err != nil {
			return err
		}
	}
	return t.applyGuarded(ctx, objectSet(obj), mode, func(old *unstructured.Unstructured) error {
		if old == nil {
			return nil
		}
		if old.GetLabels()[slotKey] != id.Slot || old.GetLabels()[releaseKey] == "" {
			return errChanged
		}
		if !sameVersion(old, id) && count(old, "spec", "replicas") != 0 {
			return errChanged
		}
		return nil
	})
}

func (t traffic) baseline(ctx context.Context, stable *slotIdentity) error {
	if stable == nil {
		return nil
	}
	if stable.ServiceHash != t.serviceHash {
		return errChanged
	}
	if err := t.healthy(ctx, *stable); err != nil {
		return err
	}
	return t.apply(ctx, objectSet(t.route(*stable, false), t.route(*stable, true)), verifyLive)
}

func (t traffic) trial(ctx context.Context, p *rolloutProgress) error {
	if err := t.healthy(ctx, p.Candidate); err != nil {
		return err
	}
	if err := t.verifyObjects(ctx, p.Candidate, objectSet(t.slot(p.Candidate, false))); err != nil {
		return err
	}
	if p.Stable != nil {
		if err := t.healthy(ctx, *p.Stable); err != nil {
			return err
		}
	}
	active := p.Candidate
	if p.Phase == "preview" {
		active = *p.Stable
	}
	for preview, id := range map[bool]slotIdentity{false: active, true: p.Candidate} {
		ok, err := t.routed(ctx, id, preview)
		if err != nil {
			return err
		}
		if !ok {
			// EndpointSlice removal can lag a downscale. Never accept a
			// foreign or stale endpoint, but allow convergence in the window.
			if id.ScaleUID != "" {
				return errScaling
			}
			return errChanged
		}
	}
	return nil
}

// Only replicas is changed. Never reconstruct or re-apply the old pod
// template using the new chart. A retry accepts a previous successful
// scale-down, subject to the same identity and workload checks.
func (t traffic) retire(ctx context.Context, id slotIdentity, optional bool) error {
	obj := t.deploymentRef(id)
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		live, err := t.read(ctx, obj)
		if optional && apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		n, ok, err := unstructured.NestedInt64(live.Object, "spec", "replicas")
		if err != nil || !ok || live.GetLabels()[slotKey] != id.Slot {
			return errChanged
		}
		if n == 0 {
			switch {
			case optional && id.UID == "":
				// Staging may never have reached its identity checkpoint.
			case id.ScaleUID != "":
				if !sameVersion(live, id) {
					return errChanged
				}
			case live.GetLabels()[releaseKey] != id.Release || string(live.GetUID()) != id.UID || live.GetGeneration() != id.Generation+1:
				return errChanged
			}
			return t.finishManagedPatch(ctx, live)
		}
		if !sameVersion(live, id) {
			return errChanged
		}
		return t.replaceField(ctx, live, "/spec/replicas", int64(0))
	})
	if err != nil {
		return err
	}
	live, err := t.read(ctx, obj)
	if optional && apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if count(live, "spec", "replicas") != 0 {
		return errChanged
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	return t.waitForReady(ctx, objectSet(obj))
}

func (t traffic) verifyInstalled(ctx context.Context, app installation) error {
	if !t.matches(app) {
		return errChanged
	}
	if err := t.checkInstalledScale(ctx, *app.Active); err != nil {
		return err
	}
	if err := t.healthy(ctx, *app.Active); err != nil {
		return err
	}
	if err := t.verifyObjects(ctx, *app.Active, t.activeObjects(*app.Active)); err != nil {
		return err
	}
	id := idleSlot(*app.Active)
	standby, err := t.read(ctx, t.slot(id, true))
	if err != nil {
		return err
	}
	if standby.GetLabels()[slotKey] != id.Slot || standby.GetLabels()[releaseKey] == "" || !ready(standby) || count(standby, "spec", "replicas") != 0 {
		return errors.New("standby slot is active or unavailable")
	}
	return nil
}
