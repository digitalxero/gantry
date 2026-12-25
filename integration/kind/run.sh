#!/usr/bin/env bash
# Run in throwaway rootless Podman containers only. Never use an ambient context.
set -euo pipefail
umask 077
rollout_test="${GANTRY_KIND_ROLLOUT:-0}"
service_burst="${GANTRY_KIND_SERVICE_BURST:-0}"
scaling_test="${GANTRY_KIND_SCALING:-0}"
if [[ "$scaling_test" == 1 ]]; then source integration/kind/scaling.sh; fi
if [[ "$service_burst" == 1 || "$scaling_test" == 1 ]]; then rollout_test=1; fi
if [[ "$rollout_test" == 1 ]]; then source integration/kind/rollout.sh; fi

create_cluster() {
  local name="$1" kube="$2"
  local config=()
  if [[ "$service_burst" == 1 ]]; then
    # One hundred application pods coexist during a 50-service A/B update.
    cat > "$LAB/cluster.yaml" <<'YAML'
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
  - role: control-plane
    kubeadmConfigPatches:
      - |
        kind: KubeletConfiguration
        maxPods: 160
YAML
    config+=(--config "$LAB/cluster.yaml")
  fi
  systemd-run --scope --user --quiet -p Delegate=yes kind create cluster --name "$name" --kubeconfig "$kube" --wait 2m "${config[@]}"
  "$kubectl" --kubeconfig "$kube" wait --for=condition=Ready nodes --all --timeout=120s
}

cluster_ip() {
  podman inspect --format '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$1"
}

build_images() {
  mkdir "$LAB/build"
  cp dist/candidate dist/tools/{fixture,unready} "$LAB/build/"
  podman build -q -t "$base/hub:current" .
  printf 'FROM %s/hub:current\nCOPY --chmod=0555 candidate /usr/local/bin/gantry\n' "$base" |
    podman build --pull=never -q -f - -t "$base/candidate:test" "$LAB/build"
  # This image can render, but cannot serve the readiness probe. The
  # intentionally invalid listen address affects only its controller mode.
  printf 'FROM %s/hub:current\nCOPY --chmod=0555 unready /usr/local/bin/gantry\nENV GANTRY_LISTEN=invalid\n' "$base" |
    podman build --pull=never -q -f - -t "$base/unready:test" "$LAB/build"
  printf 'FROM scratch\nCOPY --chmod=0555 fixture /fixture\nUSER 65532:65532\nENTRYPOINT ["/fixture"]\n' |
    podman build -q -f - -t "$base/fixture:test" "$LAB/build"
  local img node name ref archive
  for img in hub:current candidate:test unready:test fixture:test; do
    name="${img%:*}"
    archive="$LAB/$name.tar"
    podman save --format docker-archive "$base/$img" > "$archive"
    for node in "${nodes[@]}"; do
      podman exec -i "$node" ctr -n k8s.io images import --base-name "$base/$name" --digests - < "$archive" >/dev/null
      ref=$(podman exec "$node" crictl inspecti "$base/$img" |
        jq -er --arg repo "$base/$name@" '.status.repoDigests[] | select(startswith($repo))')
      if [[ -f "$LAB/$name.image" ]]; then
        [[ "$ref" == "$(cat "$LAB/$name.image")" ]]
      fi
      printf '%s\n' "$ref" > "$LAB/$name.image"
      [[ "$(podman exec "$node" crictl inspecti "$ref" | jq -er '.status.id')" == "sha256:$(podman image inspect "$base/$img" --format '{{.Id}}')" ]]
    done
  done
}

prepare_repository() {
  local tree="$LAB/tree"
  mkdir "$tree"
  cp -R examples/local/{chart,defaults.yaml,environments} "$tree"
  cat >> "$tree/environments/dev.yaml" <<EOF
workload:
  enabled: true
  image: $(cat "$LAB/fixture.image")
  httpCheck: true
EOF
  export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
  git -C "$tree" init -q --initial-branch=main
  git -C "$tree" add --all
  git -C "$tree" -c user.name=Shipping -c user.email=shipping@example.org commit -qm "Deploy parcel tracker"
  git -C "$tree" rev-parse HEAD > "$LAB/first"
  if [[ "$rollout_test" == 1 ]]; then rollout_commits; fi
  printf '  pinPort: true\n' >> "$tree/environments/dev.yaml"
  git -C "$tree" -c user.name=Shipping -c user.email=shipping@example.org commit -qam "Pin the server port"
  git -C "$tree" rev-parse HEAD > "$LAB/fixed"
  git clone -q --bare --no-local "$tree" "$LAB/repo.git"
  git -C "$LAB/repo.git" update-server-info
  # The gateway is unprivileged and receives a read-only bind mount.
  chmod -R a+rX "$LAB/repo.git"
}

