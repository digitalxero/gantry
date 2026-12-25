#!/usr/bin/env bash
# Run inside a disposable Debian or Rocky Linux container.
set -euo pipefail
format=$1
base="$PWD/dist/release"
channel="${GANTRY_REPOSITORY:-file://$base/trial/repo}"
key="${GANTRY_PUBLIC_KEY:-$base/trial/repo/gantry.asc}"
case "$format" in
  deb)
    export DEBIAN_FRONTEND=noninteractive
    install -Dm644 "$key" /etc/apt/keyrings/gantry.asc
    if [[ $channel == https:* ]]; then
      apt-get -qq update
      apt-get -qq -y --no-install-recommends install ca-certificates
    fi
    echo "deb [signed-by=/etc/apt/keyrings/gantry.asc] $channel/apt stable main" >/etc/apt/sources.list.d/gantry.list
    apt-get -o APT::Update::Error-Mode=any -o Acquire::Retries=3 update -qq
    # Debian slim deliberately strips /usr/share/doc. Include this one
    # directory so the installation test can verify the bundled manuals.
    apt-get install -o 'Dpkg::Options::=--path-include=/usr/share/doc/gantry*' --no-install-recommends -y -qq gantry
    dpkg-query -W gantry
    ;;
  rpm)
    install -Dm644 "$key" /etc/pki/rpm-gpg/gantry.asc
    cat >/etc/yum.repos.d/gantry.repo <<EOF
[gantry]
name=Gantry
baseurl=$channel/rpm
gpgkey=file:///etc/pki/rpm-gpg/gantry.asc
gpgcheck=1
repo_gpgcheck=1
enabled=1
EOF
    dnf -y --setopt=install_weak_deps=False install gantry
    rpm -q gantry
    ;;
  *) exit 2 ;;
esac
test -s /usr/lib/systemd/system/gantry@.service
test -s /usr/share/doc/gantry/updates.md
test "$(gantry version)" = "$(cat "$base/version")"
test "$(sha256sum /usr/bin/gantry | cut -d' ' -f1)" = "$(cat "$base/trial/linux-amd64.sha256")"
gantry check -config examples/local/hub.yaml
gantry check -config examples/local/controller.yaml
echo "Installed and verified $format package $(gantry version)"
