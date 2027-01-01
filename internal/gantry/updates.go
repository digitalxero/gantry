package gantry

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"time"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

type hubUpdateConfig struct {
	Mode        string `yaml:"mode"`
	Namespace   string `yaml:"namespace"`
	StatefulSet string `yaml:"statefulSet"`
}

func (u *hubUpdateConfig) validate(peers int) error {
	switch u.Mode {
	case "":
		u.Mode = "notify"
	case "disabled", "notify":
	case "binary":
		if peers != 0 {
			return errors.New("binary updates require a single independently supervised hub")
		}
	case "kubernetes":
		if !nameOK(u.Namespace) || !nameOK(u.StatefulSet) {
			return errors.New("Kubernetes hub updates require namespace and statefulSet")
		}
		return nil
	default:
		return errors.New("updates.mode must be notify, disabled, binary or kubernetes")
	}
	if u.Namespace != "" || u.StatefulSet != "" {
		return errors.New("only Kubernetes hub updates accept a workload")
	}
	return nil
}

type releaseCheck struct {
	at       time.Time // Last attempt, used for pacing and display.
	verified time.Time // When release was last authenticated.
	release  *signedRelease
}

type updateService struct {
	client       releaseClient
	check        atomic.Pointer[releaseCheck]
	busy         atomic.Bool
	workload     dynamic.ResourceInterface
	installation atomic.Pointer[binaryInstallation]
	lifetime     context.Context
}

func (s *updateService) start(ctx context.Context, cfg hubUpdateConfig) error {
	if cfg.Mode == "disabled" {
		return nil
	}
	s.client = gitlabReleases()
	s.lifetime = ctx
	if cfg.Mode == "kubernetes" {
		kc, err := rest.InClusterConfig()
		if err != nil {
			return errors.New("hub upgrades require an in-cluster service account")
		}
		kc.Timeout = 8 * time.Second
		kc.UserAgent = "gantry-hub/" + version
		k, err := dynamic.NewForConfig(kc)
		if err != nil {
			return errors.New("cannot create hub update client")
		}
		s.workload = k.Resource(supported["apps/v1/StatefulSet"]).Namespace(cfg.Namespace)
	}
	// No controller polls a release feed. One independent cache per hub
	// replica keeps release registry outages out of the delivery path.
	go func() {
		for ctx.Err() == nil {
			s.refresh(ctx, false)
			select {
			case <-ctx.Done():
				return
			case <-time.After(10 * time.Minute):
			}
		}
	}()
	return nil
}