prepare_network() {
  local node_ip second_ip
  node_ip=$(cluster_ip "$A-control-plane")
  second_ip=$(cluster_ip "${nodes[-1]}")
  [[ -n "$node_ip" ]]
  controller_url="https://$node_ip:30443"
  if [[ "$pki" == secret || "$pki" == csi ]]; then dist/tools/fixture pki "$LAB/pki" "$node_ip"; fi
  podman run --rm -d --name "$net-gateway" --network "$net" -p 127.0.0.1::8443 \
    -e "ROLLOUT_TEST=$rollout_test" -e "SECOND_NODE=$second_ip" -v "$LAB/repo.git:/git:ro" "$base/fixture:test" gateway "http://$node_ip:30180" >/dev/null
  for _ in $(seq 1 50); do
    podman logs "$net-gateway" 2>/dev/null | sed -n '/BEGIN CERTIFICATE/,/END CERTIFICATE/p' > "$LAB/ca.crt"
    if grep -q 'END CERTIFICATE' "$LAB/ca.crt"; then break; fi
    sleep 0.2
  done
  local password
  password=$(openssl rand -hex 32)
  printf 'POSTGRES_PASSWORD=%s\n' "$password" > "$LAB/pg.env"
  podman run --rm -d --name "$net-db" --network "$net" --env-file "$LAB/pg.env" docker.io/library/postgres:17-alpine >/dev/null
  for _ in $(seq 1 80); do
    if podman exec "$net-db" pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1; then break; fi
    sleep 0.25
  done
  local key
  for key in GANTRY_OPERATOR GANTRY_PUSH_SECRET GANTRY_PARCEL_PUSH_SECRET GANTRY_WAKE_SECRET GANTRY_DEV_0 GANTRY_DEV_1; do
    printf '%s=%s\n' "$key" "$(openssl rand -hex 32)"
  done > "$LAB/hub.env"
  if [[ "$pki" == managed ]]; then printf 'GANTRY_CA_KEY=%s\n' "$(openssl rand -hex 32)" >> "$LAB/hub.env"; fi
  printf 'GANTRY_DATABASE_URL=postgres://postgres:%s@%s/postgres?sslmode=disable\n' "$password" "$(cluster_ip "$net-db")" >> "$LAB/hub.env"
}

set_endpoints() {
  local port
  port=$(podman port "$net-gateway" 8443/tcp | cut -d: -f2)
  public="https://$(cluster_ip "$net-gateway"):8443"
  admin="https://127.0.0.1:$port"
  printf 'Authorization: Bearer %s\n' "$(sed -n 's/^GANTRY_OPERATOR=//p' "$LAB/hub.env")" > "$LAB/operator"
  curl -fsS --noproxy '*' --cacert "$LAB/ca.crt" "$admin/repository/info/refs" |
    grep -q "$(cat "$LAB/fixed")"
}

pki_values() {
  echo 'controllerPKI:'
  printf '  mode: %s\n  serverName: "%s"\n' "$pki" "$(cluster_ip "$A-control-plane")"
  if [[ "$pki" == managed ]]; then
    echo '  lifetime: 90s'
  elif [[ "$pki" == certManager ]]; then
    echo '  trustBundleSecret: peer-roots'
    echo '  issuerRef: {group: cert-manager.io, kind: Issuer, name: lab}'
  fi
}

