package gantry

import (
	"encoding/json"
	"errors"
	"maps"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
)

const (
	scaleStaging = "staging"
	scalePreview = "preview"
	scaleSwitch  = "switching"
	scaleLive    = "live"
	scaleRestore = "restoring"
	scaleSettled = "serving"
)

var (
	errScaleBinding = errors.New("missing or incompatible rollout scale target")
	errScaleLimit   = errors.New("scale request exceeds reviewed capacity")
	errScaling      = errors.New("waiting for rollout capacity")
)

func sameScalePolicy(a, b *scalePolicy) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

// Store only identities and allocation rules in the cluster. Both controller
// replicas can keep responding to /scale while Git or the hub is unreachable.
// No rule here can retire or wake a slot. Only a leased rollout can do that.
type scalePlan struct {
	RestoreFrom string        `json:"restoreFrom,omitempty"`
	Sequence    int64         `json:"sequence"`
	Release     string        `json:"release"`
	Phase       string        `json:"phase"`
	Policy      scalePolicy   `json:"policy"`
	Retain      int64         `json:"retain"`
	Stable      *slotIdentity `json:"stable,omitempty"`
	Candidate   *slotIdentity `json:"candidate,omitempty"`
}

type capacity struct {
	stable, candidate int64
	// Logical traffic capacity excludes the rollback reserve and any
	// pre-warmed pods. Counting both as demand can distort HPA tolerance.
	stableShare, candidateShare int64
}

func fraction(n, pct int64) int64 {
	return (n*pct + 99) / 100
}

// One scaler owns total demand. Round each independent cohort up to a
// whole pod. Any extra capacity has a specific job during the handoff.
func (p scalePlan) allocate(n int64) (capacity, error) {
	var c capacity
	if n < 1 || n > p.Policy.MaxReplicas || p.Policy.MaxReplicas > 100000 || p.Retain < 0 || p.Retain > p.Policy.MaxReplicas || p.Policy.PreviewPercent < 0 || p.Policy.PreviewPercent >= 100 {
		return c, errScaleLimit
	}
	pct := p.Policy.PreviewPercent
	switch p.Phase {
	case scaleSettled:
		if p.Stable != nil {
			c.stable, c.stableShare = n, n
		}
	case scaleRestore:
		if p.Stable != nil {
			c.stable, c.stableShare = max(n, p.Retain), n
		}
		// While the old version warms back up, the current route can
		// still receive a further burst. Its health must never block
		// restoration of the known-good version.
		switch p.RestoreFrom {
		case scalePreview:
			c.stableShare = fraction(n, 100-pct)
			c.candidate, c.candidateShare = fraction(n, pct), n-c.stableShare
		case scaleSwitch, scaleLive:
			c.stableShare = 0
			c.candidate, c.candidateShare = n, n
		}
	case scaleStaging:
		if p.Stable != nil {
			c.stable, c.stableShare = max(n, p.Retain), n
		}
		c.candidate = n
		if p.Stable != nil && pct > 0 {
			c.candidate = fraction(n, pct)
		}
		if p.Stable == nil {
			c.candidateShare = n
		}
	case scalePreview, scaleSwitch:
		if p.Phase == scalePreview && (p.Stable == nil || pct == 0) {
			return c, errScaleBinding
		}
		if p.Stable != nil {
			c.stableShare = fraction(n, 100-pct)
			c.stable = max(p.Retain, c.stableShare)
		}
		c.candidateShare = n - c.stableShare
		c.candidate = n
		if p.Phase == scalePreview {
			c.candidate = fraction(n, pct)
		}
	case scaleLive:
		// The previous version stays at the cutover count. A later
		// traffic increase belongs exclusively to the new version.
		c.stable = p.Retain
		c.candidate, c.candidateShare = n, n
	default:
		return c, errScaleBinding
	}
	return c, nil
}

func (p scalePlan) selector(cluster, app string) string {
	s := labels.Set{ownerKey: app, clusterKey: cluster}
	serving := p.Stable
	phase := p.Phase
	if phase == scaleRestore && p.RestoreFrom != "" {
		phase = p.RestoreFrom
	}
	switch phase {
	case scaleLive:
		serving = p.Candidate
	case scalePreview, scaleSwitch:
		if p.Policy.PreviewPercent > 0 && p.Stable != nil {
			serving = nil
		}
	case scaleStaging:
		if p.Stable == nil {
			serving = p.Candidate
		}
	}
	if serving != nil {
		s[slotKey], s[releaseKey] = serving.Slot, serving.Release
	}
	return s.String()
}

