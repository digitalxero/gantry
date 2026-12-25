# Install Gantry

A single executable runs the command line, the hub with its Beacon console, or one cluster controller. Use the Linux image for a Kubernetes installation. Linux is required to execute a controller upgrade comparison. For a disposable, local evaluation, start with [the sandbox](../README.md#try-it-locally).

## Get a signed release

The [GitLab downloads](https://gitlab.com/digitalxero/gantry/-/releases/permalink/latest) are public. Choose a tag once, then fetch all its files by that tag. This example installs Linux amd64. Replace the file name for Linux arm64, macOS amd64 or arm64, or Windows amd64 (`gantry-windows-amd64.exe`).

```sh
tag=v0.1.0
base="https://gitlab.com/api/v4/projects/90742582/packages/generic/gantry/$tag"
name=gantry-linux-amd64
for file in gantry.asc SHA256SUMS SHA256SUMS.asc "$name"; do
  curl --fail --location --proto '=https' --remote-name "$base/$file" || exit 1
done
fingerprint=$(gpg --show-keys --with-colons gantry.asc | awk -F: '$1=="fpr" {print $10}')
test "$fingerprint" = EE2DBD734A31C93DFFF2B50CA0F667600DF4CD8C || exit 1
gpg --dearmor --output gantry.gpg gantry.asc
gpgv --keyring "$PWD/gantry.gpg" SHA256SUMS.asc SHA256SUMS || exit 1
awk -v name="$name" '$2==name' SHA256SUMS | sha256sum --check - || exit 1
install -Dm755 "$name" "$HOME/.local/bin/gantry"
"$HOME/.local/bin/gantry" version
```

Verify the fingerprint independently before trusting the downloaded public key. The [OpenPGP key](../internal/gantry/keys/gantry.asc) signs the checksums and Linux packages. The [Cosign key](../internal/gantry/keys/cosign.pub) signs the multi-architecture image and the catalog used by the [updater](updates.md). Its DER SubjectPublicKeyInfo SHA-256 digest is `43eee30a10ea2c8bb9995192bc3461f7e51eb4d94af683657c8ec15c390f8229`.

## Kubernetes

Download `gantry-0.1.0.tgz`, `hub-values.yaml` and `controller-values.yaml` alongside the binary. Check each against the signed `SHA256SUMS`. The chart carries the release's image digest. The values files contain placeholder hosts and Secret names that you must replace.

1. Prepare the [database, operator roles, identity provider and TLS](operations.md). Keep private values in Secrets.
2. Install the hub in its own namespace. Expose the management listener over HTTPS and the controller listener with TLS passthrough. The latter requires mutual TLS 1.3.
3. [Enroll a controller](controller-pki.md), then install it with a separate Helm release and identity on each target cluster. Keep application namespaces separate from the controller.
4. Use **Controllers** for [upgrade previews and management updates](updates.md). The packaged chart supports `releaseUpdates: false` for an offline installation.

```sh
helm upgrade --install gantry-hub gantry-0.1.0.tgz -n gantry-system \
  --kube-context "$HUB_CONTEXT" -f hub-values.yaml
helm upgrade --install gantry-controller gantry-0.1.0.tgz -n gantry-system \
  --kube-context "$CLUSTER_CONTEXT" -f controller-values.yaml
```

## Container image

Use the digest in the signed release's `image.json`. The version tag and `latest` point to the Linux amd64 and arm64 index. The following commands use the `base` from the download example.

```sh
curl -fsSL "$base/image.json" -o image.json
curl -fsSL "$base/cosign.pub" -o cosign.pub
awk '$2=="image.json" || $2=="cosign.pub"' SHA256SUMS | sha256sum --check - || exit 1
image=$(jq -er .image image.json)
cosign verify --key cosign.pub --insecure-ignore-tlog=true "$image" || exit 1
docker run --rm "$image" version
```

The registry stores the signature as an OCI referrer. This key-based release process does not submit artifacts to a public transparency log. The verification command still requires the pinned key and image digest.

## Debian and Ubuntu

Use the verified `gantry.asc` above. The channel carries signed index metadata for amd64 and arm64.

```sh
sudo install -Dm644 gantry.asc /etc/apt/keyrings/gantry.asc
echo 'deb [signed-by=/etc/apt/keyrings/gantry.asc] https://gitlab.com/api/v4/projects/90742582/packages/generic/gantry-linux/1/apt stable main' | sudo tee /etc/apt/sources.list.d/gantry.list
sudo apt-get update
sudo apt-get install gantry
gantry version
```

## Rocky Linux and Fedora

```sh
sudo install -Dm644 gantry.asc /etc/pki/rpm-gpg/gantry.asc
sudo tee /etc/yum.repos.d/gantry.repo <<'EOF'
[gantry]
name=Gantry
baseurl=https://gitlab.com/api/v4/projects/90742582/packages/generic/gantry-linux/1/rpm
enabled=1
gpgcheck=1
repo_gpgcheck=1
gpgkey=file:///etc/pki/rpm-gpg/gantry.asc
EOF
sudo dnf install gantry
gantry version
```

For direct installation check the DEB or RPM against the signed release checksums first. Use `apt install ./gantry_0.1.0-1_amd64.deb` or `dnf install ./gantry-0.1.0-1.x86_64.rpm`. Change `amd64` to `arm64` or `x86_64` to `aarch64` as appropriate.

## Run a packaged service

The DEB and RPM install `/usr/bin/gantry`, documentation and `gantry@.service`. Installation does not start a service. Put a validated hub configuration in `/etc/gantry/hub.yaml` and its environment variables in a root-only `/etc/gantry/hub.env`. For a controller use `controller.yaml` and `controller.env`. The unit uses a dynamic user, a private temporary directory and persistent state under `/var/lib/gantry-hub` or `/var/lib/gantry-controller`. Ensure any configured files are readable by that service account without making private keys world readable. For a managed controller, provision its writable state directory with the enrolled identity before startup.

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now gantry@hub
sudo systemctl status gantry@hub
```

Use your package manager for subsequent updates and restart the selected service. For a highly available fleet use independent controllers and the [Helm installation](operations.md).
