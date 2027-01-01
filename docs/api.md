# Fleet API walkthrough

Use a disposable [local sandbox](../README.md#try-it-locally) for these requests. The examples use Bash, curl and jq. Set `GANTRY_URL` to the **exact** loopback origin printed at startup and `COMMIT` to the second commit SHA. Enter the temporary operator token at the prompt. Avoid shell tracing.

```sh
read -r -p "Hub origin > " GANTRY_URL
read -r -p "Commit SHA > " COMMIT
read -r -s -p "Operator token > " GANTRY_TOKEN
printf '\n'
gantry_request() {
  local method="$1" path="$2"
  shift 2
  curl --silent --show-error --fail-with-body \
    --request "$method" --url "$GANTRY_URL/api/v1/$path" \
    --header 'Content-Type: application/json' --header @- "$@" \
    <<<"Authorization: Bearer $GANTRY_TOKEN"
}
```

The console uses an HTTP-only session cookie. Operator tokens also work directly as Bearer credentials when configured. Controller credentials cannot read the user API. Cookie-authenticated writes require the configured Origin. Use `application/json` and a single object for each request. The request limit is 2 MiB.

## 1. Find the destinations

```sh
gantry_request GET fleet | jq '.clusters[] | {id,labels,actions,applications}'
gantry_request POST targets --data '{
  "application":"tracking",
  "selector":"selector: {environment: dev, cluster_type: [worker, edge]}"
}' | jq '{targets,excluded}'
```

Omit `application` to query the visible fleet without an application filter. `selector` is a YAML **string** in JSON. Distinct keys narrow the search. Values for one key are alternatives. A single cluster can be selected with `selector: {cluster: dev-0}`. The same rules apply in the console, approval flow and push configuration.

A query returns only visible destinations. An application the caller cannot view on any cluster answers like an unknown one. A plan rejects the whole release if the intersection of both selectors includes any destination outside the caller's deployment scope.

## 2. Inspect the current controller

```sh
preview=$(gantry_request POST clusters/dev-0/previews --data '{"candidate":"0.3.0"}')
release=$(jq -er .release <<<"$preview")
gantry_request GET fleet | jq --arg r "$release" '.jobs[] | select(.release == $r)'
```

Read the matching job again once it finishes. A successful **preview** can report `changes_found`. Inspect `result.report.changes` for application, object, field and change kind. A change blocks the upgrade. The initial sample removes `SERVER_PORT`.

## 3. Review a deployment to every development cluster

```sh
body=$(jq -n --arg sha "$COMMIT" '{
  application:"tracking", revision:$sha,
  selector:"selector: {environment: dev}"
}')
review=$(gantry_request POST plans --data "$body")
jq '{id,revision,targets,excluded,expires}' <<<"$review"
```

Check the full revision, sorted destination IDs, current commits and production flags. The sample should select `dev-0`, `dev-1` and `dev-2`. Nothing has been queued by this request.

Run the following only after reviewing those destinations. The operator who created the plan must approve it within ten minutes.

```sh
id=$(jq -er .id <<<"$review")
receipt=$(gantry_request POST "plans/$id/approve" --data '{}')
jq . <<<"$receipt"
release=$(jq -er .release <<<"$receipt")
gantry_request GET "releases/$release" | jq '{total,succeeded,failed,validatedMs}'
```

Reapproving the same unexpired plan returns the same release with `duplicate: true`. A production plan requires `{"confirmProduction":true}`. A review includes the cluster generation and the application's own `serviceGeneration`. A change to the selected destinations, their labels, the hub configuration, the controller or that application's queue requires another review. Work on an unrelated service can proceed without invalidating the approval.

## Release validation

`GET /api/v1/releases/{release}` returns the signed push or approved deployment's original destination count. A user needs `view` for that application on **every** destination. The hub returns 404 for partial access, an unknown ID, a controller upgrade or a release that predates migration 003. Changing a label after approval leaves the release membership intact.

```sh
gantry_request GET "releases/$release" | jq '{total,queued,running,succeeded,failed,retried,claimMs,validatedMs}'
gantry_request GET "releases/$release?targets=true" |
  jq '.targets[] | select(.status != "succeeded") | {cluster,status,attempts,code,progress}'
gantry_request GET "releases/$release?cluster=dev-0" |
  jq '.targets[] | {cluster,timing,progress}'
```

`claimMs` and `validatedMs` contain `first`, `p50`, `p95`, `p99` and `all`. Each uses the full release denominator. A value of `null` means the milestone has not been reached. Require `validatedMs.all != null` and `succeeded == total` for a successful release. `elapsedMs` continues through queueing and retries and stops when all jobs are terminal, including failures. `retried` counts destinations with more than one lease. `slowest` names the last success so far.

`targets=true` includes every destination. `cluster` alone narrows only the target details. The aggregate stays fleet-wide. The timestamps `created`, `firstClaim`, `updated` and `finished` use database epoch milliseconds, with zero for events that have not happened. `timing` contains the reporting controller's local stage durations. `renderWaitMs` measures time spent waiting for a free checkout and render worker. `sourceMs` and `renderMs` measure the work itself. `observationWaitMs` measures time queued to take fresh readings. It is already included in `analysisMs`. A reporting attempt has a 15-minute budget for a regular deployment and 25 minutes for a gated rollout. Older receipts may omit timing details. `progress` holds the latest [promotion evidence](progressive-delivery.md) or `null`. A review for a gated app includes `strategy` and `analysis` with names, comparisons, thresholds and timing, excluding raw PromQL.

For an [autoscaled rollout](autoscaling.md), the plan includes `analysis.autoscaling.maxReplicas` and, for A/B, `previewPercent`. Release details include the same policy under `progress.autoscaling`. The `preview.scale` and `live.scale` fields inside progress describe each window's most recent metric check. For example, `{"generation":2,"demand":8,"stable":6,"candidate":2}` indicates a preview across eight serving pods. During live checks, `stable` counts the rollback reserve. These are observations at check time. Read the cluster's `RolloutScale` for the current assignment.

## 4. Verify the result

Wait for all three jobs to reach `succeeded`, then repeat step 2. The second commit pins the setting. The report should now show `unchanged` with an empty change list.

The sandbox is preview-only. In an installation with upgrades enabled, an authorized operator can submit a clean preview with `POST /api/v1/clusters/dev-0/upgrades`. The `preview` field takes the integer `seq` of the latest successful preview **on that cluster**. Replace the sample number with the reviewed sequence.

```json
{"preview": 7, "confirmCluster": "dev-0"}
```

A cluster has to be online and idle. The preview must be current, less than ten minutes old and tied to the same candidate. An unfinished apply blocks it. This API addresses exactly one cluster. Track the resulting job through `GET /api/v1/fleet`.

## Check for Gantry updates

```sh
gantry_request GET updates | jq '{current,latest,available,mode,allowed,checked}'
gantry_request POST updates/check --data '{}'
gantry_request GET fleet | jq '.clusters[] | {id,version,updateVersion}'
```

A user with fleet visibility can read the hub's cached result and request a refresh. Manual checks are limited to one per hub replica every 30 seconds. Inspect `checked` and `latest`. A missing latest version can indicate disabled checks, a check in progress or a verification failure. A cluster's `updateVersion` identifies a newer stable candidate visible to this operator. Earlier pins remain available in `candidates` for explicit previews.

For a [management upgrade](updates.md), `POST /api/v1/updates/hub` requires global `upgradeHub` permission and an enabled installation mode. Send the reviewed `current`, `version` (from `latest`), `image` and `confirm` set to `"hub"`. Kubernetes also requires `uid`, `generation` and `baseImage` from the reviewed workload's `uid`, `generation` and `image`. A conflict (409) requires another review. An accepted request starts the operation. Observe `workload` for the rolling update or `installation.state` for binary replacement and restart instructions. Verify the new `current` version after completion. This endpoint leaves every controller unchanged.

## 5. Edit a label

```sh
version=$(gantry_request GET fleet |
  jq -er '.clusters[] | select(.id == "dev-1") | .labelVersion')
change=$(jq -n --argjson v "$version" '{labelVersion:$v,changes:{region:"west"}}')
gantry_request PATCH clusters/dev-1/labels --data "$change"
gantry_request POST targets --data '{"selector":"selector: {environment: dev, region: west}"}'
unset GANTRY_TOKEN
```

Use JSON `null` for deletion. The built-in `cluster` key is read-only. A label change affects future selections. It cannot change role grants, production status or the destinations of already queued jobs.

## Responses and operational endpoints

Times are milliseconds since the Unix epoch. Success responses use HTTP 200. A release receipt contains `release`, `clusters` and `duplicate`. Before role filtering, the fleet response includes the latest 50 jobs, any older service or maintenance queue heads still awaiting completion, and the latest 40 audit events per cluster. Each audit event has an `id` that is unique within its cluster. A release ID remains queryable after it drops out of that view.

| Status | Action |
| --- | --- |
| 400 or 415 | Fix the request body, selector or media type. |
| 401 | Check the credential, signed webhook or browser session. |
| 403 | Check the actor, role scope, request origin and production policy. |
| 404 | Check the review ID, actor and expiration. |
| 409 | Re-read the queue, label version and destinations. Review again if stale. For a broken push cursor, redeliver missing events in order. |
| 503 | Check hub readiness, configuration revision and database access. Verify the previous receipt before resubmitting work. |

GitHub sends signed pushes to `POST /api/v1/hooks/github/{application}`. See [webhook setup](operations.md#bind-an-application). `/internal/wake` is private hub traffic.

## Managed enrollment

These operator routes exist only with the built-in issuer. Use an authenticated Beacon session or an operator token with `view` and `enroll` for the cluster. The [CLI and Beacon flow](controller-pki.md#enroll-a-cluster) keeps controller private keys off both APIs.

| Operator call | Request and response |
| --- | --- |
| `GET /api/v1/fleet` | Authorized clusters expose `enrollment` with `trustDomain`, `id`, `issuedAt` and `expires`. Times are Unix milliseconds. An empty ID indicates no active enrollment. |
| `POST /api/v1/clusters/{id}/certificates` | Send `confirmCluster` equal to the ID and `request` as a base64 DER PKCS#10 request signed by a fresh P-256 key, with no names or extensions. Returns PEM strings `certificate` and `ca`. A second active enrollment gets HTTP 409. |
| `POST /api/v1/clusters/{id}/certificates/revoke` | Send `confirmCluster` and the observed ID in `enrollment`. A stale ID gets HTTP 409. A successful revocation returns `true`, disconnects the replicas and invalidates earlier upgrade previews. |

## Controller endpoint

Use the separate [mutual TLS listener](operations.md#controller-mutual-tls) for controller traffic. The default Helm port is 8443. Each `POST /api/v1/controller/` operation requires TLS 1.3 or newer, a trusted cluster certificate and the matching bearer token.

| Operation | Purpose |
| --- | --- |
| `next` | Register a replica or wait for work |
| `renew` | Extend one `{seq, lease}` or submit `tickets` with up to 128 unique pairs for this cluster. Use a single pair for an initial check or a route change. Send periodic heartbeats as a batch, even for one service, to use the reserved writer capacity. A batch returns `renewed` with only the live sequence numbers. Cancel work on any omitted lease. |
| `certificates/renew` | Managed mode only. Submit the same request shape as enrollment with a fresh key in the final third of validity. The mTLS identity determines the cluster. Early renewal gets HTTP 409. |
| `prepare` | Record the intended object set and echo the reviewed strategy and optional autoscaling policy before applying it |
| `progress` | For scaled jobs, echo the scale target UID at staging and the workload digest before routing. Include the observed allocation with samples and capacity confirmations. Submit observations or request a phase change for the current lease. The hub returns the durable rollout state. |
| `samples` | A rollout offer with `batchSamples: true` supports 2–8 ready `samples` on the same cluster, each with a unique `seq`, its own `lease` and 1–8 `observations`. For scaled releases each entry also carries the same `scale` reading as an individual sample. The ordered `decisions` give each `seq` and its `progress`. Null progress rejects just that entry. Malformed batches fail before any writes. |
| `ack` | Finish the job. `X-Gantry-Ack-Replay: allow` on the original request and retry enables exact receipt replay across replicas. An expired or different lease cannot change a completed job. |

Missing or untrusted certificates and unknown cluster identities fail the handshake. A valid certificate with the wrong token or a revoked managed enrollment gets HTTP 401. These routes return HTTP 404 on the console endpoint. See the [delivery contract](architecture.md#push-and-recovery).
