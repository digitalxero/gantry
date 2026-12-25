package gantry

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"
)

// Persist the complete desired object set before the first Kubernetes write.
// A crash, partial apply or missing receipt must leave a durable reminder even
// when this is the first install and there is no successful baseline yet.
type intent struct {
	Autoscaling *scalePolicy `json:"autoscaling,omitempty"`
	ticket
	Strategy string   `json:"strategy,omitempty"`
	Objects  []string `json:"objects"`
}

func validObjects(ids []string) bool {
	if len(ids) < 1 || len(ids) > 256 || !slices.IsSorted(ids) {
		return false
	}
	for i, id := range ids {
		parts := strings.Split(id, "/")
		if i > 0 && ids[i-1] == id || len(parts) != 3 || !nameOK(parts[1]) || len(validation.IsDNS1123Subdomain(parts[2])) > 0 {
			return false
		}
		switch parts[0] {
		case "ConfigMap", "Service", "Deployment", "StatefulSet", "DaemonSet", "HorizontalPodAutoscaler", "PodDisruptionBudget":
		default:
			return false
		}
	}
	return true
}

func containsAll(ids, required []string) bool {
	for _, id := range required {
		if _, ok := slices.BinarySearch(ids, id); !ok {
			return false
		}
	}
	return true
}

func pendingObjects(ctx context.Context, tx *sql.Tx, id, app string) ([]string, int64, error) {
	var raw string
	var seq int64
	err := tx.QueryRowContext(ctx, "SELECT seq,objects FROM gantry_pending WHERE cluster_id=$1 AND app=$2", id, app).Scan(&seq, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	var ids []string
	if err = json.Unmarshal([]byte(raw), &ids); err != nil {
		return nil, 0, err
	}
	return ids, seq, nil
}

func (h *hub) prepare(r *http.Request, id string) (any, error) {
	var req intent
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	if req.Lease == "" || req.Seq < 1 || !validObjects(req.Objects) {
		return nil, problem(400, "invalid apply intent")
	}
	return controllerTransaction(h, r, id, func(ctx context.Context, tx *sql.Tx) (bool, error) {
		now, err := dbNow(ctx, tx)
		if err != nil {
			return false, err
		}
		if err = extendLease(ctx, tx, now, id, req.ticket); err != nil {
			return false, err
		}
		var app, payload string
		err = tx.QueryRowContext(ctx, "SELECT app,payload FROM gantry_jobs WHERE cluster_id=$1 AND seq=$2 AND kind='deploy'", id, req.Seq).Scan(&app, &payload)
		if errors.Is(err, sql.ErrNoRows) {
			return false, problem(409, "only deployments can prepare an apply")
		}
		if err != nil {
			return false, err
		}
		var item work
		if err = json.Unmarshal([]byte(payload), &item); err != nil {
			return false, err
		}
		if item.Rollout == nil && req.Autoscaling != nil || item.Rollout != nil && !sameScalePolicy(req.Autoscaling, item.Rollout.Autoscaling) {
			return false, problem(409, "controller must honor the reviewed autoscaling policy")
		}
		if req.Strategy != item.Rollout.strategy() {
			return false, problem(409, "controller must honor the reviewed rollout strategy")
		}
		last, err := installed(ctx, tx, id, app)
		if err != nil {
			return false, err
		}
		if last.Active != nil && last.Active.ScaleUID != "" && req.Autoscaling == nil {
			return false, problem(409, "cannot drop an active scale target")
		}
		if last.Revision != "" && (last.Active == nil) != (item.Rollout == nil) {
			return false, problem(409, "changing delivery layout requires a separate migration")
		}
		prior, seq, err := pendingObjects(ctx, tx, id, app)
		if err != nil {
			return false, err
		}
		if !containsAll(req.Objects, last.Objects) || !containsAll(req.Objects, prior) || seq == req.Seq && !slices.Equal(req.Objects, prior) {
			return false, problem(409, "apply would discard a previously managed object")
		}
		if err = h.checkOwnership(ctx, tx, id, app, req.Objects); err != nil {
			return false, err
		}
		if seq != 0 {
			if err = one(ctx, tx, "DELETE FROM gantry_pending WHERE cluster_id=$1 AND app=$2 AND seq=$3", id, app, seq); err != nil {
				return false, err
			}
		}
		data, err := json.Marshal(req.Objects)
		if err != nil {
			return false, err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO gantry_pending(cluster_id,app,seq,objects) VALUES($1,$2,$3,$4)", id, app, req.Seq, string(data))
		return true, err
	})
}

func installed(ctx context.Context, tx *sql.Tx, id, app string) (installation, error) {
	var raw string
	var last installation
	err := tx.QueryRowContext(ctx, "SELECT manifest FROM gantry_installed WHERE cluster_id=$1 AND app=$2", id, app).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return last, nil
	}
	if err != nil {
		return last, err
	}
	err = json.Unmarshal([]byte(raw), &last)
	return last, err
}

func confirmApply(ctx context.Context, tx *sql.Tx, id string, item work, ids []string) error {
	pending, seq, err := pendingObjects(ctx, tx, id, item.Application)
	if err != nil {
		return err
	}
	if seq != item.Seq || !slices.Equal(ids, pending) {
		return problem(409, "receipt does not match prepared apply")
	}
	return one(ctx, tx, "DELETE FROM gantry_pending WHERE cluster_id=$1 AND app=$2 AND seq=$3", id, item.Application, seq)
}

// Grant an apply only if no other service already manages or has reserved
// these names, even if the workloads have not reached Kubernetes yet. The
// agent row write in extendLease orders competing preparations on the same
// cluster. Read both sets in one snapshot across a pending-to-installed move.
func (h *hub) checkOwnership(ctx context.Context, tx *sql.Tx, cluster, app string, ids []string) error {
	if h.db.Backend() == "postgres" {
		// Test the same two sets in one statement, using the indexed JSON
		// arrays. The namespace and kind are part of each exact object ID.
		// Most calls find no other owner. COUNT makes PostgreSQL cost the
		// complete lookup even for a generic prepared plan. EXISTS favors
		// a cheap first row and can scan every manifest on each miss.
		var other bool
		err := tx.QueryRowContext(ctx, `SELECT COUNT(*)>0 FROM (
			SELECT 1 FROM gantry_pending WHERE cluster_id=$1 AND app<>$2 AND objects::jsonb ?| $3::text[]
			UNION ALL SELECT 1 FROM gantry_installed WHERE cluster_id=$1 AND app<>$2 AND (manifest::jsonb -> 'objects') ?| $3::text[]
		) AS owners`, cluster, app, ids).Scan(&other)
		if err != nil {
			return err
		}
		if other {
			return problem(409, "another application manages this object")
		}
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT objects,0 FROM gantry_pending WHERE cluster_id=$1 AND app<>$2
		UNION ALL SELECT manifest,1 FROM gantry_installed WHERE cluster_id=$1 AND app<>$2`, cluster, app)
	if err != nil {
		return err
	}
	defer closeRows(rows)
	for rows.Next() {
		var raw string
		var installed int
		if err = rows.Scan(&raw, &installed); err != nil {
			return err
		}
		var other []string
		if installed == 1 {
			var record struct {
				Objects []string `json:"objects"`
			}
			if err = json.Unmarshal([]byte(raw), &record); err != nil {
				return err
			}
			other = record.Objects
		} else if err = json.Unmarshal([]byte(raw), &other); err != nil {
			return err
		}
		for _, k := range other {
			if _, ok := slices.BinarySearch(ids, k); ok {
				return problem(409, "another application manages this object")
			}
		}
	}
	return rows.Err()
}
