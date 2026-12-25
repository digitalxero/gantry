#!/usr/bin/env bash
# Sourced only in the rootless, disposable single-node kind lab.
# The application chart has replicas: 1 on purpose. Each HPA owns one
# durable scale target and must be able to override that initial size.

scaling_diagnostics() {
  local k=("$kubectl" --kubeconfig "$LAB/a" --request-timeout=5s)
  "${k[@]}" -n keda logs deploy/keda-operator --tail=8
  "${k[@]}" -n shipping-0 get scaledobjects,hpa,rolloutscales
  "${k[@]}" -n shipping-0 get hpa -o json | jq '.items[]|{ref:.spec.scaleTargetRef,status}'
  if [[ -f "$LAB/scaling.ndjson" ]]; then tail -3 "$LAB/scaling.ndjson"; fi
}

install_scaling() {
  local k=("$kubectl" --kubeconfig "$LAB/a") image ref name digest
  local archive=dist/tools/keda-2.21.2.tgz
  local sha=29e054e2e65804f60c2dc988c0f0f3963217f36785051d558ef7933b806cb622
  if [[ ! -s "$archive" ]]; then
    curl -fsSL --retry 3 -o "$LAB/keda.tgz" https://kedacore.github.io/charts/keda-2.21.2.tgz
    archive="$LAB/keda.tgz"
  fi
  echo "$sha  $archive" | sha256sum -c -
  helm template keda "$archive" --namespace keda --include-crds > "$LAB/keda.yaml"
  # The kind node has no dependency on registry credentials or mutable tags.
  for image in \
    keda@sha256:23a924c8e5af169e337d6dd2615428b568e7512aeafb09cf292805ddd623a9f0 \
    keda-metrics-apiserver@sha256:312450410c89ef0e0aa0d3f93457f6ffa474d34931da2050d45e4ff63fe7c3ca \
    keda-admission-webhooks@sha256:6cdf87de6a64d0822bc575d6a630d77256ebc5ec64a8e4de3b3d021192ab8804; do
    name="${image%@*}"
    ref="ghcr.io/kedacore/$image"
    if ! podman image exists "$ref"; then podman pull "$ref"; fi
    podman tag "$ref" "$base/$name:test"
    podman save --format docker-archive "$base/$name:test" |
      podman exec -i "$A-control-plane" ctr -n k8s.io images import --base-name "$base/$name" --digests - >/dev/null
    digest=$(podman exec "$A-control-plane" crictl inspecti "$base/$name:test" | jq -er '.status.id')
    [[ "$digest" == "sha256:$(podman image inspect "$ref" --format '{{.Id}}')" ]]
    grep -Fq "ghcr.io/kedacore/$name:2.21.2" "$LAB/keda.yaml"
    sed -i "s|ghcr.io/kedacore/$name:2.21.2|$base/$name:test|g" "$LAB/keda.yaml"
  done
  sed -i 's/imagePullPolicy: Always/imagePullPolicy: Never/g' "$LAB/keda.yaml"
  "${k[@]}" create namespace keda
  "${k[@]}" apply --server-side -f deploy/rolloutscale.yaml -f "$LAB/keda.yaml" > "$LAB/keda-install.log"
  "${k[@]}" wait --for=condition=Established crd/rolloutscales.gantry.dev crd/scaledobjects.keda.sh --timeout=1m
  "${k[@]}" -n keda wait --for=condition=Available deploy --all --timeout=150s
  "${k[@]}" wait --for=condition=Available apiservice/v1beta1.external.metrics.k8s.io --timeout=90s

  # Reuse the ordinary chart, 5xx ratio and minimum-request gates. Leave
  # enough time for multiple real HPA syncs, including one during validation.
  sed -i -e 's/selector: {environment: dev}/selector: {cluster: dev-0}/' \
    -e '/strategy: ab/a\        autoscaling: {maxReplicas: 12, previewPercent: 25}' \
    -e '/strategy: blueGreen/a\        autoscaling: {maxReplicas: 12}' \
    -e 's/initialDelay: 4s/initialDelay: 42s/' -e 's/timeout: 18s/timeout: 3m/' \
    -e 's/drainDelay: 7s/drainDelay: 47s/' "$LAB/extra-hub.yaml"
  sed -i -e '/parcel: &binding/a\      scaleTarget: parcel' \
    -e 's/dispatch: \*binding/dispatch: {<<: *binding, scaleTarget: dispatch}/' "$LAB/extra-dev-0.yaml"
}

