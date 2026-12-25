package gantry

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"slices"
	"strings"

	clouddb "go.digitalxero.dev/cloud-db"
)

// Never edit an applied migration. Append a new embedded file to migrations.
// Each entry contains only restartable, semicolon-separated DDL statements.
//
//go:embed migrations/001_initial.sql
var initialSchema string

//go:embed migrations/002_authority.sql
var authoritySchema string

//go:embed migrations/003_delivery.sql
var deliverySchema string

//go:embed migrations/004_service_queues.sql
var serviceQueueSchema string

//go:embed migrations/005_postgres_indexes.sql
var postgresIndexes string

var migrations = []string{initialSchema, authoritySchema, deliverySchema, serviceQueueSchema, postgresIndexes}

const ledger = `CREATE TABLE IF NOT EXISTS gantry_schema (
  version bigint PRIMARY KEY,
  fingerprint varchar(64) NOT NULL,
  applied_at bigint NOT NULL
)`

func schemaVersion(ctx context.Context, db clouddb.DB, requireCurrent bool) (int, error) {
	count, err := clouddb.ReadValue(clouddb.WithForceWriter(ctx), db, func(ctx context.Context, q clouddb.Querier) (int, error) {
		rows, err := q.QueryContext(ctx, "SELECT version,fingerprint FROM gantry_schema ORDER BY version")
		if err != nil {
			return 0, errors.New("schema history unavailable, check permissions and run gantry migrate")
		}
		defer closeRows(rows)
		n := 0
		for rows.Next() {
			var v int
			var fingerprint string
			if err = rows.Scan(&v, &fingerprint); err != nil {
				return 0, errors.New("cannot read schema history")
			}
			if v != n+1 || n >= len(migrations) || fingerprint != digest([]byte(migrations[n])) {
				return 0, fmt.Errorf("incompatible schema history at version %d", v)
			}
			n++
		}
		if rows.Err() != nil {
			return 0, errors.New("incomplete schema history")
		}
		return n, nil
	})
	if err == nil && requireCurrent && count != len(migrations) {
		return count, errors.New("database schema needs an update, run gantry migrate")
	}
	return count, err
}

func migrate(ctx context.Context, db clouddb.DB) error {
	if err := executeDDL(ctx, db, ledger); err != nil {
		return err
	}
	start, err := schemaVersion(ctx, db, false)
	if err != nil {
		return err
	}
	for i := start; i < len(migrations); i++ {
		// The logical schema is identical on every backend. Migration 005
		// adds only PostgreSQL access paths. Other dialects keep the portable
		// queries and record the same version without executing PostgreSQL DDL.
		ddl := migrations[i]
		if i == 4 && db.Backend() != "postgres" {
			ddl = ""
		}
		for statement := range strings.SplitSeq(ddl, ";") {
			if statement = strings.TrimSpace(statement); statement == "" {
				continue
			}
			if err = executeDDL(ctx, db, statement); err != nil {
				return fmt.Errorf("migration %d: %w", i+1, err)
			}
		}
		err = db.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
			now, err := dbNow(ctx, tx)
			if err != nil {
				return err
			}
			// Keep every unacknowledged job and live lease when upgrading
			// a serial queue. The schema receipt and import commit together.
			if i == 3 {
				// Fence the old writer before any requests can use a queue
				// without service heads. An existing fleet must start the new
				// hubs with a higher revision. A fresh fleet has no row yet.
				if _, err = tx.ExecContext(ctx, `UPDATE gantry_config SET fingerprint='migrated-to-service-queues',
					epoch=epoch+1 WHERE id='fleet'`); err != nil {
					return err
				}
				_, err = tx.ExecContext(ctx, `INSERT INTO gantry_service_queues(cluster_id,app,head_seq,tail_seq,generation)
					SELECT cluster_id,app,MIN(seq),MAX(seq),COUNT(*) FROM gantry_jobs
					WHERE status IN ('queued','running') GROUP BY cluster_id,app`)
				if err != nil {
					return err
				}
			}
			_, err = tx.ExecContext(ctx, "INSERT INTO gantry_schema(version,fingerprint,applied_at) VALUES($1,$2,$3)", int64(i+1), digest([]byte(migrations[i])), now)
			return err
		})
		if err != nil && db.SQLState(err) != clouddb.SQLStateUniqueViolation {
			return fmt.Errorf("could not record migration %d (SQLSTATE %s)", i+1, db.SQLState(err))
		}
		// Another replica may have completed the same DDL. Check the actual
		// bytes recorded by the winner before starting a subsequent migration.
		n, err := schemaVersion(ctx, db, false)
		if err != nil {
			return err
		}
		if n < i+1 {
			return errors.New("migration history incomplete")
		}
	}
	return nil
}

func executeDDL(ctx context.Context, db clouddb.DB, statement string) error {
	// DSQL and Spanner require DDL separate from application transactions.
	var err error
	for range 5 {
		err = db.WriteCtx(clouddb.WithLongQuery(ctx), func(ctx context.Context, q clouddb.Querier) error {
			_, err := q.ExecContext(ctx, statement)
			return err
		})
		if !slices.Contains([]string{"23505", "42P07", "40001"}, db.SQLState(err)) {
			break
		}
	}
	if err != nil {
		return fmt.Errorf("schema setup failed on %s (SQLSTATE %s)", db.Backend(), db.SQLState(err))
	}
	return nil
}
