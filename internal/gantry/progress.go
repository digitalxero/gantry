package gantry

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"net/http"
)

// Fixed slots pin one generation. Autoscaling changes the generation, so
// pin the target UID and every non-replica field of the workload instead.
type slotIdentity struct {
	ScaleUID     string `json:"scaleUID,omitempty"`
	WorkloadHash string `json:"workloadHash,omitempty"`
	Slot         string `json:"slot"`
	Release      string `json:"release"`
	UID          string `json:"uid"`
	Generation   int64  `json:"generation"`
	ServiceHash  string `json:"serviceHash"`
}

func nextSlot(stable *slotIdentity) string {
	if stable != nil && stable.Slot == "blue" {
		return "green"
	}
	return "blue"
}

type progressRequest struct {
	Scale        *scaleReading `json:"scale,omitempty"`
	ScaleUID     string        `json:"scaleUID,omitempty"`
	WorkloadHash string        `json:"workloadHash,omitempty"`
	StableHash   string        `json:"stableHash,omitempty"`
	SelectorHash string        `json:"selectorHash,omitempty"`
	ticket
	Action       string        `json:"action"`
	UID          string        `json:"uid,omitempty"`
	Generation   int64         `json:"generation,omitempty"`
	ServiceHash  string        `json:"serviceHash,omitempty"`
	ManifestHash string        `json:"manifestHash,omitempty"`
	InputHash    string        `json:"inputHash,omitempty"`
	Observations []observation `json:"observations,omitempty"`
	Reason       string        `json:"reason,omitempty"`
}

type checkResult struct {
	observation
	Name      string `json:"name"`
	Operator  string `json:"operator"`
	Threshold string `json:"threshold"`
	State     string `json:"state"`
	Unit      string `json:"unit,omitempty"`
}

type analysisWindow struct {
	Scale    *scaleReading `json:"scale,omitempty"`
	Started  int64         `json:"started"`
	Rounds   int           `json:"rounds"`
	Passes   int           `json:"passes"`
	Failures int           `json:"failures"`
	Checks   []checkResult `json:"checks"`
}

type rolloutProgress struct {
	Autoscaling      *scalePolicy    `json:"autoscaling,omitempty"`
	SelectorHash     string          `json:"selectorHash"`
	ApprovedAt       int64           `json:"approvedAt,omitempty"`
	Strategy         string          `json:"strategy"`
	Phase            string          `json:"phase"`
	Candidate        slotIdentity    `json:"candidate"`
	Stable           *slotIdentity   `json:"stable,omitempty"`
	ManifestHash     string          `json:"manifestHash"`
	InputHash        string          `json:"inputHash"`
	Updated          int64           `json:"updated"`
	Next             int64           `json:"next,omitempty"`
	Reason           string          `json:"reason,omitempty"`
	Preview          *analysisWindow `json:"preview,omitempty"`
	Live             *analysisWindow `json:"live,omitempty"`
	RequiredPasses   int             `json:"requiredPasses"`
	RequiredFailures int             `json:"requiredFailures"`
}

func (w *analysisWindow) evaluate(now int64, policy *rolloutPolicy, previous *analysisWindow, values []observation) {
	passed, violated := true, false
	var checks []checkResult
	for i, trigger := range policy.Triggers {
		value := values[i]
		m := trigger.Metadata
		c := checkResult{observation: value, Name: trigger.Name, Operator: m.Operator, Threshold: m.Threshold, State: "passed", Unit: m.Unit}
		// A cached preview result cannot validate full traffic. Preserve the
		// last timestamp even if an intervening query returned no data.
		var last int64
		if previous != nil && i < len(previous.Checks) {
			last = previous.Checks[i].At
		}
		if i < len(w.Checks) {
			last = max(last, w.Checks[i].At)
		}
		switch {
		case value.Value == nil || math.IsNaN(*value.Value) || math.IsInf(*value.Value, 0) || m.Unit == "ratio" && (*value.Value < 0 || *value.Value > 1):
			c.State = "unavailable"
		case value.At < now-30000 || value.At > now+5000 || value.At < w.Started-5000 || value.At <= last:
			c.State = "stale"
		case !m.accepts(*value.Value):
			c.State = "failed"
			violated = true
		}
		if c.State == "stale" || c.State == "unavailable" {
			c.Value = nil
			c.At = last
		}
		passed = passed && c.State == "passed"
		checks = append(checks, c)
	}
	w.Checks = checks
	w.Rounds++
	if passed {
		w.Passes++
	} else {
		w.Passes = 0
	}
	if violated {
		w.Failures++
	} else {
		w.Failures = 0
	}
}

