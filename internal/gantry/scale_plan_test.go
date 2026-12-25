package gantry

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func testScalePlan(phase string) scalePlan {
	hash := strings.Repeat("a", 64)
	return scalePlan{
		Sequence: 7, Release: "new", Phase: phase, Retain: 4,
		Policy:    scalePolicy{MaxReplicas: 12, PreviewPercent: 25},
		Stable:    &slotIdentity{Slot: "blue", Release: "previous", UID: "old-uid", Generation: 2, ScaleUID: "scale", ServiceHash: hash, WorkloadHash: hash},
		Candidate: &slotIdentity{Slot: "green", Release: "new", UID: "new-uid", Generation: 1, ScaleUID: "scale", ServiceHash: hash, WorkloadHash: hash},
	}
}

func TestRolloutCapacity(t *testing.T) {
	for _, tc := range []struct {
		phase          string
		n, pct, retain int64
		want           capacity
	}{
		{scaleStaging, 4, 25, 4, capacity{4, 1, 4, 0}},
		{scaleStaging, 8, 0, 4, capacity{8, 8, 8, 0}},
		{scalePreview, 4, 25, 4, capacity{4, 1, 3, 1}},
		{scalePreview, 8, 25, 4, capacity{6, 2, 6, 2}},
		{scalePreview, 11, 25, 4, capacity{9, 3, 9, 2}},
		{scalePreview, 1, 25, 4, capacity{4, 1, 1, 0}},
		{scaleSwitch, 8, 25, 4, capacity{6, 8, 6, 2}},
		{scaleSwitch, 8, 0, 4, capacity{8, 8, 8, 0}},
		{scaleLive, 8, 0, 4, capacity{4, 8, 0, 8}},
		{scaleLive, 12, 25, 6, capacity{6, 12, 0, 12}},
		{scaleLive, 2, 25, 6, capacity{6, 2, 0, 2}},
		{scaleRestore, 8, 0, 4, capacity{8, 0, 8, 0}},
		{scaleRestore, 2, 25, 6, capacity{6, 0, 2, 0}},
		{scaleSettled, 2, 0, 0, capacity{2, 0, 2, 0}},
	} {
		p := testScalePlan(tc.phase)
		p.Policy.PreviewPercent, p.Retain = tc.pct, tc.retain
		if p.Phase == scaleRestore || p.Phase == scaleSettled {
			p.Candidate = nil
		}
		require.True(t, p.valid("scale"))
		c, err := p.allocate(tc.n)
		require.NoError(t, err)
		assert.Equal(t, tc.want, c, "%+v", tc)
	}
	p := testScalePlan(scaleStaging)
	p.Stable, p.Retain = nil, 0
	c, err := p.allocate(8)
	require.NoError(t, err)
	assert.Equal(t, capacity{0, 8, 0, 8}, c, "bootstrap needs full capacity")
	_, err = p.allocate(0)
	assert.ErrorIs(t, err, errScaleLimit)
	_, err = p.allocate(13)
	assert.ErrorIs(t, err, errScaleLimit)
	p.Phase = scalePreview
	_, err = p.allocate(8)
	assert.ErrorIs(t, err, errScaleBinding)
}

func TestWholePodsNeverDoubleCountCohorts(t *testing.T) {
	p := testScalePlan(scalePreview)
	p.Policy.MaxReplicas, p.Retain = 100000, 1
	for pct := int64(1); pct < 100; pct++ {
		p.Policy.PreviewPercent = pct
		for _, n := range []int64{1, 2, 3, 4, 7, 8, 9, 13, 93, 99, 100, 101, 99999, 100000} {
			c, err := p.allocate(n)
			require.NoError(t, err)
			assert.GreaterOrEqual(t, c.stable*100, n*(100-pct))
			assert.GreaterOrEqual(t, c.candidate*100, n*pct)
			assert.LessOrEqual(t, c.stable+c.candidate, n+1)
			assert.Equal(t, n, c.stableShare+c.candidateShare)
		}
	}
}

