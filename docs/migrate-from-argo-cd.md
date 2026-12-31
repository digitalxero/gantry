# Migrate from Argo CD

Start with **one stateless service on one disposable cluster**. Keep the original workload running under Argo CD. Deploy a second copy through Gantry in a new namespace, compare the two, then rehearse moving traffic in both directions.

**Gantry cannot adopt Argo CD resources in place.** Each object needs one owner. If both copies would consume the same queue, write to shared storage or run a migration twice, isolate those effects first. Keep production on its current deployment path until the [release criteria](readiness.md#blockers-for-production-use) are met.

To try the workflow without an Argo CD installation, [rehearse in Beacon](#rehearse-in-beacon).

## Inventory the running application

Inspect each standalone or generated `Application`. An ApplicationSet [matrix generator](https://argo-cd.readthedocs.io/en/stable/operator-manual/applicationset/Generators-Matrix/) can combine cluster labels with Git files. A cluster may match the labels but lack the service file. Record the actual application and destination pairs to check against Gantry's plan.

With `jq` installed and the [Argo CD CLI](https://argo-cd.readthedocs.io/en/stable/user-guide/commands/argocd_app_get/) connected to the intended instance, replace the example name and inspect the last recorded sync.

```sh
APP=dev-0-tracking
argocd app get "$APP" -o json | jq '{
  name: .metadata.name, project: .spec.project,
  owners: [.metadata.ownerReferences[]?.name],
  destination: .spec.destination,
  sync: .status.sync.status, health: .status.health.status,
  lastSync: (.status.history[-1] | {deployedAt, revision, revisions})
}'
```

- Record each source revision, chart version, Helm release name, namespace, ordered values files and overrides. Check the live image digests. If history is missing or the live state differs, establish a known working baseline before proceeding.
- Compare [desired and live manifests](https://argo-cd.readthedocs.io/en/stable/user-guide/commands/argocd_app_manifests/) at that baseline. Use `argocd app manifests` with `--source live` for the running copy. When rendering from Git, pin `--revision` or pair each `--revisions` value with its one-based `--source-positions` index. Keep output private because it can contain Secrets.
- Identify the owner of each resource, route and autoscaler. Check the parent ApplicationSet or app of apps, [resource tracking](https://argo-cd.readthedocs.io/en/stable/user-guide/resource_tracking/), deletion finalizers, hooks, sync waves and ignored fields.

## Translate the destinations

Suppose the Argo CD cluster generator selects workers in two environments.

```yaml
clusters:
  selector:
    matchLabels:
      cluster_type: worker
    matchExpressions:
      - key: environment
        operator: In
        values: [lab, lab-v2]
```

Register the same labels in Gantry. The hub supplies `cluster` from the registration ID. Use it in the [hub selector](../examples/shipping/hub.yaml) to limit the pilot to `dev-0`. Remove any existing `webhookSecretEnv` and `hook:tracking` grant so every deployment needs review.

```yaml
projectSuffixes: ["-standard", "-v2"]
applications:
  tracking:
    repository: shipping/parcel-tracker
    ref: refs/heads/main
    selector:
      cluster: dev-0
      cluster_type: worker
      environment: [lab, lab-v2]
```

- All keys must match. A list gives alternatives for one key. For negative or existence tests, use an explicit `cluster` allowlist and verify the IDs. Intersect repeated conditions on a key before writing one list.
- `projectSuffixes` applies across the hub. It derives `project=lab` from `environment=lab-v2` while preserving the raw environment. An explicit `project` label wins. Keep the raw allowlist if new variants should require review.
- An Argo CD [AppProject](https://argo-cd.readthedocs.io/en/stable/user-guide/projects/) can restrict repositories and destinations. Gantry's `project` label grants no access. Rebuild access with [roles](operations.md#roles-and-operator-access), local Git bindings and Kubernetes permissions. Grant the pilot operator `view` and `deploy` for `tracking` on `dev-0`. Set `production` explicitly at registration.

The offline demo's **Import Argo CD** reads `matchLabels` and `In` constraints. It cannot run generators, evaluate templates or register applications in the hub.

## Rebuild the Helm inputs

Gantry reads one Git tree per application. For [multiple sources](https://argo-cd.readthedocs.io/en/stable/user-guide/multiple_sources/), put the unpacked chart, vendored dependencies and values files in one trusted commit. Replace `$values` references with paths from that repository's root. Record where each input came from. Preserve [Helm precedence](https://argo-cd.readthedocs.io/en/stable/user-guide/helm/#helm-value-precedence) by moving effective inline overrides and parameters into a final values file. Keep credentials out of Git.

Create a [controller binding](../examples/shipping/controller.yaml) for each service. Match the hub's application ID, repository and branch. The ID becomes Helm's release name. Here the Argo CD Application `dev-0-tracking` becomes service `tracking` on `dev-0`. Check resource names and selectors if the release name changes.

```yaml
applications:
  tracking:
    repository: shipping/parcel-tracker
    ref: refs/heads/main
    url: https://example.org/shipping/parcel-tracker.git
    namespace: shipping-pilot
    chart: charts/parcel-tracker
    valueFiles:
      - 'shared/envs/{environment}/values.yaml'
      - 'shared/envs/{environment}/values_{cluster}.yaml'
      - defaults/global.yaml
      - 'defaults/{project}.yaml'
      - 'services/{cluster_type}/tracking/values_{project}.yaml'
```

Replace the example URL. Later files win. On `dev-1`, the [Shipping example](../examples/shipping/README.md) reads `shared/envs/lab-v2/values_dev-1.yaml` and ends with `services/worker/tracking/values_lab.yaml`. A missing file fails the job.

| Argo CD behavior | Before moving the service |
| --- | --- |
| Hooks, sync waves, plugins or CRDs | Review the [supported objects](operations.md#bind-an-application). Provision namespaces, Secrets and CRDs separately. Replace ordering and hook dependencies explicitly. |
| `ignoreDifferences` on replicas | Review [sync options](https://argo-cd.readthedocs.io/en/stable/user-guide/sync-options/#respect-ignore-differences-configs) and who writes `spec.replicas`. Gantry does not import these rules. For progressive delivery use [one KEDA or HPA scale target](autoscaling.md#configure-a-service). |
| Automated prune and self-heal | Plan drift checks and cleanup separately. Gantry runs on approved work or signed pushes. A deployment that drops an installed object stops with `prune_requires_review`. |

## Rehearse in Beacon

From a source checkout with the [sandbox prerequisites](../README.md#try-it-locally), run `task sandbox:shipping`. The sandbox uses the original two-worker selector without the pilot restriction. It seeds a ConfigMap on both workers using local Git and one Kubernetes API without kubelets.

1. Sign in with the printed token. Open **Applications**, set **Group by** to `project`, choose **Deploy tracking** and paste the printed commit SHA.
2. Set **Cluster selector** to `selector: {environment: [lab, lab-v2], cluster_type: worker}`. Choose **Review deployment**. Expect `dev-0` and `dev-1`. The edge cluster `dev-2` stays out.
3. Choose **Edit**, replace the selector with `selector: {cluster: dev-0}` and review again. Choose **Deploy to 1 cluster**. Check **Deliveries** for one success. The other worker stays on the earlier commit. Press Ctrl-C to remove the lab.

A review shows the intersection of the application and request selectors. The controller fetches the commit, renders and dry-runs Kubernetes changes **after approval**. [Upgrade preview](updates.md#update-one-controller) compares two Gantry controller versions on installed workloads. It cannot compare Argo CD with Gantry.

## Validate the pilot

1. For a [Helm installation](operations.md#install-the-chart), put each Gantry fragment under `config` in the corresponding values file. Render both modes and run `gantry check -config gantry.yaml` on each generated configuration. Verify the selector and grants, create the pilot namespace, install the hub, enroll the destination and install its controller.
2. Repeat the one-cluster review using a full 40-character commit SHA from the bound branch. Check the destination ID and production flag before approving. Require `succeeded == total` and `validatedMs.all != null` in the [release receipt](api.md#release-validation).
3. Compare the new workload with the baseline, including environment variables, ports, probes, resource limits, Service endpoints and scaling. Exercise it directly. Stop on unexplained differences or failed requests.

If you see `dry_run_failed`, check for an existing object with the same kind, namespace and name. Gantry rejects objects without matching `gantry.dev/application` and `gantry.dev/cluster` labels. Never add those labels by hand. Check [field conflicts and admission errors](architecture.md#workload-execution) as well.

For the Shipping chart on your own test cluster, set `CONTEXT` to the test context and substitute the two namespace names. This read-only check compares ConfigMap data without printing the values. Expect `true` and confirm that `SERVER_PORT` survived the move.

```sh
for ns in shipping-argo shipping-pilot; do
  kubectl --context "${CONTEXT:?set a test context}" -n "$ns" get configmap tracking -o json
done | jq -se 'length == 2 and .[0].data.SERVER_PORT == "8080" and .[0].data == .[1].data'
```

## Cut over and roll back

1. Freeze changes and manual syncs for this service. Disable [automated sync](https://argo-cd.readthedocs.io/en/stable/user-guide/auto_sync/) at the owning source. For generated apps, scope the change to the pilot in the parent, keep it in the generator and verify the child's `spec.syncPolicy.automated.enabled` is `false` after reconciliation. Wait for active operations to finish and recheck the baseline.
2. Use a route managed independently of both copies. Record its old destination and direct test traffic to the new Service. Confirm requests reach the new pods. Compare error rate, latency and capacity against the original for an agreed observation window. Keep the old workload healthy.

**Roll back if health degrades.** Restore the old route first and verify requests reach the original pods. Stop new Gantry deployments, drain pending work and inspect both namespaces for partial changes. Restore the previous Argo CD sync policy only after checking its desired revision and pending changes.

## Expand to the next cluster

Widen the hub selector and grants deliberately, following the [configuration revision rules](operations.md#change-or-recover-a-fleet). Repeat the review for each additional destination. A [signed GitHub push](architecture.md#push-and-recovery) uses the entire application selector, regardless of the last manual filter. Enable it only when every match is ready. A production match rejects the push.

**Retire the old copy separately.** Removing a generator match can delete the child Application and its workloads. Inspect the actual [ApplicationSet deletion policy](https://argo-cd.readthedocs.io/en/stable/operator-manual/applicationset/Application-Deletion/) and [Application finalizers](https://argo-cd.readthedocs.io/en/stable/user-guide/app_deletion/) before changing membership. Confirm the rollback window has closed and no shared resources depend on the old copy.
