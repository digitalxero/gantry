#!/usr/bin/env bash
# Sourced by the disposable kind lab for task e2e:rollout.

rollout_commits() {
  local mode
  cp -R examples/rollout/chart "$tree/parcel"
  if [[ "$scaling_test" == 1 ]]; then
    # Give kube-proxy time to remove terminating endpoints before pods exit.
    sed -i '/^          readinessProbe:/i\          lifecycle: {preStop: {sleep: {seconds: 3}}}' "$tree/parcel/templates/app.yaml"
  fi
  for mode in standard fast broken live-errors blind interrupted restored; do
    printf 'mode: %s\nreplicas: 1\nimage: %s\n' "$mode" "$(cat "$LAB/fixture.image")" > "$tree/parcel.yaml"
    git -C "$tree" add parcel parcel.yaml
    git -C "$tree" -c user.name=Shipping -c user.email=shipping@example.org commit -qm "Test HTTP behavior $mode"
    git -C "$tree" rev-parse HEAD > "$LAB/$mode"
  done
}

rollout_values() {
  cat > "$LAB/extra-hub.yaml" <<'YAML'
config:
  roles:
    parcel-push:
      users: ['hook:parcel']
      groups: [development]
      applications: [parcel]
      actions: [deploy]
  applications:
    parcel:
      repository: shipping/parcel-tracker
      ref: refs/heads/main
      selector: {environment: dev}
      webhookSecretEnv: GANTRY_PARCEL_PUSH_SECRET
      rollout: &policy
        strategy: ab
        initialDelay: 4s
        interval: 1s
        drainDelay: 7s
        timeout: 18s
        successThreshold: 2
        failureThreshold: 2
        triggers:
          - name: request-count
            type: prometheus
            metadata:
              query: 'sum(increase(http_requests_total{cluster="{{cluster}}",release="{{candidate}}"}[5s]))'
              operator: gte
              threshold: "5"
          - name: http-errors
            type: prometheus
            metadata:
              query: 'sum(rate(http_requests_total{cluster="{{cluster}}",release="{{candidate}}",code=~"5.."}[5s])) / sum(rate(http_requests_total{cluster="{{cluster}}",release="{{candidate}}"}[5s]))'
              operator: lte
              unit: ratio
              threshold: "0.01"
    dispatch:
      repository: shipping/parcel-tracker
      ref: refs/heads/main
      selector: {cluster: dev-0}
      rollout:
        <<: *policy
        strategy: blueGreen
YAML
  cat > "$LAB/extra-dev-0.yaml" <<EOF
config:
  prometheus: {url: "$public"}
  applications:
    parcel: &binding
      repository: shipping/parcel-tracker
      ref: refs/heads/main
      url: $public/repository
      namespace: shipping-0
      chart: parcel
      valueFiles: [parcel.yaml]
    dispatch: *binding
EOF
  if [[ "$service_burst" == 1 ]]; then service_values; fi
  cat > "$LAB/extra-dev-1.yaml" <<EOF
config:
  prometheus: {url: "$public/dev-1"}
  applications:
    parcel:
      repository: shipping/parcel-tracker
      ref: refs/heads/main
      url: $public/repository
      namespace: shipping-1
      chart: parcel
      valueFiles: [parcel.yaml, second.yaml]
EOF
}

