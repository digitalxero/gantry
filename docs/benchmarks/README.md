# How long does it take to validate every deployment?

**All 50,000 healthy deployments passed in both runs of each strategy.** We changed 5,000 services on each of ten simulated clusters. The batch clock starts before the first signed push. Validation ends when the last target confirms promotion.

| Time to finish | First run | Repeat |
| --- | ---: | ---: |
| A/B, all 50,000 validated | 8m 7.184 s | 7m 10.449 s |
| Blue/green, all 50,000 validated | 6m 36.513 s | 4m 38.436 s |
| One unhealthy site, all 5,000 rollbacks | 5m 56.779 s | 4m 14.297 s |
| One unhealthy site, all 50,000 replies | 6m 20.319 s | 4m 30.501 s |
| Hub only, all 50,000 acknowledgements | 1m 53.523 s | 1m 57.620 s |

- **One service across all ten clusters.** Measured from its own signed webhook, the slowest A/B service took 6m 35.218 s and 6m 17.868 s respectively. The batch times also include waiting for a sender.
- **Rollback.** Injecting a 10% HTTP 5xx rate at one site led to 5,000 rollbacks there and 45,000 promotions elsewhere in each run. Fleet-wide validation stayed incomplete. The hub-only test skips health checks entirely.
- **Real Kubernetes.** On a separate kind cluster, all 50 services updated concurrently in 5m 42.406 s. A watch observed each previous Deployment scale to zero after approval.
- **Limits.** A previous build timed out on 5,547 A/B deployments under load. In a separate test of the current build, one of two runs across 1,000 simulated sites had 29 timeouts. Both results are included below.

The driver ran ten controller clients in a single process, each with its own Prometheus server. Two real hubs and a fresh PostgreSQL database handled each workload. The driver simulated workloads, traffic and counters. The same binaries and settings ran twice on a shared host. These times do not establish production capacity.

## Explore the results

[Reproduce these workloads](../load-testing.md) or build the chart from the [recorded results](2026-12-24.json).

```sh
task load:report -- docs/benchmarks/2026-12-24.json
```

Open `dist/load-report.html` and select a workload in **Compare runs** to see the individual clusters. The controls change the run and percentile. The JSON contains the input settings, build identifiers, per-cluster timings, failure counts and SHA-256 digests of the raw receipts.

The `gantry-measurements.zip` archive contains `cluster-times.csv` and `service-times.csv` for all four workloads and their repeats.

| Service time | Starts at | Ends at |
| --- | --- | --- |
| `webhook_to_all_ms` | Sending this service's signed webhook | Last successful response |
| `batch_to_all_ms` | Start of the batch, including time waiting for a sender | Last successful response |
| `hub_to_all_ms` | Hub enqueue time | Last success recorded by the hub |

Incomplete times stay blank. The protocol workload measures acknowledgement only. Run `python3 export.py` inside the unpacked archive to recreate both CSVs. With Python 3.9 or later, `python3 validate_export.py` verifies digests, target counts, service percentiles and the slowest cluster time against the raw results.

## 10 clusters with 5,000 service updates each

The timer starts before the first signed event. It includes waiting for one of 64 webhook senders, hub admission, leasing, preparation, any configured gates, and acknowledgement. A service contributes a success at each cluster that confirms promotion. The final column requires every intended success. Results use the original target count for nearest-rank percentiles.

| Workload | Successful receipts | First | p50 | p95 | p99 | All |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| A/B | 50,000 / 50,000 | 5m 6.419 s | 7m 0.164 s | 8m 0.213 s | 8m 4.649 s | 8m 7.184 s |
| Blue/green | 50,000 / 50,000 | 2m 36.123 s | 4m 57.016 s | 6m 32.388 s | 6m 35.114 s | 6m 36.513 s |
| Blue/green, one site unhealthy | 45,000 / 50,000 | 2m 44.448 s | 5m 12.988 s | Incomplete | Incomplete | Incomplete |
| Hub protocol | 50,000 / 50,000 | 83 ms | 1m 9.719 s | 1m 49.035 s | 1m 52.689 s | 1m 53.523 s |

