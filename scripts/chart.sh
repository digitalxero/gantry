#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
helm=dist/tools/helm
mkdir -p dist/charts

render() {
  local name=$1
  shift
  "$helm" lint --strict "${args[@]}" "$@"
  "$helm" template gantry "${args[@]}" "$@" >"dist/charts/$name.yaml"
  awk '/^  gantry.yaml: \|/{f=1;next} f&&/^    /{sub(/^    /,""); print;next} f{exit}' "dist/charts/$name.yaml" >"dist/charts/$name-config.yaml"
  dist/gantry check -config "dist/charts/$name-config.yaml"
}

reject() {
  if "$helm" template gantry "${args[@]}" "$@" >/dev/null 2>&1; then
    echo "chart accepted invalid $mode settings ($*)" >&2
    exit 1
  fi
}

for mode in hub controller; do
  args=(deploy/gantry --namespace gantry-system -f "deploy/examples/$mode.yaml")
  render "$mode"
  image="registry.gitlab.com/digitalxero/gantry@sha256:$(printf '%064d' 1)"
  render "$mode-published" --set-string "image=$image" --set candidates=null
  grep -Fq 'name: gantry-upgrade' "dist/charts/$mode-published.yaml"
  grep -Fq 'resourceNames: ["gantry"]' "dist/charts/$mode-published.yaml"
  if [[ $mode == hub ]]; then
    grep -Fq 'mode: kubernetes' dist/charts/hub-published-config.yaml
    grep -Fq 'resources: ["statefulsets"]' dist/charts/hub-published.yaml
  else
    grep -Fq 'gitlab: true' dist/charts/controller-published-config.yaml
    render controller-review --set-string "image=$image" --set candidates=null,previewOnly=true
    if grep -Fq 'name: gantry-upgrade' dist/charts/controller-review.yaml; then exit 1; fi
  fi
  render "$mode-offline" --set-string "image=$image" --set candidates=null,releaseUpdates=false
  if grep -Fq 'name: gantry-upgrade' "dist/charts/$mode-offline.yaml"; then exit 1; fi
  for provider in aws-private-ca google-cas cert-manager external-secret; do
    render "$mode-$provider" -f "deploy/examples/$provider.yaml" --set-string controllerTLSSecret="$mode-issued"
  done
  render "$mode-azure-key-vault" -f deploy/examples/azure-key-vault.yaml --set-string controllerPKI.secretProviderClass="$mode-vault"
  reject --set replicas=1
  reject --set image=gantry:latest
  for value in controllerTrustDomain= controllerTrustDomain=bad/name controllerPKI.mode=off \
      "controllerTLSSecret=$(awk '/^credentialsSecret:/ {print $2}' "deploy/examples/$mode.yaml")" \
      config.controllerTLS.insecureSkipVerify=true controllerPKI.secretProviderClass=wrong \
      controllerPKI.trustBundleSecret=wrong controllerPKI.issuerRef.name=wrong; do
    reject --set-string "$value"
  done
  reject --set-string controllerPKI.mode=secret,controllerTLSSecret=
  reject --set-string controllerPKI.mode=csi,controllerTLSSecret=
  for value in issuerRef.name= issuerRef.kind= issuerRef.group= trustBundleSecret= trustBundleSecret=tls; do
    reject -f deploy/examples/aws-private-ca.yaml --set-string "controllerTLSSecret=tls,controllerPKI.$value"
  done
  if [[ "$mode" == hub ]]; then
    reject --set-string controllerPKI.serverName=
    render hub-ip -f deploy/examples/cert-manager.yaml --set-string controllerTLSSecret=hub-ip,controllerPKI.serverName=127.0.0.1
  else
    reject --set-string controllerTLSSecret=
    if grep -q 'rolloutscales' dist/charts/controller.yaml; then
      echo "fixed deployments granted access to scale targets" >&2; exit 1
    fi
    render controller-scaling --set-string config.applications.tracking.scaleTarget=tracking,config.prometheus.url=https://metrics.example.org
    grep -Fq 'resourceNames: ["tracking"]' dist/charts/controller-scaling.yaml
    grep -A1 -F 'resources: ["deployments"]' dist/charts/controller-scaling.yaml | grep -F 'verbs: ["list", "watch"]' >/dev/null
    grep -Fq 'resources: ["rolloutscales/status"]' dist/charts/controller-scaling.yaml
    render preview --set previewOnly=true
    grep -q 'previewOnly: true' dist/charts/preview.yaml
    if grep -q 'gantry-upgrade' dist/charts/preview.yaml; then
      echo "preview-only chart granted controller patch access" >&2; exit 1
    fi
  fi
done
node scripts/chart-pki.mjs
"$helm" package deploy/gantry -d dist/charts