func TestScaleIdentityAllowsOnlyReplicaChanges(t *testing.T) {
	u := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{
		"replicas": int64(4), "template": map[string]any{"spec": map[string]any{"image": "one", "env": "release"}},
	}}}
	u.SetLabels(map[string]string{slotKey: "blue", releaseKey: "old"})
	u.SetGeneration(3)
	u.SetUID("server")
	fixed := slotIdentity{Slot: "blue", Release: "old", UID: "server", Generation: 3}
	id := fixed
	id.ScaleUID, id.WorkloadHash = "scale", workloadHash(u)
	assert.True(t, sameVersion(u, fixed))
	require.NoError(t, unstructured.SetNestedField(u.Object, int64(8), "spec", "replicas"))
	u.SetGeneration(4)
	u.SetResourceVersion("900")
	u.SetAnnotations(map[string]string{"deployment.kubernetes.io/revision": "2"})
	assert.True(t, sameVersion(u, id))
	assert.False(t, sameVersion(u, fixed))
	for _, field := range []string{"image", "env"} {
		edited := u.DeepCopy()
		require.NoError(t, unstructured.SetNestedField(edited.Object, "different", "spec", "template", "spec", field))
		assert.False(t, sameVersion(edited, id))
	}
	edited := u.DeepCopy()
	edited.SetAnnotations(map[string]string{"unexpected": "true"})
	assert.False(t, sameVersion(edited, id))
	edited = u.DeepCopy()
	edited.SetUID("replacement")
	assert.False(t, sameVersion(edited, id))
	edited = u.DeepCopy()
	edited.SetGeneration(2)
	assert.False(t, sameVersion(edited, id))
}

func TestScaleHandoffFencesOldDecisions(t *testing.T) {
	preview := testScalePlan(scalePreview)
	assert.False(t, preview.valid("replaced"))
	bad := testScalePlan(scalePreview)
	bad.Candidate.WorkloadHash = ""
	assert.False(t, bad.valid("scale"))
	assert.False(t, preview.allows(bad))
	next := testScalePlan(scaleSwitch)
	assert.True(t, preview.allows(next))
	assert.False(t, next.allows(preview))
	live := testScalePlan(scaleLive)
	assert.False(t, preview.allows(live))
	assert.True(t, next.allows(live))
	assert.False(t, live.allows(next))
	restoring := testScalePlan(scaleRestore)
	restoring.Candidate = nil
	assert.True(t, live.allows(restoring))
	assert.False(t, restoring.allows(live))
	settled := testScalePlan(scaleSettled)
	settled.Candidate, settled.Retain = nil, 0
	assert.False(t, live.allows(settled))
	assert.True(t, restoring.allows(settled))
	settled.Stable = live.Candidate
	assert.True(t, live.allows(settled))
	assert.False(t, settled.allows(live))
	staging := testScalePlan(scaleStaging)
	staging.Sequence, staging.Release, staging.Stable, staging.Candidate = 8, "next", live.Candidate, nil
	assert.True(t, settled.allows(staging))
	assert.False(t, staging.allows(settled))
	assert.False(t, live.allows(staging))
	assert.NotContains(t, preview.selector("dev-0", "parcel"), slotKey)
	assert.Contains(t, live.selector("dev-0", "parcel"), slotKey+"=green")
	assert.Contains(t, restoring.selector("dev-0", "parcel"), slotKey+"=blue")
}

