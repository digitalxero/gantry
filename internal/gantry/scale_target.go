package gantry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/util/retry"
)

var scaleGVR = schema.GroupVersionResource{Group: "gantry.dev", Version: "v1alpha1", Resource: "rolloutscales"}

type scaleBinding struct {
	*agent
	app, namespace, name string
}

func (a *agent) scaleFor(app string) (scaleBinding, bool) {
	b := a.config.Applications[app]
	if b == nil || b.ScaleTarget == "" {
		return scaleBinding{}, false
	}
	return scaleBinding{a, app, b.Namespace, b.ScaleTarget}, true
}

func (s scaleBinding) targets() dynamic.ResourceInterface {
	return s.kube.Resource(scaleGVR).Namespace(s.namespace)
}

func (s scaleBinding) deployments() dynamic.ResourceInterface {
	return s.kube.Resource(supported["apps/v1/Deployment"]).Namespace(s.namespace)
}

// Only the status subresource is writable by Gantry. Spec.replicas
// stays under the control of a single HPA or another /scale writer.
type scaleStatus struct {
	Plan               *scalePlan `json:"plan,omitempty"`
	Selector           string     `json:"selector"`
	Replicas           int64      `json:"replicas"`
	ObservedGeneration int64      `json:"observedGeneration"`
	StableReplicas     int64      `json:"stableReplicas"`
	CandidateReplicas  int64      `json:"candidateReplicas"`
	ReadyReplicas      int64      `json:"readyReplicas"`
	Limited            bool       `json:"limited"`
	Blocked            string     `json:"blocked,omitempty"`
}

type scaleTarget struct {
	object *unstructured.Unstructured
	status scaleStatus
	demand int64
}

func (s scaleBinding) owned(u *unstructured.Unstructured) bool {
	return u.GetNamespace() == s.namespace && u.GetLabels()[clusterKey] == s.config.Cluster && u.GetLabels()[ownerKey] == s.app && u.GetDeletionTimestamp() == nil
}

func (s scaleBinding) target(ctx context.Context, uid string) (*scaleTarget, error) {
	u, err := s.targets().Get(ctx, s.name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if !s.owned(u) || u.GetUID() == "" || uid != "" && string(u.GetUID()) != uid || u.GetName() != s.name {
		return nil, errScaleBinding
	}
	t := &scaleTarget{object: u, demand: count(u, "spec", "replicas")}
	if t.demand < 1 || t.demand > 100000 {
		return nil, errScaleLimit
	}
	status, found, err := unstructured.NestedMap(u.Object, "status")
	if err != nil {
		return nil, errScaleBinding
	}
	if found {
		if err = runtime.DefaultUnstructuredConverter.FromUnstructured(status, &t.status); err != nil {
			return nil, errScaleBinding
		}
	}
	if p := t.status.Plan; p != nil && !p.valid(string(u.GetUID())) {
		return nil, errScaleBinding
	}
	return t, nil
}

func (s scaleBinding) updateStatus(ctx context.Context, t *scaleTarget, next scaleStatus) error {
	if reflect.DeepEqual(t.status, next) {
		return nil
	}
	raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&next)
	if err != nil {
		return err
	}
	u := t.object.DeepCopy()
	u.Object["status"] = raw
	_, err = s.targets().UpdateStatus(ctx, u, metav1.UpdateOptions{FieldManager: "gantry-scale"})
	return err
}

