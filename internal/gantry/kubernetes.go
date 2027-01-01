package gantry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/util/csaupgrade"
	"k8s.io/client-go/util/retry"
)

func (a *agent) resource(o *unstructured.Unstructured) dynamic.ResourceInterface {
	return a.kube.Resource(gvr(o)).Namespace(o.GetNamespace())
}

type applyMode int

const (
	preflight applyMode = iota
	commitApply
	verifyLive
	verifyScaled
	preflightScaled
)

func (a *agent) apply(ctx context.Context, objs objects, mode applyMode) error {
	return a.applyGuarded(ctx, objs, mode, nil)
}

// Run the rollout guard against the exact resource version sent in the
// patch. nil means that the operation is an initial create.
func (a *agent) applyGuarded(ctx context.Context, objs objects, mode applyMode, guard func(*unstructured.Unstructured) error) error {
	verify := mode == verifyLive || mode == verifyScaled
	dry := mode != commitApply
	var dryRun []string
	if dry {
		dryRun = []string{metav1.DryRunAll}
	}
	for _, id := range sortedKeys(objs) {
		obj := objs[id].DeepCopy()
		resource := a.resource(obj)
		manager := "gantry-" + obj.GetLabels()[ownerKey]
		old, err := resource.Get(ctx, obj.GetName(), metav1.GetOptions{})
		switch {
		case mode == verifyScaled && err == nil && old.GetKind() == "Deployment" && !ready(old) && !rolloutFailed(old) && old.GetDeletionTimestamp() == nil:
			return errScaling
		case verify && (err != nil || !ready(old)):
			return errors.New("managed resource missing or unavailable")
		case apierrors.IsNotFound(err):
			if guard != nil {
				if err = guard(nil); err != nil {
					return err
				}
			}
			// Use create on first ownership so an unrelated resource that
			// raced the GET cannot be adopted by an upsert.
			old, err = resource.Create(ctx, obj, metav1.CreateOptions{DryRun: dryRun, FieldManager: manager + "-init", FieldValidation: metav1.FieldValidationStrict})
			if err == nil && !dry {
				_, err = completeOwnership(ctx, resource, old, manager)
			}
		case err != nil:
			return err
		default:
			if old.GetLabels()[ownerKey] != obj.GetLabels()[ownerKey] || old.GetLabels()[clusterKey] != a.config.Cluster || old.GetDeletionTimestamp() != nil {
				return errors.New("resource ownership mismatch")
			}
			if !dry {
				old, err = completeOwnership(ctx, resource, old, manager)
				if err != nil {
					return err
				}
			}
			if guard != nil {
				if err = guard(old); err != nil {
					return err
				}
			}
			if (mode == verifyScaled || mode == preflightScaled) && obj.GetKind() == "Deployment" {
				if n := count(old, "spec", "replicas"); n < 1 {
					return errChanged
				} else if err = unstructured.SetNestedField(obj.Object, n, "spec", "replicas"); err != nil {
					return err
				}
			}
			obj.SetResourceVersion(old.GetResourceVersion())
			data, e := obj.MarshalJSON()
			if e != nil {
				return e
			}
			var applied *unstructured.Unstructured
			applied, err = resource.Patch(ctx, obj.GetName(), types.ApplyPatchType, data, metav1.PatchOptions{DryRun: dryRun, FieldManager: manager, FieldValidation: metav1.FieldValidationStrict})
			if err == nil && verify {
				// A dry run of the installed chart must be a no-op. Ignore
				// server-generated bookkeeping such as the manager timestamp.
				for _, u := range []*unstructured.Unstructured{old, applied} {
					u.SetManagedFields(nil)
					u.SetResourceVersion("")
				}
				if !reflect.DeepEqual(old.Object, applied.Object) {
					return errors.New("installed configuration has drifted")
				}
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Kubernetes records a POST as an Update field manager. Convert only our
// bootstrap entry to Apply using client-go's resourceVersion-guarded patch.
// This is idempotent if a controller exits between the create and conversion.
func completeOwnership(ctx context.Context, resource dynamic.ResourceInterface, obj *unstructured.Unstructured, manager string) (*unstructured.Unstructured, error) {
	current := obj
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var err error
		if current == nil {
			current, err = resource.Get(ctx, obj.GetName(), metav1.GetOptions{})
			if err != nil {
				return err
			}
			if current.GetUID() != obj.GetUID() || current.GetLabels()[ownerKey] != obj.GetLabels()[ownerKey] || current.GetLabels()[clusterKey] != obj.GetLabels()[clusterKey] {
				return errors.New("resource changed owner")
			}
		}
		patch, err := csaupgrade.UpgradeManagedFieldsPatch(current, sets.New(manager+"-init"), manager)
		if err != nil || patch == nil {
			return err
		}
		current, err = resource.Patch(ctx, obj.GetName(), types.JSONPatchType, patch, metav1.PatchOptions{FieldManager: manager})
		if err != nil {
			current = nil
		}
		return err
	})
	return current, err
}

// An error about the request, never about the workload: the API server
// timed out, throttled, lost a write race or could not be reached. The
// question is still open, so a caller may ask again before judging.
func unanswered(err error) bool {
	if err == nil || errors.Is(err, errChanged) || errors.Is(err, errScaling) || errors.Is(err, errScaleBinding) || errors.Is(err, errScaleLimit) {
		return false
	}
	if apierrors.IsConflict(err) || apierrors.IsTimeout(err) || apierrors.IsServerTimeout(err) || apierrors.IsTooManyRequests(err) ||
		apierrors.IsInternalError(err) || apierrors.IsServiceUnavailable(err) {
		return true
	}
	// client-go reports a transport failure as *url.Error. Its rate limiter
	// refuses a wait that cannot fit the request timeout with a plain error.
	var transport *url.Error
	return errors.As(err, &transport) || strings.Contains(err.Error(), "client rate limiter Wait returned an error")
}

const apiPatience = 30 * time.Second

// Repeat a read-only check while the API cannot answer it. A definite
// result, including a changed workload, returns at once. patience bounds
// the unanswered period. Zero waits for as long as ctx allows.
func steady(ctx context.Context, patience time.Duration, check func(context.Context) error) error {
	var since time.Time
	for {
		err := check(ctx)
		if !unanswered(err) || ctx.Err() != nil {
			return err
		}
		if since.IsZero() {
			since = time.Now()
		} else if patience > 0 && time.Since(since) >= patience {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(2 * time.Second):
		}
	}
}

func count(u *unstructured.Unstructured, group, key string) int64 {
	v, _, _ := unstructured.NestedInt64(u.Object, group, key)
	return v
}

func ready(u *unstructured.Unstructured) bool {
	if u.GetDeletionTimestamp() != nil {
		return false
	}
	if u.GetAPIVersion() != "apps/v1" {
		return true
	}
	if count(u, "status", "observedGeneration") < u.GetGeneration() {
		return false
	}
	n, found, _ := unstructured.NestedInt64(u.Object, "spec", "replicas")
	if !found {
		n = 1
	}
	switch u.GetKind() {
	case "Deployment":
		return count(u, "status", "updatedReplicas") == n && count(u, "status", "availableReplicas") == n && count(u, "status", "replicas") == n
	case "StatefulSet":
		return count(u, "status", "updatedReplicas") == n && count(u, "status", "readyReplicas") == n && count(u, "status", "replicas") == n
	case "DaemonSet":
		n = count(u, "status", "desiredNumberScheduled")
		return count(u, "status", "updatedNumberScheduled") == n && count(u, "status", "numberAvailable") == n
	default:
		return false
	}
}

func (a *agent) waitForReady(ctx context.Context, objs objects) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	for _, id := range sortedKeys(objs) {
		obj := objs[id]
		if obj.GetAPIVersion() != "apps/v1" {
			continue
		}
		for {
			current, err := a.resource(obj).Get(ctx, obj.GetName(), metav1.GetOptions{})
			switch {
			case unanswered(err) && ctx.Err() == nil:
				// One missed poll is not a failed workload. Ask again.
			case err != nil:
				return err
			case current.GetLabels()[ownerKey] != obj.GetLabels()[ownerKey] || current.GetLabels()[clusterKey] != a.config.Cluster:
				return errors.New("ownership changed")
			case rolloutFailed(current) && !ready(current):
				return errors.New("workload deployment failed")
			}
			if err == nil && ready(current) {
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(2 * time.Second):
			}
		}
	}
	return nil
}

const rolloutKey = "gantry.dev/rollout"
const priorKey = "gantry.dev/prior-image"
const proofKey = "gantry.dev/preview-proof"

func (a *agent) controllerDeployment(ctx context.Context) (*unstructured.Unstructured, int, string, error) {
	cfg := a.config.Upgrade
	d, err := a.kube.Resource(supported["apps/v1/Deployment"]).Namespace(cfg.Namespace).Get(ctx, cfg.Deployment, metav1.GetOptions{})
	if err != nil {
		return nil, 0, "", err
	}
	if d.GetLabels()[clusterKey] != a.config.Cluster || d.GetLabels()["app.kubernetes.io/component"] != "controller" {
		return nil, 0, "", errors.New("wrong controller deployment")
	}
	cs, _, _ := unstructured.NestedSlice(d.Object, "spec", "template", "spec", "containers")
	for i, c := range cs {
		obj, _ := c.(map[string]any)
		if obj["name"] == cfg.Container {
			image, _ := obj["image"].(string)
			if !imageRef.MatchString(image) {
				return nil, 0, "", errors.New("controller image must be pinned by digest")
			}
			return d, i, image, nil
		}
	}
	return nil, 0, "", errors.New("controller container unavailable")
}

func (a *agent) patchController(ctx context.Context, d *unstructured.Unstructured, index int, from, to, release, proof string) error {
	imagePath := fmt.Sprintf("/spec/template/spec/containers/%d/image", index)
	annotations := d.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[rolloutKey], annotations[priorKey], annotations[proofKey] = release, from, proof
	patch := []map[string]any{
		// Replace, never test: a stale version then fails in storage with
		// 409 Conflict. A failed test is 422, which nothing retries.
		{"op": "replace", "path": "/metadata/resourceVersion", "value": d.GetResourceVersion()},
		{"op": "test", "path": imagePath, "value": from},
		{"op": "add", "path": "/metadata/annotations", "value": annotations},
		{"op": "replace", "path": imagePath, "value": to},
	}
	data, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	_, err = a.resource(d).Patch(ctx, d.GetName(), types.JSONPatchType, data, metav1.PatchOptions{FieldManager: "gantry-controller"})
	return err
}

func (a *agent) rollout(ctx context.Context, item work, comparison *report) result {
	req := item.Upgrade
	d, index, live, err := a.controllerDeployment(ctx)
	if err != nil {
		return failed("controller_unavailable")
	}
	if string(d.GetUID()) != comparison.DeploymentUID {
		return failed("controller_replaced")
	}
	if d.GetAnnotations()[rolloutKey] == "rollback-"+item.Release {
		return a.observeRollback(ctx, item, comparison)
	}
	if live != req.Image {
		if live != comparison.BaseImage || d.GetGeneration() != comparison.DeploymentGeneration {
			return failed("controller_changed")
		}
		if version != req.Current || !ready(d) || count(d, "spec", "replicas") < 2 {
			return failed("controller_not_ready")
		}
		if err = a.patchController(ctx, d, index, live, req.Image, item.Release, req.Proof); err != nil {
			return failed("controller_patch_failed")
		}
	}
	// The old pod may exit during its own rollout. The successor can only
	// resume the exact release marked by the earlier, fenced JSON patch.
	deadline := time.Now().Add(5 * time.Minute)
	for {
		d, index, live, err = a.controllerDeployment(ctx)
		if err != nil {
			return failed("controller_unavailable")
		}
		annotations := d.GetAnnotations()
		if string(d.GetUID()) != comparison.DeploymentUID || d.GetGeneration() != comparison.DeploymentGeneration+1 ||
			live != req.Image || annotations[rolloutKey] != item.Release || annotations[proofKey] != req.Proof {
			return failed("rollout_superseded")
		}
		if ready(d) {
			return result{Success: true, Code: "upgraded", Report: comparison}
		}
		if rolloutFailed(d) || time.Now().After(deadline) {
			prior := annotations[priorKey]
			if prior != comparison.BaseImage || !imageRef.MatchString(prior) {
				return failed("rollback_failed")
			}
			err = a.patchController(ctx, d, index, live, prior, "rollback-"+item.Release, req.Proof)
			if err == nil {
				return a.observeRollback(ctx, item, comparison)
			}
			// A status update can land between the read and the patch. Read
			// the Deployment again and recheck who owns the rollout. Giving
			// up here would leave the failing image in place.
			if !unanswered(err) {
				return failed("rollback_failed")
			}
		}
		select {
		case <-ctx.Done():
			return failed("rollout_interrupted")
		case <-time.After(2 * time.Second):
		}
	}
}

func rolloutFailed(d *unstructured.Unstructured) bool {
	if count(d, "status", "observedGeneration") < d.GetGeneration() {
		return false
	}
	conditions, _, _ := unstructured.NestedSlice(d.Object, "status", "conditions")
	for _, raw := range conditions {
		c, _ := raw.(map[string]any)
		if c["type"] == "Progressing" && c["status"] == "False" && c["reason"] == "ProgressDeadlineExceeded" {
			return true
		}
	}
	return false
}

func (a *agent) observeRollback(ctx context.Context, item work, comparison *report) result {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	for {
		d, _, live, err := a.controllerDeployment(ctx)
		if err != nil || string(d.GetUID()) != comparison.DeploymentUID || d.GetGeneration() != comparison.DeploymentGeneration+2 ||
			live != comparison.BaseImage || d.GetAnnotations()[rolloutKey] != "rollback-"+item.Release || d.GetAnnotations()[proofKey] != item.Upgrade.Proof {
			return failed("rollback_unconfirmed")
		}
		if ready(d) {
			return failed("rolled_back")
		}
		if rolloutFailed(d) {
			return failed("rollback_failed")
		}
		select {
		case <-ctx.Done():
			return failed("rollback_unconfirmed")
		case <-time.After(2 * time.Second):
		}
	}
}
