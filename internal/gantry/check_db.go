package gantry

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	clouddb "go.digitalxero.dev/cloud-db"
)

// Use only synthetic keys that cannot be a cluster, application, plan or
// session ID. Exercise each runtime table with the operations the hub needs.
// The ledger and the audit log deliberately have narrower grants.
var runtimeChecks = []struct {
	table, key, insert, update string
	remove                     bool
}{
	{"gantry_config", "id", "(id, revision, fingerprint, epoch) VALUES ($1, 1, '', 0)", "epoch=epoch+1", false},
	{"gantry_authority", "id", "(id, generation, sealed) VALUES ($1, 1, '')", "generation=2", false},
	{"gantry_enrollments", "cluster_id", "(cluster_id, enrollment_id, issued_at, expires) VALUES ($1, '', 0, 0)", "expires=1", false},
	{"gantry_clusters", "id", "(id, edits, label_version, generation, queued, completed) VALUES ($1, '{}', 0, 0, 0, 0)", "queued=queued+1", false},
	{"gantry_agents", "id", "(id, agent_version, candidates, seen_at) VALUES ($1, '', '{}', 0)", "seen_at=1", false},
	{"gantry_plans", "id", "(id, actor, body, expires, approved_at) VALUES ($1, '', '{}', 0, 0)", "approved_at=1", true},
	{"gantry_pushes", "app", "(app, revision, release_id, targets) VALUES ($1, '', '', '[]')", "", false},
	{"gantry_heads", "app", "(app, revision) VALUES ($1, '')", "revision='probe'", false},
	{"gantry_jobs", "cluster_id", "(cluster_id, seq, release_id, kind, app, revision, payload, status, attempts, lease, expires, result_body, created, finished) VALUES ($1, 1, '', 'deploy', '', '', '{}', 'queued', 0, '', 0, 'null', 0, 0)", "attempts=attempts+1", false},
	{"gantry_service_queues", "cluster_id", "(cluster_id, app, head_seq, tail_seq, generation) VALUES ($1, '', 1, 1, 1)", "head_seq=0", false},
	{"gantry_delivery", "release_id", "(release_id, cluster_id, seq, first_claim, updated, progress) VALUES ($1, '', 1, 0, 0, 'null')", "first_claim=1", false},
	{"gantry_installed", "cluster_id", "(cluster_id, app, manifest) VALUES ($1, '', '{}')", "", true},
	{"gantry_pending", "cluster_id", "(cluster_id, app, seq, objects) VALUES ($1, '', 1, '[]')", "", true},
	{"gantry_audit", "cluster_id", "(cluster_id, event_id, created, actor, action_name, app, release_id, details) VALUES ($1, '', 0, '', 'check', '', '', '{}')", "", false},
	{"gantry_sessions", "id", "(id, actor, teams, config_hash, expires) VALUES ($1, '', '[]', '', 0)", "", true},
	{"gantry_logins", "id", "(id, nonce, verifier, config_hash, expires) VALUES ($1, '', '', '', 0)", "", true},
}

// Run separately from migrations, with the hub's runtime credential. Never
// start a hub, change the fleet revision, issue DDL or commit probe data.
func checkDB(ctx context.Context, db clouddb.DB) error {
	n, err := schemaVersion(ctx, db, true)
	if err != nil {
		return err
	}
	id := "_" + newID()
	rollback := errors.New("discard database check")
	stage := ""
	err = db.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		stage = "database time"
		if _, err := dbNow(ctx, tx); err != nil {
			return err
		}
		for _, c := range runtimeChecks {
			stage = "INSERT " + c.table
			if err := one(ctx, tx, "INSERT INTO "+c.table+" "+c.insert, id); err != nil {
				return err
			}
			where := " WHERE " + c.key + "=$1"
			stage = "SELECT " + c.table
			var observed string
			if err := tx.QueryRowContext(ctx, "SELECT "+c.key+" FROM "+c.table+where, id).Scan(&observed); err != nil {
				return err
			}
			if observed != id {
				return errors.New("unexpected database check row")
			}
			if c.update != "" {
				stage = "UPDATE " + c.table
				if err := one(ctx, tx, "UPDATE "+c.table+" SET "+c.update+where, id); err != nil {
					return err
				}
			}
			if c.remove {
				stage = "DELETE " + c.table
				if err := one(ctx, tx, "DELETE FROM "+c.table+where, id); err != nil {
					return err
				}
			}
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		return fmt.Errorf("runtime check failed on %s at %s (SQLSTATE %s)", db.Backend(), stage, db.SQLState(err))
	}
	err = db.ReadCtx(clouddb.WithForceWriter(ctx), func(ctx context.Context, q clouddb.Querier) error {
		var count int64
		if err := q.QueryRowContext(ctx, "SELECT count(*) FROM gantry_config WHERE id=$1", id).Scan(&count); err != nil {
			return err
		}
		if count != 0 {
			return errors.New("unexpected committed database check")
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("could not confirm rollback on %s", db.Backend())
	}
	fmt.Printf("cloud-db/%s schema %d, runtime access and rollback verified\n", db.Backend(), n)
	return nil
}
