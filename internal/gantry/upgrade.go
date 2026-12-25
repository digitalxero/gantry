package gantry

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
)

type rehearsal struct {
	Config     string         `json:"config"`
	Generation int64          `json:"generation"`
	Current    string         `json:"current"`
	Target     string         `json:"target"`
	Image      string         `json:"image"`
	BinaryHash string         `json:"binaryHash"`
	Apps       []installation `json:"apps"`
	Proof      string         `json:"proof,omitempty"`
	Approved   *report        `json:"approved,omitempty"`
}

type change struct {
	App    string `json:"app"`
	Object string `json:"object"`
	Field  string `json:"field"`
	Kind   string `json:"kind"`
}
type report struct {
	Config               string            `json:"config"`
	Generation           int64             `json:"generation"`
	PreviewOnly          bool              `json:"previewOnly"`
	BaseImage            string            `json:"baseImage,omitempty"`
	DeploymentUID        string            `json:"deploymentUID,omitempty"`
	DeploymentGeneration int64             `json:"deploymentGeneration,omitempty"`
	Changes              []change          `json:"changes"`
	Hashes               map[string]string `json:"hashes"`
	Current              string            `json:"current"`
	Target               string            `json:"target"`
	BinaryHash           string            `json:"binaryHash"`
	Image                string            `json:"image"`
}

func (r *report) proof() string {
	b, _ := json.Marshal(r)
	return digest(b)
}

func (r *report) validFor(req *rehearsal) bool {
	if r == nil || req == nil || r.Config != req.Config || r.Generation != req.Generation || r.Current != req.Current || r.Target != req.Target || r.Image != req.Image ||
		r.BinaryHash != req.BinaryHash || len(r.Hashes) != len(req.Apps) || r.Changes == nil {
		return false
	}
	if !r.PreviewOnly && (!imageRef.MatchString(r.BaseImage) || r.DeploymentUID == "" || r.DeploymentGeneration < 1 || r.BaseImage == r.Image) {
		return false
	}
	for _, x := range req.Apps {
		if !checksum.MatchString(r.Hashes[x.Application]) {
			return false
		}
		if r.Hashes[x.Application] != x.ManifestHash && !slices.ContainsFunc(r.Changes, func(d change) bool { return d.App == x.Application }) {
			return false
		}
	}
	return true
}

// A changed render is reviewable but cannot be rolled out by this API. Pin
// the application inputs and produce a clean comparison before an upgrade.
func (r *report) safe() bool { return r != nil && r.Changes != nil && len(r.Changes) == 0 }

func (h *hub) preview(r *http.Request, u identity) (any, error) {
	var req struct {
		Candidate string `json:"candidate"`
	}
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	if !releaseVersion.MatchString(req.Candidate) {
		return nil, problem(400, "select a candidate version")
	}
	return h.reviewController(r, u, req.Candidate, 0)
}

func (h *hub) upgrade(r *http.Request, u identity) (any, error) {
	var req struct {
		Preview        int64  `json:"preview"`
		ConfirmCluster string `json:"confirmCluster"`
	}
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	if req.Preview <= 0 || req.ConfirmCluster != r.PathValue("id") {
		return nil, problem(400, "provide the reviewed preview and confirm this cluster by name")
	}
	return h.reviewController(r, u, "", req.Preview)
}

func (h *hub) reviewController(r *http.Request, u identity, version string, previewID int64) (any, error) {
	id := r.PathValue("id")
	kind := "preview"
	if previewID > 0 {
		kind = "upgrade"
	}
	if !h.allows(u, "view", id, "") || !h.allows(u, kind, id, "") {
		return nil, problem(403, "controller operation denied")
	}
	res, err := transact(r.Context(), h, func(ctx context.Context, tx *sql.Tx) (receipt, error) {
		if err := h.advance(ctx, tx); err != nil {
			return receipt{}, err
		}
		all, err := h.inventory(ctx, tx, inventoryScope{cluster: id})
		if err != nil {
			return receipt{}, err
		}
		c := all[id]
		now, err := dbNow(ctx, tx)
		if err != nil {
			return receipt{}, err
		}
		if c.Queued != c.Completed || c.SeenAt < now-90000 || c.Version == "" {
			return receipt{}, problem(409, "wait for an online controller with an empty queue")
		}
		if !h.fullScope(u, kind, c) {
			return receipt{}, problem(403, "controller operation requires access to every managed application")
		}
		if len(c.Incomplete) != 0 {
			return receipt{}, problem(409, "redeploy incomplete applications before reviewing the controller")
		}
		var check *rehearsal
		if kind == "preview" {
			release := c.Candidates[version]
			if release == nil || version == c.Version {
				return receipt{}, problem(409, "candidate unavailable on this cluster")
			}
			check = &rehearsal{Config: h.config.hash, Generation: c.Generation, Current: c.Version, Target: version, Image: release.Image, BinaryHash: release.SHA256}
			for _, name := range sortedKeys(c.Installed) {
				check.Apps = append(check.Apps, c.Installed[name])
			}
		} else {
			if previewID != c.Completed {
				return receipt{}, problem(409, "run a new preview after other work")
			}
			var raw, receiptBody string
			err = tx.QueryRowContext(ctx, `SELECT payload,result_body FROM gantry_jobs WHERE cluster_id=$1 AND seq=$2
				AND kind='preview' AND status='succeeded' AND finished>$3`, id, previewID, now-600000).Scan(&raw, &receiptBody)
			if errors.Is(err, sql.ErrNoRows) {
				return receipt{}, problem(409, "preview unavailable or older than ten minutes")
			}
			if err != nil {
				return receipt{}, err
			}
			var prior work
			var ack result
			if err = json.Unmarshal([]byte(raw), &prior); err != nil {
				return receipt{}, err
			}
			if err = json.Unmarshal([]byte(receiptBody), &ack); err != nil {
				return receipt{}, err
			}
			check = prior.Upgrade
			if !ack.Report.validFor(check) || !ack.Report.safe() || ack.Report.PreviewOnly {
				return receipt{}, problem(409, "render changes must be resolved first")
			}
			release := c.Candidates[check.Target]
			if c.Generation != check.Generation || c.Version != check.Current || check.Config != h.config.hash ||
				release == nil || release.SHA256 != check.BinaryHash || release.Image != check.Image {
				return receipt{}, problem(409, "cluster or candidate changed, preview again")
			}
			check.Proof = ack.Report.proof()
			check.Approved = ack.Report
		}
		job := work{Kind: kind, Revision: check.Target, Release: newID(), Upgrade: check}
		if err = enqueue(ctx, tx, now, id, c.Generation, 0, job); err != nil {
			return receipt{}, err
		}
		details := map[string]any{"from": check.Current, "to": check.Target, "image": check.Image, "apps": len(check.Apps), "preview": previewID}
		return receipt{Release: job.Release, Clusters: []string{id}}, audit(ctx, tx, now, u.Actor, kind+".queued", id, "", job.Release, details)
	})
	return h.afterCommit(res, err)
}
