//go:build integration

package gantry

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/go-logr/logr/testr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/log"
)

// A real API server exercises CRD validation, managed fields, status,
// /scale, watch reconnects and stale resourceVersion rejection. The kind
// lab covers the HPA, kubelets, actual routing and Prometheus separately.
func TestRolloutScaleAPI(t *testing.T) {
	log.SetLogger(testr.New(t))
	local := false
	server := &envtest.Environment{UseExistingCluster: &local, CRDDirectoryPaths: []string{"../../deploy/rolloutscale.yaml"}, ErrorIfCRDPathMissing: true}
	kc, err := server.Start()
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, server.Stop()) })
	kc.QPS, kc.Burst = 100, 150
	client, err := dynamic.NewForConfig(kc)
	require.NoError(t, err)
	a := &agent{config: &controllerConfig{Cluster: "dev-0", Applications: map[string]*binding{"parcel": {Namespace: "default", ScaleTarget: "parcel"}}}, kube: client}
	s, ok := a.scaleFor("parcel")
	require.True(t, ok)
	ctx := t.Context()
	get := metav1.GetOptions{}
	create := metav1.CreateOptions{}
	labels := map[string]string{ownerKey: s.app, clusterKey: a.config.Cluster}
	target := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "gantry.dev/v1alpha1", "kind": "RolloutScale", "spec": map[string]any{"replicas": int64(4)},
	}}
	target.SetName(s.name)
	target.SetNamespace(s.namespace)
	target.SetLabels(labels)
	u, err := s.targets().Create(ctx, target, create)
	require.NoError(t, err)
	uid := string(u.GetUID())
	require.NotEmpty(t, uid)
	_, err = s.target(ctx, "wrong")
	require.ErrorIs(t, err, errScaleBinding)
	setDemand := func(n int64) error {
		return retry.RetryOnConflict(retry.DefaultRetry, func() error {
			obj, err := s.targets().Get(ctx, s.name, get, "scale")
			if err != nil {
				return err
			}
			if err = unstructured.SetNestedField(obj.Object, n, "spec", "replicas"); err != nil {
				return err
			}
			_, err = s.targets().Update(ctx, obj, metav1.UpdateOptions{FieldManager: "traffic"}, "scale")
			return err
		})
	}
	require.Error(t, setDemand(0))
	require.Error(t, setDemand(100001))
	require.NoError(t, s.checkWriters(ctx, 12))
	testHPAWriters(t, s)

	app := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment", "spec": map[string]any{
			"replicas": int64(1), "selector": map[string]any{"matchLabels": map[string]any{"app": s.name}},
			"template": map[string]any{
				"metadata": map[string]any{"labels": map[string]any{"app": s.name}},
				"spec":     map[string]any{"containers": []any{map[string]any{"name": "server", "image": "example.org/server:v1"}}},
			},
		},
	}}
	app.SetName(s.name)
	app.SetNamespace(s.namespace)
	app.SetLabels(labels)
	plan := testScalePlan(scaleStaging)
	layout := &layout{deployment: app, serviceHash: plan.Candidate.ServiceHash}
	r := releaseRun{traffic: traffic{a, layout}, item: work{Application: s.app, Stable: plan.Stable, Release: plan.Release, ticket: ticket{Seq: plan.Sequence},
		Rollout: &rolloutPolicy{Strategy: ab, Autoscaling: &plan.Policy}}}
	deployment := func(id *slotIdentity) *unstructured.Unstructured {
		d, e := s.deployments().Get(ctx, s.name+"-"+id.Slot, get)
		require.NoError(t, e)
		return d
	}
	markReady := func(id *slotIdentity) {
		d := deployment(id)
		n := count(d, "spec", "replicas")
		d.Object["status"] = map[string]any{"observedGeneration": d.GetGeneration(), "replicas": n, "updatedReplicas": n, "availableReplicas": n, "readyReplicas": n}
		_, err = s.deployments().UpdateStatus(ctx, d, metav1.UpdateOptions{})
		require.NoError(t, err)
	}
	for _, id := range []*slotIdentity{plan.Stable, plan.Candidate} {
		obj := layout.slot(*id, false)
		if id == plan.Stable {
			require.NoError(t, unstructured.SetNestedField(obj.Object, int64(4), "spec", "replicas"))
		}
		require.NoError(t, a.apply(ctx, objectSet(obj), commitApply))
		markReady(id)
		d := deployment(id)
		id.Generation, id.UID = d.GetGeneration(), string(d.GetUID())
		id.ScaleUID, id.WorkloadHash = uid, workloadHash(d)
	}
	// A first opt-in must inspect the exact previous UID and generation.
	plan.Stable.ScaleUID, plan.Stable.WorkloadHash = "", ""
	req := progressRequest{}
	plan.Stable.Generation++
	require.ErrorIs(t, r.prepareScale(ctx, &req), errChanged)
	plan.Stable.Generation--
	require.NoError(t, r.prepareScale(ctx, &req))
	require.Equal(t, uid, req.ScaleUID)
	require.NotEmpty(t, req.StableHash)
	plan.Stable.ScaleUID, plan.Stable.WorkloadHash = req.ScaleUID, req.StableHash
	require.NoError(t, s.publish(ctx, uid, plan))
	plan.Phase = scalePreview
	require.NoError(t, s.publish(ctx, uid, plan))
	pending, err := s.reconcile(ctx)
	require.NoError(t, err)
	require.False(t, pending)
	old, err := s.target(ctx, uid)
	require.NoError(t, err)
	require.NoError(t, setDemand(8))
	require.True(t, apierrors.IsConflict(s.resize(ctx, old, deployment(plan.Stable), 5)))
	pending, err = s.reconcile(ctx)
	require.NoError(t, err)
	assert.True(t, pending)
	assert.EqualValues(t, 6, count(deployment(plan.Stable), "spec", "replicas"))
	assert.EqualValues(t, 2, count(deployment(plan.Candidate), "spec", "replicas"))
	markReady(plan.Stable)
	markReady(plan.Candidate)
	pending, err = s.reconcile(ctx)
	require.NoError(t, err)
	require.False(t, pending)
	actual, err := s.targets().Get(ctx, s.name, get, "scale")
	require.NoError(t, err)
	assert.EqualValues(t, 8, count(actual, "spec", "replicas"))
	assert.EqualValues(t, 8, count(actual, "status", "replicas"))
	testRestoredServiceOwnership(t, r, plan)
	plan.Phase = scaleSwitch
	require.NoError(t, s.publish(ctx, uid, plan))
	_, err = s.reconcile(ctx)
	require.NoError(t, err)
	markReady(plan.Candidate)
	plan.Phase = scaleLive
	require.NoError(t, s.publish(ctx, uid, plan))
	require.NoError(t, setDemand(10))
	_, err = s.reconcile(ctx)
	require.NoError(t, err)
	assert.EqualValues(t, 6, count(deployment(plan.Stable), "spec", "replicas"))
	assert.EqualValues(t, 10, count(deployment(plan.Candidate), "spec", "replicas"))
	markReady(plan.Candidate)
	// Crash after the retirement patch but before field ownership was
	// finalized. A replay must leave the slot reusable by a later release.
	_, err = s.deployments().Patch(ctx, s.name+"-blue", types.MergePatchType, []byte(`{"spec":{"replicas":0}}`), metav1.PatchOptions{FieldManager: "gantry-" + s.app + "-init"})
	require.NoError(t, err)
	markReady(plan.Stable)
	require.NoError(t, r.retire(ctx, *plan.Stable, false))
	later := slotIdentity{Release: "later", Slot: "blue", ScaleUID: uid}
	require.NoError(t, a.apply(ctx, objectSet(layout.slot(later, false)), preflight))
	previous := plan
	plan.Stable, plan.Candidate, plan.Phase, plan.Retain = plan.Candidate, nil, scaleSettled, 0
	require.NoError(t, s.publish(ctx, uid, plan))
	require.ErrorIs(t, s.publish(ctx, uid, previous), errChanged)
	require.NoError(t, r.checkInstalledScale(ctx, *plan.Stable))
	before := deployment(plan.Stable).GetResourceVersion()
	require.NoError(t, r.verifyObjects(ctx, *plan.Stable, objectSet(layout.slot(*plan.Stable, false))))
	assert.Equal(t, before, deployment(plan.Stable).GetResourceVersion(), "preview must not mutate the live Deployment")

	// Change demand between watch lifetimes and during watch delivery.
	// List-on-start and two independent controller replicas must converge.
	start := func() func() {
		wctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		replica := &agent{config: a.config, kube: client}
		changes, err := metadata.NewForConfig(kc)
		require.NoError(t, err)
		replica.watches = replica.scaleSources(client, changes)
		go func() { defer close(done); replica.runScaleWatches(wctx) }()
		require.Eventually(t, replica.watches[s.namespace].writers.HasSynced, 10*time.Second, 50*time.Millisecond)
		require.Eventually(t, replica.watches[s.namespace].slots.HasSynced, 10*time.Second, 50*time.Millisecond)
		stop := func() {
			cancel()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Error("watch failed to stop")
			}
		}
		t.Cleanup(stop)
		return stop
	}
	expect := func(n int64) {
		require.Eventually(t, func() bool {
			got, e := s.deployments().Get(ctx, s.name+"-green", get)
			return e == nil && count(got, "spec", "replicas") == n
		}, 12*time.Second, 40*time.Millisecond)
		assert.Zero(t, count(deployment(previous.Stable), "spec", "replicas"))
	}
	// After the HPA has settled, Deployment availability can change without
	// another write to /scale. The logical target should still be current.
	stop := start()
	expectReady := func(n int64) {
		t.Helper()
		require.Eventually(t, func() bool {
			x, e := s.target(ctx, uid)
			return e == nil && x.demand == 10 && x.status.ReadyReplicas == n && x.status.Replicas == 10
		}, 5*time.Second, 50*time.Millisecond, "reported available replicas must follow the Deployment")
	}
	expectReady(10)
	partial := []byte(`{"status":{"readyReplicas":5,"availableReplicas":5}}`)
	_, err = s.deployments().Patch(ctx, s.name+"-green", types.MergePatchType, partial, metav1.PatchOptions{}, "status")
	require.NoError(t, err)
	expectReady(5)
	markReady(plan.Stable)
	expectReady(10)
	stop()
	require.NoError(t, setDemand(3))
	first := start()
	expect(3)
	second := start()
	for _, n := range []int64{2, 6, 8, 9, 7} {
		require.NoError(t, setDemand(n))
	}
	expect(7)
	first()
	// An individual-slot HPA introduced after promotion must prevent
	// further resizes, even without a new release. Removal unblocks demand.
	createTestHPA(t, s, "competing", "green", "AverageValue", 12)
	require.Eventually(t, func() bool {
		result, e := s.target(ctx, uid)
		return e == nil && result.status.Blocked == "IncompatibleAutoscaler"
	}, 5*time.Second, 30*time.Millisecond)
	require.NoError(t, setDemand(4))
	assert.Never(t, func() bool {
		got, e := s.deployments().Get(ctx, s.name+"-green", get)
		return e != nil || count(got, "spec", "replicas") != 7
	}, 300*time.Millisecond, 20*time.Millisecond)
	require.NoError(t, s.kube.Resource(supported["autoscaling/v2/HorizontalPodAutoscaler"]).Namespace(s.namespace).Delete(ctx, "competing", metav1.DeleteOptions{}))
	expect(4)
	require.Eventually(t, func() bool {
		result, e := s.target(ctx, uid)
		return e == nil && result.status.Blocked == ""
	}, 5*time.Second, 30*time.Millisecond)
	require.NoError(t, setDemand(18))
	expect(12)
	require.Eventually(t, func() bool {
		result, e := s.target(ctx, uid)
		return e == nil && result.status.Limited && result.demand == 18
	}, 5*time.Second, 30*time.Millisecond)
	second()
	d := deployment(plan.Stable)
	patch := []byte(`{"spec":{"template":{"spec":{"containers":[{"name":"server","image":"example.org/server:changed"}]}}}}`)
	_, err = s.deployments().Patch(ctx, d.GetName(), types.MergePatchType, patch, metav1.PatchOptions{})
	require.NoError(t, err)
	require.NoError(t, setDemand(6))
	_, err = s.reconcile(ctx)
	require.ErrorIs(t, err, errChanged)
	assert.EqualValues(t, 12, count(deployment(plan.Stable), "spec", "replicas"))
	blocked, err := s.target(ctx, uid)
	require.NoError(t, err)
	assert.Equal(t, "WorkloadChanged", blocked.status.Blocked)
	assert.Zero(t, blocked.status.ReadyReplicas, "an unverified workload cannot be counted as ready")
	assert.EqualValues(t, 6, blocked.demand)
	_, err = s.targets().Patch(ctx, s.name, types.MergePatchType, []byte(`{"metadata":{"labels":{"gantry.dev/application":"different"}}}`), metav1.PatchOptions{})
	require.NoError(t, err)
	_, err = s.reconcile(ctx)
	require.ErrorIs(t, err, errScaleBinding)
}