rollout_prometheus() {
  # Official prometheus:v3.10.0 multi-platform manifest.
  local ref=docker.io/prom/prometheus@sha256:82bb24e3e06c60145789c95653b187f9b73fe7012489a756a0c4fa490a7829f6
  if ! podman image exists "$ref"; then podman pull "$ref"; fi
  podman tag "$ref" "$base/prometheus:test"
  local node
  for node in "${nodes[@]}"; do
    podman save --format docker-archive "$base/prometheus:test" |
      podman exec -i "$node" ctr -n k8s.io images import --base-name "$base/prometheus" --digests - >/dev/null
  done
  if [[ "$scaling_test" == 1 ]]; then
    rollout_meter 0 "" '["meter"]' '["127.0.0.1:9191"]'
    return
  fi
  if [[ "$service_burst" == 1 ]]; then
    rollout_meter 0 "" "$(jq -nc --args '$ARGS.positional' traffic "${services[@]}")" \
      "$(jq -nc --args '$ARGS.positional | map(.+"-preview:80")' "${services[@]}")"
    return
  fi
  rollout_meter 0 "" '["traffic", "parcel", "dispatch"]' '[parcel-preview:80, dispatch-preview:80]'
  rollout_meter 1 "/dev-1" '["traffic", "parcel"]' '[parcel-preview:80]'
}

rollout_meter() {
  local i="$1" prefix="$2" args="$3" services="$4"
  local k=("$kubectl" --kubeconfig "${targets[$i]}" -n "shipping-$i")
  cat > "$LAB/prom.yml" <<YAML
global:
  scrape_interval: 1s
  scrape_timeout: 900ms
scrape_configs:
  - job_name: orders
    static_configs:
      - targets: $services
        labels: {cluster: dev-$i}
YAML
  "${k[@]}" create configmap prometheus --from-file="$LAB/prom.yml"
  "${k[@]}" apply -f - <<EOF
apiVersion: v1
kind: Pod
metadata: { name: meter, labels: { app: meter } }
spec:
  automountServiceAccountToken: false
  containers:
    - name: traffic
      image: $(cat "$LAB/fixture.image")
      args: $args
    - name: prometheus
      image: $base/prometheus:test
      imagePullPolicy: Never
      args: ["--config.file=/config/prom.yml", "--storage.tsdb.path=/tmp/prometheus", "--storage.tsdb.retention.time=1h"]
      volumeMounts: [{name: config, mountPath: /config}]
      readinessProbe: {httpGet: {path: /-/ready, port: 9090}, periodSeconds: 2}
  volumes:
    - name: config
      configMap: {name: prometheus}
---
apiVersion: v1
kind: Service
metadata: {name: meter}
spec:
  type: NodePort
  selector: {app: meter}
  ports: [{port: 9090, nodePort: 3099$i}]
EOF
  "${k[@]}" wait pod/meter --for=condition=Ready --timeout=90s
  curl --retry 10 --retry-all-errors --retry-delay 1 --noproxy '*' --cacert "$LAB/ca.crt" -fsS \
    "$admin$prefix/api/v1/query" --data-urlencode 'query=vector(1)' | jq -e '.data.result[0].value[1]=="1"' >/dev/null
}

rollout_diagnostics() {
  local k=("$kubectl" --kubeconfig "$LAB/a" --request-timeout=5s)
  "${k[@]}" -n controller-0 logs -l app.kubernetes.io/component=controller -c controller --tail=9
  "${k[@]}" -n shipping-0 logs meter -c prometheus --tail=6
  "${k[@]}" -n shipping-0 get deploy,service,endpointslice
  if [[ -s "$LAB/current.json" ]]; then jq '.targets' "$LAB/current.json"; fi
}