# Run the actual CSI driver with a local provider in each disposable node.
# Only copy the test leaf identities needed by that node. No cloud access.
setup_csi() {
  local i node role
  for i in "${!nodes[@]}"; do
    node="${nodes[$i]}"
    local k=("$kubectl" --kubeconfig "${targets[$i]}")
    "${k[@]}" apply -f dist/tools/csi/driver.yaml
    podman exec "$node" mkdir -p /var/run/secrets-store-csi-providers /gantry-pki
    local roles=()
    if ((i == 0)); then roles+=(hub dev-0); fi
    if ((i == 1 || ${#nodes[@]} == 1)); then roles+=(dev-1 replacement); fi
    for role in "${roles[@]}"; do
      podman cp "$LAB/pki/$role" "$node:/gantry-pki/$role"
    done
    podman cp dist/tools/csi/provider "$node:/gantry-provider"
    podman exec -d "$node" /gantry-provider
    "${k[@]}" -n kube-system rollout status daemonset/csi-secrets-store --timeout=180s
    "${k[@]}" wait --for=condition=Established crd/secretproviderclasses.secrets-store.csi.x-k8s.io
    podman exec "$node" test -S /var/run/secrets-store-csi-providers/gantry-test.sock
  done
}

install_release() {
  local kube="$1" ns="$2" role="$3" values="$4"
  local extra=()
  if [[ "$pki" == csi ]]; then
    local peer=hub
    if [[ "$role" == hub ]]; then peer=controllers; fi
    sed -e "s/namespace: gantry-system/namespace: $ns/" \
      -e "s/gantry-dev-0-/gantry-$role-/g" -e "s/gantry-hub-trust/gantry-$peer-trust/" \
      -e "s/<managed-identity-client-id>/fixture-$role/" \
      deploy/examples/azure-key-vault-class.yaml > "$LAB/$role-class.yaml"
    "$kubectl" --kubeconfig "$kube" apply --dry-run=server -f "$LAB/$role-class.yaml"
    sed 's/provider: azure/provider: gantry-test/' "$LAB/$role-class.yaml" |
      "$kubectl" --kubeconfig "$kube" apply -f -
    extra=(-f deploy/examples/azure-key-vault.yaml --set-string "controllerPKI.secretProviderClass=gantry-$role-tls")
  fi
  if [[ "$rollout_test" == 1 && -f "$LAB/extra-$role.yaml" ]]; then extra+=(-f "$LAB/extra-$role.yaml"); fi
  helm upgrade --install gantry "$chart" --namespace "$ns" --kubeconfig "$kube" -f "$values" "${extra[@]}" --wait --timeout 3m
}

setup_cert_manager() {
  # Install the upstream release only inside the disposable cluster(s).
  local kube role
  curl -fsSL --retry 3 https://github.com/cert-manager/cert-manager/releases/download/v1.22.0/cert-manager.yaml -o "$LAB/cert-manager.yaml"
  echo "31988d40b809e2a07393c3fbcb954601bc262fb50e2c6bfb394f8acf57a348fd  $LAB/cert-manager.yaml" | sha256sum -c -
  for kube in "$LAB/a" "$LAB/b"; do
    if [[ ! -f "$kube" ]]; then continue; fi
    "$kubectl" --kubeconfig "$kube" apply --server-side -f "$LAB/cert-manager.yaml" >/dev/null
    "$kubectl" --kubeconfig "$kube" -n cert-manager wait --for=condition=Available deployment --all --timeout=180s
  done
  # Each namespaced test issuer has a distinct CA. Only the public
  # certificates cross the boundary between the hub and controller clusters.
  for role in gantry-hub controller-0 controller-1; do
    openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 3 \
      -subj "/CN=Lab $role" -addext 'basicConstraints=critical,CA:TRUE,pathlen:0' \
      -addext 'keyUsage=critical,keyCertSign' -keyout "$LAB/$role.key" -out "$LAB/$role.crt"
  done
  cat "$LAB/controller-0.crt" "$LAB/controller-1.crt" > "$LAB/controllers.crt"
}

install_issuer() {
  local ns="$2" ca=gantry-hub
  local k=("$kubectl" --kubeconfig "$1" -n "$ns")
  if [[ "$ns" == gantry-hub ]]; then ca=controllers; fi
  "${k[@]}" create secret generic peer-roots --from-file="ca.crt=$LAB/$ca.crt"
  "${k[@]}" create secret tls lab-ca --key "$LAB/$ns.key" --cert "$LAB/$ns.crt"
  for _ in $(seq 1 24); do
    if printf '%s\n' 'apiVersion: cert-manager.io/v1' 'kind: Issuer' 'metadata: {name: lab}' 'spec: {ca: {secretName: lab-ca}}' |
      "${k[@]}" apply --server-side -f -; then break; fi
    sleep 2
  done
  "${k[@]}" wait --for=condition=Ready issuer/lab --timeout=1m
}

assert_managed() {
  local i before actual original
  for i in 0 1; do
    local k=("$kubectl" --kubeconfig "${targets[$i]}" -n "controller-$i")
    before=$(controller_pods "$i")
    original=$(jq -r '.certificate' "$LAB/identity-$i.json" | openssl x509 -pubkey -noout)
    for _ in $(seq 1 55); do
      actual=$("${k[@]}" get secret controller-tls -o json | jq -r '.data["identity.json"]' | base64 -d | jq -r '.certificate' | openssl x509 -pubkey -noout)
      if [[ "$original" != "$actual" ]]; then break; fi
      sleep 2
    done
    [[ "$original" != "$actual" ]]
    [[ "$before" == "$(controller_pods "$i")" ]]
    "${k[@]}" get pods -o json | jq -e '.items|length==2 and all(.[].status.containerStatuses[]; .ready and .restartCount==0)' >/dev/null
    hub_request fleet | jq -e --arg id "dev-$i" 'any(.audit[]; .cluster==$id and .action=="certificate.renewed")' >/dev/null
  done
  "$kubectl" --kubeconfig "$LAB/a" -n gantry-hub get pods -o json |
    jq -e '.items|length==2 and all(.[].status.containerStatuses[]; .ready and .restartCount==0)' >/dev/null
  echo "Both enrolled controller keys rotated in place. Four controller pods and both hub pods remained ready without restarts."
}

assert_cert_manager() {
  local k=("$kubectl" --kubeconfig "${targets[1]}" -n controller-1)
  local prior current before
  before=$(controller_pods 1)
  prior=$("${k[@]}" get secret controller-tls -o json | jq -r '.data["tls.crt"]' | base64 -d | openssl x509 -pubkey -noout)
  # Removing the leaf Secret in this test forces cert-manager to reissue it.
  "${k[@]}" delete secret controller-tls
  "${k[@]}" wait --for=create secret/controller-tls --timeout=120s
  "${k[@]}" wait --for=condition=Ready certificate/gantry-controller-tls --timeout=120s
  current=$("${k[@]}" get secret controller-tls -o json | jq -r '.data["tls.crt"]' | base64 -d | openssl x509 -pubkey -noout)
  [[ "$prior" != "$current" ]]
  "${k[@]}" annotate pods --all gantry.dev/test-rotation=issued --overwrite
  "${k[@]}" wait --for=condition=Ready pod --all --timeout=120s
  [[ "$before" == "$(controller_pods 1)" ]]
  echo "cert-manager issued all three identities and replaced the dev-1 key without restarting either replica."
}

install_hub() {
  local kube="$LAB/a"
  local k=("$kubectl" --kubeconfig "$kube")
  "${k[@]}" create namespace gantry-hub
  "${k[@]}" -n gantry-hub create secret generic hub --from-env-file="$LAB/hub.env"
  if [[ "$pki" == secret ]]; then "${k[@]}" -n gantry-hub create secret generic hub-tls --from-file="$LAB/pki/hub"; fi
  if [[ "$pki" == certManager ]]; then install_issuer "$kube" gantry-hub; fi
  grep '^GANTRY_DATABASE_URL=' "$LAB/hub.env" > "$LAB/migrate.env"
  "${k[@]}" -n gantry-hub create secret generic schema --from-env-file="$LAB/migrate.env"
  cat > "$LAB/hub.yaml" <<EOF
mode: hub
image: $(cat "$LAB/hub.image")
credentialsSecret: hub
controllerTrustDomain: fleet.example.org
migrationSecret: schema
config:
  revision: 1
  publicURL: $public
  databaseEnv: GANTRY_DATABASE_URL
  clusters:
    dev-0: {group: development, production: false, tokenEnv: GANTRY_DEV_0, labels: {environment: dev}}
    dev-1: {group: development, production: false, tokenEnv: GANTRY_DEV_1, labels: {environment: dev}}
  applications:
    tracking:
      repository: shipping/parcel-tracker
      ref: refs/heads/main
      selector: {environment: dev}
      webhookSecretEnv: GANTRY_PUSH_SECRET
  users:
    operator: {tokenEnv: GANTRY_OPERATOR}
  roles:
    operators:
      users: ['user:operator']
      groups: [development]
      applications: ['*']
      actions: [view, deploy, labels, preview, upgrade, enroll]
    webhook:
      users: ['hook:tracking']
      groups: [development]
      applications: [tracking]
      actions: [deploy]
EOF
  if [[ "$pki" != managed ]]; then echo 'controllerTLSSecret: hub-tls' >> "$LAB/hub.yaml"; fi
  pki_values >> "$LAB/hub.yaml"
  install_release "$kube" gantry-hub hub "$LAB/hub.yaml"
  "${k[@]}" -n gantry-hub patch service gantry --type=json -p='[{"op":"add","path":"/spec/type","value":"NodePort"},{"op":"add","path":"/spec/ports/0/nodePort","value":30180}]'
  "${k[@]}" -n gantry-hub patch service gantry-control --type=json -p='[{"op":"add","path":"/spec/type","value":"NodePort"},{"op":"add","path":"/spec/ports/0/nodePort","value":30443}]'
  curl --retry 15 --retry-all-errors --retry-delay 1 --noproxy '*' --cacert "$LAB/ca.crt" -fsS "$admin/readyz"
}

install_controller() {
  local i="$1" kube="$2" ns="controller-$1"
  local k=("$kubectl" --kubeconfig "$kube")
  "${k[@]}" create namespace "$ns"
  "${k[@]}" create namespace "shipping-$i"
  grep "^GANTRY_DEV_$i=" "$LAB/hub.env" > "$LAB/controller-$i.env"
  "${k[@]}" -n "$ns" create secret generic controller --from-env-file="$LAB/controller-$i.env"
  case "$pki" in
    managed)
      GANTRY_OPERATOR=$(sed -n 's/^GANTRY_OPERATOR=//p' "$LAB/hub.env") SSL_CERT_FILE="$LAB/ca.crt" \
        dist/gantry enroll -hub "$admin" -cluster "dev-$i" -trust-domain fleet.example.org -out "$LAB/identity-$i.json"
      "${k[@]}" -n "$ns" create secret generic controller-tls --from-file="identity.json=$LAB/identity-$i.json"
      ;;
    secret) "${k[@]}" -n "$ns" create secret generic controller-tls --from-file="$LAB/pki/dev-$i" ;;
    certManager) install_issuer "$kube" "$ns" ;;
  esac
  "${k[@]}" -n "$ns" create configmap gateway-ca --from-file="$LAB/ca.crt"
  cat > "$LAB/controller-$i.yaml" <<EOF
mode: controller
image: $(cat "$LAB/hub.image")
credentialsSecret: controller
controllerTLSSecret: controller-tls
controllerTrustDomain: fleet.example.org
trustedCAConfigMap: gateway-ca
config:
  cluster: dev-$i
  hubURL: $controller_url
  tokenEnv: GANTRY_DEV_$i
  applications:
    tracking:
      repository: shipping/parcel-tracker
      ref: refs/heads/main
      url: $public/repository
      namespace: shipping-$i
      chart: chart
      valueFiles: [defaults.yaml, 'environments/{environment}.yaml']
candidates:
  0.3.0:
    image: $(cat "$LAB/candidate.image")
    sha256: $(sha256sum dist/candidate | cut -d' ' -f1)
  0.3.1:
    image: $(cat "$LAB/unready.image")
    sha256: $(sha256sum "$LAB/build/unready" | cut -d' ' -f1)
EOF
  pki_values >> "$LAB/controller-$i.yaml"
  install_release "$kube" "$ns" "dev-$i" "$LAB/controller-$i.yaml"
}

