#!/usr/bin/env bash
# The optional provider's Go dependencies stay out of the product module.
set -euo pipefail
cd "$(dirname "$0")"
export GOWORK=off CGO_ENABLED=0
out="$PWD/../../../dist/tools/csi"
mkdir -p "$out"
go build -mod=readonly -trimpath -o "$out/provider" .
go mod verify
driver=$(go list -mod=readonly -m -f '{{.Dir}}' sigs.k8s.io/secrets-store-csi-driver)
test -n "$driver"
# Reuse the manifests from the same checksummed module as the gRPC types.
{
  for name in rbac-secretproviderclass secrets-store.csi.x-k8s.io_secretproviderclasses \
    secrets-store.csi.x-k8s.io_secretproviderclasspodstatuses csidriver secrets-store-csi-driver; do
    echo '---'
    sed -e '1{/^---$/d;}' -e 's/--enable-secret-rotation=false/--enable-secret-rotation=true/' \
      -e 's/--rotation-poll-interval=2m/--rotation-poll-interval=5s/' "$driver/deploy/$name.yaml"
    echo
  done
} > "$out/driver.yaml"
grep -q -- '--enable-secret-rotation=true' "$out/driver.yaml"
grep -q -- '--rotation-poll-interval=5s' "$out/driver.yaml"