The [full policy](../../examples/rollout/hub.yaml) checks that the candidate's HTTP 5xx ratio is at most 1%, the two-minute request count is at least 200 and the oldest sample is under 30 seconds old. All three conditions must pass together in three consecutive rounds. Two consecutive failed rounds or a four-minute timeout trigger restoration. A/B checks the preview and then live traffic. Blue/green checks live traffic. The minimum wait for a healthy update is five minutes for A/B and two and a half minutes for blue/green. The protocol test has no health checks.

In the fault run, `site-0000` had a 10% error rate. It reported 5,000 simulated rollbacks by **5m 56.779 s**. The final response, including successes on the other nine sites, arrived at 6m 20.319 s. No service passed on every cluster.

### A/B by cluster

Each row covers 5,000 targets from the same starting point. Peak counts simultaneous executions of the attempts with acknowledged results. It includes the time spent waiting for evidence.

| Cluster | Passed | Peak | First | p50 | p95 | p99 | All |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `site-0000` | 5,000 | 5,000 | 5m 6.815 s | 6m 59.644 s | 8m 0.039 s | 8m 4.419 s | 8m 5.481 s |
| `site-0001` | 5,000 | 5,000 | 5m 6.989 s | 7m 0.487 s | 8m 0.856 s | 8m 5.355 s | 8m 6.396 s |
| `site-0002` | 5,000 | 5,000 | 5m 6.419 s | 6m 58.790 s | 7m 57.993 s | 8m 1.976 s | 8m 3.245 s |
| `site-0003` | 5,000 | 5,000 | 5m 7.228 s | 7m 1.043 s | 8m 1.100 s | 8m 5.954 s | 8m 7.184 s |
| `site-0004` | 5,000 | 5,000 | 5m 6.598 s | 6m 59.715 s | 7m 59.909 s | 8m 3.925 s | 8m 4.778 s |
| `site-0005` | 5,000 | 5,000 | 5m 6.742 s | 7m 0.239 s | 8m 0.257 s | 8m 4.563 s | 8m 5.701 s |
| `site-0006` | 5,000 | 5,000 | 5m 6.701 s | 7m 0.323 s | 7m 59.959 s | 8m 4.300 s | 8m 5.173 s |
| `site-0007` | 5,000 | 5,000 | 5m 6.763 s | 7m 0.090 s | 8m 0.115 s | 8m 4.448 s | 8m 5.637 s |
| `site-0008` | 5,000 | 5,000 | 5m 6.705 s | 7m 0.467 s | 7m 59.909 s | 8m 4.211 s | 8m 5.104 s |
| `site-0009` | 5,000 | 5,000 | 5m 6.936 s | 6m 59.512 s | 8m 1.259 s | 8m 6.016 s | 8m 7.122 s |

At 3m 44.752 s into the first A/B batch, a read-only database check found all 50,000 jobs running at once. Each cluster had 5,000 distinct services on their first lease and zero expired leases. The archive includes `checks/dense-active.json` and the PostgreSQL query in `checks/active-jobs.sql`. Running includes time waiting for the next metric round. It does not mean the test started 50,000 pods.

### A/B by service

Each of the 5,000 services contributes once when its last cluster confirms. The second clock excludes time waiting for the driver to send that service's webhook.

| Clock | First | p50 | p95 | p99 | All |
| --- | ---: | ---: | ---: | ---: | ---: |
| Batch to final cluster | 5m 7.228 s | 7m 1.043 s | 8m 1.259 s | 8m 6.016 s | 8m 7.184 s |
| Individual webhook to final cluster | 5m 7.228 s | 6m 19.376 s | 6m 33.849 s | 6m 34.726 s | 6m 35.218 s |

All webhook responses arrived by 1m 33.619 s. Every target had received a first lease by 2m 39.648 s. The A/B run recorded 900,000 queries, 0 unusable query results, 0 stale readings, 0 repeated live windows, 0 receipt retries and 0 jobs with more than one lease. The longest measured wait to start an observation round was 15.910 s. Synthetic counters were published every five seconds, with a longest observed interval of 5.094 s.

| Workload | Driver errors | HTTP errors | ACK retries | Jobs re-leased |
| --- | ---: | ---: | ---: | ---: |
| A/B | 0 | 0 | 0 | 0 |
| Blue/green | 0 | 0 | 0 | 0 |
| Blue/green, one site unhealthy | 0 | 0 | 0 | 0 |
| Hub protocol | 0 | 0 | 0 | 0 |