rollout_run() {
  local app="$1" mode="$2" strategy="$3" expected="$4" previous="$5" next="$6" plan id status phase seen_live=0 seen_preview=0
  local status_file="$LAB/rollout-$app.json"
  local k=("$kubectl" --kubeconfig "$LAB/a" -n shipping-0)
  plan=$(hub_request plans --data "$(jq -nc --arg sha "$(cat "$LAB/$mode")" --arg app "$app" '{application:$app,revision:$sha,selector:"selector: {cluster: dev-0}"}')")
  jq -e --arg strategy "$strategy" '.strategy==$strategy and [.targets[].id]==["dev-0"]' <<<"$plan" >/dev/null
  id=$(hub_request "plans/$(jq -er .id <<<"$plan")/approve" --data '{}' | jq -er .release)
  echo "Running $app $strategy with $mode"
  for _ in $(seq 1 240); do
    hub_request "releases/$id?targets=true" > "$status_file"
    status=$(jq -er '.targets[0].status' "$status_file")
    phase=$(jq -r '.targets[0].progress.phase' "$status_file")
    if [[ "$status" == failed || "$status" == succeeded ]]; then break; fi
    if [[ "$previous" != none && ( "$phase" == preview && "$seen_preview" == 0 || "$phase" == live && "$seen_live" == 0 ) ]]; then
      "${k[@]}" get deploy "$app-$previous" -o json | jq -e '.spec.replicas==1 and .status.availableReplicas==1' >/dev/null
      "${k[@]}" get service "$app-preview" -o json | jq -e --arg id "$id" '.spec.selector["gantry.dev/release"]==$id' >/dev/null
      if [[ "$phase" == preview ]]; then
        seen_preview=1
        "${k[@]}" get service "$app" -o json | jq -e --arg prev "$previous" '.spec.selector["gantry.dev/slot"]==$prev' >/dev/null
      else
        seen_live=1
        "${k[@]}" get service "$app" -o json | jq -e --arg id "$id" '.spec.selector["gantry.dev/release"]==$id' >/dev/null
        if [[ "$mode" == interrupted ]]; then
          # The old version must be restorable without fetching Git.
          chmod 600 "$LAB/repo.git/info/refs"
          "$kubectl" --kubeconfig "$LAB/a" -n controller-0 delete pod -l app.kubernetes.io/component=controller --wait=false
          echo "Removed both controller pods during live analysis with the repository unavailable."
        fi
      fi
    fi
    sleep 0.5
  done
  jq -e --arg expected "$expected" '.total==1 and .targets[0].code==$expected' "$status_file" >/dev/null
  if [[ "$expected" == promoted ]]; then
    jq -e '.succeeded==1 and .validatedMs.all>0 and .targets[0].progress.phase=="promoted" and .targets[0].progress.live.passes>=2 and .targets[0].timing.analysisMs>0' "$status_file" >/dev/null
  else
    jq -e '.failed==1 and .validatedMs.all==null and .targets[0].progress.phase=="rolled_back"' "$status_file" >/dev/null
    if [[ "$expected" == threshold_failed ]]; then
      jq -e '(.targets[0].progress|(.live // .preview)) | .failures==2 and any(.checks[]; .name=="http-errors" and .value>0.01 and .state=="failed")' "$status_file" >/dev/null
    elif [[ "$mode" == interrupted ]]; then
      jq -e '.targets[0].attempts>=2 and .retried==1' "$status_file" >/dev/null
      chmod 644 "$LAB/repo.git/info/refs"
    else
      jq -e '.targets[0].progress.live.checks|length>0 and all(.[];.state=="unavailable")' "$status_file" >/dev/null
    fi
  fi
  if [[ "$previous" != none ]]; then
    if [[ "$strategy" == ab ]]; then [[ "$seen_preview" == 1 ]]; else [[ "$seen_preview" == 0 ]]; fi
    if [[ "$strategy" == ab && "$mode" == broken ]]; then [[ "$seen_live" == 0 ]]; else [[ "$seen_live" == 1 ]]; fi
  fi
  "${k[@]}" get services "$app" "$app-preview" -o json | jq -e --arg slot "$next" 'all(.items[]; .spec.selector["gantry.dev/slot"]==$slot)' >/dev/null
  "${k[@]}" get deploy "$app-blue" "$app-green" -o json | jq -e --arg slot "$next" 'all(.items[]; if .metadata.labels["gantry.dev/slot"]==$slot then .spec.replicas==1 and .status.availableReplicas==1 else .spec.replicas==0 end)' >/dev/null
  jq -c '.targets[0] | {code,attempts,phase:.progress.phase,checks:((.progress.live // .progress.preview).checks|map({name,value,state})),analysisMs:.timing.analysisMs}' "$status_file"
}


