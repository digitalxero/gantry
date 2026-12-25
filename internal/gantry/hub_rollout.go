package gantry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
)

type hubWorkload struct {
	UID        string `json:"uid"`
	Name       string `json:"name"`
	Image      string `json:"image"`
	Generation int64  `json:"generation"`
	Replicas   int64  `json:"replicas"`
	Updated    int64  `json:"updated"`
	Ready      int64  `json:"ready"`
	Healthy    bool   `json:"healthy"`
	paths      []string
	object     *unstructured.Unstructured
}

func (w *hubWorkload) matches(req hubApproval) bool {
	return w.Healthy && w.UID == req.UID && w.Generation == req.Generation && w.Image == req.BaseImage && w.Image != req.Image
}

func (h *hub) hubWorkload(ctx context.Context) (*hubWorkload, error) {
	cfg := h.config.Updates
	d, err := h.updates.workload.Get(ctx, cfg.StatefulSet, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	return inspectHub(d, cfg)
}

func inspectHub(d *unstructured.Unstructured, cfg hubUpdateConfig) (*hubWorkload, error) {
	labels := d.GetLabels()
	if d.GetAPIVersion() != "apps/v1" || d.GetKind() != "StatefulSet" || d.GetNamespace() != cfg.Namespace ||
		d.GetName() != cfg.StatefulSet || d.GetUID() == "" || d.GetResourceVersion() == "" || d.GetGeneration() < 1 ||
		labels["app.kubernetes.io/name"] != "gantry" || labels["app.kubernetes.io/instance"] != cfg.StatefulSet ||
		labels["app.kubernetes.io/component"] != "hub" {
		return nil, errors.New("wrong management workload")
	}
	strategy, _, _ := unstructured.NestedString(d.Object, "spec", "updateStrategy", "type")
	rolling, _, err := unstructured.NestedMap(d.Object, "spec", "updateStrategy", "rollingUpdate")
	if err != nil || strategy != "RollingUpdate" || (rolling["partition"] != nil && rolling["partition"] != int64(0)) ||
		(rolling["maxUnavailable"] != nil && rolling["maxUnavailable"] != int64(1)) {
		return nil, errors.New("expected a one-at-a-time, unpartitioned rolling update")
	}
	w := &hubWorkload{UID: string(d.GetUID()), Name: d.GetName(), Generation: d.GetGeneration(), object: d,
		Replicas: count(d, "spec", "replicas"), Updated: count(d, "status", "updatedReplicas"), Ready: count(d, "status", "readyReplicas")}
	w.Healthy = ready(d) && w.Replicas >= 2
	for _, group := range []string{"containers", "initContainers"} {
		containers, _, err := unstructured.NestedSlice(d.Object, "spec", "template", "spec", group)
		if err != nil {
			return nil, err
		}
		for i, item := range containers {
			obj, _ := item.(map[string]any)
			image, _ := obj["image"].(string)
			if group == "containers" && obj["name"] == "hub" {
				w.Image = image
			} else if group != "initContainers" || obj["name"] != "migrate" {
				continue
			}
			if image != w.Image || !imageRef.MatchString(image) || !strings.HasPrefix(image, releaseImage) {
				return nil, errors.New("management containers must share a pinned Gantry release")
			}
			w.paths = append(w.paths, fmt.Sprintf("/spec/template/spec/%s/%d/image", group, i))
		}
		if w.Image == "" {
			return nil, errors.New("missing hub container")
		}
	}
	return w, nil
}

func (h *hub) patchHub(ctx context.Context, w *hubWorkload, req hubApproval, id string) error {
	annotations := w.object.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[rolloutKey], annotations[priorKey] = id, w.Image
	patch := []map[string]any{
		{"op": "test", "path": "/metadata/uid", "value": w.UID},
		{"op": "test", "path": "/metadata/resourceVersion", "value": w.object.GetResourceVersion()},
		{"op": "add", "path": "/metadata/annotations", "value": annotations},
	}
	for _, path := range w.paths {
		patch = append(patch, map[string]any{"op": "test", "path": path, "value": w.Image}, map[string]any{"op": "replace", "path": path, "value": req.Image})
	}
	data, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	updated, err := h.updates.workload.Patch(ctx, w.Name, types.JSONPatchType, data, metav1.PatchOptions{FieldManager: "gantry-hub"})
	if err != nil {
		return err
	}
	next, err := inspectHub(updated, h.config.Updates)
	if err != nil || next.Image != req.Image || next.UID != w.UID || next.Generation <= w.Generation {
		return errors.New("hub patch did not select the approved release")
	}
	return nil
}