The driver counted 0 missed deadlines among 67,418 lease renewal calls. Batches in a renewal cycle share a deadline, so the count can include multiple calls in that cycle. The driver checked all 50,000 acknowledgements against the hub ledger.

The HTTP counts include timeouts and non-200 responses before any simulated losses. Driver errors include acknowledgement retries and failed calls that surfaced to the dispatcher. The two counters overlap. Neither measures the number of failed deployments.

### How the controller spent each metric round

These measurements are per round in the main A/B simulation. Waiting excludes the delays specified by the policy. Recording includes waiting to send, hub processing and returning the result. The per-round figures do not include the Kubernetes health checks performed in the live test.

| Stage | Rounds | Mean | Maximum | At least 15 s |
| --- | ---: | ---: | ---: | ---: |
| Waiting for capacity | 300,000 | 1,797.554 ms | 15,910.000 ms | 587 |
| Three concurrent PromQL queries | 300,000 | 6.865 ms | 378.698 ms | 0 |
| Recording the decision | 300,000 | 37.959 ms | 702.911 ms | 0 |

The controller clients sent 34,668 grouped observation requests. Singleton checks and other phases accounted for 479,197 individual progress requests. The Prometheus client recorded 29,915 new connection assignments and 870,085 reused ones.

### What changed between runs?

The controller clients started work sooner on the blue/green repeat. All targets had a first lease by 2m 2.578 s, compared with 3m 28.982 s on the first run. That let all 5,000 services overlap on each cluster. On the first run some finished before others began, with 4,093 to 4,123 concurrent jobs at peak.

The hub-only workload shows why both clocks matter. In the first run, the last webhook started after 1m 52.373 s. In the repeat it started after 1m 15.584 s. The slowest individual request through all ten acknowledgements took 6.489 s and 52.202 s, respectively. Only the batch clock captures time in the sender queue. These are two observations on a shared host. They cannot establish a latency guarantee.

The `repeatRuns` section of the JSON includes per-cluster times for the second pass. Select **First result** or **Repeat** in the interactive report to switch sets on a common scale. The first run opens by default. In the A/B repeat 33 renewal requests missed their deadlines. The number of jobs that needed a new lease was 0.

### Resource use on the repeat

Each cell shows **peak sampled resident memory / CPU seconds** for the named group. CPU time sums across cores and processes. The driver includes all ten controller clients, webhook senders, synthetic traffic and result collection.

| Workload | Two hubs | Shared driver | Ten Prometheus processes |
| --- | ---: | ---: | ---: |
| A/B | 202 MiB / 1,507 s | 2,082 MiB / 1,534 s | 1,019 MiB / 387 s |
| Blue/green | 203 MiB / 1,101 s | 1,958 MiB / 1,069 s | 999 MiB / 198 s |
| Blue/green, one site unhealthy | 205 MiB / 1,106 s | 1,975 MiB / 1,083 s | 1,005 MiB / 186 s |
| Hub protocol | 186 MiB / 420 s | 140 MiB / 350 s | — |

