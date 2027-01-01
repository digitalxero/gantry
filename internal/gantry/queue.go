package gantry

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"time"
)

const leaseDuration = 30 * time.Second
const holdDuration = 20 * time.Second

type ticket struct {
	Seq   int64  `json:"seq"`
	Lease string `json:"lease"`
}

type work struct {
	ticket
	BatchSamples bool             `json:"batchSamples,omitempty"`
	Rollout      *rolloutPolicy   `json:"rollout,omitempty"`
	Stable       *slotIdentity    `json:"stable,omitempty"`
	Progress     *rolloutProgress `json:"progress,omitempty"`
	Cluster      string           `json:"cluster"`
	Kind         string           `json:"kind"`
	Release      string           `json:"release"`
	Application  string           `json:"application,omitempty"`
	Revision     string           `json:"revision"`
	Install      *installation    `json:"install,omitempty"`
	Push         bool             `json:"push,omitempty"`
	Previous     string           `json:"previous,omitempty"`
	Upgrade      *rehearsal       `json:"upgrade,omitempty"`
}

// The hub and controller must agree on how long a single reporting
// attempt may run, including any wait for a free render worker.
func (w work) attemptBudget() time.Duration {
	if w.Rollout != nil {
		return 25 * time.Minute
	}
	return 15 * time.Minute
}

type result struct {
	retry        bool
	Success      bool         `json:"success"`
	Code         string       `json:"code"`
	ManifestHash string       `json:"manifestHash,omitempty"`
	InputHash    string       `json:"inputHash,omitempty"`
	Objects      []string     `json:"objects,omitempty"`
	Report       *report      `json:"report,omitempty"`
	Timing       *stageTiming `json:"timing,omitempty"`
}
type acknowledgement struct {
	ticket
	Result result `json:"result"`
}

type heartbeat struct {
	ReleaseBinary string                `json:"releaseBinary,omitempty"`
	Register      bool                  `json:"register,omitempty"`
	Version       string                `json:"version"`
	Candidates    map[string]*candidate `json:"candidates"`
}

func marshalWork(item work) ([]byte, error) {
	data, err := json.Marshal(item)
	if len(data) > 512<<10 {
		return nil, problem(400, "work item exceeds 512 KiB")
	}
	return data, err
}