func createTestHPA(t *testing.T, s scaleBinding, name, slot, kind string, max int64) {
	t.Helper()
	ctx := t.Context()
	client := s.kube.Resource(supported["autoscaling/v2/HorizontalPodAutoscaler"]).Namespace(s.namespace)
	api, resource, target := "gantry.dev/v1alpha1", "RolloutScale", s.name
	if slot != "" {
		api, resource, target = "apps/v1", "Deployment", s.name+"-"+slot
	}
	field := "averageValue"
	if kind == "Value" {
		field = "value"
	}
	hpa := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "autoscaling/v2", "kind": "HorizontalPodAutoscaler",
		"spec": map[string]any{
			"scaleTargetRef": map[string]any{"apiVersion": api, "kind": resource, "name": target},
			"minReplicas":    int64(1), "maxReplicas": max,
			"metrics": []any{map[string]any{
				"type": "External", "external": map[string]any{"metric": map[string]any{"name": "traffic"}, "target": map[string]any{"type": kind, field: "10"}},
			}},
		},
	}}
	hpa.SetNamespace(s.namespace)
	hpa.SetName(name)
	_, err := client.Create(ctx, hpa, metav1.CreateOptions{})
	require.NoError(t, err)
}

func testHPAWriters(t *testing.T, s scaleBinding) {
	t.Helper()
	ctx := t.Context()
	client := s.kube.Resource(supported["autoscaling/v2/HorizontalPodAutoscaler"]).Namespace(s.namespace)

	remove := func(name string) { require.NoError(t, client.Delete(ctx, name, metav1.DeleteOptions{})) }
	createTestHPA(t, s, "traffic", "", "AverageValue", 12)
	require.NoError(t, s.checkWriters(ctx, 12))
	require.ErrorIs(t, s.checkWriters(ctx, 11), errScaleBinding)
	for _, slot := range []string{"", "blue", "green"} {
		createTestHPA(t, s, "competing", slot, "AverageValue", 12)
		require.ErrorIs(t, s.checkWriters(ctx, 12), errScaleBinding)
		remove("competing")
	}
	remove("traffic")
	createTestHPA(t, s, "incompatible", "", "Value", 12)
	require.ErrorIs(t, s.checkWriters(ctx, 12), errScaleBinding)
	remove("incompatible")
}

