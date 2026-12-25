# What should Gantry do better?

**Make a controller upgrade a reviewable change to one cluster.** Start with a staging operator who needs to know which application will break, why it will break and which production clusters cannot be affected.

This document describes the study and its acceptance goals. See the [implemented architecture](../docs/architecture.md) and [release gates](../docs/readiness.md) for current behavior.

The interactive study uses nine fictional clusters. Its controller versions, manifests, permissions, Git events and failovers are examples. It provides no evidence of real Kubernetes behavior, authentication, availability or recovery times.

## Application targeting

One app release can span a group. A controller upgrade always names one cluster.

- Resolve label filters against the clusters the caller may see. All distinct keys must match. Multiple values for a key are alternatives. The built-in `cluster` label makes an individual cluster selectable by name.
- Show the exact matching set, current app revisions and proposed commit. Treat a group as a live query until review. Freeze the target IDs and immutable artifact digest for the approved release. Recheck permissions and membership before sending. Block a stale or partially unauthorized plan before accepting any work.
- Keep production safeguards and access grants independent of editable labels. Audit label changes. Record the selector, resolved targets, actor and each delivery result under a shared release ID. Distinguish paused deliveries from healthy rollouts. A production system must also validate controller acknowledgements and workload readiness.
- Test `environment=dev` against `dev-0`, `dev-1` and `dev-2`. Deploy the same revision to all three, then narrow with `team=shipping` and verify only the first two change. Pause one member, change a label during review and try an unauthorized production member. Verify no other app or controller changes.

The demo models a one-time selection. A future subscription could resolve that selector again for each approved Git push. Adding a label alone should never silently replay an old release.

## Shipping example

**Make every destination label available before selecting a cluster.** In the sample matrix, the generator first matches `environment` and `cluster_type`. It computes a project value for the generated app and the Git file path. The same input environment has two jobs. The raw name selects shared settings. The normalized name selects project defaults and the service file.

In the [interactive example](../dist/shipping.html), the fleet derives a `project` label from `environment` by trimming a trailing `-standard` and then a trailing `-v2`, once each and in that order. An explicit project label takes priority. A cluster without either label has no project. This rule is specific to the Shipping sample. In the original fleet a project is an ordinary optional label. The application owns `team=shipping`. A cluster needs its own team label for a team selector to match it.

| Demo cluster | Raw environment | Project | Cluster type | Tracking selector |
| --- | --- | --- | --- | --- |
| dev-0 | lab | lab | worker | Matches |
| dev-1 | lab-v2 | lab | worker | Matches |
| dev-2 | lab-v2 | lab | edge | Excluded by type |
| dev-au | preview-standard | preview | worker | Excluded by project |

Use **Selector YAML** from Clusters or Applications to carry the same selection into Targets. Every key must match. A list of values allows any of those values for one key. A missing key fails the requirement. An empty selector cannot deploy. A free-text or status filter that hides clusters becomes an explicit list of visible cluster IDs for review.

- [Tracking targets](../examples/shipping/tracking-targets.yaml) selects the workers sharing project `lab`. A new environment such as `lab-standard` could join that project. The current nonprod allowlist would exclude that environment. Keep a raw environment condition when this distinction matters.
- [Nonprod targets](../examples/shipping/nonprod-targets.yaml) preserves all 11 raw environments and all three types. It reproduces the **cluster generator’s candidate set only**. Git file discovery decides which services exist for each candidate in the original matrix.
- **Import Argo CD** accepts a cluster selector or an ApplicationSet with one cluster generator, optionally paired with Git in a matrix. It intersects repeated `In` requirements and `matchLabels`. An unsupported operator, conflicting requirements or an ambiguous generator set rejects the import. The full document stays in the local import dialog. Only accepted label requirements go into the filter state.

### Values resolution

Expand a matched cluster to inspect the ordered files. For `dev-1` the first two paths use the full environment, while the last two use the normalized project.

| Order | Example path | Source |
| --- | --- | --- |
| 1 | `shared/envs/lab-v2/values.yaml` | Shared repo, simulated |
| 2 | `shared/envs/lab-v2/values_dev-1.yaml` | Shared repo, simulated |
| 3 | `defaults/global.yaml` | Service repo, simulated |
| 4 | `defaults/lab.yaml` | Project example |
| 5 | `services/worker/tracking/values_lab.yaml` | Service example |

The sample service disables the default HPA, enables KEDA with both counts set to one, and asks the drift comparison to ignore `/spec/replicas` on Deployments. Chart and image release metadata do not select clusters. The sample Git revision is fictional.

The mock inventory and its per-cluster file availability are illustrative. A missing file in the demo means that input was not modeled. The sample blocks the whole selected Tracking release if any required file is absent. A real migration should compare generated cluster, service and path combinations against the original, then pin both repositories and the chart before authorizing a rollout.

## The first acceptance test

