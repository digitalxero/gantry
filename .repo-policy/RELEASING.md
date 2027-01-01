# Releasing Gantry

A protected default-branch pipeline in [digitalxero/gantry](https://gitlab.com/digitalxero/gantry) owns the stable tags, release files, signed APT and DNF repositories, container and GitLab Pages. Keep the default branch protected and review changes to the CI definition and release tools with particular care. Use Conventional Commits for commits and merge request titles. Merges are fast-forward with squash after successful checks.

The release scripts adapt the MIT-licensed [Rustty Rabbit packaging pipeline](https://gitlab.com/digitalxero/rustty-rabbit/-/tree/69fec646313d52207ebd4e3b432e55b6d4c04399/.repo-policy) by Dj Gilcrease. The binary naming, GitLab discovery, checksum sidecars and self-update commands follow the [SpacetimeDB CLI](https://gitlab.com/digitalxero/spacetimedb/cli/-/tree/ac6c5c91e0281c1f0d9da6a8dfb6c7f426159481/internal/upgrade). Gantry adds an embedded verification key and a signed binding between each executable and the container digest.

## Rehearse locally

Use a full source clone with the tags fetched, Linux amd64, Go 1.27, Node 24, npm, Task and Python 3.11 or later. Install Git, CA certificates, curl, apt-utils, binutils, createrepo-c, GnuPG, OpenSSL and rpm. Include the Go binary directory in `PATH`. Leave the four signing variables unset.

```sh
git fetch --tags origin
task release:tools
task policy:check
task release:version:next
task browser
task check
task site
task release:rehearse
```

The rehearsal fetches the pinned image base, creates temporary keys, builds and verifies the signed packages and repository indexes, then pushes and verifies the image in a temporary local registry. It leaves the install test inputs under `dist/release/trial`. In disposable Debian and Rocky Linux containers with the source and outputs mounted at the working directory, run `bash .repo-policy/install.sh deb` or `bash .repo-policy/install.sh rpm` respectively. Those commands change system package sources and install packages.

## Publish and recover

1. Check the version and commit in `dist/release/plan.json`. The initial feature release is `v0.1.0`. Subsequent versions come from svu. chglog produces the release notes and full changelog. Merge request builds have a pipeline-specific development version. A change that requires no version bump can still update Pages.
2. Review the passing pipeline. Each of the five binary builds includes the same Beacon bundle. The packaging job compares two nFPM builds for each Linux architecture. The signing rehearsal and clean installs must pass before the release job runs.
3. Only the `release` environment receives `GANTRY_GPG_KEY_B64`, `GANTRY_GPG_PASSWORD`, `GANTRY_COSIGN_KEY_B64` and `GANTRY_COSIGN_PASSWORD`. Keep them protected, masked and hidden, with expansion disabled. The key variables hold base64-encoded encrypted key exports. The keys must match [the public keys](../internal/gantry/keys/). Keep recovery copies and passwords separately in secure storage. Plan key rotation before expiry. Distribute a compatible trust update to existing installations before switching the signing key.
4. The serialized publisher verifies the branch tip, uses the GitLab job credential, reads back uploads, verifies image signatures, updates the Linux repositories and creates the release and tag at the tested SHA. The Pages job then deploys the tested static site.
5. For a transient error retry the same job at the same commit. The publisher checks existing bytes and signatures and refuses conflicting assets or tags. If there is a conflict, stop and investigate the registry and release provenance. Never move a public version tag. For a published defect, fix forward with a new version.
6. From a clean, unauthenticated environment, follow [the install checks](../docs/packages.md), compare the tag and release commit, check `gantry upgrade --list`, install both packages, verify the container by digest, and open the project site and release links. See [the update guide](../docs/updates.md) for a one-cluster preview and a separate management upgrade.

## Recover an unfinished version

The tag is created last. A release job can fail after it has uploaded files, and a newer commit can reach the default branch before the retry. The old job then reports that a newer commit superseded it. The new job plans the same version and stops with `holds files from an unfinished release of another commit`.

Read the log of the failed job first. Look for lines that start with `Uploaded and verified apt/` or `Uploaded and verified rpm/`.

- **No such lines.** The Linux repositories never offered the version. In the package registry, delete version `vX.Y.Z` of the generic package `gantry`. In the container registry, delete the `vX.Y.Z` tag. Then retry the release job of the newest default-branch pipeline.
- **The lines are there.** Machines may have installed the version, so its number is taken. Delete nothing. Create the annotated tag `vX.Y.Z` on the commit named in the failed job. Then run a new pipeline on the default branch. It publishes the next version.
