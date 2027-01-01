#!/usr/bin/env bash
# Isolated databases and a throwaway Kubernetes control plane. No ambient kubeconfig.
set -euo pipefail
cd "$(dirname "$0")/.."
export KUBEBUILDER_ASSETS="${KUBEBUILDER_ASSETS:-$(dist/tools/setup-envtest use -p path 1.37.0)}"
unset KUBECONFIG USE_EXISTING_CLUSTER
export AWS_EC2_METADATA_DISABLED=true
export AWS_ACCESS_KEY_ID=localtest
export AWS_SECRET_ACCESS_KEY=localtest
unset AWS_PROFILE AWS_SESSION_TOKEN
export GANTRY_TEST_BIN="$PWD/dist/gantry"
export GANTRY_TEST_CANDIDATE="$PWD/dist/candidate"
test_flags=()
handle=""
cleanup() {
  if [[ -n "$handle" ]]; then
    docker rm --force "$handle" >/dev/null || true
    handle=""
  fi
}
race_dir=""
cleanup_all() {
  cleanup
  if [[ -n "$race_dir" ]]; then rm -rf -- "$race_dir"; fi
}
trap cleanup_all EXIT
if [[ "${GANTRY_TEST_RACE:-0}" == 1 ]]; then
  race_dir=$(mktemp -d -t gantry-race-XXXXXXXX)
  export GANTRY_TEST_BIN="$race_dir/gantry"
  export GANTRY_TEST_CANDIDATE="$race_dir/candidate"
  test_flags=(-race)
  go build -race -o "$GANTRY_TEST_BIN" ./cmd/gantry
  go build -race -ldflags="-X gantry/internal/gantry.version=0.3.0" -o "$GANTRY_TEST_CANDIDATE" ./cmd/gantry
