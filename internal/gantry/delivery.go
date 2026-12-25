package gantry

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"
)

// Controller-local elapsed times. No controller clock is subtracted from a
// hub clock, and an absent timing record is distinct from a zero cost stage.
type stageTiming struct {
	RenderWaitMs      int64 `json:"renderWaitMs,omitempty"`
	SourceMs          int64 `json:"sourceMs"`
	RenderMs          int64 `json:"renderMs"`
	PreflightMs       int64 `json:"preflightMs"`
	ApplyMs           int64 `json:"applyMs"`
	ReadyMs           int64 `json:"readyMs"`
	AnalysisMs        int64 `json:"analysisMs,omitempty"`
	ObservationWaitMs int64 `json:"observationWaitMs,omitempty"`
}

func (s stageTiming) validFor(item work) bool {
	if item.Kind != "deploy" || s.ObservationWaitMs < 0 || s.ObservationWaitMs > s.AnalysisMs {
		return false
	}
	// Observation wait is part of analysis. All other stages are disjoint.
	left := item.attemptBudget().Milliseconds()
	for _, ms := range []int64{s.RenderWaitMs, s.SourceMs, s.RenderMs, s.PreflightMs, s.ApplyMs, s.ReadyMs, s.AnalysisMs} {
		if ms < 0 || ms > left {
			return false
		}
		left -= ms
	}
	return true
}

func lap(start *time.Time) int64 {
	now := time.Now()
	duration := now.Sub(*start)
	*start = now
	return duration.Milliseconds()
}

type deliveryTarget struct {
	Cluster    string          `json:"cluster"`
	Status     string          `json:"status"`
	Attempts   int64           `json:"attempts"`
	FirstClaim int64           `json:"firstClaim"`
	Finished   int64           `json:"finished"`
	Code       string          `json:"code,omitempty"`
	Timing     *stageTiming    `json:"timing,omitempty"`
	Updated    int64           `json:"updated"`
	Progress   json.RawMessage `json:"progress"`
}

type milestones struct {
	First *int64 `json:"first"`
	P50   *int64 `json:"p50"`
	P95   *int64 `json:"p95"`
	P99   *int64 `json:"p99"`
	All   *int64 `json:"all"`
}

// Nearest rank over the entire frozen target set. A failed or missing
// destination has no successful latency. Never remove it from the denominator.
func reached(times []int64, total int) milestones {
	slices.Sort(times)
	at := func(rank int) *int64 {
		if rank < 1 || rank > len(times) {
			return nil
		}
		return &times[rank-1]
	}
	return milestones{at(1), at((total*50 + 99) / 100), at((total*95 + 99) / 100), at((total*99 + 99) / 100), at(total)}
}

type deliveryView struct {
	Release     string           `json:"release"`
	Application string           `json:"application"`
	Revision    string           `json:"revision"`
	Created     int64            `json:"created"`
	ElapsedMs   int64            `json:"elapsedMs"`
	Total       int              `json:"total"`
	Queued      int              `json:"queued"`
	Running     int              `json:"running"`
	Succeeded   int              `json:"succeeded"`
	Failed      int              `json:"failed"`
	Retried     int              `json:"retried"`
	Slowest     string           `json:"slowest,omitempty"`
	ClaimMs     milestones       `json:"claimMs"`
	ValidatedMs milestones       `json:"validatedMs"`
	Targets     []deliveryTarget `json:"targets,omitempty"`
}

func (h *hub) delivery(r *http.Request, who identity) (any, error) {
	id := r.PathValue("id")
	missing := problem(404, "release unavailable")
	if len(id) > 64 {
		return nil, missing
	}
	return readSnapshot(r.Context(), h, func(ctx context.Context, tx *sql.Tx) (*deliveryView, error) {
		now, err := dbNow(ctx, tx)
		if err != nil {
			return nil, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT d.cluster_id,d.first_claim,d.updated,d.progress,j.app,j.revision,j.created,j.status,j.attempts,j.finished,j.result_body
			FROM gantry_delivery d LEFT JOIN gantry_jobs j ON j.cluster_id=d.cluster_id AND j.seq=d.seq AND j.release_id=d.release_id
			WHERE d.release_id=$1 ORDER BY d.cluster_id`, id)
		if err != nil {
			return nil, err
		}
		defer closeRows(rows)
		v := &deliveryView{Release: id}
		var claims, successes []int64
		var end, lastSuccess int64
		detail := r.URL.Query().Get("targets") == "true"
		only := r.URL.Query().Get("cluster")
		for rows.Next() {
			var t deliveryTarget
			var app, revision, raw, progress string
			var created int64
			if err = rows.Scan(&t.Cluster, &t.FirstClaim, &t.Updated, &progress, &app, &revision, &created, &t.Status, &t.Attempts, &t.Finished, &raw); err != nil {
				return nil, err
			}
			// Never show a restricted subset as if it were the release.
			if !h.allows(who, "view", t.Cluster, app) {
				return nil, missing
			}
			if v.Total == 0 {
				v.Application, v.Revision, v.Created = app, revision, created
			}
			if app != v.Application || revision != v.Revision || created != v.Created {
				return nil, errors.New("inconsistent release ledger")
			}
			v.Total++
			if t.Attempts > 1 {
				v.Retried++
			}
			if t.FirstClaim > 0 {
				claims = append(claims, max(0, t.FirstClaim-created))
			}
			switch t.Status {
			case "queued":
				v.Queued++
			case "running":
				v.Running++
			case "failed":
				v.Failed++
			case "succeeded":
				if t.Finished == 0 {
					return nil, errors.New("missing completion time")
				}
				v.Succeeded++
				successes = append(successes, max(0, t.Finished-created))
				if t.Finished > lastSuccess {
					v.Slowest = t.Cluster
					lastSuccess = t.Finished
				}
			default:
				return nil, errors.New("invalid delivery state")
			}
			end = max(end, t.Finished)
			if detail || only != "" && t.Cluster == only {
				var res result
				if err = json.Unmarshal([]byte(raw), &res); err != nil {
					return nil, err
				}
				t.Code, t.Timing, t.Progress = res.Code, res.Timing, json.RawMessage(progress)
				t.Updated = max(t.Updated, t.Finished)
				v.Targets = append(v.Targets, t)
			}
		}
		if err = rows.Err(); err != nil {
			return nil, err
		}
		if v.Total == 0 {
			return nil, missing
		}
		if v.Queued+v.Running > 0 {
			end = now
		}
		v.ElapsedMs = max(0, end-v.Created)
		v.ClaimMs, v.ValidatedMs = reached(claims, v.Total), reached(successes, v.Total)
		return v, nil
	})
}