1. Freeze a cluster’s inputs. Record the Git commit, chart and dependency digests, values and overlays, renderer and plugin versions, cluster API capabilities and controller image digests.
2. Render every managed app twice, in isolation, with the running and proposed controllers. Compare current render to candidate render separately from live drift. Use a [Kubernetes server-side dry run](https://kubernetes.io/docs/reference/using-api/api-concepts/#dry-run) for admission and validation where supported. Flag incomplete coverage, including hooks, CRD changes and runtime dependencies.
3. Show the affected app, workload, container and field. Block missing required environment variables or secret references, resource deletions, privilege expansion and unrenderable charts. Show secret references without disclosing values. Open a reviewed change to pin missing inputs in Git, then regenerate the preview.
4. Approve a plan bound to one cluster UID and the reviewed inputs. Invalidate it if any inputs, permissions or policies change. The upgrader must reject a wildcard target. Keep production as a separate approval.
5. Roll only the selected controller. Compare actual results to the plan. Check readiness, service errors and a synthetic transaction before promotion. Stop on regressions. Restore the previous controller independently of subsequent app releases. Explicitly flag irreversible data migrations and CRD changes.

A dry run cannot establish that a service will start. The test passes when the two missing bindings are caught before rollout, the fixed service starts, and the other eight controller digests stay unchanged. Repeat with a stale plan and a failed health check.

## Push delivery without scanning every repository

**Ship the bus with Gantry.** The hub stores work through cloud-db and embeds the wakeup mechanism. An operator can upgrade a spoke without disturbing the event log.

- A Git webhook or release publisher submits a delivery ID, source and immutable revision. Authenticate the sender, validate the ref and resolve permitted targets from registered subscriptions. Acknowledge only after durable storage.
- Route to outbound cluster subscriptions scoped to the tenant, application and cluster. The controller verifies the approved revision, applies it idempotently and records the outcome. Keep a per-target cursor. Delay, deduplicate or quarantine out-of-order events so an old retry cannot revert a newer deployment.
- Expose the receipt from source to cluster. Include lag, retries, failed events and a replay action. A disconnected spoke keeps reconciling the last accepted state against Kubernetes watches. It catches up on reconnect.
- Watch for loss **before the bus**. [GitHub does not automatically retry failed webhook deliveries](https://docs.github.com/en/webhooks/testing-and-troubleshooting-webhooks/redelivering-webhooks). Recover through the provider’s delivery history or a publisher with a durable outbox. Alert on gaps and offer a targeted resync. With no reliable source receipt, an event that never arrives cannot be reconstructed by the bus alone.

A separate broker remains an option if measured throughput or fan-out demands it. Any change must preserve the database transaction that records the approved destinations and the release.

## Enterprise release gates

| Priority | Capability | Evidence to require |
| --- | --- | --- |
| First | Isolation and identity | OIDC and SAML group mapping, SCIM deprovisioning, workload identities and short-lived emergency access. Enforce read and write scope server-side at organization, group, cluster, namespace, app and action levels. Verify effective permissions, explicit denials and cross-tenant isolation. |
| First | Availability and recovery | Redundant ingress, UI/API, datastore, scheduler, bus and per-cluster controllers. Fence duplicate writers. Kill a leader, lose a zone, interrupt the hub connection and restore a backup into a clean environment. Measure recovery time and data loss. |
| First | Change governance | Sign and verify immutable build inputs. Separate requesters and approvers. Export tamper-evident evidence connecting the pull request, plan, decision, rollout, health and rollback. Add freeze windows and time-limited exceptions. |
| Next | Progressive delivery | Promote the same artifact digest through rings, with canaries, health budgets, automatic stops and explicit recovery limits. Show a fleet-wide impact report without granting a fleet-wide write. |
| Next | Adoption and ownership | Import existing Argo CD applications read-only. Run both renderers in shadow mode, show differences, identify the owning team, and transfer one app at a time with only one active writer. |

For cluster-side permissions, use the [Kubernetes RBAC guidance](https://kubernetes.io/docs/concepts/security/rbac-good-practices/). Include permission changes and membership revocation in the failure tests.

## Competitive baseline

- Argo CD documents [webhooks](https://argo-cd.readthedocs.io/en/stable/operator-manual/webhook/) and [server-side diff](https://argo-cd.readthedocs.io/en/stable/user-guide/diff-strategies/). The [argocd-agent project](https://argocd-agent.readthedocs.io/stable/concepts/agent-modes/managed/) also supports workload-cluster controllers with central management.
- Akuity documents [instance version changes and per-cluster agent upgrade controls](https://docs.akuity.io/argocd/managing-instances/settings/general/).
- Octopus documents [applied manifest comparisons](https://octopus.com/docs/kubernetes/deployment-verification/applied-manifests/diffs) and [controlled promotion](https://octopus.com/docs/releases/lifecycles).

The opportunity to validate with operators is the complete sequence from a version-specific preview to a single-cluster rollout with a verifiable outcome. These references do not establish a pricing comparison or exclusive capabilities.
