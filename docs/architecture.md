# Gantry architecture

**One fleet per hub database. One logical controller per cluster.** The same binary serves either role. Run multiple replicas of each role for availability.

```mermaid
flowchart LR
  user["Operator · Beacon"] -->|HTTPS| ingress["Hub ingress"]
  git["GitHub"] -->|Signed push| ingress
  ingress --> a["Hub A"]
  ingress --> b["Hub B"]
  a <-->|Signed wakeups| b
  a --> db[("cloud-db")]
  b --> db
  subgraph dev ["dev-0"]
    c1["Controller A"]
    c2["Controller B"]
    k["Kubernetes API"]
    c1 --> k
    c2 --> k
  end
  c1 -->|mTLS 1.3+| control["TCP 8443 · TLS passthrough"]
  c2 -->|mTLS 1.3+| control
  control --> a
  control --> b
  c1 -->|On demand| source["Bound Git repository"]
  c2 -->|On demand| source
```

The browser talks only to the hub. Each controller initiates its own connections to the hub, Git and its local Kubernetes API. The hub never receives a managed cluster kubeconfig, Git access token or rendered manifest. With [signed updates](updates.md), the hub reads release metadata from GitLab and has a projected token for its local StatefulSet. Controllers verify the signature and fetch their own candidate binary only on a preview or approval.

## Controller identity

The [controller transport](../internal/gantry/controller_tls.go) uses a dedicated listener on each hub replica. Only the hub process terminates this connection. Both peers enforce TLS 1.3 or newer and verify chains against pinned peer CA bundles. The controller checks the DNS name or IP in `hubURL` and requires a client certificate request before sending HTTP. It ignores ambient proxies, follows no redirects and has no plaintext fallback.