// Renewing a lease or confirming a checkpoint is not a new observation.
func (w *analysisWindow) fresh(now int64) bool {
	if w == nil || len(w.Checks) == 0 {
		return false
	}
	for _, check := range w.Checks {
		if check.State != "passed" || now-check.At >= 30000 {
			return false
		}
	}
	return true
}

func (p *rolloutProgress) abort(reason string) {
	p.Phase = "reverting"
	p.Reason = reason
	p.Next = 0
}

// The hub owns phase transitions, the clock, and the threshold decisions.
// Only a complete round of simultaneous passes can advance a window.
func (p *rolloutProgress) transition(now int64, item work, req progressRequest) error {
	policy := item.Rollout
	invalid := problem(409, "rollout checkpoint does not match the current phase")
	if req.Action != "stage" && !sameScalePolicy(policy.Autoscaling, p.Autoscaling) {
		return invalid
	}
	switch req.Action {
	case "stage":
		if p.Phase != "" || !checksum.MatchString(req.ManifestHash) || !checksum.MatchString(req.InputHash) || !checksum.MatchString(req.ServiceHash) || !checksum.MatchString(req.SelectorHash) ||
			item.Stable != nil && item.Stable.ServiceHash != req.ServiceHash {
			return invalid
		}
		if policy.Autoscaling == nil {
			if req.ScaleUID != "" || req.StableHash != "" || item.Stable != nil && item.Stable.ScaleUID != "" {
				return invalid
			}
		} else {
			if req.ScaleUID == "" || len(req.ScaleUID) > 128 || item.Stable != nil && (item.Stable.ScaleUID != req.ScaleUID || !checksum.MatchString(item.Stable.WorkloadHash)) {
				return invalid
			}
		}
		*p = rolloutProgress{Autoscaling: policy.Autoscaling, Phase: "staging", SelectorHash: req.SelectorHash, Strategy: policy.Strategy, Stable: item.Stable,
			Candidate:    slotIdentity{ScaleUID: req.ScaleUID, Slot: nextSlot(item.Stable), Release: item.Release, ServiceHash: req.ServiceHash},
			ManifestHash: req.ManifestHash, InputHash: req.InputHash, RequiredPasses: policy.SuccessThreshold, RequiredFailures: policy.FailureThreshold}
	case "route":
		if p.Phase != "staging" || req.UID == "" || len(req.UID) > 128 || req.Generation <= 0 {
			return invalid
		}
		if policy.Autoscaling != nil && !checksum.MatchString(req.WorkloadHash) || policy.Autoscaling == nil && req.WorkloadHash != "" {
			return invalid
		}
		p.Candidate.UID, p.Candidate.Generation, p.Candidate.WorkloadHash = req.UID, req.Generation, req.WorkloadHash
		p.Phase = "routing_live"
		if p.Stable != nil && p.Strategy == ab {
			p.Phase = "routing_preview"
		}
	case "confirmPreview":
		// Warming to full capacity may take longer than the freshness
		// interval. Recheck the cohort before authorizing the cutover.
		if policy.Autoscaling == nil || p.Phase != "routing_live" || p.Preview == nil || p.Live != nil || !req.Scale.acceptable(p, p.Phase) {
			return invalid
		}
		if !p.Preview.fresh(now) || p.Preview.resized(req.Scale) {
			if now >= p.Preview.Started+policy.Timeout.Milliseconds() {
				p.abort("analysis_timeout")
			} else {
				p.Phase, p.Next = "preview", now
				if !p.Preview.fresh(now) {
					p.Preview.Passes = 0
				}
			}
		}
	case "observe":
		window := &analysisWindow{Started: now, Checks: []checkResult{}}
		switch p.Phase {
		case "routing_preview":
			p.Phase, p.Preview = "preview", window
		case "routing_live":
			p.Phase, p.Live = "live", window
		default:
			return invalid
		}
		p.Next = now + policy.InitialDelay.Milliseconds()
	case "sample":
		window, previous := p.Live, p.Preview
		if p.Phase == "preview" {
			window, previous = p.Preview, nil
		} else if p.Phase != "live" {
			return invalid
		}
		if window == nil || now < p.Next {
			return invalid
		}
		deadline := window.Started + policy.Timeout.Milliseconds()
		if now >= deadline {
			p.abort("analysis_timeout")
			break
		}
		if len(req.Observations) != len(policy.Triggers) || !req.Scale.acceptable(p, p.Phase) ||
			window.Scale != nil && (req.Scale == nil || req.Scale.Generation < window.Scale.Generation || req.Scale.Generation == window.Scale.Generation && req.Scale.Demand != window.Scale.Demand) {
			return invalid
		}
		window.Scale = req.Scale
		window.evaluate(now, policy, previous, req.Observations)
		p.Next = min(deadline, now+policy.Interval.Milliseconds())
		switch {
		case window.Failures >= policy.FailureThreshold:
			p.abort("threshold_failed")
		case window.Passes >= policy.SuccessThreshold:
			if p.Phase == "preview" {
				p.Phase, p.Next = "routing_live", 0
			} else if now-window.Started >= policy.DrainDelay.Milliseconds() {
				p.Phase, p.Next, p.ApprovedAt = "retiring", 0, now
			}
		}
	case "confirm":
		if p.Phase != "retiring" || p.Live == nil || !req.Scale.acceptable(p, p.Phase) {
			return invalid
		}
		if now-p.ApprovedAt > 30000 || policy.Autoscaling != nil && !p.Live.fresh(now) {
			// The old slot is still live, so require another full window if
			// the controller was interrupted after the last good sample.
			p.Phase, p.ApprovedAt = "routing_live", 0
			// A scaled retry is already serving full traffic. Keep that
			// fact until observe starts a fresh live analysis.
			if policy.Autoscaling == nil {
				p.Live = nil
			}
		} else if p.Live.resized(req.Scale) {
			if now >= p.Live.Started+policy.Timeout.Milliseconds() {
				p.abort("analysis_timeout")
			} else {
				p.Phase, p.ApprovedAt, p.Next = "live", 0, now
			}
		}
	case "promote":
		if p.Phase != "retiring" {
			return invalid
		}
		p.Phase = "promoted"
	case "abort":
		if p.Phase == "" || p.Phase == "rolled_back" || p.Phase == "promoted" || p.Phase == "reverting" {
			return invalid
		}
		switch req.Reason {
		case "readiness_failed", "staging_failed", "routing_failed", "candidate_changed", "analysis_timeout", "analysis_unavailable":
			p.abort(req.Reason)
		default:
			return invalid
		}
	case "restore":
		if p.Phase != "reverting" {
			return invalid
		}
		p.Phase = "rolled_back"
	default:
		return invalid
	}
	p.Updated = now
	return nil
}

