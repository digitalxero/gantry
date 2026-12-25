package gantry

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"net/http"
	"time"
)

const maxRenewals = 128

type renewedLeases struct {
	Renewed []int64 `json:"renewed"`
}

type leaseRequest struct {
	ticket
	Tickets []ticket `json:"tickets,omitempty"`
}

// A single mTLS request can renew unrelated services on the same cluster.
// Return the exact surviving sequence numbers so an expired ticket stops
// its own worker without cancelling a valid neighbour.
func (h *hub) renewMany(r *http.Request, cluster string, req leaseRequest) (any, error) {
	if req.Seq != 0 || req.Lease != "" || len(req.Tickets) == 0 || len(req.Tickets) > maxRenewals {
		return nil, problem(400, "invalid lease batch")
	}
	seen := map[int64]bool{}
	for _, t := range req.Tickets {
		if t.Seq < 1 || t.Lease == "" || len(t.Lease) > 64 || seen[t.Seq] {
			return nil, problem(400, "invalid lease batch")
		}
		seen[t.Seq] = true
	}
	active, err := controllerWrite(h, r, cluster, h.leaseWrites, func(ctx context.Context, tx *sql.Tx) ([]int64, error) {
		now, err := dbNow(ctx, tx)
		if err != nil {
			return nil, err
		}
		expires := now + leaseDuration.Milliseconds()
		live := make([]int64, 0, len(req.Tickets))
		if h.db.Backend() == "postgres" {
			data, e := json.Marshal(req.Tickets)
			if e != nil {
				return nil, e
			}
			rows, e := tx.QueryContext(ctx, `UPDATE gantry_jobs j SET expires=$1
				FROM json_to_recordset($4::json) AS t(seq bigint,lease text)
				WHERE j.cluster_id=$2 AND j.seq=t.seq AND j.lease=t.lease AND j.status='running' AND j.expires>$3
				RETURNING j.seq`, expires, cluster, now, string(data))
			if e != nil {
				return nil, e
			}
			defer closeRows(rows)
			for rows.Next() {
				var seq int64
				if e = rows.Scan(&seq); e != nil {
					return nil, e
				}
				live = append(live, seq)
			}
			if e = rows.Err(); e != nil {
				return nil, e
			}
		} else {
			for _, t := range req.Tickets {
				res, e := tx.ExecContext(ctx, renewLeaseSQL, expires, cluster, t.Seq, t.Lease, now)
				if e != nil {
					return nil, e
				}
				n, e := res.RowsAffected()
				if e != nil {
					return nil, e
				}
				if n == 1 {
					live = append(live, t.Seq)
				}
			}
		}
		if len(live) > 0 {
			err = markSeen(ctx, tx, now, cluster)
		}
		return live, err
	})
	return renewedLeases{Renewed: active}, err
}

const renewLeaseSQL = `UPDATE gantry_jobs SET expires=$1 WHERE cluster_id=$2 AND seq=$3
	AND lease=$4 AND expires>$5 AND status='running'`

func markSeen(ctx context.Context, tx *sql.Tx, now int64, cluster string) error {
	return one(ctx, tx, "UPDATE gantry_agents SET seen_at=$1 WHERE id=$2", now, cluster)
}

// Measure from BEFORE the last successful request. This puts a conservative
// upper bound on local work even when a response, the renewal loop or the
// network stalls. Leave an entire heartbeat interval before database expiry.
const localLeaseLimit = leaseDuration - leaseDuration/4

type activeLease struct {
	ticket
	ctx    context.Context
	cancel context.CancelFunc
	expiry *time.Timer
}

// One owner for the lease set and one heartbeat stream per replica.
// Completed worker contexts are discarded on the next sweep. A new lease
// with a reused sequence supersedes only that job's previous local attempt.
func (a *agent) keepLeases(ctx context.Context) {
	active := map[int64]activeLease{}
	// Independent offsets avoid a synchronized burst after a fleet restart.
	const interval = leaseDuration / 4
	tick := time.NewTimer(rand.N(interval) + time.Nanosecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case l := <-a.leases:
			if old, ok := active[l.Seq]; ok {
				old.cancel()
			}
			active[l.Seq] = l
		case <-tick.C:
			tick.Reset(interval)
			var batch []activeLease
			for seq, l := range active {
				if l.ctx.Err() != nil {
					delete(active, seq)
					continue
				}
				batch = append(batch, l)
			}
			// All chunks share one deadline, even on very large clusters.
			guard, stop := context.WithTimeout(ctx, leaseDuration/4)
			for len(batch) > 0 {
				n := min(maxRenewals, len(batch))
				a.renewActive(guard, batch[:n])
				batch = batch[n:]
			}
			stop()
		}
	}
}

func (a *agent) renewActive(ctx context.Context, batch []activeLease) {
	// Even one active lease uses the reserved heartbeat pool. Single
	// ticket requests are for starting a job or guarding a route change.
	req := leaseRequest{Tickets: make([]ticket, 0, len(batch))}
	for _, l := range batch {
		req.Tickets = append(req.Tickets, l.ticket)
	}
	var valid renewedLeases
	started := time.Now()
	err := a.call(ctx, "renew", req, &valid)
	if errors.Is(err, errHubUnavailable) {
		// No new time was granted. The next tick can still succeed before
		// each worker's independent timer stops it. Never extend on error.
		return
	}
	ok := map[int64]bool{}
	if err == nil {
		for _, seq := range valid.Renewed {
			ok[seq] = true
		}
	}
	for _, l := range batch {
		left := time.Until(started.Add(localLeaseLimit))
		if !ok[l.Seq] || left <= 0 || !l.expiry.Reset(left) {
			// A timer that has already fired must never revive its worker.
			l.expiry.Stop()
			l.cancel()
		}
	}
}