// Keep all API-defaulted workload fields in the pin. Generation alone
// cannot distinguish a replica change from an image or environment edit.
func workloadHash(obj *unstructured.Unstructured) string {
	spec, found, err := unstructured.NestedMap(obj.Object, "spec")
	if err != nil || !found {
		return ""
	}
	delete(spec, "replicas")
	annotations := maps.Clone(obj.GetAnnotations())
	delete(annotations, "deployment.kubernetes.io/revision")
	if len(annotations) == 0 {
		annotations = nil
	}
	data, err := json.Marshal(map[string]any{"spec": spec, "labels": obj.GetLabels(), "annotations": annotations, "owners": obj.GetOwnerReferences()})
	if err != nil {
		return ""
	}
	return digest(data)
}

func (p scalePlan) valid(uid string) bool {
	if uid == "" || p.Sequence < 1 || p.Release == "" || p.RestoreFrom != "" && p.Phase != scaleRestore || p.Stable == nil && p.Retain != 0 ||
		p.Phase == scaleSettled && p.Retain != 0 || p.Stable != nil && p.Phase != scaleSettled && p.Retain < 1 {
		return false
	}
	if _, err := p.allocate(1); err != nil {
		return false
	}
	for _, id := range []*slotIdentity{p.Stable, p.Candidate} {
		if id == nil {
			continue
		}
		if id.ScaleUID != uid || id.UID == "" || id.Generation <= 0 || id.Release == "" || !checksum.MatchString(id.ServiceHash) || !checksum.MatchString(id.WorkloadHash) ||
			(id.Slot != "blue" && id.Slot != "green") {
			return false
		}
	}
	if p.Candidate != nil && (p.Candidate.Release != p.Release || p.Stable != nil && (p.Candidate.Slot == p.Stable.Slot || p.Candidate.UID == p.Stable.UID || p.Candidate.ServiceHash != p.Stable.ServiceHash)) {
		return false
	}
	switch p.Phase {
	case scaleStaging:
		return true
	case scaleSettled:
		return p.Candidate == nil
	case scaleRestore:
		if p.Candidate == nil {
			return p.RestoreFrom == ""
		}
		return p.Stable != nil && (p.RestoreFrom == scaleLive || p.RestoreFrom == scaleSwitch || p.RestoreFrom == scalePreview && p.Policy.PreviewPercent > 0)
	case scalePreview:
		return p.Candidate != nil && p.Stable != nil && p.Policy.PreviewPercent > 0
	case scaleSwitch, scaleLive:
		return p.Candidate != nil
	default:
		return false
	}
}

// A queued event is only a hint. Never let a delayed job overwrite
// another release's capacity assignment or unwind a completed cutover.
func (p scalePlan) allows(next scalePlan) bool {
	if next.Sequence > p.Sequence {
		return p.Phase == scaleSettled && (next.Phase == scaleStaging || next.Phase == scaleRestore) && sameSlot(p.Stable, next.Stable)
	}
	if next.Sequence != p.Sequence || next.Release != p.Release || next.Policy != p.Policy {
		return false
	}
	if next.Phase == scaleSettled {
		switch p.Phase {
		case scaleLive:
			return sameSlot(p.Candidate, next.Stable)
		case scaleRestore, scaleSettled:
			return sameSlot(p.Stable, next.Stable)
		default:
			return false
		}
	}
	if p.Phase == scaleSettled || !sameSlot(p.Stable, next.Stable) {
		return false
	}
	if next.Phase == scaleRestore {
		return true
	}
	if p.Candidate != nil && !sameSlot(p.Candidate, next.Candidate) {
		return false
	}
	switch p.Phase {
	case scaleStaging:
		return next.Phase == scaleStaging || next.Phase == scalePreview || next.Phase == scaleSwitch
	case scalePreview:
		return next.Phase == scalePreview || next.Phase == scaleSwitch
	case scaleSwitch:
		return next.Phase == scaleSwitch || next.Phase == scaleLive
	case scaleLive:
		return next.Phase == scaleLive
	}
	return false
}

// The hub authorizes a release and phase. A scale event can adjust its
// capacity, but cannot substitute a different slot or advance traffic.
func (p *scalePlan) matches(r *releaseRun) bool {
	if p == nil || p.Sequence != r.item.Seq || p.Release != r.item.Release || !sameScalePolicy(&p.Policy, r.item.Rollout.Autoscaling) ||
		!sameSlot(p.Stable, r.p.Stable) {
		return false
	}
	if r.p.Phase == "reverting" {
		// A restore may be retried after local settlement and before
		// the hub durably records the final receipt.
		return (p.Phase == scaleRestore || p.Phase == scaleSettled) && (p.Candidate == nil || sameSlot(p.Candidate, &r.p.Candidate))
	}
	if !sameSlot(p.Candidate, &r.p.Candidate) {
		return false
	}
	switch r.p.Phase {
	case "routing_preview":
		return p.Phase == scaleStaging || p.Phase == scalePreview
	case "preview":
		return p.Phase == scalePreview || p.Phase == scaleSwitch
	case "routing_live":
		return p.Phase == scaleSwitch || p.Phase == scaleLive
	case "live", "retiring":
		return p.Phase == scaleLive
	}
	return false
}

func sameSlot(a, b *slotIdentity) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}