# The pre-existing version of each service must remain available while
# the other service runs its own analysis. Observe overlap on the hub
# clock, independent of test shell scheduling and controller selection.
rollout_pair() {
  local first second failed=0
  rollout_run parcel "$1" ab "$2" "$3" "$4" &
  first=$!
  rollout_run dispatch "$5" blueGreen "$6" "$7" "$8" &
  second=$!
  wait "$first" || failed=1
  wait "$second" || failed=1
  [[ "$failed" == 0 ]] || return 1
  jq -se '
    [.[].targets[0]] as $t |
    ($t|length)==2 and ($t[0].cluster==$t[1].cluster) and
    ([$t[].firstClaim]|max)<([$t[].finished]|min) and
    ($t[0].progress.preview.started < $t[1].finished) and
    ($t[1].progress.live.started < $t[0].finished)
  ' "$LAB/rollout-parcel.json" "$LAB/rollout-dispatch.json" >/dev/null
  jq -sc '[.[] | {application,release,cluster:.targets[0].cluster,claimed:.targets[0].firstClaim,
    analysis:(.targets[0].progress.preview.started // .targets[0].progress.live.started),
    finished:.targets[0].finished,phase:.targets[0].progress.phase}]' \
    "$LAB/rollout-parcel.json" "$LAB/rollout-dispatch.json" | tee -a "$LAB/concurrency.jsonl"
}

verify_rollouts() {
  rollout_prometheus
  rollout_run parcel standard ab promoted none blue
  rollout_run dispatch standard blueGreen promoted none blue
  rollout_pair fast promoted blue green fast promoted blue green
  local preview
  preview=$(hub_request clusters/dev-0/previews --data '{"candidate":"0.3.0"}')
  await_release "$preview" 1 unchanged >/dev/null
  echo 'Controller upgrade preview verified both application layouts.'
  rollout_run parcel broken ab threshold_failed green green
  rollout_pair live-errors threshold_failed green green standard promoted green blue
  rollout_run dispatch broken blueGreen threshold_failed blue blue
  rollout_run dispatch blind blueGreen analysis_timeout blue blue
  rollout_run dispatch interrupted blueGreen analysis_timeout blue blue
  preview=$(hub_request clusters/dev-0/previews --data '{"candidate":"0.3.0"}')
  await_release "$preview" 1 unchanged >/dev/null
  echo 'The previous versions passed a controller upgrade preview after rollback and failover.'
  rollout_pair restored promoted green blue restored promoted blue green
  echo 'Both applications recovered, retired the previous release and reused the inactive slot.'
  rollout_push fleet healthy
  rollout_push partial broken
  rollout_push recovered healthy
  jq -s --argjson clusters "$count" --arg binary "$(sha256sum dist/gantry | cut -d' ' -f1)" \
    --slurpfile parallel "$LAB/concurrency.jsonl" \
    '{kindClusters:$clusters,hubSHA256:$binary,releases:.,parallel:$parallel}' "$LAB/rollouts.jsonl" > dist/rollout-results.json
  echo 'Verified all destinations, one-site rollback and fleet recovery. See dist/rollout-results.json.'
}

