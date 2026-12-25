package gantry

import (
	"context"
	"database/sql"
	"errors"
)

// Sequence numbers stay unique within the cluster for receipts and history.
// Each service has its own runnable head. The empty service name belongs to
// controller maintenance, which can only be submitted to a drained cluster.
func schedule(ctx context.Context, tx *sql.Tx, item work, reviewed int64) error {
	var generation int64
	err := tx.QueryRowContext(ctx, `SELECT generation FROM gantry_service_queues
		WHERE cluster_id=$1 AND app=$2`, item.Cluster, item.Application).Scan(&generation)
	initial := errors.Is(err, sql.ErrNoRows)
	if !initial && err != nil {
		return err
	}
	if item.Kind == "deploy" && !item.Push && generation != reviewed {
		return problem(409, "service changed, review again")
	}
	if initial {
		return one(ctx, tx, `INSERT INTO gantry_service_queues(cluster_id,app,head_seq,tail_seq,generation)
			VALUES($1,$2,$3,$3,1)`, item.Cluster, item.Application, item.Seq)
	}
	return one(ctx, tx, `UPDATE gantry_service_queues SET tail_seq=$1,
		head_seq=CASE WHEN head_seq=0 THEN $1 ELSE head_seq END,generation=generation+1
		WHERE cluster_id=$2 AND app=$3 AND generation=$4 AND tail_seq<$1`, item.Seq, item.Cluster, item.Application, generation)
}

// Both enqueue and completion advance the cluster counters before modifying
// the service row. The queue generation fences a concurrent same-service plan.
// Only a service with a backlog needs a range lookup in the job history.
func advanceService(ctx context.Context, tx *sql.Tx, item work) (bool, error) {
	var tail, next int64
	err := tx.QueryRowContext(ctx, `SELECT tail_seq FROM gantry_service_queues
		WHERE cluster_id=$1 AND app=$2 AND head_seq=$3`, item.Cluster, item.Application, item.Seq).Scan(&tail)
	if err != nil {
		return false, err
	}
	if tail != item.Seq {
		err = tx.QueryRowContext(ctx, `SELECT seq FROM gantry_jobs
			WHERE cluster_id=$1 AND app=$2 AND seq>$3 AND seq<=$4 AND status='queued'
			ORDER BY seq LIMIT 1`, item.Cluster, item.Application, item.Seq, tail).Scan(&next)
		if err != nil {
			return false, err
		}
	}
	return next != 0 || item.Kind != "deploy", one(ctx, tx, `UPDATE gantry_service_queues SET head_seq=$1,generation=generation+1
		WHERE cluster_id=$2 AND app=$3 AND head_seq=$4 AND tail_seq=$5`, next, item.Cluster, item.Application, item.Seq, tail)
}

// An outstanding controller operation takes precedence even when its lease
// is still live. No newly queued deployment can pass this barrier. Otherwise
// pick the oldest runnable service, or the earliest lease expiry for a wake.
const selectHead = `SELECT j.seq,j.payload,j.expires,j.lease,j.attempts
	FROM gantry_service_queues q JOIN gantry_jobs j
		ON j.cluster_id=q.cluster_id AND j.seq=q.head_seq AND j.app=q.app
	WHERE q.cluster_id=$1 AND q.head_seq>0 AND j.status IN ('queued','running')
	ORDER BY CASE WHEN q.app='' THEN 0 ELSE 1 END,
		CASE WHEN j.expires<=$2 THEN 0 ELSE j.expires END, j.seq LIMIT 1`

// PostgreSQL can use a partial index for each state. Fetch only the best
// candidate of each kind before loading the payload. Joining and sorting
// thousands of leased payloads on every claim would make a burst quadratic.
// A queued successor must be skipped while its service head is running.
// Only a service head can be running. Include a pending maintenance
// barrier even when it is neither eligible nor the next lease to expire.
// Isolate the expiry range before ordering by sequence. A generic plan for
// ORDER BY seq LIMIT 1 can otherwise walk the entire cluster's history on
// the common path where every running lease is still valid.
const selectPostgresHead = `WITH expired AS MATERIALIZED (
	SELECT seq FROM gantry_jobs WHERE cluster_id=$1 AND status='running' AND expires<=$2
), candidates AS (
	SELECT head_seq AS seq,0 AS priority FROM gantry_service_queues
		WHERE cluster_id=$1 AND app='' AND head_seq>0
	UNION ALL
	(SELECT j.seq,1 FROM gantry_jobs j
		WHERE j.cluster_id=$1 AND j.status='queued' AND j.seq=(
			SELECT q.head_seq FROM gantry_service_queues q WHERE q.cluster_id=$1 AND q.app=j.app)
		ORDER BY j.seq LIMIT 1)
	UNION ALL
	(SELECT seq,1 FROM expired ORDER BY seq LIMIT 1)
	UNION ALL
	(SELECT seq,1 FROM gantry_jobs
		WHERE cluster_id=$1 AND status='running' AND expires>$2 ORDER BY expires,seq LIMIT 1)
)
SELECT j.seq,j.payload,j.expires,j.lease,j.attempts FROM candidates c
	JOIN gantry_jobs j ON j.cluster_id=$1 AND j.seq=c.seq
	ORDER BY c.priority, CASE WHEN j.expires<=$2 THEN 0 ELSE j.expires END, j.seq LIMIT 1`
