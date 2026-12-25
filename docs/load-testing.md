# How long until every destination is validated?

The main exercise sends **5,000 distinct service changes to ten simulated clusters**. Each cluster has its own controller identity, lease renewals, work queue, counter publisher and Prometheus process. All ten share two hubs and one PostgreSQL writer. That gives 50,000 service and cluster pairs, each with its own job. A second revision of a service waits only for that service on that cluster.

Report when the first and last clusters finish, how many services passed on all ten and how long the last successful acknowledgement took. A failed or offline destination keeps the overall result incomplete. Keep the validation policy and failure counts alongside the times.

[Akuity's scale exercise](https://akuity.io/blog/argo-cd-ultimate-scalability) is a separate reference. They deployed 50 applications per cluster on 1,000 K3s clusters with Kustomize. This has the same installation count and a different load on each controller. Their report gives no directly comparable change-to-last-validation objective for Gantry.

See the [local measurements and their limits](benchmarks/README.md). To explore the recorded receipts without starting any clusters, run `task load:report -- docs/benchmarks/2026-12-24.json` and open `dist/load-report.html`.

## Choose a test

| Run | What happens inside the timer | What it establishes |
| --- | --- | --- |
| `task load:clusters` | Sign 5,000 pushes, target ten sites each, check preview and live traffic against the full Prometheus policy | Per-cluster and per-service confirmation times with simulated workloads |
| `task load:clusters:blue` | Switch to each simulated candidate, then run live checks | Blue/green timings for the same 50,000 jobs |
| `task load:clusters:rollback` | Give every candidate at one site a 10% HTTP 5xx rate | Require all 5,000 rollbacks and 45,000 promotions, and keep the overall release incomplete |
| `task load:clusters:protocol` | Send the same 5,000 changes and acknowledge immediately after preparation | Delivery overhead without any health checks |
| `task load` | Send a signed GitHub push through the hub, claim jobs, send prepared object identities and acknowledge simulated work | Hub throughput, SQL, wakeups, TLS and queue latency |
| `GANTRY_LOAD_PROFILE=kubernetes task load` | Update a Git branch, sign and deliver events, fetch Git, render Helm, dry-run and apply a ConfigMap, GET the new value and await the receipt | Change through Kubernetes object verification under a bounded number of workers |
| `GANTRY_LOAD_PROFILE=prometheus task load` | Deliver a signed event, simulate routes, send counters to a real Prometheus server and enforce the example gates | Decision latency, query volume and hub load during analysis |
| `task e2e:rollout` | Push a Git change, deliver a signed event, start pods, check readiness, shift traffic, query Prometheus and observe final release status | Small-scale application health and rollback, including a bad candidate at just one destination |
| `task e2e:services` | Install and then update 50 real services on one kind cluster with the full example policy | Parallel service progress, both versions available during analysis, actual HTTP 5xx checks and retirement of all old versions |

Use the [local prerequisites](../README.md#try-it-locally). The larger runs need several thousand available file descriptors, CPU, memory and space for etcd and temporary Git trees. Check `ulimit -n`. Both live tests need the [kind prerequisites](readiness.md#live-kubernetes-check). Use disposable local infrastructure. No load profile connects to your installed Gantry, Git provider or existing Kubernetes cluster.

### Repeatable workloads

The `load:clusters` commands use a local Linux container engine and a temporary Unix socket. The four tests share a compiled driver when run as a suite. Each A/B or blue/green exercise runs ten copies of the Prometheus binary from the pinned container image on host loopback. The controllers are independent clients in one Go test process. Ten simulated sites share the same host CPU, memory and disk. Choose an idle machine for comparable results. The 30-minute deadline limits the timed part of each run. It is separate from the four-minute deadline on each analysis window.

```sh
# Start small, then run all four workloads in sequence and build the report.
GANTRY_LOAD_NAME=smoke GANTRY_LOAD_CLUSTERS=10 GANTRY_LOAD_APPS=5 task load
task load:clusters:all
```

Each workload has its own isolated setup and clock. For a long test on a shared machine, run these commands one at a time. If a launch is interrupted, first save any partial JSON under a new name, then repeat that case and finish the remaining ones. Check the `started` time and `hubSHA256` in each receipt before combining them. An abrupt stop can leave a previous file in place.

```sh
task load:clusters
task load:clusters:blue
task load:clusters:rollback
task load:clusters:protocol
task load:report -- dist/load-clusters.json dist/load-clusters-blue.json \
  dist/load-clusters-5xx.json dist/load-clusters-protocol.json
```

Open `dist/load-report.html`. **Compare runs** puts the four tests on one scale. Select a workload to inspect it, or use **By cluster** to choose A/B, blue/green or the rollback exercise from the run list. The rank buttons switch between the first, p50, p95, p99 and last confirmation. Select the time column to put incomplete and slow clusters first. Switch to **Hub only** for the protocol test.

The recorded benchmark has a separate **Capacity tests** tab. It includes the earlier run that timed out during live analysis and the more constrained runs. Those have their own measurements and do not contribute to the primary comparison. Open **Metric checks** on an instrumented run to see waiting, query and decision times.

The recorded benchmark also includes **First result** and **Repeat** buttons. These keep the time scale fixed while you switch between runs. Open **Process samples** on a repeated workload to inspect the hubs, driver and Prometheus. The sampler excludes the database. A single suite run has no repeat controls. Inspect `sites` in the JSON for claim and terminal times. The common clock includes time waiting for a webhook slot. The driver sends up to 64 signed events at once and changes every service exactly once. Overlapping jobs continue while the next hooks arrive.

The four named workloads keep every site connected, disable response loss and fix the cluster and service counts. Use `task load` for different settings. Its default reference workload is 1,000 sites with 50 apps each and one changed app. Run each test separately. A new `NAME` preserves previous receipts in `dist/load-<name>.json`.

```sh
# Ten sites and independent metrics backends using container networking.
GANTRY_LOAD_NAME=ten GANTRY_LOAD_PROFILE=prometheus GANTRY_LOAD_CLUSTERS=10 \
  GANTRY_LOAD_APPS=5000 GANTRY_LOAD_CHANGES=5000 GANTRY_LOAD_DEADLINE=1800 \
  GANTRY_LOAD_MIN_PARALLEL=50 GANTRY_LOAD_PROM_SERVERS=10 \
  GANTRY_LOAD_COUNTER_INTERVAL=5 GANTRY_LOAD_PROM_WORKERS_PER_CLUSTER=8 task load

# Fail a single cluster with a 10% HTTP 5xx rate while the other nine promote.
GANTRY_LOAD_NAME=blue-bad GANTRY_LOAD_PROFILE=prometheus GANTRY_LOAD_CLUSTERS=10 \
  GANTRY_LOAD_STRATEGY=blueGreen GANTRY_LOAD_UNHEALTHY=1 GANTRY_LOAD_PROM_SERVERS=10 task load

# Competing replicas, a disconnected site and simulated lost responses.
GANTRY_LOAD_NAME=offline GANTRY_LOAD_CLUSTERS=10 GANTRY_LOAD_APPS=50 \
  GANTRY_LOAD_CHANGES=50 GANTRY_LOAD_REPLICAS=2 GANTRY_LOAD_OFFLINE=1 GANTRY_LOAD_LOST_ACKS=2 task load

# Real Git, Helm and ConfigMap readback in a shared Kubernetes API.
GANTRY_LOAD_NAME=kube GANTRY_LOAD_PROFILE=kubernetes GANTRY_LOAD_CLUSTERS=10 \
  GANTRY_LOAD_APPS=50 GANTRY_LOAD_CHANGES=50 GANTRY_LOAD_WORKERS=12 GANTRY_LOAD_DEADLINE=600 task load

# Single-site overlap and real pods are separate checks.
task load:services
task e2e:services
GANTRY_KIND_CLUSTERS=2 task e2e:rollout
```

The [driver](../internal/gantry/load_run_test.go) starts a new PostgreSQL 17 container bound to loopback by default and real hub processes. It issues a managed client certificate for each cluster, registers the replicas over TLS 1.3 and seeds a complete installation ledger. Setup, credential issuance and initial population are outside the clock. In-process controller clients use the real lease, renewal and acknowledgement protocol, with held receives opened before the change. The single host is both the load generator and the system being measured.

The [Kubernetes fixture](../internal/gantry/load_kube_test.go) uses a local Git repository and **one** envtest API server and etcd. It seeds one namespace per destination and one ConfigMap per installation. It runs the controller's deployment code and the production renderer in test subprocesses. Each successful receipt requires a readback of that destination's new value. A separate inventory pass after the clock checks every installation, including unchanged and offline destinations. There are no kubelets, image pulls, remote network hops or application health gates in this profile.

The [Prometheus profile](../internal/gantry/load_metrics_test.go) reads the [example policy](../examples/rollout/hub.yaml), including the two-minute lookback, minimum volume and stale-scrape checks. By default one local Prometheus server receives a pair of synthetic counters per active candidate once per second via the [OTLP HTTP receiver](https://prometheus.io/docs/guides/opentelemetry/). Each pair represents 100 requests per second. Set `UNHEALTHY` to give the first N sites a 10% 5xx ratio. Other sites have zero errors. Controller clients run the real queries and the hub decides each outcome. Prepared identities, Kubernetes readiness, traffic changes and retiring pods are simulated. The clock starts with the signed event. This measures the additional work of checking releases, including waiting for evidence. Do not add this time to the Kubernetes profile to predict a production rollout.

For larger tests, `PROM_SERVERS` assigns whole sites round-robin to independent local servers. `COUNTER_INTERVAL` staggers counter updates by site. Each group of sites has an independent publisher so a slow upload cannot hold up other groups. The publisher uses its actual observation time and never fills in a missed sample. These settings preserve the configured PromQL and decision intervals. A single machine running the driver and all endpoints must have enough CPU for the query peaks as well as control traffic. Check `driverGomaxprocs`, `hubGomaxprocs` and `prometheusGomaxprocs` together. The default runs Prometheus in a container. On Linux, `PROM_LOCAL=1` explicitly copies the executable from the same digest-pinned image into a temporary directory and runs it as your user on loopback with an empty scrape configuration. This avoids rootless container network forwarding overhead. PostgreSQL remains containerized. On a local Linux engine, `PG_SOCKET=1` disables the database container's network and shares only a temporary Unix socket directory with the hub processes. Keep topology, resource allocation and sampling cadence in the report.

Every controller replica has room for eight concurrent observation rounds. It waits for a slot before querying Prometheus and releases the slot once it records the result with the hub. Each round runs the three example queries concurrently. The initial delay, time between rounds and routing steps hold no observation slots. Each service keeps its own lease. Waiting for a slot consumes the analysis deadline. The driver and physical controller share this [window timer and checkpoint logic](../internal/gantry/rollout.go).

Overlapping rounds reuse up to eight Prometheus connections per controller replica. A 100 ms idle timeout allows reuse between closely spaced checks and releases the pool between waves. Ready observations can share one authenticated [controller request](api.md#controller-endpoint). Every job still has its own transaction. `controllerRequests.samples.requests` counts these HTTP requests, which carry 2–8 service results each. `controllerRequests.progress.requests` includes single samples and phase changes.

The driver can additionally limit just the query portion. The ten-cluster test sets `PROM_WORKERS_PER_CLUSTER=8` for each simulated cluster. This keeps the same ceiling on queries even if a site has more than one replica. Alternatively `PROM_WORKERS` sets a single shared limit for contention tests. Choose only one of these driver limits.

The [kind test](../integration/kind/rollout.sh) uses real controller pods, two destinations and a separate Prometheus instance per destination. By default the destinations are namespaces on one cluster. Set `GANTRY_KIND_CLUSTERS=2` on a suitably sized host to run two clusters. It uses real HTTP requests with accelerated [error-rate checks](progressive-delivery.md). `dist/rollout-results.json` records a healthy deployment, a partial rollback and recovery. The external timer runs from immediately before a local Git push until the test observes a terminal result via the API, sampled every half second. A partial failure has three distinct outcomes. `changeToRollbackObservedMs` records when the failed site acknowledged restoration, `changeToTerminalObservedMs` records the last result across both sites and `changeToValidatedObservedMs` remains null.

The [50-service exercise](../integration/kind/rollout.sh) runs on one disposable cluster with two controller replicas for the selected destination. It loads the full A/B policy directly from the example, sends 50 signed hooks with separate credentials per wave and directs real requests to each regular and preview Service. The update requires all 50 previews to overlap, then all 50 live windows to overlap, with 100 available Deployments at both checks. After promotion only the new slots may serve. `dist/service-results.json` contains all release records and the hub and observer clocks. A separate Deployment watch writes `dist/service-watch.jsonl`. For each service, the test checks availability of the previous slot until approval, readiness of the new one by that point and observed scale-down of the old one at or after approval. These timestamps show when the test received each watch event. The observer queries all releases in batches, waiting five seconds between sweeps. `analysisOverlapMs` measures from the last live check window starting to the first service passing the complete policy. `liveOverlapMs` continues until the first job finishes. The chart shows both approval and final confirmation for each service. The [kind node configuration](https://kind.sigs.k8s.io/docs/user/configuration/#kubeadm-config-patches) raises `maxPods` to 160. A per-run Podman configuration sets a limit of 8,192 tasks for this disposable lab, covering the kubelet, workload and runtime threads. Rootless labs also need enough unprivileged kernel keyring entries for all pods and containers. A per-user quota of 200 was exhausted in this test. The disposable guest used `kernel.keys.maxkeys=2048` and `kernel.keys.maxbytes=524288`. The scripts leave host settings alone.

### Restrict the available CPUs

For a controlled comparison, run both builds with the same policy and CPU list. Keep the normal check intervals and record incomplete runs. On Linux, [taskset](https://man7.org/linux/man-pages/man1/taskset.1.html) can limit the driver and its children. Check which logical CPUs are available on your test host first. The following example uses the eight CPUs selected on the measurement host.

```sh
taskset --cpu-list 0,2,4,6,8,10,12,13 task load:clusters
```

Save the previous receipt before running this command. It writes the usual `dist/load-clusters.json`. Inside the measurement archive, `capacity/controlled.py` runs the same test on prebuilt binaries and collects CPU affinity and host pressure samples. The database lives in a separate container. A busy shared test host can cause evidence to arrive too late even with healthy traffic.

### Size the monitoring path

The example has three queries per round. For an A/B update, each healthy service needs three passing rounds in preview and another three on live traffic. That is at least **18 queries per destination**, or **900,000 queries** when 5,000 services change on ten sites. Retries and inconclusive samples add more.

A synchronized round for 5,000 services at one cluster needs 15,000 queries. All ten together need 150,000. Finishing one round in 15 seconds would require an average of 1,000 queries per second per server during sampling. Actual demand is uneven. Each window starts with two minutes of waiting, and many services can finish staging together. Measure concurrent queries, queue time, execution time, scrape freshness and ingest lag at the monitoring backend as well as in Gantry. Verify that enough **fresh** rounds can finish before the window expires.

### Interpret a run

Build a portable comparison with the exact receipts you want to include. Switch between workloads and milestones in `dist/load-report.html`. For a large multi-cluster test the comparison groups runs with the same cluster count, installed applications per cluster and updates per cluster as the first large Prometheus run. Other workloads retain their own tabs. An incomplete release can have a fast p99. The report keeps **All** empty until every destination is validated. Live pod tests show the time to observe the whole release. The 50-service timeline shows each job from claim through validation, sorted by finish time. Choose a service for exact phase timings. Milestone buttons select the service at that rank and keep the full timeline visible.

```sh
task load:report -- dist/load-clusters.json dist/load-clusters-protocol.json \
  dist/load-blue-bad.json dist/load-kube.json dist/rollout-results.json dist/service-results.json
```

To compare two runs of the same ten-cluster workload, save the first receipts in a separate directory. Generate a second set and pass `--repeat` between the groups. The file names, hub build, cluster list and options must match. Each file's original timing and target counts remain intact.

```sh
# Run after task load:clusters:all
first="$(mktemp -d dist/first-XXXXXXXX)"
cp dist/load-clusters.json dist/load-clusters-blue.json dist/load-clusters-5xx.json \
  dist/load-clusters-protocol.json "$first/"
task load:clusters:all
task load:report -- "$first"/load-*.json --repeat dist/load-clusters.json \
  dist/load-clusters-blue.json dist/load-clusters-5xx.json dist/load-clusters-protocol.json
```

Use the JSON to diagnose individual runs.

```sh
jq '{expected,succeeded,failed,unconfirmed,confirmedMs,services,metrics,controllerRequests}' dist/load-clusters.json
jq '.sites[] | {cluster,succeeded,failed,unconfirmed,peakConcurrent,confirmedMs,terminalMs}' dist/load-clusters.json
jq '.changes | sort_by(.pushToLastMs) | reverse | .[:5] | map({
  application,pushStartedMs,pushResponseMs,pushToLastMs,slowest:.hub.slowest
})' dist/load-clusters.json
```

- **Cluster completion.** Each `sites[]` entry covers all changes planned for that cluster. Its `confirmedMs.all` is the last successfully acknowledged service. `terminalMs.all` can include a rollback. The fleet's last confirmation equals the slowest cluster's last confirmation when all sites pass.
- **Service completion.** One service contributes one duration to `services.burstToLastMs` when every target has succeeded. `services.pushToLastMs` measures those same releases starting just before their individual signed requests. The latter excludes waiting to send the webhook. Both distributions use the original count of changed services. Individual durations are available in `changes[].pushToLastMs`.
- **`confirmedMs.all` is the headline.** One monotonic clock covers the change through the last successful acknowledgement response. The protocol clock starts just before sending the signed events. The Kubernetes clock starts before moving the branch. A burst uses the same start for every app. `firstLeaseObservedMs` uses the same clock and includes waiting for earlier jobs on that destination.
- **One job per service per cluster.** Fifty distinct services can share the same five minutes of A/B analysis. A second revision of any one service waits for that service. The actual time also includes staging, readiness, evidence collection, retirement and acknowledgement. Inspect `changes[].confirmedMs` from the common start and compare `firstLeaseObservedMs` with per-stage timings.
- **Measure overlap directly.** `parallelism.minSitePeak` and `maxSitePeak` are the lowest and highest peak counts of simultaneous executions at connected sites. `sitesAtFullOverlap` counts sites where every changed application ran at once. Each interval covers execution on the acknowledged attempt, including any wait for a local Kubernetes worker. Earlier abandoned attempts are excluded. This shows how many jobs overlap. The kind exercise separately checks that every version is actually available.
- **Time to contain a failure is separate.** `terminalMs` includes acknowledged successes and failures. An offline site leaves its `all` null. During a deliberate 5xx fault, `metrics.rollbackMs` measures the time until the failed sites report rollback. Its denominator is the number of injected failures, counted across the affected applications. Only a confirmed `threshold_failed` result on an intended site contributes.
- **The denominator stays fixed.** Nearest-rank milestones cover every planned app and cluster pair. With 999 of 1,000 successes, the 99th percentile can exist and `all` must stay null. Count failures, retries and unconfirmed jobs separately. Never drop a disconnected cluster from the denominator or count a rollback as a successful validation.
- **The [release API](api.md#release-validation) is the operator view.** Each app has its own clock. Database transaction timestamps measure release creation through the hub recording the claim or terminal receipt. They exclude earlier webhook travel and returning the response. Controller durations use local elapsed time on the reporting attempt. Compare phase distributions to locate pressure. Adding phase percentiles does not recover the end-to-end percentile.
- **A missed response is different from repeated execution.** `receiptRetries` counts acknowledgement retries, `retried` counts jobs leased more than once, and `requestErrors` includes recovered client errors. `executionSlotWait` measures the shared test machine's Kubernetes worker limit inside a lease. In a real controller receipt, `timing.renderWaitMs` measures time queued for a Git and Helm worker. The control plane can hand out work much faster than a single machine can run Helm.
- **Locate overloaded endpoints.** `controllerRequests` measures HTTP responses by operation before receipt-loss injection. Inspect timeouts, transport errors, stale conflicts, server errors and responses over five seconds. A held `next` can normally take 20 seconds. A long renewal is more urgent. Counts in `controllerRequests.renew.timeouts` can include multiple batches sharing one deadline. Check them even when `requestErrors` is zero. The next successful heartbeat can preserve a job's original lease. Metrics exclude calls cancelled during shutdown.
- **Reconcile the database.** The driver compares its counts against `database.jobs` and compares promotion and rollback confirmations against `database.phaseEntries` from the audit log. A mismatch fails the run. Repeated live windows can create more `rollout.live` entries than jobs. The diagnostic `database.sequentialRowsRead` counts live rows fetched by sequential scans since setup, including verification. These [PostgreSQL counters](https://www.postgresql.org/docs/17/monitoring-stats.html#MONITORING-PG-STAT-ALL-TABLES-VIEW) can lag. Check query plans before attributing a cost to one request.
- **Check the traffic generator.** `metrics.maxCounterIntervalMs` reports the longest observed gap between updates started for the same active group of sites. `metrics.maxCounterPublishMs` reports the longest time to send a group, including encoding and ingestion responses. Check both against the configured cadence and scrape-age threshold.
- **Check sampling delays.** `metrics.maxObservationWaitMs` gives the longest wait for a single round, including controller admission and any extra query limit in the driver. It is omitted for a sub-millisecond maximum. `stageMs.observationWait` reports the cumulative wait per successful execution. Each round is rounded down to whole milliseconds.
- **Separate waiting from processing.** In the report open **Metric checks** for a workload. `metrics.admission` measures waiting for the controller and any additional driver slot, excluding the configured delays. `metrics.query` covers the round's concurrent PromQL requests together. `metrics.decision` covers the return from the queries through the hub response, including any wait to send. Each records a count, mean and maximum in microseconds and counts at or above one and fifteen seconds. Admission uses the controller's whole-millisecond measurements. Expired or cancelled rounds can end before reaching the next step.
- **Check query volume.** `metrics.queries` counts Prometheus queries, and `metrics.unavailable` counts unusable query responses before the hub's freshness check. `queryTransportErrors` includes transport failures, cancellations and timeouts. `queryCancelled` and `queryTimeouts` count the subset with cancellation or deadline errors at the transport. The controller cancels in-flight queries when an analysis window closes. `queryStatusErrors` counts non-200 responses. `newQueryConnections` and `reusedQueryConnections` count connections assigned to query attempts. A cancellation can happen before connection assignment. `metrics.staleChecks` counts readings the hub rejected as stale. `metrics.repeatLiveWindows` counts retirement checks that required fresh live evidence before scale-down. Two consecutive failing rounds force a rollback with the example settings. A deliberate failure test passes only if the selected destinations fail with `threshold_failed` and every other connected site passes. The release remains incomplete.
- **Interrupted tests keep the original target count.** If the driver receives SIGINT or SIGTERM while measuring, it stops taking work, writes a partial receipt with `failures.interrupted` and exits unsuccessfully. Hitting the test deadline records `failures.deadline_exceeded`. Check `unconfirmed` and `database.jobs`. Interruption can leave queued and running jobs in the final database snapshot. The driver cleans up its disposable services on graceful exit. A forced stop of the test process or its launcher can prevent both cleanup and a receipt. Check for unfinished test containers before retrying. Stopping before measurement begins also leaves no measurement.
- **Pass criteria depend on the scenario.** For normal runs require `complete`, all expected responses and hub counts, and a clean inventory check in Kubernetes mode. The offline test passes only if the expected jobs remain queued. It stops once the connected clients finish. It tests honest reporting without measuring reconnection time. The deadline ends data collection. Set `GANTRY_LOAD_BUDGET_MS` to require complete success within a stricter measured time. The JSON is written before that assertion. Apply a budget to a single healthy workload. A deliberate rollback or offline test leaves validation incomplete and fails a completion budget. The chart labels a missed budget while preserving the measured time for a complete release. Changing the percentile never changes the budget result.

### Controls

All settings below have the prefix `GANTRY_LOAD_`. Use a DNS label for `NAME`.

| Setting | Default | Allowed values |
| --- | --- | --- |
| `PROFILE` | `protocol` | `protocol`, `kubernetes`, `prometheus` |
| `CLUSTERS` | 1,000 | 1–1,000 |
| `APPS` | 50 | 1–5,000 per cluster, up to 100,000 total installations |
| `CHANGES` | 1 | 1–`APPS`, one signed push per changed app |
| `PUSH_WORKERS` | Smaller of 64 and `CHANGES` | Maximum concurrent webhook requests, from 1 through `CHANGES` |
| `MIN_PARALLEL` | 1 | Minimum peak concurrent executions required **at every connected site**, up to `CHANGES` |
| `HUBS` | 2 | 1–4 |
| `HUB_CPUS` | 0 | Go scheduler limit per hub, 0 inherits Go's default, 1–256 sets `GOMAXPROCS` |
| `PG_SOCKET` | 0 | 1 connects to the isolated PostgreSQL container via a Unix socket on a local Linux host |
| `REPLICAS` | 1 | 1–2 per cluster |
| `OFFLINE` | 0 | 0 through `CLUSTERS` minus one |
| `LOST_ACKS` | 0 | 0 through the connected cluster count. Drop the first successful acknowledgement response per active replica at that many sites. |
| `WORKERS` | Smaller of 12 and Go's scheduler limit | 1–64, caps execution against the one shared Kubernetes API in the load driver only |
| `DELAY_MS` | 0 | 0–60,000, protocol only |
| `STRATEGY` | `ab` | `ab` or `blueGreen`, Prometheus only |
| `PROM_LOCAL` | 0 | 1 runs the image's Prometheus binary directly on the host loopback interface |
| `PROM_WORKERS_PER_CLUSTER` | 0 | Independent concurrent observation rounds per simulated cluster, up to `CHANGES`. Zero disables the extra per-site limit. |
| `PROM_WORKERS` | 0 | Maximum concurrent observation rounds across the driver, up to `CLUSTERS` × `CHANGES`. Zero leaves the controller limits in effect without a shared limit. |
| `PROM_SERVERS` | 1 | 1 to the smaller of 16 and `CLUSTERS`, Prometheus only |
| `PROM_CPUS` | 4 | With `PROM_LOCAL=1`, sets `GOMAXPROCS` per Prometheus server to 1–256. This only affects the local test endpoint. |
| `COUNTER_INTERVAL` | 1 | 1–10 seconds between synthetic counter updates, fixed at 1 for accelerated tests |
| `UNHEALTHY` | 0 | Up to the connected cluster count, Prometheus only |
| `FAST` | 0 | Set to 1 for an accelerated Prometheus smoke test with 5 s lookback and delay, 1 s interval, 7 s drain and 40 s timeout. |
| `DEADLINE` | 180, or 600 for Prometheus | 1–43,200 seconds, timed section only |
| `BUDGET_MS` | 0 | 0–43,200,000, zero disables the time budget |

## Qualify a production fleet

Use the same release IDs and fixed target counts on independently provisioned clusters. First run warm and cold changes separately. Capture the Git provider event time, signed request arrival, durable enqueue, first lease, source, render, dry run, apply, pod readiness, analysis, retirement and the last confirmed result. Keep clock synchronization error in the report. For a black-box measurement, start a monotonic timer at push and stop when the API confirms the whole release. Include webhook transit and the observation interval.

1. Repeat single-cluster, label-selected and fleet changes against typical and worst-case charts. Change repository layouts, admission webhooks, cache state, network delay, image size and API throttling independently. Include typical background changes, label filtering, UI sessions, upgrades and certificate renewal.
2. Run increasing sustained push rates and long soaks. Report per-release and per-destination p50, p95, p99, last success, failed and still-queued counts. Record throughput, queue age, CPU, RSS, database transaction conflicts and pool waits, Git traffic, Kubernetes 429s and Prometheus query duration. Watch backlog recovery after stopping the load. Repeat runs and show variation.
3. Kill a hub, restart controllers, disconnect a site and fail the database writer. Replay webhooks and drop replies. Verify eventual recovery, exact membership, no accidental promotions, no duplicate application effects and bounded retry amplification. Track time to **restored traffic** separately from time to successful rollout.
4. Set budgets for delivery overhead and total validation independently. Include the configured observation windows in the latter. For the [example policy](../examples/rollout/hub.yaml), a healthy A/B update spends at least five minutes checking preview and live traffic. A request-volume floor must be achievable in the smaller cohort. Keep the previous version available while checks run.

Only claim capacity for the tested workload, topology and failure modes. Publish software versions, host and database sizes, raw receipts, test parameters and any competing load with each result.