hub_request() {
  local path="$1"
  shift
  curl --noproxy '*' --silent --show-error --fail-with-body --cacert "$LAB/ca.crt" \
    --max-time 30 -H "@$LAB/operator" -H 'Content-Type: application/json' "$admin/api/v1/$path" "$@"
}

await_release() {
  local receipt="$1" count="$2" expected="$3" release jobs
  release=$(jq -er '.release' <<<"$receipt")
  for _ in $(seq 1 180); do
    jobs=$(hub_request fleet | jq -c --arg id "$release" '[.jobs[] | select(.release==$id)]')
    if [[ "$expected" == rolled_back ]] && jq -e 'length==1 and .[0].status=="failed" and .[0].result.code=="rolled_back"' <<<"$jobs" >/dev/null; then
      printf '%s\n' "$jobs"
      return 0
    fi
    if jq -e 'any(.[]; .status=="failed")' <<<"$jobs" >/dev/null; then
      jq '[.[] | {cluster,kind,status,code:.result.code}]' <<<"$jobs" >&2
      return 1
    fi
    if jq -e --argjson n "$count" --arg code "$expected" \
      'length==$n and all(.[]; .status=="succeeded" and .result.code==$code)' <<<"$jobs" >/dev/null; then
      printf '%s\n' "$jobs"
      return 0
    fi
    sleep 1
  done
  echo "Timed out waiting for release $release" >&2
  return 1
}

