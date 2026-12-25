"""Sign the release catalog and stamp the chart with an immutable image."""
import base64
import gzip
import io
import json
from pathlib import Path
import re
import subprocess
import tarfile
import tempfile

from common import ROOT, output, require
from images import encode
from signing import COSIGN_PUBLIC, COSIGN_SECRET

CHART = ROOT / "deploy/gantry"


def envelope(payload, keys, existing):
    """Verify prior bytes on retry. Generate a detached ECDSA signature without publishing the payload."""
    with tempfile.TemporaryDirectory() as tmp:
        folder = Path(tmp)
        manifest = folder / "release"
        manifest.write_bytes(payload)
        prior = existing("releases.json")
        if prior is None:
            config, bundle = folder / "signing.json", folder / "bundle.json"
            config.write_bytes(subprocess.check_output(["cosign", "signing-config", "create"]))
            subprocess.run(["cosign", "sign-blob", "--yes", "--signing-config", config, "--bundle", bundle,
                            "--key", keys.private / COSIGN_SECRET, manifest], env=keys.cosign_env(), check=True)
            signature = json.loads(bundle.read_bytes())["messageSignature"]["signature"]
            prior = encode(dict(manifest=base64.b64encode(payload).decode(), signature=signature)) + b"\n"
        record = json.loads(prior)
        require(set(record) == {"manifest", "signature"} and
                base64.b64decode(record["manifest"], validate=True) == payload, "unexpected release catalog")
        signature = folder / "signature"
        signature.write_bytes(base64.b64decode(record["signature"], validate=True))
        subprocess.run(["openssl", "dgst", "-sha256", "-verify", keys.public / COSIGN_PUBLIC,
                        "-signature", signature, manifest], check=True)
        return prior


def replace(data, old, new):
    require(data.count(old) == 1, f"expected one chart field {old!r}")
    return data.replace(old, new)


def package(out, version, image):
    """Pin the chart's image and appVersion to this release, with deterministic archives."""
    values = replace((CHART / "values.yaml").read_text(), 'image: ""', f'image: "{image}"')
    chart = replace((CHART / "Chart.yaml").read_text(), 'version: 0.1.0', f'version: {version}')
    chart = replace(chart, 'appVersion: 0.1.0-dev', f'appVersion: "{version}"')
    overrides = {"Chart.yaml": chart.encode(), "values.yaml": values.encode()}
    epoch = int(output("git", "show", "-s", "--format=%ct", "HEAD"))
    package = out / f"gantry-{version}.tgz"
    with package.open("wb") as stream, gzip.GzipFile(filename="", fileobj=stream, mode="wb", mtime=epoch) as compressed:
        with tarfile.open(fileobj=compressed, mode="w", format=tarfile.USTAR_FORMAT) as tar:
            for path in sorted(CHART.rglob("*")):
                require(not path.is_symlink(), "symlink in the Helm chart")
                if path.is_dir():
                    continue
                relative = path.relative_to(CHART).as_posix()
                require(relative in overrides or re.fullmatch(r"(?:templates|crds)/[_a-z-]+\.(?:yaml|tpl)", relative),
                        "unreviewed chart file " + relative)
                raw = overrides.get(relative, path.read_bytes())
                entry = tarfile.TarInfo("gantry/" + relative)
                entry.size, entry.mode, entry.mtime = len(raw), 0o644, epoch
                tar.addfile(entry, io.BytesIO(raw))
    for mode, expected in (("controller", "gitlab: true"), ("hub", "mode: kubernetes")):
        example = (ROOT / f"deploy/examples/{mode}.yaml").read_text().split("\ncandidates:")[0]
        path = out / f"{mode}-values.yaml"
        path.write_text(re.sub(r"(?m)^image: .*\n", "", example).rstrip() + "\n")
        args = [package, "-n", "gantry-system", "-f", path]
        subprocess.run(["helm", "lint", "--strict", *args], check=True)
        rendered = output("helm", "template", "gantry", *args)
        require(all(v in rendered for v in (image, expected, "gantry-upgrade")), "invalid published chart")
    return package
