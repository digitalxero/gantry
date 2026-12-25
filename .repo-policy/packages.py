"""Build the five native executables and reproducible Linux packages."""
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile

from common import ROOT, digest, output, require
from tools import RELEASES

ARCHES = {"amd64": "x86_64", "arm64": "aarch64"}
TARGETS = ("linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64", "windows-amd64")
NFPM = RELEASES["packaging"][0][1]
VERSION = re.compile(r"(\d+\.\d+\.\d+)(?:-(dev\.\d+\.g[0-9a-f]{12}))?")


def coordinates(version, arch):
    match = VERSION.fullmatch(version)
    require(match and arch in ARCHES, "expected a release or pipeline preview")
    base, preview = match.groups()
    revision = "0." + preview if preview else "1"
    native = f"{base}-{revision}"
    names = {"deb": f"gantry_{native}_{arch}.deb", "rpm": f"gantry-{native}.{ARCHES[arch]}.rpm"}
    return base, revision, names


def binary(target):
    require(target in TARGETS, "unsupported release platform")
    return "gantry-" + target + (".exe" if target.startswith("windows-") else "")


def plan_at(base):
    plan = json.loads((base / "plan.json").read_bytes())
    require(plan["commit"] == output("git", "rev-parse", "HEAD") and VERSION.fullmatch(plan["version"]),
            "release plan is not for this checkout")
    return plan


def compile_binary(base, target):
    plan = plan_at(base)
    directory = base / "bin"
    directory.mkdir(exist_ok=True)
    name = binary(target)
    goos, arch = target.split("-")
    env = dict(os.environ, GOOS=goos, GOARCH=arch, CGO_ENABLED="0", GOWORK="off")
    for asset in ("console.js", "console.css", "licenses.txt"):
        require((ROOT / "internal/gantry/web" / asset).stat().st_size > 0, "build the Beacon console first")
    path = directory / name
    version = plan["version"]
    subprocess.run(["go", "build", "-trimpath", "-buildvcs=false", "-mod=readonly",
                    "-ldflags", f"-s -w -X gantry/internal/gantry.version={version}",
                    "-o", path, "./cmd/gantry"], env=env, check=True)
    metadata = output("go", "version", "-m", path)
    require(all(entry in metadata for entry in ("gantry/cmd/gantry", "CGO_ENABLED=0",
                                                "GOOS=" + goos, "GOARCH=" + arch)), "unexpected Go build")
    if target == "linux-amd64":
        require(output(path, "version") == version, "wrong embedded version")
        for config in ("examples/local/hub.yaml", "examples/local/controller.yaml"):
            subprocess.run([path, "check", "-config", config], check=True)
    receipt = dict(target=target, version=version, commit=plan["commit"], go=output("go", "version"),
                   sha256=digest(path), console=digest(ROOT / "internal/gantry/web/console.js"))
    (directory / (name + ".json")).write_text(json.dumps(receipt, sort_keys=True) + "\n")
    print(f"Built {name} {version} {receipt['sha256']}", flush=True)


def receipts(base):
    plan = plan_at(base)
    builds = {}
    for target in TARGETS:
        name = binary(target)
        receipt = json.loads((base / "bin" / (name + ".json")).read_bytes())
        require(receipt["target"] == target and receipt["version"] == plan["version"] and
                receipt["commit"] == plan["commit"] and digest(base / "bin" / name) == receipt["sha256"],
                f"unverified release executable {name}")
        builds[name] = receipt
    for key in ("go", "console"):
        require(len({b[key] for b in builds.values()}) == 1, f"mixed {key} inputs")
    return builds


def build(base, dest, arch, signing=None):
    version = plan_at(base)["version"]
    number, revision, files = coordinates(version, arch)
    epoch = output("git", "show", "-s", "--format=%ct", "HEAD")
    tool = subprocess.run(["nfpm", "--version"], text=True, capture_output=True, check=True)
    require(re.search(r"(?m)^GitVersion:\s+v?" + re.escape(NFPM) + r"$", tool.stdout + tool.stderr),
            f"install nFPM {NFPM} with task release:tools")
    dest.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory() as tmp:
        work = Path(tmp)
        doc = work / "doc"
        doc.mkdir()
        shutil.copyfile(base / "bin" / binary("linux-" + arch), work / "gantry")
        shutil.copyfile(ROOT / "deploy/gantry@.service", work / "gantry@.service")
        for name in ("LICENSE", "README.md", "docs/operations.md", "docs/controller-pki.md", "docs/updates.md"):
            shutil.copyfile(ROOT / name, doc / Path(name).name)
        for path in work.rglob("*"):
            path.chmod(0o755 if path.is_dir() else 0o644)
            os.utime(path, (int(epoch), int(epoch)))
        env = dict(os.environ, GANTRY_VERSION=number, GANTRY_REVISION=revision, GANTRY_ARCH=arch,
                   SOURCE_DATE_EPOCH=epoch, GANTRY_NFPM_KEY="")
        if signing:
            key, password = signing
            env.update(GANTRY_NFPM_KEY=str(key.resolve()), NFPM_PASSPHRASE=password.decode())
            for fmt in ("DEB", "RPM"):
                env.pop(f"NFPM_{fmt}_PASSPHRASE", None)
        for fmt, name in files.items():
            subprocess.run(["nfpm", "package", "--config", ROOT / "nfpm.yaml", "--packager", fmt,
                            "--target", (dest / name).resolve()], cwd=work, env=env, check=True)
    return {name: digest(dest / name) for name in files.values()}


def candidate(base, arch):
    first = build(base, base / "unsigned", arch)
    with tempfile.TemporaryDirectory() as tmp:
        second = build(base, Path(tmp), arch)
        require(first == second, "nFPM produced different unsigned package bytes")
    print(f"Reproducible {arch} packages: {first}")