func (s *updateService) refresh(parent context.Context, manual bool) {
	if !s.busy.CompareAndSwap(false, true) {
		return
	}
	defer s.busy.Store(false)
	prev := s.check.Load()
	if prev != nil {
		interval := time.Hour
		if prev.release == nil || prev.verified.Before(prev.at) {
			interval = 10 * time.Minute
		}
		if manual {
			interval = 30 * time.Second
		}
		if time.Since(prev.at) < interval {
			return
		}
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	rel, err := s.client.resolve(ctx, "")
	if parent.Err() != nil {
		return
	}
	now := time.Now()
	next := &releaseCheck{at: now, verified: now, release: rel}
	if errors.Is(err, errRegistryUnreachable) && prev != nil {
		// No answer is not a retraction. Keep what was verified until its
		// own two hours run out, and ask again sooner. Controllers would
		// otherwise drop the candidate of a preview under review.
		next.release, next.verified = prev.release, prev.verified
	}
	s.check.Store(next)
}

func (s *updateService) latest() *signedRelease {
	if c := s.check.Load(); c != nil && time.Since(c.verified) < 2*time.Hour {
		return c.release
	}
	return nil
}

type binaryInstallation struct {
	Version string `json:"version"`
	State   string `json:"state"`
}

type updateView struct {
	Current      string              `json:"current"`
	Latest       string              `json:"latest,omitempty"`
	Image        string              `json:"image,omitempty"`
	Available    bool                `json:"available"`
	Checked      int64               `json:"checked,omitempty"`
	Checking     bool                `json:"checking"`
	Mode         string              `json:"mode"`
	Allowed      bool                `json:"allowed"`
	Workload     *hubWorkload        `json:"workload,omitempty"`
	Installation *binaryInstallation `json:"installation,omitempty"`
}

func (h *hub) canUpgradeHub(u identity) bool {
	// Config validation requires this action to have explicit global scope.
	// It cannot be assembled from a union of cluster upgrade permissions.
	for _, r := range h.config.Roles {
		if slices.Contains(r.Actions, "upgradeHub") &&
			(slices.Contains(r.Users, u.Actor) || slices.ContainsFunc(u.Teams, func(t string) bool { return slices.Contains(r.Teams, t) })) {
			return true
		}
	}
	return false
}

func (h *hub) updateStatus(r *http.Request, u identity) (any, error) {
	if !slices.ContainsFunc(sortedKeys(h.config.Clusters), func(id string) bool { return h.allows(u, "view", id, "") }) {
		return nil, problem(403, "fleet access required")
	}
	mode := h.config.Updates.Mode
	v := updateView{Mode: mode, Current: version, Allowed: h.canUpgradeHub(u)}
	if mode == "disabled" {
		return v, nil
	}
	if r.Method == http.MethodPost {
		if err := decode(r, &struct{}{}); err != nil {
			return nil, err
		}
		h.updates.refresh(r.Context(), true)
	}
	v.Checking = h.updates.busy.Load()
	if c := h.updates.check.Load(); c != nil {
		v.Checked = c.at.UnixMilli()
	}
	if rel := h.updates.latest(); rel != nil {
		v.Latest, v.Image, v.Available = rel.Version, rel.Image, newer(rel.Version, version)
	}
	if v.Allowed {
		if mode == "kubernetes" {
			v.Workload, _ = h.hubWorkload(r.Context())
		}
		v.Installation = h.updates.installation.Load()
	}
	return v, nil
}

type hubApproval struct {
	Current    string `json:"current"`
	Version    string `json:"version"`
	Image      string `json:"image"`
	Confirm    string `json:"confirm"`
	UID        string `json:"uid,omitempty"`
	Generation int64  `json:"generation,omitempty"`
	BaseImage  string `json:"baseImage,omitempty"`
}

func (h *hub) auditUpdate(ctx context.Context, u identity, req hubApproval, id, action string) error {
	_, err := transact(ctx, h, func(ctx context.Context, tx *sql.Tx) (struct{}, error) {
		now, err := dbNow(ctx, tx)
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, audit(ctx, tx, now, u.Actor, "hub.upgrade."+action, "", "", id, req)
	})
	return err
}

func (h *hub) upgradeHub(r *http.Request, u identity) (any, error) {
	cfg := h.config.Updates
	if !h.canUpgradeHub(u) || (cfg.Mode != "binary" && cfg.Mode != "kubernetes") {
		return nil, problem(403, "management upgrades are not enabled for this account")
	}
	var req hubApproval
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	rel := h.updates.latest()
	if rel == nil || !newer(rel.Version, version) || req.Current != version || req.Version != rel.Version || req.Image != rel.Image {
		return nil, problem(409, "release or running version changed, check for updates again")
	}
	if req.Confirm != "hub" {
		return nil, problem(400, "type hub to confirm this management upgrade")
	}
	id := newID()
	if cfg.Mode == "binary" {
		return h.installBinary(u, req, id, rel)
	}
	ctx := r.Context()
	target, err := h.hubWorkload(ctx)
	if err != nil || !target.matches(req) {
		return nil, problem(409, "wait for a healthy, unchanged hub and review the upgrade again")
	}
	if err = h.auditUpdate(ctx, u, req, id, "requested"); err != nil {
		return nil, err
	}
	if err = h.patchHub(ctx, target, req, id); err != nil {
		_ = h.auditUpdate(ctx, u, req, id, "unconfirmed")
		return nil, problem(409, "could not confirm the hub patch, refresh its rollout status before retrying")
	}
	if err = h.auditUpdate(ctx, u, req, id, "submitted"); err != nil {
		return nil, problem(503, "hub patch submitted, verify rollout status and the audit log")
	}
	return map[string]string{"state": "submitted", "release": id}, nil
}

// A standalone hub must explicitly opt in. Leave process replacement to the
// local supervisor. An HA Helm installation always uses the StatefulSet path.
func (h *hub) installBinary(u identity, req hubApproval, id string, rel *signedRelease) (any, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, problem(409, "cannot locate the running binary")
	}
	path, err := filepath.EvalSymlinks(self)
	if err != nil || path == "/usr/bin/gantry" {
		return nil, problem(409, "use the system package manager for this installation")
	}
	s := &h.updates
	old := s.installation.Load()
	pending := &binaryInstallation{Version: rel.Version, State: "downloading"}
	if (old != nil && old.State != "failed") || !s.installation.CompareAndSwap(old, pending) {
		return nil, problem(409, "a binary update is already pending")
	}
	if err = h.auditUpdate(s.lifetime, u, req, id, "requested"); err != nil {
		s.installation.Store(old)
		return nil, err
	}
	go func() {
		installed, err := s.client.replace(s.lifetime, rel, path)
		state := "restart"
		if err != nil {
			state = "failed"
		} else if installed != path {
			state = "rename"
		}
		s.installation.Store(&binaryInstallation{Version: rel.Version, State: state})
		_ = h.auditUpdate(s.lifetime, u, req, id, state)
	}()
	return pending, nil
}
