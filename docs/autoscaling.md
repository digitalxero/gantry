# Autoscale a service during a rollout

Give each service on each cluster **one scale target**. KEDA or an existing HPA requests capacity for the whole service. Gantry allocates that capacity between the blue and green Deployments as traffic moves. The target keeps its name across releases.

Keep the two uses of Prometheus separate.

- **How many pods do we need?** Measure the total incoming request rate for the service and cluster, once, before traffic splits. Include errors so a failing release cannot hide demand.
- **Should this release stay live?** Use the candidate's own [5xx ratio and minimum request count](progressive-delivery.md). Errors on a small cohort can disappear in a service-wide average.

## What happens when traffic doubles

With 10 requests per second per pod, a change from 36 to 72 requests per second calls for four then eight replicas. Assume an A/B cohort receives a quarter of requests.

| At eight requested replicas | Previous | Candidate | Where requests go |
| --- | ---: | ---: | --- |
| A/B preview | 6 | 2 | 75% previous, 25% candidate |
| A/B preparing to switch | 6 | 8 | Same split until the candidate is ready |
| A/B live checks | 6 | 8 | All traffic on candidate |
| Blue/green if the spike starts **after** cutover | 4 | 8 | All traffic on candidate |
| After approval and drain | 0 | 8 | All traffic on candidate |

- **Preview.** Gantry rounds each share up to whole pods and keeps at least the previous version's initial size.
- **Switch.** Gantry warms the candidate to full demand before moving the main Service. The previous version stays at its cutover size during live checks. Further increases go to the candidate alone.
- **Rollback.** Gantry restores the previous version to current demand and verifies readiness **before** routing back. It waits for ready endpoints on both Services before retiring the failed version.

## Size for the spike and the handoff

**Give the running pods time to absorb a burst.** Before new pods start, 72 requests per second across four pods averages 18 per pod. With a 25% preview, the single preview pod can also see 18. If a pod can only sustain 10, raise the minimum or lower the target. Measure latency and errors during the scrape, HPA sync and startup delay. Allow extra margin for uneven traffic.

**Reserve space for rollback.** A blue/green spike *before* switching can require eight ready pods on each side. For a ceiling of 12, budget for up to 24 desired replicas per service per cluster during handoff, plus terminating pods, other workloads and simultaneous releases. A first install uses a single active version.

## Configure a service

Use the [two-resource chart](../examples/rollout/chart) with a ready HTTP server. Provision the scale target and autoscaler separately from the chart. Use the workload cluster's context for these commands.

1. Install the [namespaced resource definition](../deploy/rolloutscale.yaml) once on the cluster. The CRD itself is cluster-wide. Create one [RolloutScale](../examples/rollout/scaling/target.yaml) in the application namespace. Start at a safe size. Create the object once and leave `spec.replicas` under the autoscaler's control. Exclude this field from Git reconcilers after creation.

   ```sh
   kubectl apply -f deploy/rolloutscale.yaml
   kubectl wait --for=condition=Established crd/rolloutscales.gantry.dev
   kubectl create -f examples/rollout/scaling/target.yaml
   ```

2. Add `scaleTarget` to the [controller binding](../examples/rollout/controller.yaml). Use the original Deployment name without a slot suffix. Match the namespace and the `gantry.dev/application` and `gantry.dev/cluster` labels on the target. Deploy both controller replicas with this binding and the updated [Helm Role](../deploy/gantry/templates/rbac.yaml).

   ```yaml
   # applications.parcel on controller dev-0
   namespace: shipping
   scaleTarget: parcel
   ```

3. Add `autoscaling` to the [hub rollout policy](../examples/rollout/hub.yaml). Keep the Prometheus checks and advance the hub configuration revision. Apply controller and hub configuration before approving a rollout.

   ```yaml
   # applications.parcel.rollout
   strategy: ab
   autoscaling:
     maxReplicas: 12
     previewPercent: 25
   ```

   For `blueGreen`, omit `previewPercent`. For `ab`, choose 1–99 and configure the same traffic share at your trusted ingress. Gantry switches Service selectors. The [header route](../examples/rollout/route.yaml) needs an upstream cohort assignment.

   Measure the actual **request** split because 25% of users may generate more than 25% of requests. A single total-rate metric cannot detect an uneven cohort or a slower candidate. Use a conservative per-pod threshold and verify each version under load.