push_event() {
  local app="${1:-tracking}" revision="${2:-$(cat "$LAB/first")}" before="${3:-}" payload signature
  payload=$(jq -nc --arg sha "$revision" --arg before "$before" '{repository:{full_name:"shipping/parcel-tracker"},ref:"refs/heads/main",before:(if $before=="" then ("0"*40) else $before end),after:$sha}')
  signature=$(node --input-type=module - "$LAB/hub.env" "$payload" "$app" <<'NODE'
import { createHmac } from 'node:crypto'
import { readFileSync } from 'node:fs'
const service = /^freight-([0-9]{2})$/.exec(process.argv[4])
const field = service ? new RegExp('^GANTRY_FREIGHT_' + service[1] + '=(.+)$', 'm')
  : process.argv[4] === 'parcel' ? /^GANTRY_PARCEL_PUSH_SECRET=(.+)$/m : /^GANTRY_PUSH_SECRET=(.+)$/m
const key = readFileSync(process.argv[2], 'utf8').match(field)[1]
console.log(createHmac('sha256', key).update(process.argv[3]).digest('hex'))
NODE
)
  curl --noproxy '*' --silent --show-error --fail-with-body --cacert "$LAB/ca.crt" --max-time 30 \
    -H "X-Hub-Signature-256: sha256=$signature" -H 'X-GitHub-Event: push' -H 'Content-Type: application/json' \
    --data-binary "$payload" "$admin/api/v1/hooks/github/$app"
}

check_app() {
  local i="$1" pod
  local k=("$kubectl" --kubeconfig "${targets[$i]}")
  "${k[@]}" -n "shipping-$i" rollout status deployment/tracking --timeout=1m
  pod=$("${k[@]}" -n "shipping-$i" get pod -l app=tracking -o jsonpath='{.items[0].metadata.name}')
  "${k[@]}" get --raw "/api/v1/namespaces/shipping-$i/pods/$pod:8080/proxy/readyz" | grep -Fx "ready dev"
}