# Measure a real Git update through a signed webhook, kubelet readiness and
# both Prometheus gates. The same release must be judged separately at each site.
rollout_push() {
  local mode="$1" second="$2" tree="$LAB/tree" before after id started observed receipt previous rollback=null
  before=$(git -C "$tree" rev-parse HEAD)
  printf 'mode: %s\nreplicas: 1\nimage: %s\n' "$mode" "$(cat "$LAB/fixture.image")" > "$tree/parcel.yaml"
  printf 'mode: %s\n' "$second" > "$tree/second.yaml"
  git -C "$tree" add parcel.yaml second.yaml
  git -C "$tree" -c user.name=Shipping -c user.email=shipping@example.org commit -qm "Change parcel $mode"
  after=$(git -C "$tree" rev-parse HEAD)
  started=$(date +%s%3N)
  git -C "$tree" push -q "$LAB/repo.git" main
  git -C "$LAB/repo.git" update-server-info
  chmod -R a+rX "$LAB/repo.git"
  receipt=$(push_event parcel "$after" "$before")
  jq -e '.clusters==["dev-0","dev-1"] and .duplicate==false' <<<"$receipt" >/dev/null
  id=$(jq -er .release <<<"$receipt")
  for _ in $(seq 1 240); do
    hub_request "releases/$id?targets=true" > "$LAB/current.json"
    observed=$(( $(date +%s%3N) - started ))
    if [[ "$rollback" == null && "$second" == broken ]] &&
      jq -e '.targets[1] | .status=="failed" and .progress.phase=="rolled_back"' "$LAB/current.json" >/dev/null; then
      rollback="$observed"
    fi
    if jq -e '.total==2 and .succeeded+.failed==2' "$LAB/current.json" >/dev/null; then break; fi
    sleep 0.5
  done
  jq -e --arg after "$after" '
    .revision==$after and [.targets[].cluster]==["dev-0","dev-1"] and
    .targets[0].progress.phase=="promoted" and .targets[0].progress.preview.passes>=2 and
    .targets[0].progress.live.passes>=2 and .targets[0].timing.analysisMs>0
  ' "$LAB/current.json" >/dev/null
  if [[ "$second" == broken ]]; then
    [[ "$rollback" != null && "$rollback" -gt 0 && "$rollback" -le "$observed" ]]
    jq -e '.succeeded==1 and .failed==1 and .validatedMs.all==null and .validatedMs.p95==null
      and .targets[1].code=="threshold_failed" and .targets[1].progress.phase=="rolled_back"
      and .targets[1].progress.live==null
      and any(.targets[1].progress.preview.checks[]; .name=="http-errors" and .value>0.01 and .state=="failed")
      ' "$LAB/current.json" >/dev/null
    previous=$(cat "$LAB/last-healthy")
  else
    jq -e '.succeeded==2 and .failed==0 and .validatedMs.all>0 and
      all(.targets[]; .progress.phase=="promoted" and .progress.live.passes>=2)' "$LAB/current.json" >/dev/null
    if [[ "$mode" == recovered ]]; then jq -e '.targets[1].progress.preview.passes>=2' "$LAB/current.json" >/dev/null; fi
    printf '%s\n' "$id" > "$LAB/last-healthy"
    previous="$id"
  fi
  local i expected
  for i in 0 1; do
    expected="$id"
    if [[ "$i" == 1 ]]; then expected="$previous"; fi
    local k=("$kubectl" --kubeconfig "${targets[$i]}" -n "shipping-$i")
    "${k[@]}" get services parcel parcel-preview -o json |
      jq -e --arg id "$expected" 'all(.items[]; .spec.selector["gantry.dev/release"]==$id)' >/dev/null
    "${k[@]}" get deploy parcel-blue parcel-green -o json |
      jq -e --arg id "$expected" '([.items[].spec.replicas]|sort)==[0,1] and
        any(.items[]; .spec.replicas==1 and .status.availableReplicas==1 and
          .spec.template.metadata.labels["gantry.dev/release"]==$id)' >/dev/null
  done
  jq -c --arg mode "$mode" --argjson observed "$observed" --argjson rollback "$rollback" '
    {mode:$mode,changeToTerminalObservedMs:$observed,changeToRollbackObservedMs:$rollback,
     changeToValidatedObservedMs:(if .validatedMs.all then $observed else null end),
     release,revision,total,succeeded,failed,elapsedMs,validatedMs,targets:[.targets[] |
      {cluster,status,code,attempts,timing,phase:.progress.phase,
       preview:.progress.preview.checks,live:.progress.live.checks}]}
  ' "$LAB/current.json" | tee -a "$LAB/rollouts.jsonl"
}

