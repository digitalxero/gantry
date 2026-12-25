package gantry

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	clouddb "go.digitalxero.dev/cloud-db"
	_ "go.digitalxero.dev/cloud-db/dsql"
	_ "go.digitalxero.dev/cloud-db/postgres"
	_ "go.digitalxero.dev/cloud-db/spanner"
)

func newID() string { return rand.Text() }

func openDB(ctx context.Context, url string) (clouddb.DB, error) {
	// A single successful query on one connection is a poor recovery signal
	// for a pool reconnecting across multiple channels. Let cloud-db gate
	// traffic on consecutive writer probes, without replaying failed writes.
	db, err := clouddb.New().
		WithURL(url).
		WithApplicationName("gantry").
		WithHealthCheckInterval(2 * time.Second).
		WithHealthCheckTimeout(time.Second).
		WithFailureThreshold(2).
		WithRecoveryThreshold(3).
		Build(ctx)
	if err != nil {
		return nil, errors.New("cannot open database, check databaseEnv and connectivity")
	}
	return db, nil
}

var errRevision = errors.New("stale or conflicting hub configuration, increase revision for a change")

func (h *hub) initDB(ctx context.Context) error {
	db, err := openDB(ctx, h.config.database)
	if err != nil {
		return err
	}
	h.db = db
	if h.config.AutoMigrate {
		if err = migrate(ctx, db); err != nil {
			_ = db.Close()
			return err
		}
	}
	if _, err = schemaVersion(ctx, db, true); err != nil {
		_ = db.Close()
		return err
	}
	var authority *fleetAuthority
	for range 5 {
		err = db.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
			if err := h.ensureConfig(ctx, tx); err != nil {
				return err
			}
			if h.config.ControllerTLS.managed() {
				next, err := h.loadAuthority(ctx, tx, true)
				if err != nil {
					return err
				}
				authority = next
			}
			return nil
		})
		if err == nil || db.SQLState(err) != clouddb.SQLStateUniqueViolation {
			break
		}
	}
	if err != nil {
		_ = db.Close()
		if errors.Is(err, errRevision) {
			return errRevision
		}
		if errors.Is(err, errAuthority) {
			return errAuthority
		}
		return fmt.Errorf("database initialization failed on %s (SQLSTATE %s), run gantry migrate first", db.Backend(), db.SQLState(err))
	}
	if authority != nil {
		h.credentials.issuer.Store(authority)
		slog.Info("fleet CA ready", "generation", authority.generation, "rotateAt", authority.rotateAt)
	}
	slog.Info("database ready", "driver", "cloud-db", "backend", db.Backend(), "revision", h.config.Revision)
	return nil
}

func (h *hub) ensureConfig(ctx context.Context, tx *sql.Tx) error {
	var revision int64
	var fingerprint string
	err := tx.QueryRowContext(ctx, "SELECT revision,fingerprint FROM gantry_config WHERE id='fleet'").Scan(&revision, &fingerprint)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		_, err = tx.ExecContext(ctx, "INSERT INTO gantry_config(id,revision,fingerprint,epoch) VALUES('fleet',$1,$2,0)", h.config.Revision, h.config.hash)
	case err != nil:
		return err
	case h.config.Revision > revision:
		err = one(ctx, tx, "UPDATE gantry_config SET revision=$1,fingerprint=$2,epoch=epoch+1 WHERE id='fleet' AND revision=$3", h.config.Revision, h.config.hash, revision)
	case fingerprint != h.config.hash:
		return errRevision
	default:
		return nil
	}
	if err != nil {
		return err
	}
	for id := range h.config.Clusters {
		var n int64
		if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM gantry_clusters WHERE id=$1", id).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			continue
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO gantry_clusters(id,edits,label_version,generation,queued,completed) VALUES($1,'{}',0,0,0,0)", id); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO gantry_agents(id,agent_version,candidates,seen_at) VALUES($1,'','{}',0)", id); err != nil {
			return err
		}
	}
	return nil
}

func one(ctx context.Context, q clouddb.Querier, statement string, args ...any) error {
	res, err := q.ExecContext(ctx, statement, args...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return problem(409, "state changed, refresh and try again")
	}
	return nil
}

func (h *hub) active(ctx context.Context, q clouddb.Querier) error {
	var hash string
	if err := q.QueryRowContext(ctx, "SELECT fingerprint FROM gantry_config WHERE id='fleet'").Scan(&hash); err != nil {
		return err
	}
	if hash != h.config.hash {
		return problem(503, "hub configuration has changed")
	}
	return nil
}
func (h *hub) current(ctx context.Context) error {
	// A partition can otherwise tie up readiness checks for the full query
	// timeout. Stay within the probe budget and fail closed on every API.
	ctx = clouddb.WithQueryTimeout(clouddb.WithForceWriter(ctx), 2*time.Second)
	return h.db.ReadCtx(ctx, h.active)
}

// cloud-db can replay the callback on conflicts. Responses, notifications and
// cluster side effects must stay outside the callback.
func transact[T any](ctx context.Context, h *hub, fn func(context.Context, *sql.Tx) (T, error)) (T, error) {
	return clouddb.WriteTxValue(clouddb.WithMaxAttempts(ctx, 8), h.db, func(ctx context.Context, tx *sql.Tx) (T, error) {
		var zero T
		if err := h.active(ctx, tx); err != nil {
			return zero, err
		}
		return fn(ctx, tx)
	})
}

// A predicate read alone is insufficient under snapshot isolation. Label
// edits, config changes and target approvals all advance the same epoch so
// a concurrent expansion cannot slip between a review and its commit.
func (h *hub) advance(ctx context.Context, tx *sql.Tx) error {
	return one(ctx, tx, "UPDATE gantry_config SET epoch=epoch+1 WHERE id='fleet' AND fingerprint=$1", h.config.hash)
}

func dbNow(ctx context.Context, q clouddb.Querier) (int64, error) {
	var now time.Time
	err := q.QueryRowContext(ctx, "SELECT CURRENT_TIMESTAMP").Scan(&now)
	return now.UnixMilli(), err
}

func eventID(now int64) string { return fmt.Sprintf("%019d-%s", now, newID()) }

func audit(ctx context.Context, tx *sql.Tx, now int64, actor, action, cluster, app, release string, details any) error {
	payload, err := json.Marshal(details)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO gantry_audit(cluster_id,event_id,created,actor,action_name,app,release_id,details)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, cluster, eventID(now), now, actor, action, app, release, string(payload))
	return err
}

func (h *hub) cleanup(ctx context.Context) {
	timer := time.NewTicker(10 * time.Minute)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			err := h.db.WriteCtx(ctx, func(ctx context.Context, q clouddb.Querier) error {
				now, err := dbNow(ctx, q)
				if err != nil {
					return err
				}
				for _, table := range []string{"gantry_logins", "gantry_sessions", "gantry_plans"} {
					if _, err = q.ExecContext(ctx, "DELETE FROM "+table+" WHERE expires <= $1", now); err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil && ctx.Err() == nil {
				slog.Warn("expired record cleanup failed")
			}
		}
	}
}
