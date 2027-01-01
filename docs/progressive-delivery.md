# Promote a release using HTTP error rate

A pod can be ready and still return errors. Gantry can keep the previous version running, expose the new one to traffic and wait for Prometheus to show it is safe to retire the old pods. The checks run independently on each selected cluster. A rollback on one cluster does not reverse successful promotions elsewhere.

## Choose who sees the candidate

| Strategy | While the candidate starts | After readiness | Before retiring the old pods |
| --- | --- | --- | --- |
| `ab` | Both Services stay on the previous release | Only the preview Service changes. Its cohort must pass a full analysis window before the main Service switches. | Run a fresh analysis under full traffic and respect the drain delay. |
| `blueGreen` | Both Services stay on the previous release | Switch both Services to the ready candidate. | Require live traffic checks and the drain delay. |

On first deployment there is no previous release. Both Services point at the candidate for one live window. A failed bootstrap leaves the route on a dormant slot, retains the incomplete installation record and requires a new deployment. There is no earlier healthy version to restore.

The [Gateway API example](../examples/rollout/route.yaml) directs requests with `X-Cohort: preview` to `parcel-preview` and normal requests to `parcel` using [HTTPRoute header matching](https://gateway-api.sigs.k8s.io/guides/http-routing/). Install it separately on your Gateway implementation. Assign the cohort at a trusted ingress and strip untrusted versions of this header. Keep the assignment stable for each user. Gantry switches Service selectors. The edge owns user bucketing, percentages and authentication. This is a release safety check. It does not calculate statistical significance for an experiment.

## Scale while releasing

For KEDA or HPA-managed HTTP services, use [one scale target per service and cluster](autoscaling.md). Gantry allocates demand between versions, keeps rollback capacity and waits for the latest requested size before moving traffic. Run `task e2e:scaling` to double requests during both strategies.

## Try it

```sh
task e2e:rollout
```

The disposable [kind test](../integration/kind/rollout.sh) uses the built-in issuer, two hubs, controller replicas, a real Prometheus server and a test client that sends HTTP requests directly to both Services. It checks promotion, errors confined to preview, errors beginning after cutover, missing metrics, standby reuse and controller upgrade previews. The test uses shortened windows and a single replica per slot. See the [kind prerequisites](readiness.md#live-kubernetes-check). Three signed pushes then exercise two development destinations with separate Prometheus servers. The middle push causes HTTP errors on only one destination. Gantry must keep the previous version there and promote the other one. See [change-to-validation timing](load-testing.md). The test does not install a Gateway implementation.

For your own installation, use the [hub policy](../examples/rollout/hub.yaml), [controller binding](../examples/rollout/controller.yaml) and [chart](../examples/rollout/chart) together. Replace the example endpoints and image with your own. The application reads `GANTRY_RELEASE` from the Pod label `gantry.dev/release`. Configure instrumentation and scraping to attach that value as `release` and the Gantry cluster ID as `cluster`. The release ID is shared by the destinations of one push. Include the cluster matcher when querying shared Prometheus infrastructure.

## Decide what “good” means

The example requires all three checks to pass in the same round. These are example thresholds to tune for your traffic and error budget.

| Check | Required result | Why |
| --- | --- | --- |
| Candidate 5xx ratio | At most `0.01`, or 1% | Catch application failures after readiness. |
| Candidate request volume | At least 200 estimated requests in two minutes | Avoid approving an idle or lightly used release. |
| Oldest observed sample | Less than 30 seconds old | Detect a stale scrape even when the query timestamp is recent. |

```yaml
rollout:
  strategy: ab
  initialDelay: 2m
  interval: 15s
  timeout: 4m
  drainDelay: 2m30s
  successThreshold: 3
  failureThreshold: 2
  triggers:
    - name: http-errors
      type: prometheus
      metadata:
        query: >-
          sum(rate(http_requests_total{cluster="{{cluster}}",release="{{candidate}}",code=~"5.."}[2m]))
          / sum(rate(http_requests_total{cluster="{{cluster}}",release="{{candidate}}"}[2m]))
        operator: lte
        unit: ratio
        threshold: "0.01"
    - name: requests
      type: prometheus
      metadata:
        query: >-
          sum(increase(http_requests_total{cluster="{{cluster}}",release="{{candidate}}"}[2m]))
        operator: gte
        threshold: "200"
    - name: scrape-age
      type: prometheus
      metadata:
        query: >-
          time() - min(timestamp(http_requests_total{cluster="{{cluster}}",release="{{candidate}}"}))
        operator: lt
        threshold: "30"
```

Initialize a zero-valued 5xx counter for each new instance. A missing series is inconclusive. Avoid converting missing data to zero. Apply [`rate` before aggregation](https://prometheus.io/docs/prometheus/latest/querying/functions/#rate) to account for counter resets. Prometheus extrapolates `increase` over the range, which can yield fractional counts. Use a separate signal for a missing instance or incomplete scrape coverage if required. A timestamp on an instant query alone cannot establish the age of every underlying sample. See [Prometheus staleness](https://prometheus.io/docs/prometheus/latest/querying/basics/#staleness).

The two-minute delay lets the query window fill with traffic from the new phase. Three checks spaced 15 seconds apart give an earliest pass about 150 seconds after each switch. A/B therefore needs at least five minutes of analysis with this policy, plus rollout work. Overlapping windows share data. Use them to check stability. Size the request threshold for the smaller preview cohort. If there is no organic traffic, provide a meaningful synthetic request stream or use an appropriate metric for that workload.

## Policy and recovery

- One to eight named triggers use `type: prometheus`, a finite numeric threshold and `gt`, `gte`, `lt` or `lte`. At least one query must use an equality matcher such as `release="{{candidate}}"`. Gantry substitutes the candidate release ID, `{{revision}}`, `{{application}}`, `{{namespace}}` and `{{cluster}}`. No general-purpose template execution is available. Check the semantics of each query in Prometheus before enabling the policy.
- Use optional `unit: ratio` for a fraction from zero to one. Beacon shows `0.01` as `1%`. Queries and numerical comparisons stay in the original units. An out-of-range ratio cannot pass.
- The default interval is 15 seconds, timeout three minutes per window, success threshold three and failure threshold two. Delays default to zero. Intervals range from one to 60 seconds, thresholds from one to 60 and the timeout from three seconds to five minutes. Keep the live drain delay plus one interval below the timeout, so an observation can still start after the drain. The timeout includes the initial delay. Keep checking until both the pass streak and live drain time are satisfied.
- The controller POSTs to the [Prometheus instant query API](https://prometheus.io/docs/prometheus/latest/querying/api/#instant-queries) on the configured endpoint. Use HTTPS with system trust and a dedicated read-only token. Plain HTTP is restricted to loopback. The client follows no redirects, limits replies to 1 MiB and times each request out after five seconds. Each controller releases idle Prometheus connections between rounds. For a central endpoint, test simultaneous sites × triggers against the server's [connection and query limits](https://prometheus.io/docs/prometheus/latest/command-line/prometheus/). Keep monitoring independent of the candidate's failure domain.
- A result must be one finite scalar or a single-element vector. Errors, warnings, empty or multi-series results, non-finite values and repeated or stale timestamps cannot advance promotion. Evaluation times must be at most 30 seconds old and no more than five seconds in the future. Keep system clocks synchronized. A round with any actual threshold violation counts as a failure. A round containing only passing and inconclusive results breaks both streaks. Consecutive failures or a window timeout restore the previous route.
- Both Deployments and both Services remain managed. The hub stores the policy in the queued job and each phase change under the controller's lease. A replacement resumes the original deadline and starts a new pass streak. After five lost leases, a pending trial must revert. A checkpoint with an uncertain retirement is reconciled against the actual old slot. The controller checks the previous Deployment UID and generation (or the workload content and target UID for autoscaled slots), switches the routes back and verifies ready endpoints before retiring a rejected candidate. Recovery can use the prepared object identities without Git. An unavailable or unexpectedly modified resource can hold the queue for operator intervention.
- In **Deliveries**, open a cluster job to see fleet completion, current phase, threshold comparisons and the last readings for each window. Inspect [release details](api.md#release-validation) for all destinations. During a stuck recovery, check controller connectivity, the approved namespace, Deployment identity, Service selectors, EndpointSlices, readiness and Prometheus access. Restore access or correct the changed resource before resuming. Do not delete the pending ledger or manually scale down the previous version to clear the queue.

## Workload boundary

Use a new application with exactly one `apps/v1` Deployment and one matching ordinary ClusterIP Service. Configure a positive replica count, simple matching labels and a readiness probe. Keep the Service manifest stable across releases. Reserve `gantry.dev/application`, `gantry.dev/cluster`, `gantry.dev/slot` and `gantry.dev/release` for Gantry. The generated Deployments have `-blue` and `-green` suffixes. The main Service keeps its name and the second uses `-preview`. The chart grants controllers with a Prometheus binding read access to Pods and EndpointSlices in workload namespaces.

Each application has a separate queue on each cluster. A second revision of the same application waits for promotion or rollback. Other applications can enter preview, switch traffic and finish independently. The [50-service test](load-testing.md) observes both versions of every service during both analysis windows.

Budget enough capacity for both versions. Keep the versions compatible with shared databases and in-flight requests. The drain delay gives existing connections time to finish. It does not prove every connection has drained. Keep the HPA or KEDA ScaledObject outside the application chart. Target the shared `RolloutScale` and never either slot. Charts with extra resources, StatefulSets and in-place layout migrations are outside this implementation. Use a separate application and plan the traffic transition for an existing single-Deployment installation. The controller verifies the active slot, both Services and a dormant standby during controller upgrade preview.