func TestScaleCheckpointsAndStaleGates(t *testing.T) {
	item := testWork(ab)
	hash := strings.Repeat("a", 64)
	item.Stable.ScaleUID, item.Stable.WorkloadHash = "scale", hash
	item.Rollout.Autoscaling = &scalePolicy{MaxReplicas: 12, PreviewPercent: 25}
	item.Rollout.Timeout = 2 * time.Minute
	item.Rollout.SuccessThreshold = 1
	require.NoError(t, item.Rollout.validate())
	assert.Equal(t, item.Rollout.Autoscaling, item.Rollout.review().Autoscaling)
	p := &rolloutProgress{}
	stage := progressRequest{Action: "stage", ServiceHash: hash, ManifestHash: hash, SelectorHash: hash, InputHash: hash}
	require.Error(t, p.transition(100000, item, stage))
	stage.ScaleUID = "different"
	require.Error(t, p.transition(100000, item, stage))
	stage.ScaleUID = "scale"
	require.NoError(t, p.transition(100000, item, stage))
	route := progressRequest{Action: "route", UID: "green", Generation: 1}
	require.Error(t, p.transition(100000, item, route))
	route.WorkloadHash = hash
	require.NoError(t, p.transition(100000, item, route))
	require.NoError(t, p.transition(100000, item, progressRequest{Action: "observe"}))
	sample := func(now int64, n int64) progressRequest {
		q := observeAt(now, 0, 100)
		q.Scale = &scaleReading{Generation: 1, Demand: 4, Stable: 4, Candidate: n}
		return q
	}
	full := &scaleReading{Generation: 1, Demand: 4, Stable: 4, Candidate: 4}
	require.Error(t, p.transition(101000, item, observeAt(101000, 0, 100)))
	require.Error(t, p.transition(101000, item, sample(101000, 2)))
	require.NoError(t, p.transition(101000, item, sample(101000, 1)))
	require.Equal(t, "routing_live", p.Phase)
	require.NoError(t, p.transition(129000, item, progressRequest{Action: "confirmPreview", Scale: full}))
	require.NoError(t, p.transition(131001, item, progressRequest{Action: "confirmPreview", Scale: full}))
	assert.Equal(t, "preview", p.Phase)
	assert.Zero(t, p.Preview.Passes)
	assert.EqualValues(t, 100000, p.Preview.Started)
	require.NoError(t, p.transition(132000, item, sample(132000, 4)))
	require.NoError(t, p.transition(132000, item, progressRequest{Action: "confirmPreview", Scale: full}))
	require.NoError(t, p.transition(132000, item, progressRequest{Action: "observe"}))
	require.NoError(t, p.transition(137000, item, sample(137000, 4)))
	require.Equal(t, "retiring", p.Phase)
	require.NoError(t, p.transition(168000, item, progressRequest{Action: "confirm", Scale: full}))
	assert.Equal(t, "routing_live", p.Phase)
	assert.NotNil(t, p.Live)
	assert.Error(t, p.transition(168000, item, progressRequest{Action: "confirmPreview", Scale: full}))
	require.NoError(t, p.transition(168000, item, progressRequest{Action: "observe"}))
	assert.Zero(t, p.Live.Passes)
	assert.EqualValues(t, 168000, p.Live.Started)
}