controller_pods() {
  local i="$1"
  "$kubectl" --kubeconfig "${targets[$i]}" -n "controller-$i" get pods -l app.kubernetes.io/component=controller -o json |
    jq -cer '[.items[] | select(.metadata.deletionTimestamp==null) | {uid:.metadata.uid,image:.spec.containers[0].image,ready:.status.containerStatuses[0].ready}] | sort_by(.uid)'
}

check_versions() {
  local i="$1" version="$2" image="$3" pod
  local k=("$kubectl" --kubeconfig "${targets[$i]}" -n "controller-$i")
  controller_pods "$i" | jq -e --arg ref "$image" 'length==2 and all(.[]; .ready and .image==$ref)' >/dev/null
  while read -r pod; do
    [[ "$("${k[@]}" exec "$pod" -c controller -- gantry version)" == "$version" ]]
  done < <("${k[@]}" get pod -l app.kubernetes.io/component=controller -o json | jq -r '.items[]|select(.metadata.deletionTimestamp==null)|.metadata.name')
}

send_initial() {
  local sent
  sent=$(push_event)
  jq -e '.clusters==["dev-0","dev-1"] and (.duplicate|not)' <<<"$sent" >/dev/null
  push_event | jq -e --arg id "$(jq -er .release <<<"$sent")" '.duplicate and .release==$id' >/dev/null
  await_release "$sent" 2 applied >/dev/null
  check_app 0
  check_app 1
  echo "Both services answered on the port supplied by the installed chart."
}

preview_change() {
  local preview jobs sequence status
  preview=$(hub_request clusters/dev-0/previews --data '{"candidate":"0.3.0"}')
  jobs=$(await_release "$preview" 1 changes_found)
  jq -e 'any(.[0].result.report.changes[]; .kind=="removed" and .field=="/spec/template/spec/containers/tracker/env/SERVER_PORT")' <<<"$jobs" >/dev/null
  sequence=$(jq -er '.[0].seq' <<<"$jobs")
  status=$(curl --noproxy '*' --silent --show-error --cacert "$LAB/ca.crt" --max-time 30 \
    -o /dev/null -w '%{http_code}' -H "@$LAB/operator" -H 'Content-Type: application/json' \
    --data "{\"preview\":$sequence,\"confirmCluster\":\"dev-0\"}" "$admin/api/v1/clusters/dev-0/upgrades")
  [[ "$status" == 409 ]]
  echo "The candidate removed SERVER_PORT. Gantry blocked the upgrade."
}

pin_port() {
  local plan fixed receipt
  fixed=$(cat "$LAB/fixed")
  plan=$(hub_request plans --data "$(jq -nc --arg sha "$fixed" '{application:"tracking",revision:$sha,selector:"selector: {environment: dev}"}')")
  jq -e '[.targets[].id]==["dev-0","dev-1"]' <<<"$plan" >/dev/null
  receipt=$(hub_request "plans/$(jq -er .id <<<"$plan")/approve" --data '{}')
  await_release "$receipt" 2 applied >/dev/null
  echo "Deployed the pinned port to both targets."
}

upgrade_one() {
  local version="$1" outcome="$2"
  local preview jobs seq receipt
  preview=$(hub_request clusters/dev-0/previews --data "{\"candidate\":\"$version\"}")
  jobs=$(await_release "$preview" 1 unchanged)
  seq=$(jq -er '.[0].seq' <<<"$jobs")
  receipt=$(hub_request clusters/dev-0/upgrades --data "{\"preview\":$seq,\"confirmCluster\":\"dev-0\"}")
  jq -e '.clusters==["dev-0"]' <<<"$receipt" >/dev/null
  await_release "$receipt" 1 "$outcome" | jq -cr '.[0] | {cluster,status,attempts,code:.result.code}'
  "$kubectl" --kubeconfig "$LAB/a" -n controller-0 rollout status deploy/gantry --timeout=1m
}


assert_roles() {
  local k=("$kubectl" --kubeconfig "$LAB/a" auth can-i --as=system:serviceaccount:controller-0:gantry)
  "${k[@]}" -n controller-0 patch deployment/gantry --quiet
  [[ "$("${k[@]}" -n controller-1 patch deployment/gantry || true)" == no ]]
  [[ "$("${k[@]}" -n shipping-1 create deployments || true)" == no ]]
  [[ "$("${k[@]}" -n shipping-0 get secrets || true)" == no ]]
  [[ "$("${k[@]}" -n controller-0 list secrets || true)" == no ]]
  [[ "$("${k[@]}" -n controller-0 get secret/controller || true)" == no ]]
  [[ "$("${k[@]}" -n controller-0 create secrets || true)" == no ]]
  [[ "$("${k[@]}" -n controller-1 update secret/controller-tls || true)" == no ]]
  for action in get update; do
    if [[ "$pki" == managed ]]; then
      "${k[@]}" -n controller-0 "$action" secret/controller-tls --quiet
    else
      [[ "$("${k[@]}" -n controller-0 "$action" secret/controller-tls || true)" == no ]]
    fi
  done
  echo "Controller Role permits its own upgrade and denies unrelated deployments and Secrets."
}