fi
schema() {
  GANTRY_DATABASE_URL="$GANTRY_TEST_DB" "$GANTRY_TEST_BIN" migrate -config examples/local/hub.yaml
}
check_database() {
  GANTRY_DATABASE_URL="$GANTRY_TEST_DB" "$GANTRY_TEST_BIN" check-db -config examples/local/hub.yaml
}
pg_admin() {
  docker exec -i "$handle" psql -q -v ON_ERROR_STOP=1 -U postgres -d postgres "$@"
}
# Exercise the upgrade path on a disposable database with a live lease, two
# service heads and previously completed jobs. An empty install cannot prove
# that the version-4 import and the retiring hub's write fence work.
verify_queue_migration() {
  pg_admin <<'SQL'
DELETE FROM gantry_schema WHERE version>=4;
DROP INDEX IF EXISTS gantry_installed_by_app, gantry_queues_by_app, gantry_queued_by_sequence,
                     gantry_leases_by_expiry, gantry_installed_objects, gantry_pending_objects;
DROP TABLE gantry_service_queues;
INSERT INTO gantry_config VALUES ('fleet', 7, 'old', 10);
INSERT INTO gantry_jobs (cluster_id,seq,release_id,kind,app,revision,payload,status,attempts,lease,expires,result_body,created,finished)
VALUES ('old',1,'one','deploy','parcel','v1','{}','succeeded',1,'',0,'{}',1,2),
       ('old',2,'two','deploy','routes','v1','{}','failed',1,'',0,'{}',1,3),
       ('old',3,'three','deploy','parcel','v2','{}','running',1,'valid',123456,'null',4,0),
       ('old',4,'four','deploy','routes','v2','{}','queued',0,'',0,'null',4,0),
       ('old',5,'five','deploy','parcel','v3','{}','queued',0,'',0,'null',4,0);
SQL
  schema
  schema
  # DSQL uses a local PostgreSQL container here but must skip PG-specific DDL.
  local indexes=0
  if [[ "$backend" == postgres ]]; then indexes=6; fi
  [[ "$(pg_admin -Atc "SELECT count(*) FROM pg_indexes WHERE schemaname='public' AND indexname IN (
    'gantry_installed_by_app','gantry_queues_by_app','gantry_queued_by_sequence',
    'gantry_leases_by_expiry','gantry_installed_objects','gantry_pending_objects')")" == "$indexes" ]]
  [[ "$(pg_admin -Atc 'SELECT app,head_seq,tail_seq,generation FROM gantry_service_queues ORDER BY app')" == $'parcel|3|5|2\nroutes|4|4|1' ]]
  [[ "$(pg_admin -Atc "SELECT status,lease,expires FROM gantry_jobs WHERE seq=3")" == 'running|valid|123456' ]]
  [[ "$(pg_admin -Atc "SELECT revision,epoch,fingerprint<>'old' FROM gantry_config")" == '7|11|t' ]]
  pg_admin <<'SQL'
DELETE FROM gantry_config WHERE id='fleet';
DELETE FROM gantry_jobs WHERE cluster_id='old';
DELETE FROM gantry_service_queues WHERE cluster_id='old';
SQL
}
restrict_runtime() {
  local login
  login="$(openssl rand -hex 32)"
  # This runs only on the fresh local PostgreSQL container created below.
  verify_queue_migration
  # Also verify that neither a future schema nor a changed checksum is accepted.
  pg_admin -c "INSERT INTO gantry_schema VALUES (6,'future',0)"
  if schema 2>/dev/null; then echo 'accepted an unknown migration' >&2; exit 1; fi
  pg_admin -c "DELETE FROM gantry_schema WHERE version=6"
  [[ "$(pg_admin -Atc 'SELECT fingerprint FROM gantry_schema WHERE version=5')" == "$(sha256sum internal/gantry/migrations/005_postgres_indexes.sql | cut -d' ' -f1)" ]]
  [[ "$(pg_admin -Atc 'SELECT fingerprint FROM gantry_schema WHERE version=4')" == "$(sha256sum internal/gantry/migrations/004_service_queues.sql | cut -d' ' -f1)" ]]
  [[ "$(pg_admin -Atc 'SELECT fingerprint FROM gantry_schema WHERE version=3')" == "$(sha256sum internal/gantry/migrations/003_delivery.sql | cut -d' ' -f1)" ]]
  [[ "$(pg_admin -Atc 'SELECT fingerprint FROM gantry_schema WHERE version=2')" == "$(sha256sum internal/gantry/migrations/002_authority.sql | cut -d' ' -f1)" ]]
  local checksum
  checksum="$(pg_admin -Atc 'SELECT fingerprint FROM gantry_schema WHERE version=1')"
  [[ "$checksum" == "$(sha256sum internal/gantry/migrations/001_initial.sql | cut -d' ' -f1)" ]]
  pg_admin -c "UPDATE gantry_schema SET fingerprint='changed' WHERE version=1"
  if schema 2>/dev/null; then echo 'accepted a changed migration' >&2; exit 1; fi
  pg_admin <<SQL
UPDATE gantry_schema SET fingerprint='$checksum' WHERE version=1;
CREATE ROLE gantry_runtime LOGIN PASSWORD '$login';
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
SQL
  pg_admin < deploy/examples/postgres-runtime.sql
  if pg_admin -c 'SET ROLE gantry_runtime; CREATE TABLE denied (id bigint)' >/dev/null 2>&1; then
    echo 'runtime may create tables' >&2; exit 1
  fi
  if pg_admin -c 'SET ROLE gantry_runtime; UPDATE gantry_schema SET fingerprint=fingerprint' >/dev/null 2>&1; then
    echo 'runtime may change the schema ledger' >&2; exit 1
  fi
  if pg_admin -c 'SET ROLE gantry_runtime; DELETE FROM gantry_audit WHERE false' >/dev/null 2>&1; then
    echo 'runtime may delete audit records' >&2; exit 1
  fi
  export GANTRY_TEST_DB="postgres://gantry_runtime:$login@127.0.0.1:$port/postgres?sslmode=disable"
  if [[ "$backend" == dsql ]]; then
    export GANTRY_TEST_DB="dsql://gantry_runtime@127.0.0.1:$port/postgres?region=us-east-1&sslmode=disable"
  fi
  pg_admin -c "REVOKE UPDATE ON gantry_jobs FROM gantry_runtime"
  local failure
  if failure=$(check_database 2>&1); then echo 'accepted missing queue write access' >&2; exit 1; fi
  [[ "$failure" == *'UPDATE gantry_jobs'* ]]
  [[ "$failure" != *"$login"* ]]
  pg_admin -c "GRANT UPDATE ON gantry_jobs TO gantry_runtime"
  echo "Rejected unknown and changed schemas. Running with a DML-only role."
}
go test "${test_flags[@]}" -count=1 -timeout=2m -tags=integration -run '^TestRolloutScaleAPI$' -v ./internal/gantry
for backend in ${GANTRY_TEST_BACKENDS:-postgres spanner dsql}; do
  case "$backend" in
    postgres|dsql)
      # Isolated local PostgreSQL also exercises the DSQL connector's wire path.
      # IAM authentication and the managed DSQL engine require a live AWS test.
      password="$(openssl rand -hex 24)"
      options=(-e "POSTGRES_PASSWORD=$password")
      if [[ "$backend" == dsql ]]; then options+=(-e POSTGRES_HOST_AUTH_METHOD=trust); fi
      handle=$(docker run --rm -d -p 127.0.0.1::5432 "${options[@]}" docker.io/library/postgres:17-alpine)
      port=$(docker port "$handle" 5432/tcp | head -n 1 | cut -d: -f2)
      for _ in $(seq 1 80); do
        if docker exec "$handle" pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1; then break; fi
        sleep 0.25
      done
      export GANTRY_TEST_DB="postgres://postgres:$password@127.0.0.1:$port/postgres?sslmode=disable"
      if [[ "$backend" == dsql ]]; then
        export GANTRY_TEST_DB="dsql://postgres@127.0.0.1:$port/postgres?region=us-east-1&sslmode=disable"
      fi
      ;;
    spanner)
      handle=$(docker run --rm -d -p 127.0.0.1::9010 gcr.io/cloud-spanner-emulator/emulator:1.5.63@sha256:914500962181ddda88e9a9e4ab58dc2115abbe82920c82989a7e1def05f998a2)
      port=$(docker port "$handle" 9010/tcp | head -n 1 | cut -d: -f2)
      export GANTRY_TEST_DB="spanner://127.0.0.1:$port/projects/gantry/instances/test/databases/gantry?auto_config_emulator=true&dialect=postgresql"
      ;;
    *) echo "unknown test backend" >&2; exit 1 ;;
  esac
  echo "Testing cloud-db/$backend"
  schema
  schema
  if [[ "$backend" == postgres || "$backend" == dsql ]]; then restrict_runtime; fi
  check_database
  if [[ "$backend" == postgres || "$backend" == dsql ]]; then
    [[ "$(pg_admin -Atc 'SELECT (SELECT count(*) FROM gantry_config)+(SELECT count(*) FROM gantry_jobs)+(SELECT count(*) FROM gantry_audit)')" == 0 ]]
  fi
  go test "${test_flags[@]}" -count=1 -timeout=8m -tags=integration -v ./integration
  cleanup
done