func TestDemandChangeJustBeforeCutoverOrRetirement(t *testing.T) {
	item := testWork(ab)
	item.Rollout.Autoscaling = &scalePolicy{MaxReplicas: 12, PreviewPercent: 25}
	item.Rollout.Timeout = time.Minute
	item.Rollout.SuccessThreshold = 1
	require.NoError(t, item.Rollout.validate())
	preview := &scaleReading{Generation: 1, Demand: 4, Stable: 4, Candidate: 1}
	full := &scaleReading{Generation: 2, Demand: 8, Stable: 6, Candidate: 8}
	p := &rolloutProgress{Phase: "preview", Strategy: ab, Stable: item.Stable, Autoscaling: item.Rollout.Autoscaling,
		Preview: &analysisWindow{Started: 101000}}
	check := observeAt(102000, 0, 500)
	check.Scale = preview
	require.NoError(t, p.transition(102000, item, check))
	require.Equal(t, "routing_live", p.Phase)
	assert.Error(t, p.transition(102500, item, progressRequest{Action: "confirmPreview", Scale: preview}))
	require.NoError(t, p.transition(103000, item, progressRequest{Action: "confirmPreview", Scale: full}))
	assert.Equal(t, "preview", p.Phase)
	assert.Equal(t, 1, p.Preview.Passes)
	assert.EqualValues(t, 101000, p.Preview.Started)
	check = observeAt(104000, 0, 500)
	check.Scale = full
	require.NoError(t, p.transition(104000, item, check))
	require.NoError(t, p.transition(104100, item, progressRequest{Action: "confirmPreview", Scale: full}))
	require.NoError(t, p.transition(105000, item, progressRequest{Action: "observe"}))
	check = observeAt(110000, 0, 500)
	check.Scale = full
	require.NoError(t, p.transition(110000, item, check))
	require.Equal(t, "retiring", p.Phase)
	grown := &scaleReading{Generation: 3, Demand: 12, Stable: 6, Candidate: 12}
	require.NoError(t, p.transition(111000, item, progressRequest{Action: "confirm", Scale: grown}))
	assert.Equal(t, "live", p.Phase)
	assert.EqualValues(t, 105000, p.Live.Started)
	require.Error(t, p.transition(111100, item, progressRequest{Action: "promote"}))
	check = observeAt(112000, 0, 500)
	check.Scale = grown
	require.NoError(t, p.transition(112000, item, check))
	require.NoError(t, p.transition(112100, item, progressRequest{Action: "confirm", Scale: grown}))
	require.NoError(t, p.transition(112200, item, progressRequest{Action: "promote"}))
	assert.Equal(t, "promoted", p.Phase)
	assert.EqualValues(t, 12, p.Live.Scale.Candidate)
	assert.EqualValues(t, 6, p.Live.Scale.Stable)
}

func TestRestoreHandlesAnotherSpikeWhileTheOldPodsStart(t *testing.T) {
	p := testScalePlan(scaleRestore)
	p.RestoreFrom = scaleLive
	require.True(t, p.valid("scale"))
	got, err := p.allocate(12)
	require.NoError(t, err)
	assert.Equal(t, capacity{12, 12, 0, 12}, got)
	p.RestoreFrom = scalePreview
	require.True(t, p.valid("scale"))
	got, err = p.allocate(12)
	require.NoError(t, err)
	assert.Equal(t, capacity{12, 3, 9, 3}, got)
	p.RestoreFrom = scaleSettled
	assert.False(t, p.valid("scale"))
}

// A controller that renders identical manifests can still strand an HPA.
// Exercise the same digest-pinned subprocess as a real preview. The
// response file lets the test vary only the advertised scale API.
func TestScaleCapabilityRequiredForControllerPreview(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("candidate comparison requires Linux")
	}
	input := renderInput{Root: "../../examples/rollout", Chart: "chart", Application: "parcel", Cluster: "dev-0", Namespace: "shipping", KubeVersion: "v1.37.0"}
	objects, err := input.render(t.Context())
	require.NoError(t, err)
	require.Len(t, objects, 2)
	input.Root = t.TempDir()
	script := []byte("#!/bin/sh\n[ \"$1\" = render ] || exit 1\nexec /bin/cat response.json\n")
	binary := &candidate{Binary: filepath.Join(input.Root, "candidate"), SHA256: digest(script)}
	require.NoError(t, os.WriteFile(binary.Binary, script, 0o700))
	for _, api := range []string{"", "gantry.dev/unsupported", scaleGVR.GroupVersion().String()} {
		data, err := json.Marshal(output{Version: "0.3.0", Objects: objects, RolloutScaleAPI: api})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(input.Root, "response.json"), data, 0o600))
		for _, scaled := range []bool{false, true} {
			input.requireScaling = scaled
			got, err := input.run(t.Context(), binary, "0.3.0")
			if scaled && api != scaleGVR.GroupVersion().String() {
				require.ErrorContains(t, err, "lacks rollout scale support")
				assert.Nil(t, got)
				continue
			}
			require.NoError(t, err)
			assert.Equal(t, objects.hash(), got.hash())
		}
	}
}