assert_tls() {
  if [[ "$pki" == managed ]]; then assert_managed; return; fi
  local i
  for i in 0 1; do
    "$kubectl" --kubeconfig "${targets[$i]}" -n "controller-$i" get deployment gantry -o json |
      jq -e '.spec.template.spec | any(.containers[0].volumeMounts[]; .name=="controller-tls" and .readOnly and (has("subPath")|not))
        and all(.initContainers[].volumeMounts[]; .name!="controller-tls")' >/dev/null
  done
  "$kubectl" --kubeconfig "$LAB/a" -n gantry-hub get statefulset gantry -o json |
    jq -e '.spec.template.spec | any(.containers[0].volumeMounts[]; .name=="controller-tls" and .readOnly)
      and all(.initContainers[].volumeMounts[]; .name!="controller-tls")' >/dev/null
  if [[ "$pki" == certManager ]]; then assert_cert_manager; return; fi
  local k=("$kubectl" --kubeconfig "${targets[1]}" -n controller-1)
  local before selector=app.kubernetes.io/component=controller
  before=$(controller_pods 1)
  # Change only dev-1. The CSI provider switches complete test snapshots
  # when kubelet republishes the volume. Never put a real key on the CLI.
  if [[ "$pki" == csi ]]; then
    podman exec "${nodes[-1]}" sh -c 'echo broken > /gantry-pki/phase'
  else
    "${k[@]}" patch secret controller-tls --type=merge -p='{"stringData":{"tls.key":"invalid"}}'
  fi
  "${k[@]}" annotate pods -l "$selector" gantry.dev/test-rotation=broken
  "${k[@]}" wait --for=condition=Ready=false pod -l "$selector" --timeout=150s
  if [[ "$pki" == csi ]]; then
    podman exec "${nodes[-1]}" sh -c 'echo issued > /gantry-pki/phase'
  else
    "${k[@]}" create secret generic controller-tls --from-file="$LAB/pki/replacement" --dry-run=client -o json |
      jq '{data}' | "${k[@]}" patch secret controller-tls --type=merge --patch-file=/dev/stdin
  fi
  "${k[@]}" annotate pods -l "$selector" gantry.dev/test-rotation=issued --overwrite
  "${k[@]}" wait --for=condition=Ready pod -l "$selector" --timeout=150s
  [[ "$before" == "$(controller_pods 1)" ]]
  "${k[@]}" get pods -l "$selector" -o json | jq -e 'all(.items[].status.containerStatuses[]; .restartCount==0)' >/dev/null
  echo "Both replicas rejected the broken key and recovered with a newly issued identity without a restart."
}

verify_upgrade() {
  local before_0 before_1
  before_0=$(controller_pods 0)
  before_1=$(controller_pods 1)
  check_versions 0 "$(dist/gantry version)" "$(cat "$LAB/hub.image")"
  check_versions 1 "$(dist/gantry version)" "$(cat "$LAB/hub.image")"
  send_initial
  preview_change
  [[ "$before_0" == "$(controller_pods 0)" ]]
  pin_port
  # Shorten the real Deployment controller's failure deadline only in this lab.
  "$kubectl" --kubeconfig "$LAB/a" -n controller-0 patch deployment gantry --type=merge -p '{"spec":{"progressDeadlineSeconds":45}}'
  "$kubectl" --kubeconfig "$LAB/a" -n controller-0 rollout status deployment/gantry --timeout=1m
  upgrade_one 0.3.1 rolled_back
  check_versions 0 "$(dist/gantry version)" "$(cat "$LAB/hub.image")"
  check_app 0
  echo "The unready image rolled back to the original digest."
  upgrade_one 0.3.0 upgraded
  check_versions 0 "$(dist/candidate version)" "$(cat "$LAB/candidate.image")"
  check_versions 1 "$(dist/gantry version)" "$(cat "$LAB/hub.image")"
  controller_pods 0 | jq -e --argjson prior "$before_0" '([.[].uid]+[$prior[].uid]) | unique | length==4' >/dev/null
  [[ "$before_1" == "$(controller_pods 1)" ]]
  check_app 0
  check_app 1
  echo "Both dev-0 pods replaced. Both dev-1 pod UIDs and digests stayed unchanged."
}

