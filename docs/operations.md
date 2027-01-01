# Running Gantry

For a throwaway local fleet, run `task sandbox` from the [repository root](../README.md). The rest of this guide is for installing the alpha in an isolated evaluation environment. Use [the readiness checklist](readiness.md) before considering production.

## Choose the database

Create one dedicated database per fleet. The hub and migration command both use [go.digitalxero.dev/cloud-db v0.1.0](https://pkg.go.dev/go.digitalxero.dev/cloud-db@v0.1.0). Supply the writer URL through the variable named by `databaseEnv`. The default examples use `GANTRY_DATABASE_URL`.

| Target | Example URL |
| --- | --- |
| PostgreSQL or Aurora PostgreSQL writer | `postgres://gantry@writer.example.org:5432/gantry?sslmode=verify-full` |
| Aurora DSQL | `dsql://gantry@CLUSTER_ID.dsql.us-east-1.on.aws/postgres` |
| Spanner | `spanner:///projects/PROJECT/instances/INSTANCE/databases/DATABASE` |
| Local Spanner emulator | `spanner://127.0.0.1:9010/projects/gantry/instances/test/databases/gantry?auto_config_emulator=true&dialect=postgresql` |

- PostgreSQL needs a login accepted by the server. If including a password in the URL, percent-encode it and keep the full URL in a Secret. Supply the trusted CA chain for the endpoint.
- For [Aurora DSQL](https://pkg.go.dev/go.digitalxero.dev/cloud-db@v0.1.0/dsql), provide the pod with AWS credentials and grant its IAM identity access to the named database user. The driver signs a token for each new connection. Check [DSQL SQL compatibility](https://docs.aws.amazon.com/aurora-dsql/latest/userguide/working-with-postgresql-compatibility-migration-guide.html) against your expected transaction sizes.
- Create Spanner with the [PostgreSQL dialect](https://docs.cloud.google.com/spanner/docs/reference/postgresql/overview). Give the hub [Application Default Credentials](https://cloud.google.com/docs/authentication/application-default-credentials). The [Spanner driver](https://pkg.go.dev/go.digitalxero.dev/cloud-db@v0.1.0/spanner) accepts a host override for the emulator. Leave it out for the managed service.
- Allow enough connections for every replica. Use URL options such as `pool_max_open=10` and `pool_max_idle=5` to set per-process limits. Size the pool and measure it under load before increasing the replica count.

Run `dist/gantry migrate -config hub.yaml` once with schema-owner credentials. This command accepts a complete Hub configuration and reads only the database credential. It runs each initial table creation separately and records the migration checksum in `gantry_schema`. Repeating setup is safe on the same version. The hub refuses to start on missing, changed or unknown migration history. Start with an empty database. Checksums track the migration files and cannot detect manual column edits.

Use a new runtime identity with no table ownership or DDL privileges. The [PostgreSQL grants](../deploy/examples/postgres-runtime.sql) list the operations Gantry uses on each table. The schema ledger is read-only and audit entries can only be inserted and read. Adapt these grants to your provider. The example [adds privileges](https://www.postgresql.org/docs/17/sql-grant.html) without revoking any inherited rights. Keep `autoMigrate` disabled on normal hub replicas.

With the **runtime** URL in the same environment variable, check the connection before starting the hub.

```sh
dist/gantry check-db -config hub.yaml
```

This command reads the migration ledger and database clock. It exercises the hub's table operations on temporary row IDs in one transaction, rolls it back and confirms the test configuration is absent. It never runs migrations, starts a server or changes the fleet revision. Use a dedicated Gantry database. The check issues real SQL writes, so database audit systems may record them. Success establishes basic access on that endpoint. Test IAM renewal, connection loss, load and recovery separately.

## Configure sign-in

Choose at least one method. OIDC and SAML can coexist. Both use the same role mapping, a five-minute single-use sign-in challenge and database-backed browser sessions lasting at most one hour. Teams are captured at sign-in. Gantry logout clears its own session. A configuration revision change invalidates all existing sessions.

### OpenID Connect

Register a confidential web client with the exact redirect URI `https://gantry.example.org/auth/callback`. Use the [authorization code flow](https://openid.net/specs/openid-connect-core-1_0.html#CodeFlowAuth) and [S256 PKCE](https://datatracker.ietf.org/doc/html/rfc7636). Put group names in a string array in the signed ID token. The hub requests `openid` automatically. Add only the extra scopes your issuer requires.

```yaml
oidc:
  issuer: https://login.example.org/realms/engineering
  clientID: gantry
  clientSecretEnv: GANTRY_OIDC_SECRET
  groupsClaim: groups
  scopes: [groups]
```

The hub must reach discovery, token and signing-key endpoints. Direct user grants use `oidc:<subject>`. Switching issuers requires reviewing every user and team mapping.

### SAML 2.0

```yaml
saml:
  idpMetadataEnv: GANTRY_IDP_METADATA
  certificateEnv: GANTRY_SP_CERT
  privateKeyEnv: GANTRY_SP_KEY
  groupsAttribute: urn:example:groups
```

Supply a trusted identity provider XML descriptor and a matching service provider certificate and RSA private key as PEM **contents**. Use a valid certificate and a key of at least 2048 bits. The hub uses [crewjam/saml](https://pkg.go.dev/github.com/crewjam/saml@v0.6.3) with a signed HTTP Redirect request and HTTP POST response.

- Import `https://gantry.example.org/auth/saml/metadata` as the service provider metadata. That URL is also the entity ID.
- Set the assertion consumer URL to `https://gantry.example.org/auth/saml/acs`. Require a signed response or signed assertion with a persistent NameID, audience for this service provider, and the group attribute's exact Name. Direct grants use `saml:<persistent NameID>`.
- Start sign-in at Gantry. Unsolicited responses are rejected. Preserve HTTPS and [cross-site cookie handling](https://developer.mozilla.org/en-US/docs/Web/HTTP/Reference/Headers/Set-Cookie) on the callback. Only the short-lived correlation cookie uses `SameSite=None` on HTTPS.
- Plan metadata and certificate rotation ahead of expiration. Changing providers requires reviewing team names and subject grants.

### Roles and operator access

Roles grant the union of explicit permissions. A matching user **or** team must have the action for that cluster **or** its configured group. `view` and `deploy` require application scope. Use `['*']` only when all clusters or applications, including future ones, are intended. Grant `labels` carefully since it changes future release membership. A label edit applies to the whole cluster. The role's `applications` list does not narrow it. The `team` label is independent of identity-provider membership.

```yaml
roles:
  shipping:
    teams: [shipping]
    actions: [view, deploy]
    groups: [development]
    applications: [tracking]
  reviewers:
    teams: [operations]
    actions: [view, preview]
    clusters: [dev-0]
    applications: ['*']
```

Grant `upgrade` separately. Both controller operations require access to every installed application in scope. A hook receives `deploy` only for the corresponding app and allowed development group. The `production` flag lives in the cluster registration.

The [local hub](../examples/local/hub.yaml) also shows named users with dedicated bearer tokens. Omit `users` to disable operator tokens. Never share a credential between two principals. Keep tokens and hook keys at least 32 bytes long, randomly generated and free of surrounding whitespace. `openssl rand -hex 32` generates a suitable value.

## Controller mutual TLS

Every controller connection requires **mutual TLS 1.3 or newer**, including registration and idle receives. Give the hub two addresses. Use TLS passthrough for the second one so that each hub replica verifies the original client certificate.

| Use | Example origin | Helm Service for release `gantry-hub` |
| --- | --- | --- |
| Console, sign-in, user API and GitHub | `publicURL: https://gantry.example.org` | `gantry-hub:8080` behind an HTTPS gateway |
| Controllers only | `hubURL: https://controllers.example.org:8443` | `gantry-hub-control:8443` behind a TCP load balancer |

Route TCP to the ready hub replicas and allow at least 30 seconds of idle time. Preserve TLS all the way through any proxy or service mesh. The controller uses a direct connection and ignores HTTP proxy variables. Keep its endpoint reachable from the managed clusters. The console ingress cannot forward client identity using headers.

### Choose the issuer

The default is **Gantry-managed issuance and rotation**. Set the same `controllerTrustDomain` in both Helm values files and set the hub's `controllerPKI.serverName` to the hostname or IP in `hubURL`. Keep a separate encryption key in the hub credentials Secret. Grant `enroll` and `view` to a registrar for the desired groups or clusters and all their applications. This permission covers issue and revoke operations.

Follow the [managed PKI guide](controller-pki.md#start-a-managed-hub) for key generation, SSO or CLI enrollment, renewal and recovery. The hub defaults to 24-hour leaf certificates. Controllers use a separate bearer token for the same inventory ID as their [SPIFFE URI](https://spiffe.io/docs/latest/spiffe-about/spiffe-concepts/). Every connection starts with mutual TLS.

For AWS Private CA, Google CA Service, Azure Key Vault or your own PKI, select an [external overlay](controller-pki.md#external-pkis). These modes use independently delivered PEM files. Omit the managed key and enrollment steps.

For direct execution, see the [hub](../examples/local/hub.yaml) and [controller](../examples/local/controller.yaml) configs. The hub defaults to `controllerListen: 127.0.0.1:8443`. `GANTRY_CONTROLLER_LISTEN` overrides that address independently of `GANTRY_LISTEN`. The `check` command validates settings without loading credentials.

### Controller concurrency

One deployment runs per service per cluster, across all controller replicas. Distinct services can be active together. Two charts cannot both claim the same object. Use separate names or move shared resources into their own application. Allow enough capacity for old and new workloads to coexist during A/B and blue/green updates.

For [autoscaled rollouts](autoscaling.md), provision the shared target before the first release. In opted-in application namespaces, allow the controller to list and watch Deployments, HPAs and scale targets, get targets, update status for bound targets and patch its Deployments. The Deployment watch requests metadata only. Kubernetes RBAC grants list and watch on the resource as a whole. The scale watch runs independently of rendering and of the hub connection. Alert on unsatisfied replica demand, a blocked or limited target or an outdated observed generation.

Tune these optional controller `config` fields per replica. They also work at the top level of a direct controller configuration.

| Field | Default | What it limits |
| --- | ---: | --- |
| `renderWorkers` | 2 | Concurrent source and rendering pipelines, from 1 to 64. Readiness and metric checks release this slot. |
| `kubernetesQPS` | 50 | Sustained Kubernetes client requests per second, from 1 to 10,000. |
| `kubernetesBurst` | 100 | Kubernetes client burst capacity, from 1 to 10,000. |

Monitor heartbeat latency alongside render time, readiness, API throttling and Prometheus latency. Each worker stops on a rejected lease or after 22.5 seconds without a confirmed heartbeat, measured from when its last successful request began. Slow responses consume this budget. Increasing render concurrency also increases peak memory and Git traffic. Size metric backends for simultaneous checks from every active service. Each route check during a rollout reads the Service, its EndpointSlices and every ready pod behind it. Raise `kubernetesQPS` for services with hundreds of pods. [Run the 50-service test](load-testing.md#repeatable-workloads) before adjusting defaults.

For a large wave, measure the time spent waiting for Git and Helm (`renderWaitMs`) as well as the checks themselves (`analysisMs`). The 15-minute ordinary or 25-minute gated attempt starts before the worker gets a render slot. The per-window policy timeout starts after the controller observes the route. If the last services in a wave spend most of the attempt waiting for render capacity, add controller replicas or increase `renderWorkers` within the cluster's limits.

The [ten-cluster simulation](load-testing.md#repeatable-workloads) exercises the hub and Prometheus paths. It skips the cost of rendering, pod startup and Kubernetes API calls. Use the measured distribution of those costs on your own clusters to size each controller.

### Upgrade an existing installation

Current schema **005** adds six indexes to PostgreSQL and Aurora PostgreSQL. Reserve time for the index builds on an existing fleet. Normal [CREATE INDEX](https://www.postgresql.org/docs/17/sql-createindex.html) can block table writes. Aurora DSQL and Spanner record version 005 without running the PostgreSQL index DDL. For an existing 004 installation, stop hub writers, back up the database, run `gantry migrate` as the owner and run `check-db` as the runtime identity before starting the new hubs. No new grants or configuration revision change are needed for 005 alone.

For a fleet that predates schema **004**, schedule a coordinated hub upgrade. Old and new hubs use different queue rules.

1. Pause new deliveries, drain work, stop the old hub writers and take a database backup.
2. Run `gantry migrate` with schema-owner credentials. Migration 002 adds the managed authority. Migration 003 adds release timing and rollout checkpoints. Migration 004 imports any remaining queued and running work into service queues, preserves leases and fences the previous configuration. Migration 005 then runs on the same upgrade. Historical jobs from before 003 have no release timing record.
3. Apply the [runtime grants](../deploy/examples/postgres-runtime.sql), including `gantry_delivery` and `gantry_service_queues`. Run `check-db` with the hub identity. **Increase the hub configuration revision** even when the inventory is unchanged. Start all new hub replicas with that same revision and check readiness.
4. Update controllers individually to enable concurrent execution. An older controller with a synchronous receive loop still processes one job at a time. Enable [progressive delivery](progressive-delivery.md) only on updated controllers. Resume deliveries and review any stale plans again. Retain the backup because an older binary requires its original schema history.

- To keep existing TLS Secrets, select `controllerPKI.mode: secret` explicitly on **both** Helm releases and keep each workload's existing `controllerTLSSecret`. Direct configurations with PEM paths continue to use external mode.
- To adopt the built-in issuer, prepare the encryption key and the new hub settings. Replace the hub with an increased configuration revision, enroll each destination and update the controller releases to their new identity Secrets. Never use the old TLS or token Secret as a mutable enrollment Secret.
- For a token-only installation, provision the separate TCP route and install a controller that speaks mutual TLS. There is no plaintext transition mode.

Verify readiness and a fresh authenticated connection for every destination before resuming delivery.

## Install the chart

1. Build the Linux image with `task image` and the chart with `task chart`. Use a trusted registry for your deployment. Record the immutable image reference and the output of `sha256sum dist/gantry` for the exact bytes in that image.
2. Copy the [hub values](../deploy/examples/hub.yaml) and [controller values](../deploy/examples/controller.yaml) outside the checkout. Replace all example hosts, image digests, application bindings, identities and candidate hashes. For the [release chart](packages.md), start with its `hub-values.yaml` and `controller-values.yaml` so the pinned image stays intact. Remove `candidates` and set `releaseUpdates: false` to disable controller upgrades. Use different release names if the hub and a controller share a cluster and namespace.
3. Create `gantry-system` and the target application namespaces first. Configure your secret manager to supply existing Kubernetes Secrets in `gantry-system`. For managed mode, create the identity Secrets after the hub is ready. Keep credentials out of chart values. The sample Secret names and required keys are listed below.
4. Render the chart and validate the generated ConfigMap's `gantry.yaml` using `dist/gantry check -config gantry.yaml`. This validates the structure and references. Credentials and connectivity are checked at runtime.
5. Select explicit Kubernetes contexts for the hub and each controller. Install the hub first. Verify readiness, [enroll each managed cluster](controller-pki.md#enroll-a-cluster), then install its controller.

| Secret | Contents expected by the example |
| --- | --- |
| `gantry-hub` | `GANTRY_CA_KEY` in managed mode, `GANTRY_DATABASE_URL`, `GANTRY_WAKE_SECRET`, `GANTRY_OIDC_SECRET`, `GANTRY_PUSH_SECRET`, `GANTRY_DEV_0`, `GANTRY_DEV_1` |
| `gantry-schema` | `GANTRY_DATABASE_URL` for the schema owner. Omit `migrationSecret` if setup ran separately. |
| `gantry-dev-0` | Only `GANTRY_DEV_0` and any configured `gitTokenEnv` for private HTTPS Git access. |
| `gantry-dev-1` | Only `GANTRY_DEV_1` and its Git credentials. Update `cluster`, `tokenEnv` and `credentialsSecret` for this second values file. |
| `gantry-dev-0-identity` and `gantry-dev-1-identity` | One mutable `Opaque` Secret per managed cluster. Set its only key `identity.json` from the CLI output and set `controllerTLSSecret` to that Secret's name. |

The optional schema init container runs at each hub start. With cloud workload identity the pod's identity can be shared by init and runtime containers. Prefer a separate migration job with its own identity where DDL and runtime IAM permissions must differ.

```sh
helm upgrade --install gantry-hub deploy/gantry --kube-context "$HUB_CONTEXT" \
  --namespace gantry-system -f "$HUB_VALUES" --wait
```

[Install the identity](controller-pki.md#install-the-identity) before deploying the controller. For external issuance, use the corresponding [provider instructions](controller-pki.md#external-pkis) for both releases.

```sh
helm upgrade --install gantry-controller deploy/gantry --kube-context "$DEV_0_CONTEXT" \
  --namespace gantry-system -f "$DEV_0_VALUES" --wait
```

Terminate browser and webhook HTTPS at a trusted gateway matching `publicURL` exactly, without a path or trailing slash. Preserve the request body, Host and Origin. Keep `/internal/` private to hub peers. Limit login traffic and request sizes at ingress. Apply network policy for peer traffic, the dedicated controller listener, database access, identity providers, Git, DNS and the local Kubernetes API.

For a private identity provider or internal Git host, set `trustedCAConfigMap` to the name of a ConfigMap containing your PEM trust bundle in `ca.crt`. Include all CAs needed by those endpoints. The chart sets [SSL_CERT_FILE](https://pkg.go.dev/crypto/x509#SystemCertPool) and the controller supplies that bundle to [Git](https://git-scm.com/docs/git-config#Documentation/git-config.txt-httpsslCAInfo). Restart the pods when rotating this general bundle. The controller channel trusts only the managed or explicitly configured peer CA bundle.

The chart uses two replicas by default, a disruption budget and preferred spreading across nodes and zones. Verify actual placement, enough capacity for a surge pod, database redundancy and peer connectivity. The hub Service listens on port 8080. Controllers expose probes on 8081. `/healthz` checks process liveness. Hub `/readyz` checks database and configuration ownership within its three-second probe timeout. The [writer circuit](architecture.md#portable-storage) may need several successful checks after connectivity returns. Retry an interrupted approval with its existing plan ID and verify the release receipt. Controller readiness follows recent hub connectivity.

## Bind an application

For an existing Argo CD workload, follow [Migrate from Argo CD](migrate-from-argo-cd.md) before choosing a namespace or enabling a webhook.

The hub holds the repository identity, full branch ref and selector. Each destination configures its own URL, namespace, chart directory and ordered values paths. The repository and ref must agree. Later values override earlier ones. The application ID is the Helm release name. Use [the Shipping example](../examples/shipping/README.md) for a project spanning multiple environments.

Use a trusted repository. A permitted workload can run code in its namespace. Enforce workload, image and service-account policy at Kubernetes admission. The controller accepts ConfigMaps, Services, Deployments, StatefulSets, DaemonSets, HorizontalPodAutoscalers and PodDisruptionBudgets. Vendor dependencies. Avoid Helm hooks, live lookups, cluster-scoped resources, Secrets and resource deletion. See [execution limits](architecture.md#workload-execution).

For push delivery, configure GitHub for JSON push events at `https://gantry.example.org/api/v1/hooks/github/tracking`. Supply the same high-entropy key as `GANTRY_PUSH_SECRET`. Keep the [signature header and original bytes](https://docs.github.com/en/webhooks/using-webhooks/validating-webhook-deliveries) intact. A successful response means the hub durably accepted the release. Inspect **Deliveries** for individual results.

## Change or recover a fleet

- Drain in-flight work before changing grants, cluster registrations, application sources or controller bindings. Do not reuse a cluster ID for a different physical destination. Queue records and label edits are durable.
- Increase `config.revision` for **every** hub configuration change, including replica count, formatting changes to the generated file and environment-based credential rotations. A newer revision takes ownership. Older replicas refuse work and fail readiness. To revert settings, reapply the old content with a **higher** revision. Check every pod after a rollout.
- Rotate per-cluster bearer tokens on both ends. Restart pods to reload environment variables. See [managed recovery](controller-pki.md#rotation-and-recovery) or [external rotation](controller-pki.md#rotate-external-material) for TLS credentials. A temporary controller outage leaves work queued. A failed lease can be reclaimed. Investigate a failed deployment in Kubernetes before issuing another review.
- For [signed GitLab releases](updates.md), open **Controllers** in Beacon. Use the **Management UI & hub** panel to manage the hub separately.
- To upgrade one cluster with an offline image, stage the trusted candidate in that controller's values first. Set `previewOnly: true` to evaluate it without granting permission to patch the controller. The projected Kubernetes token is mounted only on the running controller. Wait for the staging rollout to settle. To proceed, enable upgrades and run a fresh preview, fix any change in Git, then confirm the named cluster. Record the successful image digest in that cluster's Helm values so a future Helm reconciliation retains it. Do not let another reconciler enforce a conflicting image during this operation.
- For an unconfirmed rollout or rollback, stop new releases, inspect the named Deployment's UID, conditions, image and `gantry.dev/rollout` annotation, then reconcile the intended digest through the release owner. Acknowledged application state reflects the last successful run. Verify live objects before retrying.
- Back up the entire database together with the matching configuration and separately managed secrets. On restore, keep ingress, webhooks and controllers disconnected. Reconcile installed revisions, queue heads, pending releases and rollout ownership against live state before reconnecting. The alpha has no automated disaster recovery workflow.