# Run the complete checked-in A/B policy against a burst of 50 independent
# applications. Each hook has a dedicated secret and a single application grant.
service_values() {
  local i app
  services=()
  for i in $(seq -w 0 49); do
    app="freight-$i"
    services+=("$app")
    printf 'GANTRY_FREIGHT_%s=%s\n' "$i" "$(openssl rand -hex 32)" >> "$LAB/hub.env"
    printf '    %s: *binding\n' "$app" >> "$LAB/extra-dev-0.yaml"
  done
  {
    printf 'config:\n  roles:\n'
    for app in "${services[@]}"; do
      echo "    $app: {users: ['hook:$app'], groups: [development], applications: [$app], actions: [deploy]}"
    done
    echo '  applications:'
    for app in "${services[@]}"; do
      cat <<YAML
    $app:
      repository: shipping/parcel-tracker
      ref: refs/heads/main
      selector: {cluster: dev-0}
      webhookSecretEnv: GANTRY_FREIGHT_${app#freight-}
YAML
      sed -n '/^    rollout:$/,/^users:$/ { /^users:$/!s/^/  /p; }' examples/rollout/hub.yaml
    done
  } > "$LAB/extra-hub.yaml"
}

service_request() {
  local action="$1" app="$2" revision="$3" before="$4" id
  if [[ "$action" == submit ]]; then
    push_event "$app" "$revision" "$before" |
      jq -er 'select(.clusters==["dev-0"] and .duplicate==false) | .release' > "$LAB/$app.id"
  else
    id=$(cat "$LAB/$app.id")
    hub_request "releases/$id?targets=true" |
      jq -ec --arg app "$app" --arg id "$id" --arg sha "$revision" \
        'select(.application==$app and .release==$id and .revision==$sha and [.targets[].cluster]==["dev-0"])' > "$LAB/$app.json"
  fi
}

service_requests() {
  local action="$1" rev="$2" before="$3" app pid failed=0
  local tasks=()
  for app in "${services[@]}"; do
    service_request "$action" "$app" "$rev" "$before" &
    tasks+=("$!")
    if [[ "${#tasks[@]}" == 10 || "$app" == freight-49 ]]; then
      for pid in "${tasks[@]}"; do wait "$pid" || failed=1; done
      tasks=()
      [[ "$failed" == 0 ]] || return 1
    fi
  done
}

# Include the Git push and every signed webhook. Check both slots directly on
# the cluster before, during and after the traffic switch.
service_wave() {
  local wave="$1" mode="$2" before="$3" slot="$4" tree="$LAB/tree"
  local phase sha start observed all_preview=false all_live=false
  local k=("$kubectl" --kubeconfig "$LAB/a" -n shipping-0)
  printf 'mode: %s\nreplicas: 1\nimage: %s\n' "$mode" "$(cat "$LAB/fixture.image")" > "$tree/parcel.yaml"
  git -C "$tree" add parcel.yaml
  git -C "$tree" -c user.name=Shipping -c user.email=shipping@example.org commit -qm "Deploy 50 services ($wave)"
  sha=$(git -C "$tree" rev-parse HEAD)
  start=$(date +%s%3N)
  git -C "$tree" push -q "$LAB/repo.git" main
  git -C "$LAB/repo.git" update-server-info
  chmod -R a+rX "$LAB/repo.git"
  service_requests submit "$sha" "$before"
  echo "Sent $wave to all 50 applications on dev-0."
  for _ in $(seq 1 120); do
    service_requests observe "$sha" "$before"
    observed=$(( $(date +%s%3N) - start ))
    jq -s '.' "$LAB"/freight-*.json > "$LAB/wave.json"
    jq -ec 'map(.targets[0]) | group_by(.progress.phase // .status) |
      map({key:(.[0].progress.phase // .[0].status),value:length})|from_entries' "$LAB/wave.json"
    if jq -e 'any(.[]; .failed>0)' "$LAB/wave.json" >/dev/null; then
      jq -c '.[]|select(.failed>0)|{application,targets}' "$LAB/wave.json" >&2
      return 1
    fi
    if [[ "$wave" == update ]]; then
      for phase in preview live; do
        if [[ "$phase" == preview && "$all_preview" == true || "$phase" == live && "$all_live" == true ]]; then continue; fi
        if jq -e --arg phase "$phase" 'length==50 and all(.[]; .targets[0].progress.phase==$phase)' "$LAB/wave.json" >/dev/null; then
          hub_request fleet | jq -e --slurpfile wave "$LAB/wave.json" '
            [.jobs[] | select(.cluster=="dev-0" and .status=="running") | .release] | sort ==
            ([$wave[0][].release] | sort)' >/dev/null
          "${k[@]}" get deploy -o json |
            jq -e '.items|length==100 and all(.[];.spec.replicas==1 and .status.availableReplicas==1)' >/dev/null
          "${k[@]}" get services -o json |
            jq -e --arg phase "$phase" --slurpfile wave "$LAB/wave.json" '
              .items|map({key:.metadata.name,value:.spec.selector})|from_entries as $s |
              all($wave[0][]; $s[.application+"-preview"]["gantry.dev/release"]==.release and
                $s[.application]["gantry.dev/slot"]==(if $phase=="preview" then "blue" else "green" end))' >/dev/null
          if [[ "$phase" == preview ]]; then all_preview=true; else all_live=true; fi
          echo "All 50 services are in $phase with 100 available Deployments."
        fi
      done
    fi
    if jq -e 'length==50 and all(.[]; .succeeded==1)' "$LAB/wave.json" >/dev/null; then break; fi
    sleep 5
  done
  if [[ "$wave" == update ]]; then [[ "$all_preview" == true && "$all_live" == true ]]; fi
  jq -e --arg wave "$wave" '
    length==50 and (map(.release)|unique|length)==50 and
    all(.[]; .succeeded==1 and .validatedMs.all>0 and (.targets[0] |
      .code=="promoted" and .progress.live.passes>=3 and ($wave=="install" or .progress.preview.passes>=3))) and
    all(.[].targets[0]; .progress.live.started < .progress.approvedAt and .progress.approvedAt <= .finished) and
    ([.[].targets[0].progress.live.started]|max)<([.[].targets[0].progress.approvedAt]|min)' "$LAB/wave.json" >/dev/null
  "${k[@]}" get deploy -o json |
    jq -e --arg slot "$slot" --slurpfile wave "$LAB/wave.json" '
      .items |map({key:.metadata.name,value:.}) | from_entries as $ds |
      all($wave[0][]; .release as $id |
        ($ds[.application+"-"+$slot]|.spec.replicas==1 and .status.availableReplicas==1 and
          .spec.template.metadata.labels["gantry.dev/release"]==$id) and
        $ds[.application+(if $slot=="blue" then "-green" else "-blue" end)].spec.replicas==0)' >/dev/null
  "${k[@]}" get services -o json |
    jq -e --slurpfile wave "$LAB/wave.json" '
      .items|map({key:.metadata.name,value:.spec.selector["gantry.dev/release"]})|from_entries as $s |
      all($wave[0][]; $s[.application+"-preview"]==.release and $s[.application]==.release)' >/dev/null
  jq -c --arg wave "$wave" --argjson elapsed "$observed" '
    (map(.created)|min) as $start | (map(.targets[0].finished-$start)|sort) as $times |
    {wave:$wave,services:length,changeToValidatedObservedMs:$elapsed,
     validatedMs:{first:$times[0],p50:$times[24],p95:$times[47],p99:$times[49],all:$times[49]},
     liveOverlapMs:(([.[].targets[0].finished]|min)-([.[].targets[0].progress.live.started]|max)),
     analysisOverlapMs:(([.[].targets[0].progress.approvedAt]|min)-([.[].targets[0].progress.live.started]|max)),
     attempts:([.[].targets[0].attempts]|add),releases:.}' "$LAB/wave.json" >> "$LAB/waves.jsonl"
  echo "Verified $wave of 50 applications in ${observed}ms."
}

# Record the observed Deployment changes separately from the hub ledger.
# Start before the Git push and keep only the fields needed to verify that
# each old version stays available until its own approval.
watch_service_slots() {
  local expected="${1:-100}"
  mkfifo "$LAB/slots"
  "$kubectl" --kubeconfig "$LAB/a" -n shipping-0 get deploy --watch --output-watch-events -o json > "$LAB/slots" &
  slot_source=$!
  jq --unbuffered -nc '
    label $done | foreach inputs as $ev ({};
      if $ev.type != "ADDED" and $ev.type != "MODIFIED" then error("unexpected Deployment watch event")
      elif ($ev.object.metadata.name|endswith("-blue")) and $ev.object.spec.replicas==0
      then .[$ev.object.metadata.name]=true else . end;
      ($ev.object | {atMs:(now*1000|floor),event:$ev.type,name:.metadata.name,generation:.metadata.generation,
        desired:.spec.replicas,available:(.status.availableReplicas // 0),release:.spec.template.metadata.labels["gantry.dev/release"]}),
      if length==50 then break $done else empty end)
  ' < "$LAB/slots" > "$LAB/slots.jsonl" &
  slot_reader=$!
  for _ in $(seq 1 30); do
    if jq -es --argjson n "$expected" '[.[]|select(.event=="ADDED")|.name]|unique|length==$n' "$LAB/slots.jsonl" >/dev/null; then return; fi
    sleep 1
  done
  echo "Did not observe all $expected Deployments before the update." >&2
  return 1
}

stop_slot_watch() {
  local pid
  for pid in "${slot_source:-}" "${slot_reader:-}"; do
    if [[ -n "$pid" ]]; then
      kill "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
    fi
  done
  slot_source=''
  slot_reader=''
}

verify_slot_history() {
  for _ in $(seq 1 30); do
    if ! kill -0 "$slot_reader" 2>/dev/null; then break; fi
    sleep 1
  done
  if kill -0 "$slot_reader" 2>/dev/null; then
    echo 'The watch did not observe all 50 retirements.' >&2
    return 1
  fi
  wait "$slot_reader"
  slot_reader=''
  stop_slot_watch
  jq -es --slurpfile waves "$LAB/waves.jsonl" '
    ($waves[0].releases|map({key:.application,value:.release})|from_entries) as $old |
    group_by(.name)|map({key:.[0].name,value:.})|from_entries as $slots |
    all($waves[1].releases[];
      . as $r | .targets[0].progress.approvedAt as $approved |
      $slots[.application+"-blue"] as $blue | $slots[.application+"-green"] as $green |
      $blue[0].event=="ADDED" and $blue[0].atMs < $r.created and
      $green[0].event=="ADDED" and $green[0].atMs < $r.created and $green[0].desired==0 and
      all($blue[]; .release==$old[$r.application] and
        (.atMs >= $approved or (.desired==1 and .available==1))) and
      any($green[]; .desired==1 and .available==1 and .release==$r.release and .atMs <= $approved) and
      any($blue[]; .desired==0 and .atMs >= $approved))
  ' "$LAB/slots.jsonl" >/dev/null
  cp "$LAB/slots.jsonl" dist/service-watch.jsonl
  echo 'Observed all 50 previous versions until approval and their subsequent scale-down.'
}

verify_service_burst() {
  rollout_prometheus
  service_wave install standard "" blue
  watch_service_slots
  service_wave update fast "$(git -C "$LAB/tree" rev-parse HEAD)" green
  verify_slot_history
  jq -s --arg binary "$(sha256sum dist/gantry | cut -d' ' -f1)" \
    '{kindClusters:1,cluster:"dev-0",hubSHA256:$binary,waves:.}' "$LAB/waves.jsonl" > dist/service-results.json
  echo 'Verified 50 concurrent services with the full A/B policy. See dist/service-results.json.'
}
