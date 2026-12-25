"""Combine verified binaries with a pinned Git and CA bundle, without a Docker daemon."""
from datetime import datetime, timezone
import gzip
import hashlib
import io
import json
from pathlib import Path
import shutil
import subprocess
import tarfile
import tempfile

from common import digest, output, require
from packages import ARCHES, binary

OCI = "application/vnd.oci.image."
SOURCE = "https://gitlab.com/digitalxero/gantry"
REPOSITORY = "registry.gitlab.com/digitalxero/gantry"
BASE = "docker.io/alpine/git@sha256:9715cfe170c5ace9f686bf65e325bca30296b8ad7ba20a910e4db2df17a224d5"
MANIFESTS = {
    "amd64": "722ae3d0512ccb8e44e3385f97e1e5714300cc08948250181e9213711d4dd17e",
    "arm64": "6b8b3380f13ce29078ae664a99e772f69542324d236299457c7619f4491cf23c",
}


def encode(data):
    return json.dumps(data, separators=(",", ":"), sort_keys=True).encode()


def blob(layout, descriptor):
    algorithm, checksum = descriptor["digest"].split(":")
    require(algorithm == "sha256" and len(checksum) == 64 and all(c in "0123456789abcdef" for c in checksum),
            "invalid OCI descriptor")
    path = layout / "blobs/sha256" / checksum
    require(path.stat().st_size == descriptor["size"] and digest(path) == checksum, "unexpected OCI blob")
    return path


def store(layout, data, kind):
    checksum = hashlib.sha256(data).hexdigest()
    (layout / "blobs/sha256" / checksum).write_bytes(data)
    return dict(digest="sha256:" + checksum, size=len(data), mediaType=OCI + kind)


def append_binary(layout, config, binary_path, epoch):
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w", format=tarfile.USTAR_FORMAT) as layer:
        info = tarfile.TarInfo("usr/local/bin/gantry")
        info.mode, info.mtime, info.size = 0o555, epoch, binary_path.stat().st_size
        with binary_path.open("rb") as src:
            layer.addfile(info, src)
    raw = buf.getvalue()
    config["rootfs"]["diff_ids"].append("sha256:" + hashlib.sha256(raw).hexdigest())
    compressed = gzip.compress(raw, compresslevel=6, mtime=epoch)
    return store(layout, compressed, "layer.v1.tar+gzip")


def platform(base, layout, arch, plan, epoch):
    with tempfile.TemporaryDirectory() as tmp:
        upstream = Path(tmp) / "base"
        subprocess.run(["crane", "pull", "--format", "oci", "--platform", "linux/" + arch, BASE, upstream], check=True)
        desc, = json.loads((upstream / "index.json").read_bytes())["manifests"]
        require(desc["digest"] == "sha256:" + MANIFESTS[arch], "unrecognized Git base image")
        manifest = json.loads(blob(upstream, desc).read_bytes())
        cfg = json.loads(blob(upstream, manifest["config"]).read_bytes())
        require(cfg["architecture"] == arch and cfg["os"] == "linux", "wrong Git base platform")
        for layer in manifest["layers"]:
            path = blob(upstream, layer)
            shutil.copyfile(path, layout / "blobs/sha256" / path.name)
    created = datetime.fromtimestamp(epoch, tz=timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    cfg["created"] = created
    cfg["config"] = dict(User="65532:65532", WorkingDir="/", Entrypoint=["/usr/local/bin/gantry"],
                         Env=["HOME=/tmp", "PATH=/usr/local/bin:/usr/bin:/bin"],
                         Labels={"org.opencontainers.image.source": SOURCE,
                                 "org.opencontainers.image.revision": plan["commit"],
                                 "org.opencontainers.image.version": plan["version"],
                                 "org.opencontainers.image.licenses": "MIT",
                                 "org.opencontainers.image.base.digest": desc["digest"]})
    cfg.setdefault("history", []).append(dict(created=created, created_by="COPY gantry /usr/local/bin/gantry"))
    manifest["layers"].append(append_binary(layout, cfg, base / "bin" / binary("linux-" + arch), epoch))
    manifest["config"] = store(layout, encode(cfg), "config.v1+json")
    descriptor = store(layout, encode(manifest), "manifest.v1+json")
    descriptor["platform"] = dict(architecture=arch, os="linux")
    return descriptor


def build(base, layout, plan):
    epoch = int(output("git", "show", "-s", "--format=%ct", "HEAD"))
    (layout / "blobs/sha256").mkdir(parents=True)
    (layout / "oci-layout").write_bytes(encode(dict(imageLayoutVersion="1.0.0")))
    manifests = [platform(base, layout, arch, plan, epoch) for arch in ARCHES]
    index = layout / "index.json"
    index.write_bytes(encode(dict(schemaVersion=2, mediaType=OCI+"index.v1+json", manifests=manifests)))
    return dict(image=REPOSITORY + "@sha256:" + digest(index), version=plan["version"],
                commit=plan["commit"], base=BASE, manifests=manifests)
