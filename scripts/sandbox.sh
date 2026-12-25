#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
unset KUBECONFIG USE_EXISTING_CLUSTER
export KUBEBUILDER_ASSETS="${KUBEBUILDER_ASSETS:-$(dist/tools/setup-envtest use -p path 1.37.0)}"
go build -o dist/tools/sandbox ./tools/sandbox
export POSTGRES_PASSWORD="$(openssl rand -hex 32)"
handle=$(docker run --rm -d -p 127.0.0.1::5432 -e POSTGRES_PASSWORD docker.io/library/postgres:17-alpine)
trap 'docker rm --force "$handle" >/dev/null || true' EXIT
port=$(docker port "$handle" 5432/tcp | head -n 1 | cut -d: -f2)
export GANTRY_LAB_DB="postgres://postgres:$POSTGRES_PASSWORD@127.0.0.1:$port/postgres?sslmode=disable"
unset POSTGRES_PASSWORD
dist/tools/sandbox "$@"
