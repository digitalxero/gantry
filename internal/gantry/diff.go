package gantry

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
)

func (a *agent) compare(ctx context.Context, item work, kubeVersion string) result {
	req := item.Upgrade
	if req == nil || a.config.Upgrade == nil || req.Target != item.Revision {
		return failed("invalid_candidate")
	}
	if item.Kind == "upgrade" {
		if a.config.Upgrade.PreviewOnly || !req.Approved.validFor(req) || req.Approved.PreviewOnly || !req.Approved.safe() || req.Approved.proof() != req.Proof {
			return failed("invalid_review")
		}
		if d, _, live, err := a.controllerDeployment(ctx); err == nil && version == req.Current &&
			(live == req.Image && d.GetAnnotations()[rolloutKey] == item.Release || d.GetAnnotations()[rolloutKey] == "rollback-"+item.Release) {
			return a.rollout(ctx, item, req.Approved)
		}
		if version == req.Target {
			f, err := os.Open("/proc/self/exe")
			if err != nil {
				return failed("binary_unavailable")
			}
			defer closeResource(f)
			hash, err := fileHash(f)
			if err != nil || hash != req.BinaryHash {
				return failed("binary_mismatch")
			}
			return a.rollout(ctx, item, req.Approved)
		}
	}
	release := a.config.Upgrade.Candidates[req.Target]
	if a.config.Upgrade.GitLab {
		// Authenticate the candidate locally even if the hub offered a
		// different digest, and repeat verification on final approval.
		if version != req.Current || !newer(req.Target, version) {
			return failed("candidate_changed")
		}
		var err error
		release, err = gitlabReleases().stage(ctx, req)
		if err != nil {
			return failed("release_verification_failed")
		}
		defer removeTemporaryFile(release.Binary)
	}
	if version != req.Current || release == nil || release.Image != req.Image || release.SHA256 != req.BinaryHash {
		return failed("candidate_changed")
	}
	out := &report{Config: req.Config, Generation: req.Generation, Current: version, Target: req.Target, Image: req.Image, BinaryHash: req.BinaryHash, Changes: []change{}, Hashes: map[string]string{}}
	out.PreviewOnly = a.config.Upgrade.PreviewOnly
	if !out.PreviewOnly {
		d, _, image, err := a.controllerDeployment(ctx)
		if err != nil || !ready(d) || image == req.Image {
			return failed("controller_not_ready")
		}
		out.BaseImage = image
		out.DeploymentUID = string(d.GetUID())
		out.DeploymentGeneration = d.GetGeneration()
	}
	if len(req.Apps) == 0 {
		// An empty inventory must still exercise the candidate binary.
		if !verifyExecutable(ctx, release, req.Target) {
			return failed("invalid_candidate")
		}
	}
	for _, app := range req.Apps {
		if code := a.compareOne(ctx, app, kubeVersion, release, out); code != "" {
			return failed(code)
		}
	}
	if item.Kind == "preview" {
		code := "unchanged"
		if !out.safe() {
			code = "changes_found"
		}
		return result{Success: true, Code: code, Report: out}
	}
	if !out.safe() || out.proof() != req.Proof {
		return failed("comparison_changed")
	}
	return a.rollout(ctx, item, out)
}