// Do not take over a slot managed by another HPA. The scale target is
// deliberately outside the application chart, just like the Gateway.
// An external /scale writer can also be used without an HPA.
func (s scaleBinding) checkWriters(ctx context.Context, maximum int64) error {
	var hpas []*unstructured.Unstructured
	if w := s.watches[s.namespace]; w != nil && w.writers.HasSynced() && !w.writers.IsStopped() {
		rows, err := w.writers.GetIndexer().ByIndex("target", s.name)
		if err != nil {
			return err
		}
		for _, obj := range rows {
			hpas = append(hpas, obj.(*unstructured.Unstructured))
		}
	} else {
		// During startup, protect the first lease even if the initial
		// informer list has not returned yet.
		rows, err := s.kube.Resource(supported["autoscaling/v2/HorizontalPodAutoscaler"]).Namespace(s.namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return err
		}
		for i := range rows.Items {
			hpas = append(hpas, &rows.Items[i])
		}
	}
	writers := 0
	for _, h := range hpas {
		ref := fieldLabels(h, "spec", "scaleTargetRef")
		name := ref["name"]
		if strings.EqualFold(ref["kind"], "Deployment") && (name == s.name+"-blue" || name == s.name+"-green") {
			return fmt.Errorf("%w: an HPA targets an individual rollout slot", errScaleBinding)
		}
		if !strings.EqualFold(ref["kind"], "RolloutScale") || name != s.name {
			continue
		}
		if ref["apiVersion"] != "gantry.dev/v1alpha1" {
			return errScaleBinding
		}
		writers++
		lo, ok, e := unstructured.NestedInt64(h.Object, "spec", "minReplicas")
		metrics, _, _ := unstructured.NestedSlice(h.Object, "spec", "metrics")
		hi := count(h, "spec", "maxReplicas")
		if e != nil || ok && (lo < 1 || lo > hi) || writers > 1 || hi < 1 || hi > maximum || len(metrics) == 0 {
			return errScaleBinding
		}
		for _, raw := range metrics {
			m, ok := raw.(map[string]any)
			if !ok || m["type"] != "External" {
				return errScaleBinding
			}
			kind, _, _ := unstructured.NestedString(m, "external", "target", "type")
			if kind != "AverageValue" {
				return errScaleBinding
			}
		}
	}
	return nil
}