func enqueue(ctx context.Context, tx *sql.Tx, now int64, id string, generation, reviewed int64, item work) error {
	item.Cluster = id
	delta := int64(0)
	if item.Kind == "upgrade" {
		delta = 1
	}
	condition, expected := "generation=$3 AND queued=completed", generation
	if item.Kind == "deploy" {
		// The configuration epoch protects selection. schedule checks the
		// reviewed service independently of other deployments.
		condition = "generation=$3"
		if item.Push {
			condition, expected = "queued=$3", item.Seq-1
		}
	}
	err := one(ctx, tx, `UPDATE gantry_clusters SET queued=queued+1,generation=generation+$1
		WHERE id=$2 AND `+condition, delta, id, expected)
	if err != nil {
		return err
	}
	var seq int64
	if err = tx.QueryRowContext(ctx, "SELECT queued FROM gantry_clusters WHERE id=$1", id).Scan(&seq); err != nil {
		return err
	}
	item.Seq = seq
	if err = schedule(ctx, tx, item, reviewed); err != nil {
		return err
	}
	if item.Kind == "deploy" {
		if err := one(ctx, tx, `INSERT INTO gantry_delivery(release_id,cluster_id,seq,first_claim,updated,progress)
			VALUES($1,$2,$3,0,$4,'null')`, item.Release, id, seq, now); err != nil {
			return err
		}
	}
	data, err := marshalWork(item)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO gantry_jobs(cluster_id,seq,release_id,kind,app,revision,payload,status,attempts,lease,expires,result_body,created,finished)
		VALUES($1,$2,$3,$4,$5,$6,$7,'queued',0,'',0,'null',$8,0)`, id, seq, item.Release, item.Kind, item.Application, item.Revision, string(data), now)
	return err
}

func (h *hub) next(r *http.Request, id string) (any, error) {
	var info heartbeat
	if err := decode(r, &info); err != nil {
		return nil, err
	}
	if !releaseVersion.MatchString(info.Version) || len(info.Version) > 128 || len(info.Candidates) > 32 {
		return nil, problem(400, "invalid controller version or candidate count")
	}
	for v, c := range info.Candidates {
		if len(v) > 128 || !releaseVersion.MatchString(v) || c == nil || c.GitLab || !checksum.MatchString(c.SHA256) || len(c.Image) > 512 || !imageRef.MatchString(c.Image) {
			return nil, problem(400, "invalid candidate")
		}
	}
	if info.Candidates == nil {
		info.Candidates = map[string]*candidate{}
	}
	if info.ReleaseBinary != "" {
		if !controllerPlatform(info.ReleaseBinary) || len(info.Candidates) != 0 {
			return nil, problem(400, "invalid release platform")
		}
		if rel := h.updates.latest(); rel != nil && newer(rel.Version, info.Version) {
			if hash := rel.Binaries[info.ReleaseBinary]; hash != "" {
				info.Candidates[rel.Version] = &candidate{Image: rel.Image, SHA256: hash, GitLab: true}
			}
		}
	}
	candidates, err := json.Marshal(info.Candidates)
	if err != nil {
		return nil, err
	}
	// Register and inspect service heads in one transaction. Capture the bell
	// before the query so a simultaneous enqueue cannot be missed.
	first := true
	deadline := time.NewTimer(holdDuration)
	defer deadline.Stop()
	for {
		bell := h.wakes[id].wait()
		offer, err := controllerTransaction(h, r, id, func(ctx context.Context, tx *sql.Tx) (claimResult, error) {
			now, err := dbNow(ctx, tx)
			if err != nil {
				return claimResult{}, err
			}
			if first {
				if err = one(ctx, tx, "UPDATE gantry_agents SET agent_version=$1,candidates=$2,seen_at=$3 WHERE id=$4", info.Version, string(candidates), now, id); err != nil || info.Register {
					return claimResult{}, err
				}
			}
			return h.claim(ctx, tx, id, now)
		})
		if err != nil || info.Register {
			return nil, err
		}
		first = false
		if offer.job != nil {
			// Transport capabilities belong to this offer, never the durable job.
			offer.job.BatchSamples = offer.job.Rollout != nil
			return offer.job, nil
		}
		var expiry <-chan time.Time
		if offer.retryAfter > 0 && offer.retryAfter <= holdDuration {
			expiry = time.After(offer.retryAfter)
		}
		select {
		case <-r.Context().Done():
			return nil, r.Context().Err()
		case <-h.stopping:
			// Nothing was leased. Release the receiver now so it reconnects
			// to another replica instead of holding the drain period open.
			return nil, nil
		case <-deadline.C:
			return nil, nil
		case <-expiry:
		case <-bell:
		}
	}
}

type claimResult struct {
	job        *work
	retryAfter time.Duration
}

func (h *hub) claim(ctx context.Context, tx *sql.Tx, id string, now int64) (claimResult, error) {
	var seq, expires, attempts int64
	var data, oldLease string
	query := selectHead
	if h.db.Backend() == "postgres" {
		query = selectPostgresHead
	}
	err := tx.QueryRowContext(ctx, query, id, now).Scan(&seq, &data, &expires, &oldLease, &attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return claimResult{}, nil
	}
	if err != nil {
		return claimResult{}, err
	}
	if expires > now {
		return claimResult{retryAfter: time.Duration(expires-now) * time.Millisecond}, nil
	}
	var item work
	if err = json.Unmarshal([]byte(data), &item); err != nil {
		return claimResult{}, err
	}
	if item.Rollout != nil && attempts > 0 {
		item.Progress, err = readProgress(ctx, tx, item)
		if err != nil {
			return claimResult{}, err
		}
	}
	if attempts >= 5 && item.Progress == nil {
		_, err = h.finish(ctx, tx, now, id, item, oldLease, result{Code: "lease_exhausted"}, "", true)
		return claimResult{retryAfter: time.Millisecond}, err
	}
	item.Lease = newID()
	res, err := tx.ExecContext(ctx, `UPDATE gantry_jobs SET lease=$1,expires=$2,attempts=attempts+1,status='running'
		WHERE cluster_id=$3 AND seq=$4 AND lease=$5 AND expires<=$6 AND status IN ('queued','running')`,
		item.Lease, now+leaseDuration.Milliseconds(), id, seq, oldLease, now)
	if err != nil {
		return claimResult{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return claimResult{}, err
	}
	if n != 1 {
		// A competing replica won this offer. Look for a different
		// service immediately, even if there is no new wakeup.
		return claimResult{retryAfter: time.Millisecond}, nil
	}
	if item.Kind == "deploy" {
		if attempts == 0 {
			// Older queued releases may predate the delivery ledger.
			if _, err := tx.ExecContext(ctx, `UPDATE gantry_delivery SET first_claim=$1,updated=$1
				WHERE release_id=$2 AND cluster_id=$3 AND seq=$4`, now, item.Release, id, seq); err != nil {
				return claimResult{}, err
			}
		}
		prev, err := installed(ctx, tx, id, item.Application)
		if err != nil {
			return claimResult{}, err
		}
		pending, _, err := pendingObjects(ctx, tx, id, item.Application)
		if err != nil {
			return claimResult{}, err
		}
		item.Stable = prev.Active
		if p := item.Progress; p != nil {
			before := p.Phase
			p.resume(now, attempts, item.Rollout)
			if err = saveProgress(ctx, tx, now, item, before, p); err != nil {
				return claimResult{}, err
			}
		}
		ids := append(prev.Objects, pending...)
		slices.Sort(ids)
		item.Install.Objects = slices.Compact(ids)
		if item.Push {
			item.Previous = prev.Revision
		}
	}
	return claimResult{job: &item}, audit(ctx, tx, now, "cluster:"+id, item.Kind+".claimed", id, item.Application, item.Release, map[string]any{"attempt": attempts + 1})
}

func (h *hub) renew(r *http.Request, id string) (any, error) {
	var req leaseRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	if req.Tickets != nil {
		return h.renewMany(r, id, req)
	}
	if req.Lease == "" || req.Seq <= 0 {
		return nil, problem(400, "invalid lease")
	}
	return controllerTransaction(h, r, id, func(ctx context.Context, tx *sql.Tx) (bool, error) {
		now, err := dbNow(ctx, tx)
		if err != nil {
			return false, err
		}
		return true, extendLease(ctx, tx, now, id, req.ticket)
	})
}

func extendLease(ctx context.Context, tx *sql.Tx, now int64, id string, req ticket) error {
	if err := one(ctx, tx, renewLeaseSQL, now+leaseDuration.Milliseconds(), id, req.Seq, req.Lease, now); err != nil {
		return err
	}
	return markSeen(ctx, tx, now, id)
}

var safeCode = regexp.MustCompile(`^[a-z_]{2,64}$`)

func (h *hub) ack(r *http.Request, id string) (any, error) {
	var req acknowledgement
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	if req.Lease == "" || req.Seq <= 0 || !safeCode.MatchString(req.Result.Code) {
		return nil, problem(400, "invalid receipt")
	}
	// The live lease is destroyed on completion. Keep only a one-way
	// fingerprint of the complete receipt for exact, opt-in retries.
	var fingerprint string
	if r.Header.Get("X-Gantry-Ack-Replay") == "allow" {
		data, err := json.Marshal(req)
		if err != nil {
			return nil, err
		}
		fingerprint = digest(data)
	}
	ok, err := controllerTransaction(h, r, id, func(ctx context.Context, tx *sql.Tx) (bool, error) {
		var raw string
		now, err := dbNow(ctx, tx)
		if err != nil {
			return false, err
		}
		err = tx.QueryRowContext(ctx, `SELECT payload FROM gantry_jobs WHERE cluster_id=$1 AND seq=$2
			AND lease=$3 AND expires>$4 AND status='running'`, id, req.Seq, req.Lease, now).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) && fingerprint != "" {
			var recorded string
			err = tx.QueryRowContext(ctx, `SELECT lease FROM gantry_jobs WHERE cluster_id=$1 AND seq=$2 AND status IN ('succeeded','failed')`, id, req.Seq).Scan(&recorded)
			if err == nil {
				if fingerprint == recorded {
					return false, nil
				}
				return false, problem(409, "different receipt already recorded")
			}
		}
		if errors.Is(err, sql.ErrNoRows) {
			return false, problem(409, "lease lost or already acknowledged")
		}
		if err != nil {
			return false, err
		}
		var item work
		if err = json.Unmarshal([]byte(raw), &item); err != nil {
			return false, err
		}
		res := req.Result
		if res.Timing != nil && !res.Timing.validFor(item) {
			return false, problem(400, "invalid delivery timing")
		}
		if item.Rollout != nil {
			if err = verifyPromotion(ctx, tx, item, res); err != nil {
				return false, err
			}
		}
		switch {
		case !res.Success:
			res = result{Code: res.Code, Timing: res.Timing}
		case item.Kind == "deploy":
			if !checksum.MatchString(res.ManifestHash) || !checksum.MatchString(res.InputHash) || !validObjects(res.Objects) || res.Report != nil {
				return false, problem(400, "invalid manifest receipt")
			}
		case item.Kind == "preview" || item.Kind == "upgrade":
			if !res.Report.validFor(item.Upgrade) {
				return false, problem(400, "invalid comparison receipt")
			}
			if item.Kind == "upgrade" && (!res.Report.safe() || res.Report.proof() != item.Upgrade.Proof) {
				return false, problem(409, "approved comparison changed")
			}
		}
		return h.finish(ctx, tx, now, id, item, req.Lease, res, fingerprint, false)
	})
	if err == nil && ok {
		h.bus.publish(id)
	}
	return err == nil, err
}

func (h *hub) finish(ctx context.Context, tx *sql.Tx, now int64, id string, item work, lease string, res result, fingerprint string, abandoned bool) (bool, error) {
	status := "failed"
	if res.Success {
		status = "succeeded"
	}
	raw, err := json.Marshal(res)
	if err != nil {
		return false, err
	}
	if len(raw) > 512<<10 {
		return false, problem(400, "receipt exceeds 512 KiB")
	}
	condition := "expires>$8"
	if abandoned {
		condition = "expires<=$8"
	}
	err = one(ctx, tx, `UPDATE gantry_jobs SET status=$1,result_body=$2,finished=$3,lease=$4,expires=0
		WHERE cluster_id=$5 AND seq=$6 AND lease=$7 AND status='running' AND `+condition, status, string(raw), now, fingerprint, id, item.Seq, lease, now)
	if err != nil {
		return false, err
	}
	delta := int64(0)
	if item.Kind == "upgrade" {
		delta = 1
	}
	// completed is a count, never a cursor. A later independent service
	// may finish first. The conditional job update above counts each once.
	if err = one(ctx, tx, "UPDATE gantry_clusters SET completed=completed+1,generation=generation+$1 WHERE id=$2 AND completed<queued", delta, id); err != nil {
		return false, err
	}
	// Wake receivers only when a successor or a maintenance barrier
	// has become eligible. Other services already have their own wakes.
	wake, err := advanceService(ctx, tx, item)
	if err != nil {
		return false, err
	}
	if res.Success && item.Kind == "deploy" {
		if err = confirmApply(ctx, tx, id, item, res.Objects); err != nil {
			return false, err
		}
		item.Install.ManifestHash, item.Install.InputHash, item.Install.Objects = res.ManifestHash, res.InputHash, res.Objects
		if err = saveInstalled(ctx, tx, id, *item.Install); err != nil {
			return false, err
		}
	}
	if res.Success && item.Kind == "upgrade" {
		for _, app := range item.Upgrade.Apps {
			app.ManifestHash = res.Report.Hashes[app.Application]
			if err = saveInstalled(ctx, tx, id, app); err != nil {
				return false, err
			}
		}
	}
	return wake, audit(ctx, tx, now, "cluster:"+id, item.Kind+"."+status, id, item.Application, item.Release, map[string]any{"code": res.Code, "revision": item.Revision})
}

func saveInstalled(ctx context.Context, tx *sql.Tx, id string, app installation) error {
	data, err := json.Marshal(app)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM gantry_installed WHERE cluster_id=$1 AND app=$2", id, app.Application); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO gantry_installed(cluster_id,app,manifest) VALUES($1,$2,$3)", id, app.Application, string(data))
	return err
}