func (a *agent) compareOne(ctx context.Context, app installation, kubeVersion string, release *candidate, out *report) string {
	dir, err := os.MkdirTemp("", "gantry-preview-")
	if err != nil {
		return "workspace_failed"
	}
	defer removeWorkingTree(dir)
	input, hash, err := source(ctx, dir, a.config, app, kubeVersion, "")
	if err != nil {
		return "source_failed"
	}
	if hash != app.InputHash {
		return "inputs_changed"
	}
	base, err := input.run(ctx, nil, version)
	if err != nil || base.hash() != app.ManifestHash {
		return "baseline_changed"
	}
	if app.Active != nil {
		layout, err := splitLayout(base)
		if err != nil || !layout.matches(app) {
			return "baseline_changed"
		}
		if err = (traffic{a, layout}).verifyInstalled(ctx, app); err != nil {
			return "live_state_changed"
		}
	} else if !slices.Equal(sortedKeys(base), app.Objects) {
		return "baseline_changed"
	} else if err = a.apply(ctx, base, verifyLive); err != nil {
		return "live_state_changed"
	}
	proposed, err := input.run(ctx, release, out.Target)
	if err != nil {
		return "candidate_failed"
	}
	again, err := input.run(ctx, release, out.Target)
	if err != nil || again.hash() != proposed.hash() {
		return "unstable_render"
	}
	out.Hashes[app.Application] = proposed.hash()
	for _, id := range sortedKeys(base) {
		if proposed[id] == nil {
			out.record(app.Application, id, "/", "removed")
			continue
		}
		out.diff(app.Application, id, "", base[id].Object, proposed[id].Object)
	}
	for _, id := range sortedKeys(proposed) {
		if base[id] == nil {
			out.record(app.Application, id, "/", "added")
		}
	}
	// The hub refuses a changed manifest hash that names no change for its
	// application. Once an earlier application fills the report, record
	// stops writing, so keep one marker for each one that differs.
	if proposed.hash() != base.hash() && !slices.ContainsFunc(out.Changes, func(c change) bool { return c.App == app.Application }) {
		out.Changes = append(out.Changes, change{app.Application, "Kubernetes", "/", "truncated"})
	}
	if app.Active != nil {
		layout, err := splitLayout(proposed)
		if err != nil || !layout.matches(app) {
			out.record(app.Application, "Kubernetes", "/", "dry_run_failed")
			return ""
		}
		proposed = layout.activeObjects(*app.Active)
	}
	mode := preflight
	if app.Active != nil && app.Active.ScaleUID != "" {
		mode = preflightScaled
	}
	if !out.safe() && a.apply(ctx, proposed, mode) != nil {
		out.record(app.Application, "Kubernetes", "/", "dry_run_failed")
	}
	return ""
}

// Reports contain paths and resource identities only. Values, Secret data and
// rendered YAML never cross the controller-to-hub boundary.
func (r *report) record(app, id, path, kind string) {
	if len(r.Changes) < 512 {
		r.Changes = append(r.Changes, change{app, id, path, kind})
	} else if len(r.Changes) == 512 {
		r.Changes = append(r.Changes, change{app, id, "/", "truncated"})
	}
}
func namedList(list []any) (map[string]any, bool) {
	out := map[string]any{}
	for _, item := range list {
		obj, ok := item.(map[string]any)
		if !ok {
			return nil, false
		}
		name, ok := obj["name"].(string)
		if !ok || name == "" || len(name) > 256 || out[name] != nil {
			return nil, false
		}
		out[name] = item
	}
	return out, true
}
func (r *report) diff(app, id, path string, before, after any) {
	if len(r.Changes) > 512 || reflect.DeepEqual(before, after) {
		return
	}
	left, lok := before.(map[string]any)
	right, rok := after.(map[string]any)
	if lok && rok {
		for _, key := range sortedKeys(left) {
			value, ok := right[key]
			sub := path + "/" + key
			if !ok {
				if key == "env" || key == "containers" || key == "initContainers" {
					// An empty list has no entries to name. Fall through so
					// the dropped key itself is still reported.
					if items, yes := left[key].([]any); yes && len(items) > 0 {
						r.diff(app, id, sub, items, []any{})
						continue
					}
				}
				r.record(app, id, sub, "removed")
			} else {
				r.diff(app, id, sub, left[key], value)
			}
		}
		for _, key := range sortedKeys(right) {
			if _, ok := left[key]; !ok {
				r.record(app, id, path+"/"+key, "added")
			}
		}
		return
	}
	a, ok := before.([]any)
	b, bok := after.([]any)
	if ok && bok && (strings.HasSuffix(path, "/env") || strings.HasSuffix(path, "/containers") || strings.HasSuffix(path, "/initContainers")) {
		old, valid := namedList(a)
		next, validNext := namedList(b)
		if valid && validNext {
			n := len(r.Changes)
			r.diff(app, id, path, old, next)
			if len(r.Changes) == n {
				r.record(app, id, path, "reordered")
			}
			return
		}
	}
	if ok && bok {
		for i := 0; i < min(len(a), len(b)); i++ {
			r.diff(app, id, fmt.Sprintf("%s/%d", path, i), a[i], b[i])
		}
		if len(a) != len(b) {
			r.record(app, id, path, "length_changed")
		}
		return
	}
	r.record(app, id, path, "changed")
}