We sampled the test driver and its children about every two seconds, including setup and result collection. CPU uses the largest sum of [user and kernel ticks](https://man7.org/linux/man-pages/man5/proc_pid_stat.5.html) observed while the group had its full process count.

[Resident memory](https://man7.org/linux/man-pages/man5/proc_pid_status.5.html) is approximate, can count shared pages multiple times and can miss short peaks. The PostgreSQL container, container engine and unrelated processes are excluded. These samples cannot size a production cluster. The raw archive contains `repeat/load-resource-samples.jsonl` and the optional Linux wrapper `repeat/sample.py`.

### What happened under CPU pressure

A previous build completed two A/B runs in 8m 2.116 s and 8m 8.064 s. The next attempt recorded **5,547 live analysis timeouts**. All 50,000 jobs reached live traffic. Every timed-out job restored the old version in the simulation, and only 4,331 services validated across all ten sites. No lease was reissued. That run counted 770 query transport errors before separate cancellation counters existed. Their individual causes are unknown.

Open **Capacity tests** to inspect the ten sites in any of these runs. Each included the same four-minute windows, HTTP 5xx threshold and sample counts required for approval. A successful time and a time until the last reply answer different questions.

| A/B experiment | Validated | All validated | All replies | Longest wait to sample | New Prometheus connections |
| --- | ---: | ---: | ---: | ---: | ---: |
| Earlier build under load | 44,453 | Incomplete | 9m 2.945 s | 52.551 s | — |
| Individual checkpoints | 50,000 | 7m 17.390 s | 7m 17.390 s | 12.240 s | 642,214 |
| Uncompressed Prometheus replies | 50,000 | 6m 59.783 s | 6m 59.783 s | 15.193 s | 663,278 |
| Grouped observations | 50,000 | 6m 42.389 s | 6m 42.389 s | 3.030 s | 690,662 |
| 100 ms connection reuse | 50,000 | 6m 46.476 s | 6m 46.476 s | 1.693 s | 18,896 |
| Earlier build · 8 logical CPUs | 50,000 | 8m 8.837 s | 8m 8.837 s | 22.497 s | 566,695 |
| Updated controller · 8 logical CPUs | 50,000 | 7m 1.716 s | 7m 1.716 s | 1.669 s | 23,503 |

We instrumented the previous build, then tested cumulative changes to Prometheus requests and hub writes. Grouped observations share a single TLS 1.3 connection per request. Each service still has its own database transaction, lease, deadline and decision. A short idle timeout allows reuse of Prometheus connections between nearby checks. The host had other workloads. Differences between individual runs include changes in available compute capacity.

Across 300,000 rounds the earlier controller waited an average of 7,857.449 ms to start a check. 36,602 waits lasted at least 15 seconds.

The updated controller averaged 15.071 ms over 300,000 rounds, with 0 waits of 15 seconds or longer. These are observations from the two runs with eight logical CPUs. They include only the wait to enter the check, excluding the query and hub response.

For the last two tests we used [taskset](https://man7.org/linux/man-pages/man1/taskset.1.html) to start the driver, two hubs and ten Prometheus servers on the same set of eight logical CPUs. Each two-second sample checked the [allowed CPUs](https://man7.org/linux/man-pages/man5/proc_pid_status.5.html) of the observed processes. CPU affinity limits where tasks can run. It does not reserve cores. The database ran separately. In both tests its main process had access to all 20 CPUs when checked.

The host-wide [CPU pressure](https://www.kernel.org/doc/html/latest/accounting/psi.html) measurements were 41.19% and 21.56% respectively. These are the shares of time some task on the machine was waiting for CPU, including setup and result collection. See `capacity/controlled.py` in the archive for the exact command and sampler.

### Earlier bottlenecks

An early build acknowledged 24,081 promotions and 25,919 failures, with 0 unconfirmed and 8,535 jobs leased again. 25,919 responses reported analysis timeouts. It used the same 10 × 5,000 layout and the same example policy. The raw archive retains this failure alongside the completed runs.

On this workload a PostgreSQL generic plan for the ownership check could scan all 50,000 installed applications on a miss. The lease lookup could scan all 5,000 jobs of a site when nothing had expired. A diagnostic EXPLAIN run reproduced both. The revised queries use the object indexes and isolate the expired leases before sorting. The first database snapshot recorded 1,215,500,000 rows read by sequential scans of installed applications. The second recorded 50,000 including setup.

In that second test, every cluster reached 5,000 active service jobs without losing a lease. The hub recorded 27,584 successes and 22,416 analysis timeouts. The controller could still query Prometheus faster than it could submit fresh observations. It now reserves room for the whole round before taking a sample, through the hub's decision. It also admits sampling, retirement checks and rollback requests separately from staging.

A third test using that admission rule recorded 50,000 promotions in 9m 42.527 s with 0 stale readings and 0 re-leased jobs. The current build also checks receipt durations using the job's own attempt limit. Pressure on the shared host varied, so these measurements cannot assign a speedup to an individual change.

Four earlier launches stopped before writing results. The cause of the SIGTERM signals is unknown. We saved their database snapshots in the archive and excluded each attempt from the timing tables. On the current build both commands ran all four workloads to completion.

| Earlier attempt | Succeeded | Rolled back | Pending |
| --- | ---: | ---: | ---: |
| First blue/green | 5,977 | 0 | 44,023 |
| First fault injection | 0 | 0 | 50,000 |
| Second blue/green | 30,863 | 0 | 19,137 |
| Second fault injection | 21,957 | 4,080 | 23,963 |

## Other checks on the current build

| Workload | Validated | First | p50 | p95 | p99 | All |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| One controller, 50 A/B services | 50 / 50 | 5m 0.183 s | 5m 0.449 s | 5m 0.660 s | 5m 0.665 s | 5m 0.665 s |
| Git and Helm, shared API | 500 / 500 | 410 ms | 5.608 s | 9.818 s | 10.107 s | 10.182 s |

- The Git and Helm workload used one envtest API and 12 execution slots. All 500 installation records were checked after the timed section. A ConfigMap readback verifies an applied value. It cannot establish pod health.
- One deliberately disconnected site left 50 of 500 jobs queued with 4 acknowledgement retries at the connected sites. The run used two replicas per cluster.
- An earlier single-site simulation received SIGTERM after its first live round. Its partial database snapshot is in the archive. The 50-service measurement above is a fresh, complete run.
- In earlier stop tests the driver received SIGTERM or SIGINT after 1,000 first leases. Both retained the incomplete results and removed the two disposable containers. A one-second deadline left 50 unconfirmed jobs and removed its database. A hard kill can still prevent cleanup.
- On the previous build, an intentional one-millisecond budget failed as expected. The driver still wrote a complete receipt for all 50 jobs. Four separate race-enabled driver checks covered lost responses, two replicas, endpoint isolation and the deadline.
- On this build, with accelerated A/B windows, one site rejected all 10 bad versions by 6.388 s. The other sites confirmed 90 successes. A second pass with Go race instrumentation in the driver confirmed 90 successes and 10 rollbacks. Both fault checks kept the fleet incomplete. Separate integration tests with the Go race detector covered the hub and controller on PostgreSQL.

### What happens when 1,000 sites share a metrics server?

We sent a single service change to 1,000 simulated sites with 50 installations each. Each client queried the same Prometheus endpoint. Both runs used the same settings. The ten-cluster workload uses a dedicated endpoint per cluster.

| A/B checks | Successful | Rolled back | Renewal deadlines missed | Jobs re-leased | All validated | All replies |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| First run | 971 | 29 | 1,036 | 241 | Incomplete | 5m 21.750 s |
| Repeat | 1,000 | 0 | 0 | 0 | 5m 5.090 s | 5m 5.090 s |

In the first run the database recorded 1,000 preview windows, 998 approvals to switch traffic and 971 live windows. Of the 29 jobs restored, 27 finished before the four-minute window could expire. On recovery the [state machine](../../internal/gantry/progress.go) also rejects a pending traffic switch when its preview approval is 30 seconds old. The remaining two rollbacks finished after the four-minute limit. All 29 recorded `analysis_timeout`. The query monitor recorded no unusable, stale or failed results. There were missed renewals, but the test did not isolate the reason the requests took so long.

The archive has the two receipts in `checks/load-shared-single.json` and `checks/load-shared-repeat.json`. All jobs reported an outcome. The validation clock stays incomplete if even one job rolls back.

## Live Kubernetes checks

A separate [test](../../integration/kind/rollout.sh) exercised **50 services on one kind cluster** with two controller replicas and actual HTTP requests. The current build took **5m 42.406 s** from Git push until the observer confirmed all 50 A/B updates. Every service had received a first lease by 3.184 s after the first enqueue.

All 100 Deployments were available at the preview and live checkpoints. All 50 live checks overlapped for 2m 13.250 s. Each old slot reached zero replicas after approval. The observer waited five seconds between sweeps.

The Kubernetes watch collected 522 Deployment events from before the update until all previous slots requested zero replicas. Each green Deployment was available before approval. The first observed request to scale its blue counterpart to zero came **after** approval in all 50 cases. The median delay from approval to observation was 2.518 s, with a maximum of 4.504 s. Those delays include watch delivery. They do not measure pod termination.

The archive includes the events in `development/service-watch.jsonl`. For this check, `kubectl get deployments -n shipping-0 --watch --output-watch-events -o json` ran against the disposable test context. An unbuffered `jq` process on the guest recorded the time, event, name, release label, generation, desired replicas and available replicas. The comparison uses `progress.approvedAt` from the corresponding service in the update receipt. Both the database and the observer ran in that guest. The test also checked that both Services selected the new release.

The two-cluster test used real pods and shorter analysis windows. One failed release could roll back while another service on the same cluster promoted.

| Change | Validated | Rollback | Last result | All validated |
| --- | ---: | ---: | ---: | ---: |
| Good version | 2 / 2 | — | 17.520 s | 17.520 s |
| 5xx at one destination | 1 / 2 | 9.593 s | 16.850 s | Incomplete |
| Corrected version | 2 / 2 | — | 16.823 s | 16.823 s |

We also took both controller pods down during analysis with the repository unavailable. Recovery retained the previous versions. A later healthy push let both services promote. A separate upgrade check blocked an image that removed `SERVER_PORT`, restored the original image after a readiness failure and changed only the selected controller. The other cluster retained both pod IDs and image digests. The guest's setup probes retried 5 transient HTTP 502 responses across the three tests.

## Earlier 1,000-site reference

Each simulated site had 50 installed services. The ten-change test used a shared limit of 96 concurrent observations. The test with 50 simultaneous changes on every site exceeded this lab's capacity in all three sampling configurations. This series used a different hub build and a different distribution of work.

| Changes per site | Validated | First | p50 | p95 | p99 | All |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 A/B | 1,000 / 1,000 | 5m 4.238 s | 5m 7.256 s | 5m 9.174 s | 5m 9.190 s | 5m 9.190 s |
| 1 blue/green | 1,000 / 1,000 | 2m 33.249 s | 2m 35.995 s | 2m 36.258 s | 2m 36.270 s | 2m 36.274 s |
| 1 blue/green, one site unhealthy | 999 / 1,000 | 2m 51.208 s | 3m 1.078 s | 3m 2.934 s | 3m 3.002 s | Incomplete |
| 10 A/B | 10,000 / 10,000 | 5m 10.163 s | 5m 45.829 s | 6m 5.477 s | 6m 7.813 s | 6m 7.993 s |
| 50 A/B, unrestricted sampling | 30,884 / 50,000 | 6m 20.286 s | 9m 4.017 s | Incomplete | Incomplete | Incomplete |
| 50 A/B, 32 workers | 0 / 50,000 | Incomplete | Incomplete | Incomplete | Incomplete | Incomplete |
| 50 A/B, 96 workers | 0 / 50,000 | Incomplete | Incomplete | Incomplete | Incomplete | Incomplete |

In the last run the driver received 47,861 failures and missed 2,139 replies. The database separately recorded 50,000 analysis timeouts and no promotions. The driver clock stays incomplete. The archive also records earlier interrupted tests, instrumentation changes and other failures under `earlierDevelopmentRuns`.

## Test conditions

- The test series began on 24 December 2026 Pacific time. Measurements span multiple hours. The JSON stores UTC start times and durations in milliseconds. The shared Linux host had an Intel Core i7-12700H, 20 logical CPUs and 62.6 GiB of RAM. Other workloads were active. The host used Go 1.27.4, rootless Podman and PostgreSQL 17. These are individual observations with no claim of run-to-run stability.
- The large ten-cluster tests used a Go scheduler limit of six in the driver and three per hub. The metric workloads used one per Prometheus process and eight concurrent observation rounds per cluster. Each controller replica allows eight concurrent rounds through the hub decision. The driver also caps concurrent queries at eight rounds per cluster. Login, registration, certificate issuance, seeding and post-run inventory checks were outside the timer.
- The live tests used one disposable KVM guest with 10 virtual CPUs and 14 GiB of RAM. The [test prerequisites](../load-testing.md#repeatable-workloads) document the extra pod and operating-system limits for that guest.
- Current hub SHA-256 `671a25ac661bd0206d3a8bfaf17adb1f28b1ebd530fbb1df6c99da87e00a4979`. Reference hub SHA-256 `490c26bcc9a865e57010e102287fe042ad61dd874498ee3ce729245f0ed755c5`. The working tree was uncommitted. The manifest digests in the JSON identify the input files, excluding this generated benchmark directory.

Use these numbers for bottleneck analysis. Follow the [production qualification](../load-testing.md#qualify-a-production-fleet) steps to measure independent Kubernetes APIs, remote repository access, real application health, sustained load and regional failure.
