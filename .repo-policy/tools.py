#!/usr/bin/env python3
"""Install checksum-pinned Linux amd64 qualification tools into a private directory."""
import argparse
import hashlib
import os
from pathlib import Path
import platform
import shutil
import subprocess
import tarfile
import tempfile


RELEASES = {
    "helm": [
        ("helm/helm", "4.3.3", "helm-v4.3.3-linux-amd64.tar.gz",
         "6cdf79e68da335e67f615c89c9ff090ff4733dbfef5ee8fd5f93ffbdd7460656", ["helm"]),
    ],
    "packaging": [
        ("goreleaser/nfpm", "2.49.2", "nfpm_2.49.2_Linux_x86_64.tar.gz",
         "494554fc9105c0bcea5c5e8e6cb9b4ac155ff5b22f27501c9e9e8d8803ca1c15", ["nfpm"]),
    ],
    "security": [
        ("gitleaks/gitleaks", "8.30.1", "gitleaks_8.30.1_linux_x64.tar.gz",
         "551f6fc83ea457d62a0d98237cbad105af8d557003051f41f3e7ca7b3f2470eb", ["gitleaks"]),
    ],
    "distribution": [
        ("sigstore/cosign", "3.1.6", "cosign-linux-amd64",
         "318a99ade4156a0c4113aa983b46c0a0830fa7896a096c63121ee47b610a94c6", ["cosign"]),
        ("google/go-containerregistry", "0.22.1", "go-containerregistry_Linux_x86_64.tar.gz",
         "0ab7a1d6932a213aed964ce97666c3077fe691c8606413674a8b3e0b9ec4cda0", ["crane"]),
    ],
}


def install(destination, repo, version, name, digest, binaries):
    url = f"https://github.com/{repo}/releases/download/v{version}/{name}"
    if repo == "helm/helm":
        url = f"https://get.helm.sh/{name}"
    print(f"Verifying {name}", flush=True)
    with tempfile.TemporaryDirectory(dir=destination) as tmp:
        archive = Path(tmp) / "upstream"
        subprocess.run(["curl", "--fail", "--silent", "--show-error", "--location", "--proto", "=https",
                        "--retry", "3", "--connect-timeout", "30", "--max-time", "300",
                        "--output", archive, url], check=True)
        with archive.open("rb") as src:
            if hashlib.file_digest(src, "sha256").hexdigest() != digest:
                raise RuntimeError(f"{name} SHA-256 mismatch")
        if not name.endswith(".tar.gz"):
            binary, = binaries
            archive.chmod(0o755)
            archive.replace(destination / binary)
            return
        with tarfile.open(archive) as tar:
            for binary in binaries:
                member, = [m for m in tar.getmembers() if Path(m.name).name == binary and m.isfile()]
                path = Path(tmp) / binary
                with tar.extractfile(member) as src, path.open("xb") as dst:
                    shutil.copyfileobj(src, dst)
                path.chmod(0o755)
                path.replace(destination / binary)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("groups", choices=RELEASES.keys(), nargs="+")
    args = parser.parse_args()
    if platform.system() != "Linux" or platform.machine() != "x86_64":
        parser.error("the verified release toolchain targets Linux x86_64")
    output = Path(os.environ.get("GANTRY_TOOLS_DIR", "dist/release-tools")).resolve()
    output.mkdir(parents=True, exist_ok=True)
    for group in args.groups:
        for release in RELEASES[group]:
            install(output, *release)
    print(f"Installed into {output}")
