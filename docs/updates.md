# Update Gantry

Open **Controllers** in Beacon. The management panel shows the running hub version, the last release check and a link to the GitLab release notes. Each controller has its own version and candidate. The management UI is embedded in the hub executable. Updating it leaves the cluster controllers alone.

## Verify a release

The hub checks public GitLab releases at startup and hourly. It retries a failed check after ten minutes. **Check for updates** requests a fresh lookup, limited to one request per hub replica every 30 seconds. A failed check clears the offer and leaves deployment processing independent of GitLab. These requests concern Gantry releases. Application repositories still deliver updates by webhook.

The hub, controller and CLI use the same release verifier. It selects a stable semantic version with platform files and checks the signed `releases.json` catalog against the Gantry public key embedded at build time. The catalog binds the GitLab tag and commit to the OCI digest and each platform's SHA-256 hash. A downloaded executable must match both the signed hash and its `.sha256` file before it can run. See the [installation guide](packages.md) for independent verification.

## Update one controller

1. Install the release chart with the official digest-pinned image. Keep `releaseUpdates: true` and omit `candidates`. The hub offers the latest compatible release when the controller next connects. Only Linux amd64 and arm64 controllers can execute previews. Keep replicas of a single controller on the same architecture so their executable checksums match.
2. Open **Controllers**. Keep the desired label filters, choose **Manage** beside one cluster and select **Preview upgrade**. The cluster must be online and idle. The controller verifies the signed download locally, compares both renderers on each installed chart and checks the live resources. An added, removed or changed field blocks approval. Correct the inputs in Git, deploy and preview again. The recorded inputs include the Kubernetes version. After a control plane upgrade the preview ends with **inputs changed** until each application is deployed once more.
3. A clean review lasts ten minutes and covers one cluster, a particular image, executable hash, workload and configuration. Type the cluster ID and choose **Upgrade**. New work, a changed deployment or a different candidate invalidates the review. The controller repeats verification before patching its Deployment and watches readiness. Check **Deliveries** for the result.
4. Commit the successful image reference to that cluster's Helm values. Keep a single owner for the image field while the update is running.

The `preview` and `upgrade` actions both require access to all managed applications on the selected cluster. `previewOnly: true` removes the chart's Deployment patch grant. Explicitly staged `candidates` remain supported for private registries and offline environments, and take precedence over online discovery. Set `releaseUpdates: false` on both chart modes to turn off the public feed and its generated workload permissions. For a hub running outside Helm use `updates: {mode: disabled}`.

## Update management

The release chart grants the hub ServiceAccount `get` and `patch` on just its own StatefulSet. It receives no access to another cluster. Review that grant before installation. Patching a workload includes control over its pod template. Give the application action `upgradeHub` only to trusted fleet operators.

```yaml
roles:
  platform:
    teams: [operations]
    clusters: ['*']
    applications: ['*']
    actions: [view, upgradeHub]
```

Open **Controllers → Review hub upgrade**. Verify the version, signed image and replica count. Confirm by typing `hub`. Gantry checks ownership, readiness, replica count, the selected version and the identity and generation of the StatefulSet. A conditional patch changes the management and migration images together. Kubernetes updates the replicas one at a time. The console shows ready and updated counts. Reload it once all replicas run the new version. Update the Helm values before a later chart reconciliation.

Read the release notes and check [schema compatibility](operations.md#upgrade-an-existing-installation) first. The button changes the executable image. A release requiring new chart permissions, a CRD change or a coordinated database migration needs the documented maintenance procedure. If a hub rollout stalls, review the first unready pod, restore the prior image from the `gantry.dev/prior-image` annotation or deployment history, and follow the StatefulSet recovery procedure. Check the database before rolling back a migration. Gantry does not claim a successful rollout on submission.

## Standalone installations

```sh
gantry version
gantry upgrade --list
gantry upgrade
gantry upgrade --version v0.1.0
```

`self-update` is an alias for `upgrade`. With no version, a current or newer installation stays in place. The explicit form can select an earlier published release. Verify data compatibility before downgrading. The CLI downloads beside the executable and replaces it after verification, preserving its mode. Windows may require closing the application and renaming the verified `.new` file. Optional `GITLAB_TOKEN` or `GL_TOKEN` credentials apply only to the CLI's initial GitLab requests. Public downloads need neither.

A standalone hub defaults to notifications. To let Beacon replace a user-owned binary on a single supervised hub, set `updates: {mode: binary}` and grant `upgradeHub`. Use a dedicated directory writable only by that account. The UI reports when the replacement is ready. Restart the service to activate it. For packages under `/usr/bin` use APT or DNF. Container installations use digest-pinned workload updates.
