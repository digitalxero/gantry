<img src="assets/marks/beacon.svg" alt="" width="48">

# Gantry

Deploy a Git revision to a group of Kubernetes clusters. Preview a controller upgrade on one of them first.

Gantry is an **early product build**. It runs a Go hub, a Beacon web console and outbound cluster controllers. A signed GitHub push or an approved plan delivers work. A label change by itself never redeploys an app.

[Project site](https://digitalxero.gitlab.io/gantry/) · [Latest downloads](https://gitlab.com/digitalxero/gantry/-/releases/permalink/latest) · [Install and verify](docs/packages.md) · [Update Gantry](docs/updates.md)

## Try it locally

On Linux, use Go 1.27, Node 24, npm, [Task](https://taskfile.dev/), Git, OpenSSL and Docker or a compatible Podman CLI.

```sh
task sandbox
```

The command starts local PostgreSQL, an isolated Kubernetes API server with etcd, a hub and three controllers. It creates a temporary Git repository and delivers an initial commit to three namespaces. It prints the loopback URL, a temporary operator token and a second commit SHA. It ignores your kubeconfig. Stop with Ctrl-C to remove the sandbox.

1. Sign in and open **Controllers → Manage dev-0 → Preview upgrade**. The candidate drops `SERVER_PORT`. Inspect the changed path.
2. In **Clusters**, select **Deploy** on the `environment=dev` group. Choose `tracking`, paste the printed commit and review all three destinations.
3. Open **Deliveries**. Once the jobs succeed, preview again. The second commit pins the setting, so the renders match.
4. Try `team=shipping` and `cluster=dev-1`. **Selector YAML** uses the same matching rules as deployment plans.

The sandbox uses one API server, separate namespaces, real ConfigMaps and two builds of Gantry with different version inputs. It has no kubelets. It permits previews and disables controller replacement.

The hub issues and renews its own controller-channel certificates by default. The sandbox handles first enrollment automatically. The printed HTTP address is for the local console. Controller traffic uses a separate TLS 1.3 endpoint, including on loopback.

To deploy across multiple environment names, run `task sandbox:shipping`. The [Shipping example](examples/shipping/README.md) selects two workers by `project=lab`, keeps their environment-specific values and excludes an edge cluster.

## Migrating from Argo CD

Follow the [Argo CD migration guide](docs/migrate-from-argo-cd.md) to translate an ApplicationSet selector, preserve Helm values order and rehearse a one-cluster cutover. Gantry requires separate resources for the pilot. Keep the original workload available for rollback.

## How it works

- The **hub** authenticates people through OpenID Connect, SAML or operator tokens. Roles grant actions by team, application, group and cluster. Production status is independent of editable labels.
- **[cloud-db](https://pkg.go.dev/go.digitalxero.dev/cloud-db@v0.1.0)** stores plans, sessions, per-service queues, leases, installed revisions and audit records. Choose PostgreSQL, Aurora PostgreSQL, Aurora DSQL or Spanner with its PostgreSQL dialect by [connection URL](docs/operations.md#choose-the-database).
- The **controller** has local Git bindings and Kubernetes permissions. It verifies the commit, renders Helm charts with ordered values, dry-runs all resources, applies changes and waits for workload readiness. The hub never needs credentials for a managed cluster. With management upgrades enabled it can patch its own StatefulSet.
- **Concurrent deployments** run one job per application per cluster. Fifty services can roll out together. Another revision of the same service waits its turn. A controller upgrade requires the whole cluster to be idle.
- **[Controller authentication](docs/operations.md#controller-mutual-tls)** requires mutual TLS 1.3 or newer. The hub checks that the certificate and bearer token identify the same registered cluster. Route the controller Service over TCP 8443 with TLS passthrough.
- **[Certificate management](docs/controller-pki.md)** is built into the hub. Enroll a controller through Beacon or the CLI. For external PKIs, use cert-manager, a mounted Secret or the Secrets Store CSI driver. [Provider examples](docs/controller-pki.md#external-pkis) cover AWS, Google Cloud and Azure.
- **[Delivery timing](docs/load-testing.md)** tracks the first, median, p95, p99 and last validated destination for each release. Open a deployment in **Deliveries** to see its fleet totals, stage timings and any outstanding work. The [local benchmark](docs/benchmarks/README.md) includes measured rollbacks and an offline report.
- **[Progressive delivery](docs/progressive-delivery.md)** supports an opt-in A/B cohort or a blue/green traffic switch. The previous version stays up while Prometheus checks the candidate under load. See the [HTTP error rate example](examples/rollout/hub.yaml).
- **[Rollout autoscaling](docs/autoscaling.md)** keeps one KEDA or HPA target per service and cluster. Gantry divides demand across A/B cohorts, warms the candidate before cutover and restores capacity before rollback.
- **[Upgrade previews](docs/updates.md)** compare the active renderer with a signed GitLab release or an operator-pinned candidate. Any rendered change blocks the rollout. A clean review can authorize only the named controller Deployment.

For your own database, run `dist/gantry migrate -config hub.yaml` with the schema owner, then `dist/gantry check-db -config hub.yaml` with the runtime identity. The [database guide](docs/operations.md#choose-the-database) includes URL formats and permissions.

See [architecture and failure handling](docs/architecture.md), [installation and identity](docs/operations.md), [the API walkthrough](docs/api.md) and [release criteria](docs/readiness.md).

## Build and verify

| Command | Result |
| --- | --- |
| `task product` | Build the embedded console and `dist/gantry`, then check the sample configurations. |
| `task image` | Package and smoke-test the Linux binary as a local non-root container. |
| `task chart` | Lint and render both Helm modes, validate their config files and package the chart. |
| `task browser` | Install Chromium for Playwright if needed. |
| `task check` | Run Go vet, race-enabled tests, TypeScript, the product and chart builds, and the offline design tests. |
| `task integration` | Run the live workflow with disposable databases, two hub processes, controllers, a local Kubernetes API and Chromium. |
| `task load:clusters` | Simulate **10 clusters × 5,000 A/B updates** with one controller and one Prometheus server per cluster. Report each cluster and the entire fleet. [Local Linux prerequisites and limits](docs/load-testing.md). |
| `task load:clusters:all` | Run all four ten-cluster tests in sequence and build the offline comparison in `dist/load-report.html`. |
| `task load:clusters:blue` | Run the same ten clusters with blue/green and live error-rate checks. |
| `task load:clusters:rollback` | Inject 5xx responses on one cluster and require all 5,000 affected services to roll back while the other nine sites promote. |
| `task load:clusters:protocol` | Run the same 50,000-job workload with simulated deployment work to isolate hub overhead. |
| `task load` | Choose the [workload and failure cases](docs/load-testing.md). The reference profile changes one application on 1,000 sites. |
| `task load:services` | Require all 50 simulated services to overlap on one controller while a real Prometheus server evaluates the full A/B policy. |
| `task load:report -- docs/benchmarks/2026-12-24.json` | Explore the recorded workloads offline or pass your own `dist/load-*.json` files. |
| `task e2e:scaling` | Double request rates during A/B and blue/green with KEDA, test rollback, replace both controllers and verify scaling with the hub offline. |
| `task e2e:rollout` | Exercise A/B and blue/green on disposable kind with live HTTP requests and a real Prometheus server. |
| `task e2e:services` | Install and update 50 services on one cluster. Verify both versions stay available through simultaneous A/B analysis. |
| `task e2e` | Install the chart, exercise two real controller Deployments, trigger rollback and verify pod replacement on [rootless kind](docs/readiness.md#live-kubernetes-check). |
| `GANTRY_KIND_PKI=certManager task e2e` | Test issuance and key replacement with local cert-manager issuers. |
| `GANTRY_KIND_PKI=csi task e2e` | Exercise the Azure CSI overlay and file rotation with a local test provider. |
| `task e2e:helm` | Repeat the rollout with separate Helm 4.2.4 and 4.3.3 builds using a chart that reads Helm capabilities. |
| `task sandbox:verify` | Exercise both local guides through approval, apply and a second preview. |
| `task site` | Generate and test the Pages site, guides, interactive demo and Beacon update workflow. |
| `task release:rehearse` | Test signed binary, package, Helm and OCI distribution with temporary keys. See [releasing Gantry](.repo-policy/RELEASING.md). |
| `task prototype` | Build the [original four design directions](design/study.md) and the offline Beacon study. |

The integration suite uses PostgreSQL, the Spanner emulator and the Aurora DSQL driver against a local PostgreSQL endpoint. Live cloud behavior, multi-zone recovery and real controller version migrations remain [release gates](docs/readiness.md).