func (s scaleBinding) slot(ctx context.Context, id slotIdentity) (*unstructured.Unstructured, error) {
	u, err := s.deployments().Get(ctx, s.name+"-"+id.Slot, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if !s.owned(u) || !sameVersion(u, id) || count(u, "spec", "replicas") < 1 {
		return nil, errChanged
	}
	return u, nil
}

func (s scaleBinding) resize(ctx context.Context, t *scaleTarget, d *unstructured.Unstructured, n int64) error {
	if n < 1 || count(d, "spec", "replicas") < 1 {
		return errScaleLimit
	}
	// Re-read the plan AFTER the Deployment. A reconciler holding an old
	// decision must not write across a handoff, a newer request or retirement.
	current, err := s.target(ctx, string(t.object.GetUID()))
	if err != nil {
		return err
	}
	if t.object.GetResourceVersion() != current.object.GetResourceVersion() {
		return apierrors.NewConflict(scaleGVR.GroupResource(), s.name, errScaling)
	}
	patch, err := json.Marshal(map[string]any{
		"metadata": map[string]any{"resourceVersion": d.GetResourceVersion(), "uid": d.GetUID()},
		"spec":     map[string]any{"replicas": n},
	})
	if err != nil {
		return err
	}
	_, err = s.deployments().Patch(ctx, d.GetName(), types.MergePatchType, patch, metav1.PatchOptions{FieldManager: "gantry-" + s.app + "-init"})
	return err
}

// Observe a single version of the desired count and the rollout phase.
// Prefer additional capacity before reducing the other slot. Pods that
// exist only to protect a cutover never inflate the reported demand.
func (s scaleBinding) reconcile(ctx context.Context) (bool, error) {
	t, err := s.target(ctx, "")
	if err != nil {
		return false, err
	}
	p := t.status.Plan
	next := scaleStatus{Plan: p, ObservedGeneration: t.object.GetGeneration()}
	if p == nil {
		next.Selector = scalePlan{}.selector(s.config.Cluster, s.app)
		return false, s.updateStatus(ctx, t, next)
	}
	// A writer can change while the application is idle. Surface
	// conflicts even if there is no pending resize or leased release.
	if err = s.checkWriters(ctx, p.Policy.MaxReplicas); err != nil {
		if errors.Is(err, errScaleBinding) {
			blocked := t.status
			blocked.Blocked = "IncompatibleAutoscaler"
			return false, errors.Join(err, s.updateStatus(ctx, t, blocked))
		}
		return false, err
	}
	next.Selector = p.selector(s.config.Cluster, s.app)
	next.Limited = t.demand > p.Policy.MaxReplicas
	c, err := p.allocate(min(t.demand, p.Policy.MaxReplicas))
	if err != nil {
		return false, err
	}
	slots := []struct {
		id            *slotIdentity
		wanted, share int64
		actual        *int64
		live          *unstructured.Unstructured
		optional      bool
	}{
		{id: p.Stable, wanted: c.stable, share: c.stableShare, actual: &next.StableReplicas},
		{id: p.Candidate, wanted: c.candidate, share: c.candidateShare, actual: &next.CandidateReplicas, optional: p.Phase == scaleRestore},
	}
	pending := false
	var problems []error
	for i := range slots {
		v := &slots[i]
		if v.id == nil {
			continue
		}
		if p.Phase == scaleLive && i == 0 {
			// Observe the reserve but do not resize it. A zero can be
			// an in-flight retirement after an approved live check. A resize
			// already in flight at cutover can also finish after publication.
			d, e := s.deployments().Get(ctx, s.name+"-"+v.id.Slot, metav1.GetOptions{})
			if e != nil {
				problems = append(problems, e)
				continue
			}
			n := count(d, "spec", "replicas")
			if !s.owned(d) || !sameVersion(d, *v.id) || n > p.Policy.MaxReplicas {
				problems = append(problems, errChanged)
				continue
			}
			next.StableReplicas = n
			continue
		}
		d, e := s.slot(ctx, *v.id)
		if e != nil {
			if v.optional {
				continue
			}
			problems = append(problems, e)
			continue
		}
		v.live = d
		*v.actual = count(d, "spec", "replicas")
		next.Replicas += min(v.share, count(d, "status", "replicas"))
		next.ReadyReplicas += min(v.share, count(d, "status", "availableReplicas"))
		pending = pending || !v.optional && !ready(d)
	}
	for _, grow := range []bool{true, false} {
		for _, v := range slots {
			if v.live == nil || *v.actual == v.wanted || (v.wanted > *v.actual) != grow {
				continue
			}
			pending = pending || !v.optional
			if !grow && (v.optional || len(problems) > 0) {
				continue
			}
			if err = s.resize(ctx, t, v.live, v.wanted); err != nil {
				if !v.optional {
					problems = append(problems, err)
				}
				continue
			}
			*v.actual = v.wanted
		}
	}
	if len(problems) > 0 {
		// A vanished or altered slot no longer contributes verified
		// capacity. Never leave a previous all-ready reading on the target.
		for _, problem := range problems {
			if errors.Is(problem, errChanged) || apierrors.IsNotFound(problem) {
				next.Blocked = "WorkloadChanged"
				return false, errors.Join(errors.Join(problems...), s.updateStatus(ctx, t, next))
			}
		}
		return false, errors.Join(problems...)
	}
	return pending, s.updateStatus(ctx, t, next)
}

func (s scaleBinding) publish(ctx context.Context, uid string, p scalePlan) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		t, err := s.target(ctx, uid)
		if err != nil {
			return err
		}
		prior := t.status.Plan
		if prior == nil {
			if p.Phase != scaleStaging && p.Phase != scaleRestore {
				return errScaleBinding
			}
		} else {
			if !prior.allows(p) {
				return fmt.Errorf("%w: stale allocation", errChanged)
			}
			if prior.Sequence == p.Sequence && prior.Phase == p.Phase && sameSlot(prior.Candidate, p.Candidate) {
				return nil
			}
		}
		next := p
		if p.Phase == scaleRestore && p.Stable != nil && prior != nil && prior.Sequence == p.Sequence {
			switch prior.Phase {
			case scalePreview, scaleSwitch, scaleLive:
				next.RestoreFrom, next.Candidate = prior.Phase, prior.Candidate
			case scaleRestore:
				return nil
			}
		}
		if p.Stable != nil && p.Phase != scaleSettled {
			if prior != nil && prior.Sequence == p.Sequence {
				next.Retain = prior.Retain
			}
			if next.Retain == 0 || p.Phase == scaleLive {
				d, e := s.slot(ctx, *p.Stable)
				if e != nil {
					return e
				}
				next.Retain = count(d, "spec", "replicas")
			}
		}
		if !next.valid(uid) {
			return errScaleBinding
		}
		if _, err = next.allocate(min(t.demand, p.Policy.MaxReplicas)); err != nil {
			return err
		}
		state := t.status
		state.Plan = &next
		state.Selector = next.selector(s.config.Cluster, s.app)
		return s.updateStatus(ctx, t, state)
	})
}