4. Install KEDA if needed. If KEDA already manages the service, point its single ScaledObject at the new `RolloutScale`. Check for any remaining HPA targeting either physical Deployment and resolve ownership before approval. KEDA maintains its generated HPA.

   Set the Prometheus address, authentication and metric labels in the [ScaledObject](../examples/rollout/scaling/keda.yaml) to suit your cluster. Verify its query returns one number. The example assumes `ingress_requests_total` exists with `cluster` and `service` labels.

   ```sh
   kubectl apply -f examples/rollout/scaling/keda.yaml
   kubectl -n shipping get scaledobject,hpa,rolloutscale
   kubectl -n shipping get rolloutscale parcel -w
   ```

   A direct `autoscaling/v2` HPA can use the same `scaleTargetRef` and an external metric with target type `AverageValue`. An independent controller can also write [the Kubernetes scale subresource](https://kubernetes.io/docs/tasks/extend-kubernetes/custom-resources/custom-resource-definitions/#scale-subresource) without an HPA. Use only one writer. KEDA creates the HPA for a [custom scale target](https://keda.sh/docs/2.21/concepts/scaling-deployments/#scaling-custom-resources). See its [Prometheus scaler](https://keda.sh/docs/2.21/scalers/prometheus/) and [ScaledObject settings](https://keda.sh/docs/2.21/reference/scaledobject-spec/).

5. Review the ceiling and cohort in Beacon, approve a release and check both the HPA and the slot counts. The first successful promotion leaves the same target attached for the next release. Test a decrease as well as an increase. Allow for scrape, query, [HPA synchronization and stabilization](https://kubernetes.io/docs/concepts/workloads/autoscaling/horizontal-pod-autoscale/), pod scheduling and readiness. Keep headroom for these delays.

## How to read the current state

Watch `kubectl -n shipping get rolloutscale parcel -w`. The [release record](api.md#release-validation) keeps historical counts at each window's last check.

| Field | Meaning |
| --- | --- |
| `spec.replicas` | Desired traffic capacity, owned by one autoscaler |
| `status.replicas` | Observed traffic capacity, excluding rounding, prewarming and rollback reserves |
| `status.readyReplicas` | Available traffic capacity |
| `status.stableReplicas` and `candidateReplicas` | Physical assignments, including temporary overlap |
| `status.plan` | Current phase, physical slot names and pinned identities. Once settled, the active version is called stable. |
| `status.limited` | A direct request exceeds the reviewed ceiling. Gantry caps it and blocks promotion. |
| `status.blocked` | `IncompatibleAutoscaler` signals a conflicting or unsupported HPA. `WorkloadChanged` means a required slot is missing or no longer matches its identity. Gantry excludes that slot from capacity. |

Require **at least one replica**. Disable scale-to-zero and any KEDA idle count of zero. Set the HPA maximum at or below the reviewed ceiling of 1–100,000. Gantry rejects per-slot HPAs, multiple HPAs on the target, resource metrics and external `Value` targets.

## Ownership and recovery

- **Controllers.** Both replicas watch the local target, index HPAs by target and watch Deployment metadata. These three watches are shared across the scaled applications in each namespace. Availability can change even if the HPA request stays constant.
- **Hub outage.** Controllers keep updating target status and slot sizes. Only a leased release can create or retire slots and switch Services. A replacement controller reads the persisted allocation and the current request. A stale event cannot wake a retired slot. If both controller replicas are down, the HPA can still write demand. At least one controller must be running to resize the Deployments.
- **Checks.** A resize waits for readiness within the original analysis budget. If demand changes after the last pass, Gantry takes another sample before cutover or retirement. An image, environment, selector or ownership change still blocks verification.
- **Controller upgrades.** A preview on an installed scaled service requires the candidate to advertise the same `RolloutScale` API. A candidate without scaling support fails the preview even when its chart output is identical.
- **Adoption.** For an existing fixed two-slot installation, verify the installed revision, remove competing writers and set the initial request to the serving size. The next rollout pins the active Deployment and target, even if the candidate fails. Keep that binding and target after adoption. Moving from one Deployment to two slots needs a separate traffic migration.
- **Unexpected changes.** A replaced or deleted target, changed owner, conflicting HPA or edited workload needs intervention. Check the HPA conditions, target UID, labels, controller logs, Deployment readiness and EndpointSlices. Preserve the previous version, release ledger, CRD and target status.

## What the lab measured

The [25 December 2026 recording](benchmarks/scaling-2026-12-25.json) used Kubernetes 1.37.0, KEDA 2.21.2 and Prometheus 3.10.0 on one disposable kind cluster. Both HPAs requested four replicas at 36 requests/s and eight at 72 requests/s.

| Healthy update | Time to eight available serving pods | Claim to promotion | Successful requests |
| --- | ---: | ---: | ---: |
| A/B, spike during preview | 19.471 s | 98.316 s | 7,020 |
| Blue/green, spike during live checks | 20.021 s | 53.207 s | 7,013 |

The first clock starts when the client acknowledges the higher request rate and stops at the first Deployment watch event showing the required pods available. The promotion clock includes the health windows, starting at the first job claim. The two healthy updates shared a measurement interval. Together they completed 14,033 requests with no failed responses or lost requests. A separate controller replacement during A/B preview completed 7,000 more with no losses or errors.

Deliberately failing a candidate's requests tripped the 1% error limit in each strategy. The previous version had eight available pods before the failed candidate scaled to zero. During blue/green recovery, the Deployments briefly requested eight each while the HPA continued to request eight for the service.

To check the recorded data and rebuild the offline report without a cluster, run `node scripts/scaling-report.mjs docs/benchmarks/scaling-2026-12-25.json` from the repository root.

## Reproduce the traffic test

Run `task e2e:scaling` with the [kind prerequisites](readiness.md#live-kubernetes-check). The [lab](../integration/kind/scaling.sh) installs KEDA and Prometheus on a disposable cluster. Two services share one controller pair.

1. Start after HTTP readiness and double traffic during an A/B preview and a blue/green live check.
2. Check both Deployment watches, approvals and downscaling after promotion.
3. Inject HTTP 5xx errors separately into each strategy. Verify that the previous version reaches full demand before retiring the failed candidate.
4. Exercise independent scaling with both hubs offline, replacement of both controllers during a preview and a controller upgrade.

The client opens fresh HTTP connections to Kubernetes Services and sends every fourth A/B request to the preview Service. It measures the delivered rates and rejects connection losses. The lab shortens metric windows and downscale stabilization. It writes observations to `dist/scaling-results.json` and an offline chart to `dist/scaling-report.html`.

The test server has no enforced throughput limit. Test production ingress, long-lived connections, node provisioning and each application's sustainable throughput separately.
