package gantry

import (
	"errors"
	"maps"
	"reflect"
	"slices"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	slotKey    = "gantry.dev/slot"
	releaseKey = "gantry.dev/release"
)

var errLayout = errors.New("rollout requires one compatible Deployment and one ClusterIP Service")
var errChanged = errors.New("rollout object identity, routing or generation changed")

type layout struct {
	deployment  *unstructured.Unstructured
	service     *unstructured.Unstructured
	serviceHash string
}

func objectSet(objs ...*unstructured.Unstructured) objects {
	set := objects{}
	for _, obj := range objs {
		set[objectID(obj)] = obj
	}
	return set
}

func fieldLabels(u *unstructured.Unstructured, fields ...string) map[string]string {
	m, _, _ := unstructured.NestedStringMap(u.Object, fields...)
	return m
}

func reserved(m map[string]string) bool {
	for _, key := range []string{ownerKey, clusterKey, slotKey, releaseKey} {
		if _, ok := m[key]; ok {
			return true
		}
	}
	return false
}

// Keep the traffic boundary small and explicit. The independent /scale
// target is provisioned outside the chart and survives slot changes.
func splitLayout(logical objects) (*layout, error) {
	l := &layout{}
	if len(logical) != 2 {
		return nil, errLayout
	}
	for _, obj := range logical {
		switch obj.GetAPIVersion() + "/" + obj.GetKind() {
		case "apps/v1/Deployment":
			l.deployment = obj
		case "v1/Service":
			l.service = obj
		default:
			return nil, errLayout
		}
	}
	d, s := l.deployment, l.service
	if d == nil || s == nil || d.GetNamespace() != s.GetNamespace() || !nameOK(s.GetName()+"-preview") || !nameOK(d.GetName()+"-green") {
		return nil, errLayout
	}
	for _, u := range logical {
		labels := u.GetLabels()
		if labels[clusterKey] == "" || labels[ownerKey] == "" || labels[ownerKey] != d.GetLabels()[ownerKey] || labels[clusterKey] != d.GetLabels()[clusterKey] {
			return nil, errLayout
		}
		if _, ok := labels[slotKey]; ok {
			return nil, errLayout
		}
		if _, ok := labels[releaseKey]; ok {
			return nil, errLayout
		}
	}
	spec, _, err := unstructured.NestedMap(s.Object, "spec")
	if err != nil || (spec["type"] != nil && spec["type"] != "ClusterIP") || spec["clusterIP"] != nil || spec["clusterIPs"] != nil ||
		spec["externalIPs"] != nil || spec["externalName"] != nil || spec["publishNotReadyAddresses"] == true {
		return nil, errLayout
	}
	selector, _, err := unstructured.NestedMap(d.Object, "spec", "selector")
	if err != nil || len(selector) != 1 {
		return nil, errLayout
	}
	match := fieldLabels(d, "spec", "selector", "matchLabels")
	pods := fieldLabels(d, "spec", "template", "metadata", "labels")
	service := fieldLabels(s, "spec", "selector")
	if len(match) == 0 || len(service) == 0 || reserved(service) || reserved(pods) || reserved(match) {
		return nil, errLayout
	}
	for _, set := range []map[string]string{match, service} {
		for k, v := range set {
			if actual, ok := pods[k]; !ok || actual != v {
				return nil, errLayout
			}
		}
	}
	if paused, _, err := unstructured.NestedBool(d.Object, "spec", "paused"); paused || err != nil {
		return nil, errLayout
	}
	if n, ok, err := unstructured.NestedInt64(d.Object, "spec", "replicas"); err != nil || ok && n <= 0 {
		return nil, errLayout
	}
	l.serviceHash = objectSet(s).hash()
	return l, nil
}

func (l *layout) labels(slot string) map[string]string {
	m := l.deployment.GetLabels()
	return map[string]string{slotKey: slot, clusterKey: m[clusterKey], ownerKey: m[ownerKey]}
}

func (l *layout) deploymentRef(id slotIdentity) *unstructured.Unstructured {
	d := l.deployment.DeepCopy()
	d.SetName(d.GetName() + "-" + id.Slot)
	return d
}

func (l *layout) slot(id slotIdentity, standby bool) *unstructured.Unstructured {
	d := l.deploymentRef(id)
	selector := fieldLabels(d, "spec", "selector", "matchLabels")
	maps.Copy(selector, l.labels(id.Slot))
	_ = unstructured.SetNestedStringMap(d.Object, selector, "spec", "selector", "matchLabels")
	pods := fieldLabels(d, "spec", "template", "metadata", "labels")
	maps.Copy(pods, selector)
	pods[releaseKey] = id.Release
	_ = unstructured.SetNestedStringMap(d.Object, pods, "spec", "template", "metadata", "labels")
	labels := d.GetLabels()
	labels[releaseKey], labels[slotKey] = id.Release, id.Slot
	d.SetLabels(labels)
	if standby {
		_ = unstructured.SetNestedField(d.Object, int64(0), "spec", "replicas")
	} else if _, found, _ := unstructured.NestedInt64(d.Object, "spec", "replicas"); !found {
		_ = unstructured.SetNestedField(d.Object, int64(1), "spec", "replicas")
	}
	return d
}

func (l *layout) route(id slotIdentity, preview bool) *unstructured.Unstructured {
	s := l.service.DeepCopy()
	if preview {
		s.SetName(s.GetName() + "-preview")
	}
	selector := fieldLabels(s, "spec", "selector")
	maps.Copy(selector, l.labels(id.Slot))
	selector[releaseKey] = id.Release
	_ = unstructured.SetNestedStringMap(s.Object, selector, "spec", "selector")
	return s
}

func (l *layout) physical(candidate slotIdentity) objects {
	return objectSet(l.slot(candidate, false), l.slot(idleSlot(candidate), true), l.route(candidate, false), l.route(candidate, true))
}

func idleSlot(candidate slotIdentity) slotIdentity {
	return slotIdentity{Slot: nextSlot(&candidate), Release: "idle"}
}

func sameRoute(live, want *unstructured.Unstructured) bool {
	return live != nil && live.GetDeletionTimestamp() == nil &&
		reflect.DeepEqual(fieldLabels(live, "spec", "selector"), fieldLabels(want, "spec", "selector"))
}

func sameVersion(live *unstructured.Unstructured, identity slotIdentity) bool {
	if live == nil || live.GetDeletionTimestamp() != nil || live.GetLabels()[slotKey] != identity.Slot || live.GetLabels()[releaseKey] != identity.Release {
		return false
	}
	if identity.UID == "" {
		return true
	}
	if string(live.GetUID()) != identity.UID {
		return false
	}
	if identity.ScaleUID != "" {
		return identity.WorkloadHash != "" && live.GetGeneration() >= identity.Generation && workloadHash(live) == identity.WorkloadHash
	}
	return live.GetGeneration() == identity.Generation
}

func (l *layout) activeObjects(id slotIdentity) objects {
	return objectSet(l.slot(id, false), l.route(id, false), l.route(id, true))
}

func (l *layout) matches(app installation) bool {
	return app.Active != nil && app.Active.ServiceHash == l.serviceHash && slices.Equal(app.Objects, sortedKeys(l.physical(*app.Active)))
}