func readProgress(ctx context.Context, tx *sql.Tx, item work) (*rolloutProgress, error) {
	var raw string
	if err := tx.QueryRowContext(ctx, `SELECT progress FROM gantry_delivery WHERE release_id=$1 AND cluster_id=$2 AND seq=$3`, item.Release, item.Cluster, item.Seq).Scan(&raw); err != nil {
		return nil, err
	}
	var progress *rolloutProgress
	if err := json.Unmarshal([]byte(raw), &progress); err != nil {
		return nil, err
	}
	return progress, nil
}

func (h *hub) progress(r *http.Request, id string) (any, error) {
	var req progressRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	if req.Seq < 1 || req.Lease == "" || len(req.Observations) > 8 {
		return nil, problem(400, "invalid rollout checkpoint")
	}
	return h.checkpoint(r, id, req)
}

// Each checkpoint has its own authorization, lease fence, policy and
// transaction, including those carried together on a single connection.
func (h *hub) checkpoint(r *http.Request, id string, req progressRequest) (*rolloutProgress, error) {
	return controllerTransaction(h, r, id, func(ctx context.Context, tx *sql.Tx) (*rolloutProgress, error) {
		now, err := dbNow(ctx, tx)
		if err != nil {
			return nil, err
		}
		// Serialize transitions on the service's own lease. Only the explicit
		// heartbeat, receive and prepare paths need the shared agent row.
		// Read mutable progress in a later statement after acquiring the lease.
		var payload string
		expires := now + leaseDuration.Milliseconds()
		if h.db.Backend() == "postgres" {
			err = tx.QueryRowContext(ctx, renewLeaseSQL+` AND kind='deploy' RETURNING payload`, expires, id, req.Seq, req.Lease, now).Scan(&payload)
		} else {
			if err = one(ctx, tx, renewLeaseSQL, expires, id, req.Seq, req.Lease, now); err != nil {
				return nil, err
			}
			err = tx.QueryRowContext(ctx, `SELECT payload FROM gantry_jobs WHERE cluster_id=$1 AND seq=$2 AND kind='deploy'`, id, req.Seq).Scan(&payload)
		}
		if errors.Is(err, sql.ErrNoRows) {
			return nil, problem(409, "expected a deployment with a current lease")
		}
		if err != nil {
			return nil, err
		}
		var item work
		if err = json.Unmarshal([]byte(payload), &item); err != nil {
			return nil, err
		}
		if item.Rollout == nil {
			return nil, problem(409, "no rollout policy")
		}
		p, err := readProgress(ctx, tx, item)
		if err != nil {
			return nil, err
		}
		if p == nil {
			_, seq, err := pendingObjects(ctx, tx, id, item.Application)
			if err != nil {
				return nil, err
			}
			if seq != item.Seq {
				return nil, problem(409, "prepare the rollout first")
			}
			prev, err := installed(ctx, tx, id, item.Application)
			if err != nil {
				return nil, err
			}
			item.Stable = prev.Active
			if req.Action == "stage" && item.Rollout.Autoscaling != nil && prev.Active != nil && prev.Active.ScaleUID == "" {
				// The controller verified the exact installed UID and generation
				// before adopting a fixed slot. Keep the pin even on rollback.
				if !checksum.MatchString(req.StableHash) || req.ScaleUID == "" {
					return nil, problem(409, "verify the installed workload before enabling autoscaling")
				}
				prev.Active.ScaleUID, prev.Active.WorkloadHash = req.ScaleUID, req.StableHash
				if err = saveInstalled(ctx, tx, id, prev); err != nil {
					return nil, err
				}
			}
			p = &rolloutProgress{}
		}
		before := p.Phase
		if err = p.transition(now, item, req); err != nil {
			return nil, err
		}
		return p, saveProgress(ctx, tx, now, item, before, p)
	})
}