cleanup() {
  local status=$?
  trap - EXIT
  set +e
  if [[ "$service_burst" == 1 || "$scaling_test" == 1 ]]; then stop_slot_watch; fi
  if (( status != 0 )); then
    if [[ "$scaling_test" == 1 && -s "$LAB/a" ]]; then scaling_diagnostics; fi
    if [[ "$rollout_test" == 1 && -s "$LAB/a" ]]; then rollout_diagnostics; fi
    for kube in "${targets[@]}"; do
      if [[ -s "$kube" ]]; then
        "$kubectl" --kubeconfig "$kube" --request-timeout=5s get pods -A
        "$kubectl" --kubeconfig "$kube" --request-timeout=5s get events -A --sort-by=.lastTimestamp | tail -12
      fi
    done
  fi
  for container in "$net-gateway" "$net-db"; do
    if podman container exists "$container"; then podman rm --force "$container" >/dev/null; fi
  done
  if [[ "${#nodes[@]}" == 2 ]]; then
    kind delete cluster --name "$B" --kubeconfig "$LAB/b"
  fi
  kind delete cluster --name "$A" --kubeconfig "$LAB/a"
  if podman network exists "$net"; then podman network rm "$net"; fi
  for img in candidate:test unready:test hub:current fixture:test prometheus:test keda:test keda-metrics-apiserver:test keda-admission-webhooks:test; do
    if podman image exists "$base/$img"; then podman image rm "$base/$img" >/dev/null; fi
  done
  rm -rf -- "$LAB"
  exit "$status"
}

main() {
  export XDG_RUNTIME_DIR="${XDG_RUNTIME_DIR:-/run/user/$(id -u)}"
  export PATH="$PWD/dist/tools:$PATH"
  for command in podman systemd-run curl jq openssl node kind helm; do command -v "$command" >/dev/null; done
  [[ "$(podman info --format '{{.Host.Security.Rootless}} {{.Host.CgroupsVersion}}')" == "true v2" ]] || {
    echo 'Use rootless Podman with cgroup v2 for this test.' >&2; exit 1
  }
  local pki="${GANTRY_KIND_PKI:-managed}"
  [[ "$pki" == managed || "$pki" == secret || "$pki" == certManager || "$pki" == csi ]]
  if [[ "$pki" == csi && ( ! -x dist/tools/csi/provider || ! -s dist/tools/csi/driver.yaml ) ]]; then
    echo 'Build the disposable CSI provider with GANTRY_KIND_PKI=csi task e2e.' >&2
    exit 1
  fi
  local count="${GANTRY_KIND_CLUSTERS:-1}"
  [[ "$count" == 1 || "$count" == 2 ]]
  [[ "$service_burst" != 1 || "$count" == 1 ]]
  [[ "$scaling_test" != 1 || ( "$count" == 1 && "$service_burst" == 0 ) ]]
  chart="dist/charts/gantry-$(awk '/^version:/ {print $2}' deploy/gantry/Chart.yaml).tgz"
  test -s "$chart"
  kubectl="${KUBEBUILDER_ASSETS:-$(setup-envtest use -p path 1.37.0)}/kubectl"
  net="gantry-$(openssl rand -hex 8)"
  base="localhost/$net"
  A="$net-a"
  B="$net-b"
  LAB=$(mktemp -d -t gantry-kind-XXXXXXXX)
  targets=("$LAB/a" "$LAB/a")
  nodes=("$A-control-plane")
  if [[ "$count" == 2 ]]; then
    targets[1]="$LAB/b"
    nodes+=("$B-control-plane")
  fi
  export KUBECONFIG="$LAB/a" KIND_EXPERIMENTAL_PROVIDER=podman KIND_EXPERIMENTAL_PODMAN_NETWORK="$net"
  export CONTAINERS_CONF_OVERRIDE="$LAB/containers.conf"
  printf '[containers]\nlog_driver = "k8s-file"\n' > "$CONTAINERS_CONF_OVERRIDE"
  # Two live slots per service share the disposable node's PID budget
  # with the kubelet, runtime, shims, probes and render subprocesses.
  if [[ "$service_burst" == 1 ]]; then echo 'pids_limit = 8192' >> "$CONTAINERS_CONF_OVERRIDE"; fi
  trap cleanup EXIT
  trap 'exit 130' INT TERM
  create_cluster "$A" "$LAB/a"
  if [[ "$count" == 2 ]]; then create_cluster "$B" "$LAB/b"; fi
  build_images
  prepare_repository
  prepare_network
  set_endpoints
  if [[ "$rollout_test" == 1 ]]; then rollout_values; fi
  if [[ "$scaling_test" == 1 ]]; then install_scaling; fi
  if [[ "$pki" == certManager ]]; then setup_cert_manager; fi
  if [[ "$pki" == csi ]]; then setup_csi; fi
  install_hub
  install_controller 0 "${targets[0]}"
  install_controller 1 "${targets[1]}"
  assert_roles
  assert_tls
  if [[ "$scaling_test" == 1 ]]; then verify_scaling
  elif [[ "$service_burst" == 1 ]]; then verify_service_burst
  elif [[ "$rollout_test" == 1 ]]; then verify_rollouts
  else verify_upgrade
  fi
  echo "Passed $pki PKI with $count disposable Kubernetes cluster(s)."
}

main "$@"