The hub requires a verified client certificate with one [SPIFFE ID](https://spiffe.io/docs/latest/spiffe-about/spiffe-concepts/) in its URI SAN. Its trust domain and cluster ID must match the fleet inventory. The [request guard](../internal/gantry/auth.go) then requires the bearer token for that ID. A label change cannot change the certificate identity. The public listener has no controller handlers, and forwarded certificate headers carry no authority.

Each operation opens a fresh authenticated connection. Session tickets and connection reuse are disabled on this channel so the next operation uses the current credentials. This adds a handshake per operation. A receive can stay open for 20 seconds and already accepted requests may finish during a rotation. See [issuance and rotation](operations.md#controller-mutual-tls).

### Managed authority

The [hub issuer](../internal/gantry/authority.go) stores its active and next signing keys as [authenticated AES-GCM ciphertext](https://pkg.go.dev/crypto/cipher#NewGCMWithRandomNonce) under a 32-byte fleet encryption key. The trust domain and authority generation are authenticated data. The [database transaction](../internal/gantry/db.go) checks that the replica can open the record before committing a configuration takeover. The primary key decides concurrent initial creation. A conditional generation update decides rollover. Replicas publish immutable key material after commit and generate separate server keys.

Each bundle includes the next root. On promotion, the hub keeps the previous public root through the overlap and drops its private key from active storage. Leaf renewal begins in the final third of validity. The serving path can keep using valid certificates during a transient refresh failure. Unavailable fleet state prevents work authorization.

[Enrollment](../internal/gantry/enrollment.go) is an operator action. The CLI signs a request with a fresh local P-256 key. The hub fixes the cluster URI, client usage, lifetime and enrollment identifier. The controller checks the signed result, then uses its enrolled identity for all renewals. A cluster's enrollment identifier persists through renewal and changes after revocation. A revoked certificate cannot regain access by renewing or reconnecting to another hub. The hub checks the current enrollment before work and after a held receive wakes.

The [controller](../internal/gantry/rotation.go) updates a single Kubernetes Secret with a [resource version precondition](https://kubernetes.io/docs/reference/using-api/api-concepts/#resource-versions). Concurrent replicas can obtain signed responses. Only the persisted winner becomes the shared identity. A file-backed process uses private temporary files and an atomic rename. See [managed recovery and external providers](controller-pki.md).

## Four decisions

| Decision | Benefit | Cost to watch |
| --- | --- | --- |
| One Go binary and an embedded console | Hub and controller share a versioned render protocol. No separate UI service. | Both images include the Helm and database dependencies. |
| A durable database queue and an in-process wakeup bus | Enqueue, source deduplication and audit commit together. No separate broker to operate. | Fleet-wide approvals contend on one epoch row. Load-test this at expected fan-out. |
| Labels select destinations and configuration grants access | An operator can use project, environment and cluster names in one query. Renaming an environment cannot change the production flag. | Label editors can affect future matches within the configured grants. Grant that action deliberately. |
| Render and apply on the destination | Kubernetes credentials stay local. Preview uses the actual candidate executable. | Each controller needs repository access and enough memory and disk for a render. |

## Resolve the destination once

A selector maps label keys to one string or a list of alternatives. Distinct keys must all match. The built-in `cluster` label is the inventory ID. Missing keys never match. Empty selectors, duplicate keys, aliases and implicit numeric or boolean values fail validation.

```yaml
selector:
  environment: dev
  cluster_type: [worker, edge]
```

For an app release, intersect the user query with the registered application's selector. **Reject the entire release** if any selected destination lacks permission. The inventory view is scoped to visible clusters. An operator may need to narrow a query to an explicit set of cluster IDs to stay inside a grant.

With optional `projectSuffixes: ["-standard", "-v2"]`, the hub derives `project` from `environment` before filtering. It removes each suffix once, in order. A supplied project label wins. The original environment still selects its own values files. The [Shipping selectors](../examples/shipping) work in the YAML editor.

A manual review expires after ten minutes. It records the actor, exact SHA, selectors, matched IDs, labels, current revisions, cluster and service generations and hub configuration fingerprint. Approval recomputes the result and rejects stale membership. Production requires explicit confirmation. The initiator approves their own plan in this build.

Label edits use a separate version so an unrelated receipt can arrive while the form is open. Edits persist over the file's base labels. A removed key stays removed until explicitly set again. Cluster groups, identities and production flags are operator configuration.

## Push and recovery

1. Verify a GitHub push over its original bytes. Require a configured repository, branch, valid commit IDs and a scoped `hook:<application>` grant. A push cannot target production. The first accepted push establishes the branch cursor. Later events must connect to it through `before`.
2. In one [cloud-db write transaction](https://pkg.go.dev/go.digitalxero.dev/cloud-db@v0.1.0#DB), record the source revision, resolved targets, per-application queue entries at each destination and audit events. A repeated application and revision returns the original receipt even with a different delivery header.
3. After commit, wake waiting controllers and send signed, opaque topic IDs to peer hubs. A wakeup carries no deployment authority. Each hub checks the queue after subscribing. Peer wakeups can be lost or repeated without losing the durable jobs.
4. A controller holds an outbound request for up to 20 seconds. An arrival wakes it immediately. Reconnection checks for missed jobs. Waiting requests also wake at the next eligible lease deadline. No idle Git fetch runs.
5. A conditional write leases the oldest unfinished job for a `(cluster, application)` pair. The controller starts that job and immediately asks for another service. A running job, including a long analysis, blocks only its own service. Two controller replicas cannot both own a live lease for the same pair. Controller preview and upgrade require a drained cluster and hold an exclusive barrier until their receipt. Deployments arriving during maintenance wait behind the barrier.
6. Before writing Kubernetes the controller registers its full set of intended object IDs with the hub. The hub rejects overlap with objects installed or reserved by another service on the cluster and binds the approved set to the active lease. A successful receipt must match those IDs. A later attempt cannot silently drop a resource from an interrupted apply.
7. Success clears the pending apply and updates installed state, the service queue and audit in one transaction. Failure advances that service's queue and leaves its last successful revision in place. An unresolved apply blocks controller changes until a redeployment succeeds. Five abandoned claims without a rollout checkpoint mark a job failed. A manual plan can reapply a failed revision.

### Ordering and failover

- [Autoscaled rollouts](autoscaling.md) add a namespace-scoped `RolloutScale` per opted-in application. A single autoscaler owns desired traffic capacity. The hub reviews the ceiling and split, then authorizes traffic transitions under the service lease. Controllers watch the local target, competing HPAs and Deployment metadata independently of the job queue. A watch event prompts a fresh read of the pinned slot. An [allocation plan](../internal/gantry/scale_plan.go) in status pins both Deployment identities and the current phase. [Reconciliation](../internal/gantry/scale_target.go) rechecks resource versions before changing replica counts. It can continue during a hub outage without advancing a release.
- [Service queues](../internal/gantry/service_queue.go) store the next eligible sequence, the last queued sequence and the generation for each pair. Sequence numbers are unique within a cluster. Completion is a count. A receipt for job 50 can arrive before job 1 without moving past unfinished work. Each approved plan checks both the cluster and its service generation.
- A lease lasts 30 seconds. Workers verify it before starting. A replica [renews its active leases](../internal/gantry/lease_batch.go) every 7.5 seconds in batches of up to 128. A rejected ticket cancels only its worker. Denied or malformed replies cancel the affected batch. A transport error or an HTTP 429 or 5xx response leaves the deadline unchanged. The next heartbeat can recover while the last confirmed grant remains valid. An independent timer cancels each worker 22.5 seconds after the **start** of its last successful lease verification or heartbeat request. This includes time spent waiting for a reply or for heartbeat registration, leaving 7.5 seconds before the database lease expires. A receipt must match the cluster, sequence, live lease and database deadline.
- The hub limits parallel controller transactions ahead of its 25-connection writer pool. Seventeen slots handle claims, initial lease verification, route checks, checkpoints and receipts. Five are reserved for active lease heartbeats and certificate renewal. The controller sends a heartbeat batch even for a single running job. This keeps new grants from competing with existing jobs for renewal capacity. The remaining capacity accommodates other requests, including health checks. Each replica allows three concurrent preparation and staging requests. Three separate slots handle samples, retirement checks and rollback so that a staging backlog cannot block them. The hub updates the individual job lease before reading and advancing its checkpoint. Only receives, explicit renewals and preparations update the shared agent heartbeat. Held receives, Kubernetes waits and Prometheus queries hold no database slot.
- A controller replica admits eight concurrent observation rounds. Each round reserves capacity **before** querying Prometheus and releases it after the hub records the decision. This keeps fresh readings from sitting behind thousands of unsubmitted samples. Waiting for admission counts against the window timeout. No slot is held during the delay between rounds.
- Git and Helm subprocesses have a separate [per-replica limit](operations.md#controller-concurrency). Waiting for Kubernetes, collecting metrics or rolling back keeps the service lease and frees the render slot. A slow application can spend minutes in analysis without adding those minutes to every other application's rollout.

Every deployment also records the frozen release and destination in `gantry_delivery`. The [release endpoint](api.md#release-validation) derives validation times from authoritative jobs and their first leases. A lost HTTP response can be retried once with the identical receipt. The terminal row replaces the lease with a fingerprint of that receipt and clears expiry. Replays neither advance the queue nor write a second audit event.

For [A/B and blue/green](progressive-delivery.md), the hub pins the policy when queuing work and evaluates typed controller observations against that policy. A durable checkpoint precedes routing, retirement and restoration. Recovery uses the original clock and validates the candidate identity and both Services. An interrupted rollback can restore the old route even if Git is down. Unresolved traffic changes hold that service's queue until they are reconciled.

The controller shares its bounded Prometheus connection pool across overlapping checks and lets idle connections expire after 100 ms. Two senders [group readings](../internal/gantry/sample_batch.go) that are already available from up to eight services on one cluster. A lone sample goes immediately through `progress`. The hub validates the envelope first, then checks enrollment, the job lease and its policy inside a separate transaction for each reading. A stale job cannot discard a valid neighbour's result. Other errors can leave some transactions committed without replies. Controllers recover from the ledger and never blindly retry observations. The single-service path covers older hub offers and HTTP 404 from a hub without the new route.

Delivery is **at least once**. A controller may stop after writing Kubernetes and before acknowledging the job. A replacement can repeat the operation. Cluster identity, application ownership and Kubernetes resource versions bound those writes. There is no distributed transaction between Kubernetes and the database.

If GitHub never reaches the hub, the queue has no record to recover. Check the delivery history and [redeliver missing events](https://docs.github.com/en/webhooks/testing-and-troubleshooting-webhooks/redelivering-webhooks) in order. Forced updates, branch deletion and a broken cursor require operator intervention.

## Portable storage

Use one [cloud-db](https://pkg.go.dev/go.digitalxero.dev/cloud-db@v0.1.0) writer URL. The hub registers `postgres`, `dsql` and `spanner`. Reads that guide decisions use the writer. Application code never opens a native driver.

- The [initial schema](../internal/gantry/migrations/001_initial.sql), [authority tables](../internal/gantry/migrations/002_authority.sql), [delivery ledger](../internal/gantry/migrations/003_delivery.sql) and [service queues](../internal/gantry/migrations/004_service_queues.sql) use explicit primary keys, application-generated IDs, millisecond times, string-encoded JSON and per-cluster sequence counters. The hub compares deadlines against database time.
- On PostgreSQL, [migration 005](../internal/gantry/migrations/005_postgres_indexes.sql) indexes service lookups, [queued and running jobs](https://www.postgresql.org/docs/17/indexes-partial.html) and [object identity arrays](https://www.postgresql.org/docs/17/datatype-json.html#JSON-INDEXING). Only the best candidates compete for a lease. Ownership checks count other services with any common object. The normal result is zero. Check both custom and [generic query plans](https://www.postgresql.org/docs/17/sql-prepare.html) at scale. A plan optimized for the first match can read the whole fleet on every miss. Aurora DSQL and Spanner record the same version and keep the portable queries without the PostgreSQL indexes.
- The [migration command](../internal/gantry/migrate.go) runs restartable schema statements individually outside data transactions and records a version and SHA-256 for each file. The hub requires matching migration history at startup.
- With the hub's credentials, [`check-db`](../internal/gantry/check_db.go) exercises runtime table access and verifies rollback without starting a hub. The running hub gives its writer and configuration check a two-second timeout. A failed check leaves the process live, returns HTTP 503 on readiness and rejects API requests. The driver probes the writer every two seconds with a one-second timeout. After two consecutive failed probes it withholds traffic until three probes succeed. Failed writes are never replayed on that basis.
- Configuration changes, label edits and approvals update the same epoch row. This forces a write conflict on concurrent scope changes even under [Aurora DSQL repeatable read](https://docs.aws.amazon.com/aurora-dsql/latest/userguide/working-with-postgresql-compatibility-migration-guide.html).
- The database library can replay a transaction callback. Network sends, notifications and Kubernetes writes occur outside those callbacks. A restored database must be reconciled against real clusters before enabling new work.
- Spanner requires its [PostgreSQL dialect](https://docs.cloud.google.com/spanner/docs/reference/postgresql/overview). Switching an empty installation takes a URL change. Moving a live fleet requires migration and reconciliation of state.

## Workload execution

The local application binding pins the repository identity, ref, Git URL, namespace, chart directory and ordered values file paths. Values file paths can reference labels with `{cluster}`, `{environment}`, `{project}` or other keys. The chart directory is used as written. A missing label fails the job.

The controller fetches the allowed branch into an isolated bare repository and requires the selected commit to be an ancestor. A push must also descend from the last installed revision, which prevents delayed events from undoing a newer manual release. Only a reviewed manual deployment can intentionally revert to an older commit. The controller extracts regular files, then runs Helm in a child process with a reduced environment. Inputs are bounded to 32 MiB and fewer than 4,096 entries. The controller renders twice and rejects inconsistent output. The reserved value `global.gantry.controllerVersion` is available to charts.

The controller accepts up to 256 supported namespaced objects. It dry-runs the full set before writing, uses a guarded create for new names and transfers only its own initial field ownership to [server-side apply](https://kubernetes.io/docs/reference/using-api/server-side-apply/). Existing objects must have matching ownership labels. Field conflicts stop the job. Deployments, StatefulSets and DaemonSets must report readiness within five minutes. A failed apply can leave partial changes. Investigate the live objects before retrying.

## Controller upgrades

1. Choose one cluster with an empty queue and recent heartbeat. The hub snapshots **every installed application** on that cluster. The actor needs view and operation scope across the complete set.
2. The controller uses each installed commit and its frozen labels. It checks the input digest, baseline manifest hash and object identities against the successful receipt. The active chart must pass a server-side dry run against existing, ready resources without changing them. The controller verifies the staged candidate's SHA-256 and version, runs it, and compares both renders by resource identity and field path. Container and environment entries are matched by name. Reports omit field values.
3. **Any changed render blocks the rollout.** Pin the intended settings in Git, deploy that change and produce another preview. A clean report is valid for ten minutes, only as the latest job on that cluster.
4. Approval requires a separate action and the typed cluster ID. The controller repeats the comparison and verifies the review proof. It checks the live Deployment UID, generation, current digest and readiness before a conditional JSON patch of its own named container.
5. The patch records the release, prior image and proof on the Deployment. A replacement process can resume an interrupted rollout. Readiness failure or timeout requests the prior digest only if the same release still owns the change. Gantry checks readiness again before reporting a completed rollback.

A renderer runs as trusted cluster software. A checksum verifies the bytes of the staged executable. Obtain the image digest and binary hash together from a trusted release process. They cannot independently prove build provenance.

## Code map

| Responsibility | Source |
| --- | --- |
| CLI and configuration | [entry point](../cmd/gantry/main.go), [runtime](../internal/gantry/app.go), [validation](../internal/gantry/config.go) |
| Identity and effective access | [sessions and OIDC](../internal/gantry/auth.go), [SAML](../internal/gantry/saml.go) |
| Destination resolution | [selectors](../internal/selector/selector.go), [fleet](../internal/gantry/state.go), [reviews and pushes](../internal/gantry/deploy.go) |
| Delivery and storage | [cloud-db](../internal/gantry/db.go), [wakeup bus](../internal/gantry/bus.go), [queue](../internal/gantry/queue.go), [pending applies](../internal/gantry/apply.go) |
| Cluster execution | [controller](../internal/gantry/controller.go), [Git](../internal/gantry/source.go), [Helm](../internal/gantry/render.go), [Kubernetes](../internal/gantry/kubernetes.go) |
| Upgrade review | [hub checks](../internal/gantry/upgrade.go), [comparison](../internal/gantry/diff.go) |
| Product UI | [Beacon](../console/console.tsx), [API types](../console/api.ts), [actions](../console/dialogs.tsx) |
