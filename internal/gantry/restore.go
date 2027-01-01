package gantry

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
)

func selectorDigest(m map[string]string) string {
	data, _ := json.Marshal(m)
	return digest(data)
}

// The previous revision can be restored even if Git disappeared while the
// controller was down. Derive names only from the exact prepared set and
// bind them to this controller's local application and namespace.
func (a *agent) recoverRoute(ctx context.Context, item work) result {
	b := a.config.Applications[item.Application]
	app := item.Install
	if item.Rollout == nil || !sameScalePolicy(item.Rollout.Autoscaling, item.Progress.Autoscaling) ||
		(item.Rollout.Autoscaling != nil) != (item.Progress.Candidate.ScaleUID != "") {
		return pendingRollout(item, errScaleBinding)
	}
	if b == nil || b.Repository != app.Repository || b.Ref != app.Ref || app.Labels["cluster"] != a.config.Cluster ||
		item.Progress.Candidate.Release != item.Release || item.Cluster != a.config.Cluster || len(app.Objects) != 4 || !validObjects(app.Objects) {
		return pendingRollout(item, errChanged)
	}
	prefix := "Deployment/" + b.Namespace + "/"
	svc := "Service/" + b.Namespace + "/"
	base := strings.TrimSuffix(strings.TrimPrefix(app.Objects[0], prefix), "-blue")
	name := strings.TrimPrefix(app.Objects[2], svc)
	if !slices.Equal(app.Objects, []string{prefix + base + "-blue", prefix + base + "-green", svc + name, svc + name + "-preview"}) {
		return pendingRollout(item, errChanged)
	}
	ref := func(version, kind, name string) *unstructured.Unstructured {
		u := &unstructured.Unstructured{}
		u.SetAPIVersion(version)
		u.SetKind(kind)
		u.SetName(name)
		u.SetNamespace(b.Namespace)
		u.SetLabels(map[string]string{clusterKey: a.config.Cluster, ownerKey: item.Application})
		return u
	}
	l := &layout{deployment: ref("apps/v1", "Deployment", base), service: ref("v1", "Service", name)}
	r := releaseRun{traffic: traffic{a, l}, item: item, p: item.Progress}
	if err := r.restore(ctx); err != nil {
		return pendingRollout(item, err)
	}
	return failed(r.p.Reason)
}

func (r *releaseRun) restoreRoute(ctx context.Context, to slotIdentity, preview bool) error {
	ref := r.service.DeepCopy()
	if preview {
		ref.SetName(ref.GetName() + "-preview")
	}
	live, err := r.read(ctx, ref)
	if r.p.Stable == nil && apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	fields := fieldLabels(live, "spec", "selector")
	for _, key := range []string{slotKey, releaseKey, ownerKey, clusterKey} {
		delete(fields, key)
	}
	if selectorDigest(fields) != r.p.SelectorHash {
		return errChanged
	}
	if err = unstructured.SetNestedStringMap(r.service.Object, fields, "spec", "selector"); err != nil {
		return err
	}
	want := r.route(to, preview)
	if sameRoute(live, want) {
		return r.finishManagedPatch(ctx, live)
	}
	if !sameRoute(live, r.route(r.p.Candidate, preview)) {
		return errChanged
	}
	return r.replaceField(ctx, live, "/spec/selector", fieldLabels(want, "spec", "selector"))
}

// Preserve the rest of the object exactly as it is. Updating through our
// bootstrap field manager lets a future apply reclaim these fields safely.
func (t traffic) replaceField(ctx context.Context, live *unstructured.Unstructured, path string, value any) error {
	// A stale read must surface as 409 Conflict so callers can read again.
	// A failed test operation returns 422 and is never retried.
	patch, err := json.Marshal([]map[string]any{
		{"op": "replace", "path": "/metadata/resourceVersion", "value": live.GetResourceVersion()},
		{"op": "replace", "path": path, "value": value},
	})
	if err != nil {
		return err
	}
	manager := "gantry-" + live.GetLabels()[ownerKey]
	resource := t.resource(live)
	current, err := resource.Patch(ctx, live.GetName(), types.JSONPatchType, patch, metav1.PatchOptions{FieldManager: manager + "-init"})
	if err != nil {
		return err
	}
	return t.finishManagedPatch(ctx, current)
}

// A controller can lose its lease between the JSON patch and managed-fields
// conversion. Replays must also finish the conversion or the next dry-run
// apply will conflict with our own bootstrap manager.
func (t traffic) finishManagedPatch(ctx context.Context, live *unstructured.Unstructured) error {
	_, err := completeOwnership(ctx, t.resource(live), live, "gantry-"+live.GetLabels()[ownerKey])
	return err
}