func saveProgress(ctx context.Context, tx *sql.Tx, now int64, item work, before string, p *rolloutProgress) error {
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if err = one(ctx, tx, `UPDATE gantry_delivery SET updated=$1,progress=$2 WHERE release_id=$3 AND cluster_id=$4 AND seq=$5`, now, string(data), item.Release, item.Cluster, item.Seq); err != nil {
		return err
	}
	if before != p.Phase {
		err = audit(ctx, tx, now, "cluster:"+item.Cluster, "rollout."+p.Phase, item.Cluster, item.Application, item.Release, map[string]any{"slot": p.Candidate.Slot, "reason": p.Reason})
	}
	return err
}

// Recovery cannot abandon a candidate that may still be receiving traffic.
// Preserve the original window deadline and never combine passes from two
// lease holders. In the retirement phase, first inspect the actual old slot.
func (p *rolloutProgress) resume(now, attempts int64, policy *rolloutPolicy) {
	var window *analysisWindow
	switch p.Phase {
	case "retiring", "promoted", "reverting", "rolled_back":
		return
	case "routing_live":
		// A failed handoff may have moved either Service already. Never
		// initiate a new cutover based on an expired preview decision.
		if p.Preview != nil && p.Live == nil && !p.Preview.fresh(now) {
			p.abort("analysis_timeout")
		}
	case "live":
		window = p.Live
	case "preview":
		window = p.Preview
	}
	p.Updated = now
	if attempts >= 5 {
		p.abort("lease_exhausted")
	} else if window != nil {
		window.Passes, window.Failures = 0, 0
		if now >= window.Started+policy.Timeout.Milliseconds() {
			p.abort("analysis_timeout")
		}
	}
}

func verifyPromotion(ctx context.Context, tx *sql.Tx, item work, res result) error {
	p, err := readProgress(ctx, tx, item)
	if err != nil {
		return err
	}
	if !res.Success {
		if p == nil {
			return nil
		}
		if p.Phase != "rolled_back" {
			return problem(409, "resume or restore the interrupted rollout")
		}
		if p.Stable == nil {
			return nil
		}
		previous, err := installed(ctx, tx, item.Cluster, item.Application)
		if err != nil {
			return err
		}
		if previous.Active == nil || *previous.Active != *p.Stable {
			return problem(409, "previous slot has changed")
		}
		// Both routes and the dormant candidate have been verified. Clear
		// only a prepared set exactly equal to the last successful layout.
		return confirmApply(ctx, tx, item.Cluster, item, previous.Objects)
	}
	if p == nil || p.Phase != "promoted" || p.Candidate.Release != item.Release || p.ManifestHash != res.ManifestHash || p.InputHash != res.InputHash {
		return problem(409, "promotion has not been validated")
	}
	item.Install.Active = &p.Candidate
	return nil
}