// The same crash boundary exists after restoring a Service selector. A
// subsequent promotion must be able to reuse it without forcing ownership.
func testRestoredServiceOwnership(t *testing.T, r releaseRun, plan scalePlan) {
	t.Helper()
	ctx := t.Context()
	selector := map[string]string{"app": "parcel"}
	s := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Service",
		"spec": map[string]any{"ports": []any{map[string]any{"port": int64(80)}}},
	}}
	s.SetName("parcel")
	s.SetNamespace("default")
	s.SetLabels(r.deployment.GetLabels())
	require.NoError(t, unstructured.SetNestedStringMap(s.Object, selector, "spec", "selector"))
	r.service = s
	r.p = &rolloutProgress{Phase: "reverting", Stable: plan.Stable, Candidate: *plan.Candidate, SelectorHash: selectorDigest(selector)}
	next := r.route(*plan.Candidate, true)
	require.NoError(t, r.apply(ctx, objectSet(next), commitApply))
	to := r.route(*plan.Stable, true)
	data, err := json.Marshal(map[string]any{"spec": map[string]any{"selector": fieldLabels(to, "spec", "selector")}})
	require.NoError(t, err)
	_, err = r.resource(next).Patch(ctx, next.GetName(), types.MergePatchType, data, metav1.PatchOptions{FieldManager: "gantry-parcel-init"})
	require.NoError(t, err)
	require.Error(t, r.switchRoute(ctx, r.p, *plan.Candidate, true, preflight))
	require.NoError(t, r.restoreRoute(ctx, *plan.Stable, true))
	require.NoError(t, r.switchRoute(ctx, r.p, *plan.Candidate, true, preflight))
}