setup_service_scale() {
  local app="$1"
  # Shorten the lab's averaging window, downscale stabilization and tolerance
  # to exercise a full increase and decrease without replacing the HPA loop.
  sed -e 's/namespace: shipping$/namespace: shipping-0/' -e "s/parcel/$app/g" \
    examples/rollout/scaling/target.yaml | "${k[@]}" create -f -
  sed -e 's/namespace: shipping$/namespace: shipping-0/' -e "s/parcel/$app/g" \
    -e 's|\[1m\]|[10s]|' -e 's|https://metrics.example.org|http://meter.shipping-0.svc:9090|' \
    -e '/^      behavior:/a\        scaleUp: {tolerance: "0.01"}' \
    -e 's/stabilizationWindowSeconds: 300/stabilizationWindowSeconds: 15/' \
    examples/rollout/scaling/keda.yaml | "${k[@]}" create -f -
  "${k[@]}" wait --for=condition=Ready "scaledobject/$app-http" --timeout=90s
}

meter_control() {
  local current
  current=$("${k[@]}" exec meter -c traffic -- /fixture load "$@")
  if [[ $# == 2 ]]; then
    jq -c --arg app "$1" '.+{app:$app}' <<<"$current" >> "$LAB/levels.ndjson"
  fi
  echo "$current"
}

start_scaled() {
  local app="$1" mode="$2" plan
  plan=$(hub_request plans --data "$(jq -nc --arg sha "$(cat "$LAB/$mode")" --arg app "$app" \
    '{application:$app,revision:$sha,selector:"selector: {cluster: dev-0}"}')")
  jq -e --arg app "$app" '[.targets[].id]==["dev-0"] and .analysis.autoscaling.maxReplicas==12 and
    (if $app=="parcel" then .strategy=="ab" and .analysis.autoscaling.previewPercent==25
     else .strategy=="blueGreen" and .analysis.autoscaling.previewPercent==null end)' <<<"$plan" >/dev/null
  hub_request "plans/$(jq -er .id <<<"$plan")/approve" --data '{}' | jq -er .release
}

# Observe both real Deployments, Service selectors and the separate /scale
# target. The release checkpoint alone cannot prove how many pods ran.
scale_snapshot() {
  local app="$1" state
  state=$("${k[@]}" get rolloutscales,deployments,services,hpa -o json |
    jq -ce --arg app "$app" --argjson at "$(date +%s%3N)" '
      def find($kind;$name): first(.items[]|select(.kind==$kind and .metadata.name==$name));
      def pod($slot): find("Deployment";$app+"-"+$slot) | {size:.spec.replicas,ready:(.status.availableReplicas//0)};
      def route($s): find("Service";$s).spec.selector["gantry.dev/slot"];
      find("RolloutScale";$app) as $s |
      find("HorizontalPodAutoscaler";"keda-hpa-"+$app+"-http") as $h |
      {at:$at,app:$app,demand:$s.spec.replicas,phase:$s.status.plan.phase,ready:$s.status.readyReplicas,
        reported:$s.status.replicas,limited:$s.status.limited,main:route($app),preview:route($app+"-preview"),
        blue:pod("blue"),green:pod("green"),hpa:$h.status.desiredReplicas}')
  jq -e '.demand>=4 and .demand<=8 and .limited==false and .blue.size<=8 and .green.size<=8' <<<"$state" >/dev/null
  echo "$state" >> "$LAB/scaling.ndjson"
  echo "$state"
}

await_scale() {
  local app="$1" phase="$2" main="$3" preview="$4" blue="$5" green="$6" demand="$7" state
  for _ in $(seq 1 80); do
    state=$(scale_snapshot "$app")
    if jq -e --arg phase "$phase" --arg main "$main" --arg preview "$preview" \
      --argjson blue "$blue" --argjson green "$green" --argjson demand "$demand" '
      .phase==$phase and .main==$main and .preview==$preview and
      .blue.size==$blue and .blue.ready==$blue and .green.size==$green and .green.ready==$green and
      .reported==$demand and .ready==$demand and .demand==$demand and .hpa==$demand' <<<"$state" >/dev/null; then
      echo "$state"
      return
    fi
    sleep 0.6
  done
  echo "No $app $phase with $blue blue and $green green pods" >&2
  return 1
}

await_scaled_release() {
  local app="$1" id="$2" expected="$3" phase status
  for _ in $(seq 1 180); do
    hub_request "releases/$id?targets=true" > "$LAB/current.json"
    status=$(jq -er '.targets[0].status' "$LAB/current.json")
    phase=$(jq -r '.targets[0].progress.phase' "$LAB/current.json")
    if [[ "$status" == failed || "$status" == succeeded ]]; then break; fi
    if [[ "$phase" == "$expected" && ( "$phase" == preview || "$phase" == live ) ]]; then break; fi
    if [[ -s "$LAB/$app-start.json" ]]; then scale_snapshot "$app" >/dev/null; fi
    sleep 0.6
  done
  jq -e --arg expected "$expected" '.targets[0].progress.phase==$expected' "$LAB/current.json" >/dev/null
  case "$expected" in
    promoted)
      jq -e '.targets[0].code=="promoted" and .succeeded==1 and .validatedMs.all>0 and
        .targets[0].progress.live.passes>=2' "$LAB/current.json" >/dev/null ;;
    rolled_back)
      jq -e '(.targets[0].progress | (.live // .preview)) as $w | .targets[0].code=="threshold_failed" and .failed==1 and $w.failures>=2 and
        any($w.checks[];.name=="http-errors" and .state=="failed" and .value>0.01)' "$LAB/current.json" >/dev/null ;;
    *) return ;;
  esac
  jq -c --arg app "$app" '.targets[0] | {code,attempts,app:$app,phase:.progress.phase,analysisMs:.timing.analysisMs,firstClaim,finished,
     preview:.progress.preview.scale,live:.progress.live.scale,
     checks:((.progress.live // .progress.preview) | {passes,failures,results:[.checks[] | {name,state,value}]})}' "$LAB/current.json" |
    tee -a "$LAB/scaling-releases.ndjson"
}

verify_scaling() {
  shopt -s inherit_errexit
  local k=("$kubectl" --kubeconfig "$LAB/a" -n shipping-0)
  local auth=("${k[@]}" auth can-i --as=system:serviceaccount:controller-0:gantry)
  local app parcel dispatch before after control ref offlineStart offlineEnd
  "${auth[@]}" update rolloutscales.gantry.dev/parcel --subresource=status --quiet
  for ref in deployments.apps horizontalpodautoscalers.autoscaling rolloutscales.gantry.dev; do
    "${auth[@]}" list "$ref" --quiet
    "${auth[@]}" watch "$ref" --quiet
  done
  for ref in parcel unrelated; do
    [[ "$("${auth[@]}" update "rolloutscales.gantry.dev/$ref" --subresource=scale || true)" == no ]]
    [[ "$("${auth[@]}" patch "rolloutscales.gantry.dev/$ref" || true)" == no ]]
  done
  [[ "$("${auth[@]}" update rolloutscales.gantry.dev/unrelated --subresource=status || true)" == no ]]
  rollout_prometheus
  setup_service_scale parcel
  setup_service_scale dispatch
  echo "Deploying two services with a separate KEDA-managed HPA each"
  parcel=$(start_scaled parcel standard)
  dispatch=$(start_scaled dispatch standard)
  await_scaled_release parcel "$parcel" live
  meter_control parcel start
  await_scaled_release dispatch "$dispatch" live
  meter_control dispatch start
  await_scaled_release parcel "$parcel" promoted
  await_scaled_release dispatch "$dispatch" promoted
  for app in parcel dispatch; do
    await_scale "$app" serving blue blue 4 0 4
    "${k[@]}" get --raw "/apis/gantry.dev/v1alpha1/namespaces/shipping-0/rolloutscales/$app/scale" |
      jq -e '.kind=="Scale" and .spec.replicas==4 and .status.replicas==4 and (.status.selector|contains("gantry.dev/slot=blue"))' >/dev/null
    meter_control "$app" > "$LAB/$app-start.json"
    jq -e '.ok>0 and .failed==0 and .lost==0' "$LAB/$app-start.json" >/dev/null
  done
  watch_service_slots 4
  echo "Doubling parcel in the preview cohort and dispatch during full traffic"
  parcel=$(start_scaled parcel fast)
  dispatch=$(start_scaled dispatch fast)
  await_scaled_release parcel "$parcel" preview
  await_scale parcel preview blue green 4 1 4
  await_scaled_release dispatch "$dispatch" live
  await_scale dispatch live green green 4 4 4
  meter_control parcel 72
  meter_control dispatch 72
  await_scale parcel preview blue green 6 2 8
  await_scale dispatch live green green 4 8 8
  await_scaled_release parcel "$parcel" live
  await_scale parcel live green green 6 8 8
  await_scaled_release dispatch "$dispatch" promoted
  jq -e '.targets[0].progress.live.scale | .demand==8 and .stable==4 and .candidate==8' "$LAB/current.json" >/dev/null
  await_scale dispatch serving green green 0 8 8
  await_scaled_release parcel "$parcel" promoted
  jq -e '.targets[0].progress | (.preview.scale | .demand==8 and .stable==6 and .candidate==2) and
    (.live.scale | .demand==8 and .stable==6 and .candidate==8)' "$LAB/current.json" >/dev/null
  await_scale parcel serving green green 0 8 8
  for app in parcel dispatch; do
    before=$(cat "$LAB/$app-start.json")
    after=$(meter_control "$app" 36)
    jq -ec --arg app "$app" --argjson before "$before" '
      select(.lost==$before.lost and .failed==$before.failed and .ok>$before.ok) |
      {app:$app,ok:(.ok-$before.ok),failed:(.failed-$before.failed),lost:(.lost-$before.lost)}' <<<"$after" |
      tee -a "$LAB/traffic.ndjson"
  done
  jq -es 'group_by(.app) | length==2 and all(.[];
    ((.[1].sent-.[0].sent)*1000/(.[1].at-.[0].at)) as $base |
    ((.[2].sent-.[1].sent)*1000/(.[2].at-.[1].at)) as $burst |
    ($base>35 and $base<37 and $burst>71 and $burst<73))' "$LAB/levels.ndjson" >/dev/null
  echo "Checking post-promotion downscale with a dormant blue slot"
  await_scale dispatch serving green green 0 4 4
  await_scale parcel serving green green 0 4 4

  echo "Doubling live traffic during a broken blue/green release"
  dispatch=$(start_scaled dispatch live-errors)
  await_scaled_release dispatch "$dispatch" live
  await_scale dispatch live blue blue 4 4 4
  meter_control dispatch 72
  await_scale dispatch live blue blue 8 4 8
  await_scaled_release dispatch "$dispatch" rolled_back
  await_scale dispatch serving green green 0 8 8
  echo "Verifying independent autoscaling while the hub is unavailable"
  control=("$kubectl" --kubeconfig "$LAB/a" -n gantry-hub)
  local original
  original=$("${control[@]}" get sts gantry -o jsonpath='{.spec.replicas}')
  "${control[@]}" scale sts gantry --replicas=0
  "${control[@]}" wait --for=delete pod -l app.kubernetes.io/component=hub --timeout=90s
  offlineStart=$(date +%s%3N)
  meter_control parcel 72
  meter_control dispatch 36
  await_scale parcel serving green green 0 8 8
  await_scale dispatch serving green green 0 4 4
  offlineEnd=$(date +%s%3N)
  "${control[@]}" scale sts gantry --replicas="$original"
  "${control[@]}" rollout status sts/gantry --timeout=120s
  curl --retry 15 --retry-all-errors --retry-delay 1 --noproxy '*' --cacert "$LAB/ca.crt" -fsS "$admin/readyz"
  echo "Replacing both controllers during A/B preview and doubling the HTTP rate again"
  meter_control parcel 36
  await_scale parcel serving green green 0 4 4
  before=$(meter_control parcel)
  parcel=$(start_scaled parcel restored)
  await_scaled_release parcel "$parcel" preview
  await_scale parcel preview green blue 1 4 4
  "$kubectl" --kubeconfig "$LAB/a" -n controller-0 delete pod -l app.kubernetes.io/component=controller --wait=false
  meter_control parcel 72
  await_scale parcel preview green blue 2 6 8
  await_scaled_release parcel "$parcel" promoted
  jq -e '.targets[0].attempts>=2 and .retried==1 and .targets[0].progress.live.scale.candidate==8' "$LAB/current.json" >/dev/null
  await_scale parcel serving blue blue 8 0 8
  after=$(meter_control parcel)
  jq -ec --argjson before "$before" 'select(.lost==$before.lost and .failed==$before.failed and .ok>$before.ok) |
    {app:"parcel",controllerReplacement:true,ok:(.ok-$before.ok),failed:(.failed-$before.failed),lost:(.lost-$before.lost)}' <<<"$after" |
    tee -a "$LAB/traffic.ndjson"
  echo "Rejecting a failing A/B cohort without switching the main route"
  meter_control parcel 36
  await_scale parcel serving blue blue 4 0 4
  parcel=$(start_scaled parcel broken)
  await_scaled_release parcel "$parcel" preview
  await_scale parcel preview blue green 4 1 4
  meter_control parcel 72
  await_scale parcel preview blue green 6 2 8
  await_scaled_release parcel "$parcel" rolled_back
  jq -e '.targets[0].progress | .live==null and (.preview.scale | .demand==8 and .stable==6 and .candidate==2)' "$LAB/current.json" >/dev/null
  await_scale parcel serving blue blue 8 0 8
  echo "Previewing and upgrading the controller while both HPAs remain enabled"
  upgrade_one 0.3.0 upgraded > "$LAB/upgrade.log"
  cat "$LAB/upgrade.log"
  jq -Rse '[split("\n")[] | fromjson? | select(.code=="upgraded" and .cluster=="dev-0" and .status=="succeeded")] |
    select(length==1) | .[0]' "$LAB/upgrade.log" > "$LAB/upgrade.json"
  await_scale parcel serving blue blue 8 0 8
  await_scale dispatch serving green green 0 4 4
  for app in parcel dispatch; do
    meter_control "$app" | jq -ec --arg app "$app" 'select(.lost==0 and .failed>0) | .+{app:$app}' >> "$LAB/totals.ndjson"
  done
  kill -0 "$slot_source" "$slot_reader"
  stop_slot_watch
  jq -es 'all(.[]; .desired>=0 and .desired<=8 and .available<=8) and
      ([.[]|select(.desired==8 and .available==8)|.name]|unique|length==4)' "$LAB/slots.jsonl" >/dev/null
  jq -n --arg binary "$(sha256sum dist/gantry | cut -d' ' -f1)" --arg fixture "$(sha256sum dist/tools/fixture | cut -d' ' -f1)" \
    --arg next "$(sha256sum dist/candidate | cut -d' ' -f1)" --slurpfile snapshots "$LAB/scaling.ndjson" --slurpfile releases "$LAB/scaling-releases.ndjson" \
    --slurpfile traffic "$LAB/traffic.ndjson" --slurpfile levels "$LAB/levels.ndjson" \
    --slurpfile totals "$LAB/totals.ndjson" --slurpfile upgrade "$LAB/upgrade.json" \
    --argjson offlineStart "$offlineStart" --argjson offlineEnd "$offlineEnd" \
    --slurpfile slots "$LAB/slots.jsonl" --arg kube "$("${k[@]}" version -o json | jq -r '.serverVersion.gitVersion')" \
    '{binaries:{controller:$binary,fixture:$fixture,upgrade:$next},kubernetes:$kube,keda:"2.21.2",prometheus:"3.10.0",baselineRPS:36,burstRPS:72,rpsPerPod:10,
      traffic:$traffic,releases:$releases,snapshots:$snapshots,levels:$levels,totals:$totals,
      hubOutage:{start:$offlineStart,end:$offlineEnd},upgrade:$upgrade[0],
      deployments:($slots|map(del(.release)))}' > dist/scaling-results.json
  echo 'Passed scale-up, promotion, scale-down, both rollbacks, hub outage, controller replacement and upgrade.'
}
