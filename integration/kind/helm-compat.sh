#!/usr/bin/env bash
# Exercise the same rollout using two Helm SDK versions. No edits to the
# product's module, source tree, chart or published build artifacts.
set -euo pipefail
umask 077
cd "$(dirname "$0")/../.."
export GOWORK=off CGO_ENABLED=0
work=$(mktemp -d -t gantry-helm-XXXXXXXX)
trap 'rm -rf -- "$work"' EXIT
mkdir "$work/dist"
cp go.mod "$work/test.mod"
cp go.sum "$work/test.sum"
go mod edit -modfile="$work/test.mod" -require=helm.sh/helm/v4@v4.2.4
cat >> "$work/test.sum" <<'SUMS'
helm.sh/helm/v4 v4.2.4 h1:qIysMI0JpTC4WXf3AQ99V6rZGT0+gO0Ww8IOnnUnaZk=
helm.sh/helm/v4 v4.2.4/go.mod h1:ZP8nFdYe7jG1PTQelKzQXQ7m09/ruhMTrpDAf+OL5ms=
SUMS

# 4.2 has no RenderWithContext. Only the previous test binary uses its older
# method, still under Gantry's cancellable renderer subprocess.
sed 's/e\.RenderWithContext(ctx, chart, params)/e.Render(chart, params)/' internal/gantry/render.go > "$work/render.go"
grep -Fq 'e.Render(chart, params)' "$work/render.go"
jq -n --arg src "$PWD/internal/gantry/render.go" --arg f "$work/render.go" \
  '{Replace:{($src):$f}}' > "$work/overlay.json"
go build -trimpath -mod=readonly -modfile="$work/test.mod" -overlay="$work/overlay.json" \
  -ldflags="-s -w -X gantry/internal/gantry.version=0.2.0" -o "$work/dist/gantry" ./cmd/gantry

check_helm() {
  local found
  found=$(go version -m "$1" | awk '$2 == "helm.sh/helm/v4" {print $3}')
  printf '%s uses Helm %s\n' "$("$1" version)" "$found"
  [[ "$found" == "$2" ]]
}
check_helm "$work/dist/gantry" v4.2.4
check_helm dist/candidate v4.3.3
check_helm dist/tools/unready v4.3.3

cp -R deploy examples Dockerfile .dockerignore "$work/"
ln -s "$PWD/dist/tools" "$work/dist/tools"
ln -s "$PWD/dist/charts" "$work/dist/charts"
ln -s "$PWD/dist/candidate" "$work/dist/candidate"
# Eliminate controller version input from the test. The initial chart relies
# only on the Helm SDK's real capabilities. The second commit pins the port.
for path in "$work"/examples/local/chart/templates/{workload,config}.yaml; do
  sed -i 's/"<0.3.0-0" .Values.global.gantry.controllerVersion/"<4.3.0-0" .Capabilities.HelmVersion.Version/g' "$path"
  grep -Fq '.Capabilities.HelmVersion.Version' "$path"
  if grep -Fq 'controllerVersion' "$path"; then exit 1; fi
done
runner="$PWD/integration/kind/run.sh"
cd "$work"
"$runner"
