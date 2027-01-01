#!/usr/bin/env python3
"""Prepare, rehearse or publish signed Linux packages, repositories and the OCI image."""
import argparse
import json
import os
from pathlib import Path
import re
import shutil
import tempfile
from urllib.error import HTTPError
from urllib.request import Request, urlopen

from release import ROOT, next_version, run, versioned_tags
from common import digest, require
import packages
import images
import registry as containers
import repositories
import signing
import catalog

OUTPUT = ROOT / "dist/release"
NAME = "gantry"
PROJECT = "90742582"
STABLE = re.compile(r"v\d+\.\d+\.\d+")


def protected_branch():
    default = os.environ.get("CI_DEFAULT_BRANCH")
    return (os.environ.get("GITLAB_CI") == "true" and bool(default)
            and os.environ.get("CI_COMMIT_BRANCH") == default and not os.environ.get("CI_COMMIT_TAG")
            and os.environ.get("CI_COMMIT_REF_PROTECTED") == "true"
            and os.environ.get("CI_PIPELINE_SOURCE") in {"push", "web", "api"})


def changelog(folder, tags, tag):
    ledger = folder / "changelog.yml"
    with tempfile.TemporaryDirectory() as tmp:
        source = ROOT
        if (ROOT / ".git").is_file():
            # chglog's go-git cannot resolve HEAD in a linked worktree.
            source = Path(tmp) / "source"
            run("git", "clone", "--quiet", "--no-hardlinks", str(ROOT), str(source))
            run("git", "-C", str(source), "checkout", "--quiet", "--detach", run("git", "rev-parse", "HEAD"))
        common = [str(source), "--conventional-commits", "--exclude-merge-commits", "--output", str(ledger)]
        if tags:
            run("chglog", "init", *common, capture=False)
        else:
            ledger.write_text("[]\n")
        if tag not in tags:
            run("chglog", "add", *common, "--version", tag, "--input", str(ledger), capture=False)
    for template, name in (("repo", "CHANGELOG.md"), ("release", "RELEASE_NOTES.md")):
        run("chglog", "format", "--input", str(ledger), "--template", template,
            "--output", str(folder / name), capture=False)
        require((folder / name).read_text().strip(), f"empty {name}")


def prepare(folder):
    require(run("git", "rev-parse", "--is-shallow-repository") == "false", "fetch full Git history first")
    sha = run("git", "rev-parse", "HEAD")
    tags = versioned_tags()
    at_head = [tag for tag in run("git", "tag", "--points-at", sha).splitlines() if STABLE.fullmatch(tag)]
    require(len(at_head) <= 1, "multiple stable version tags on this commit")
    tag = at_head[0] if at_head else next_version()
    require(STABLE.fullmatch(tag), "expected a stable vX.Y.Z version from svu")
    publishable = tag != "v0.0.0" and (tag not in tags or bool(at_head))
    version = tag[1:]
    if os.environ.get("GITLAB_CI") == "true" and not protected_branch():
        version += f"-dev.{int(os.environ['CI_PIPELINE_IID'])}.g{sha[:12]}"
        publishable = False
    folder.mkdir(parents=True, exist_ok=True)
    changelog(folder, tags, tag)
    plan = dict(commit=sha, tag=tag, version=version, publishable=publishable)
    (folder / "plan.json").write_text(json.dumps(plan, indent=2) + "\n")
    (folder / "version").write_text(version + "\n")
    print(f"Prepared {version} for {sha}. No tag or package published.")
    return plan


def request(method, url, body=None):
    """Use the job credential only on the initial GitLab request, including on download redirects."""
    req = Request(url, method=method)
    req.add_unredirected_header("JOB-TOKEN", os.environ["CI_JOB_TOKEN"])
    if body is not None:
        req.add_header("Content-Type", "application/json" if method == "POST" else "application/octet-stream")
    try:
        with urlopen(req, data=body, timeout=180) as response:
            return response.read()
    except HTTPError as exc:
        if method == "GET" and exc.code == 404:
            return None
        raise RuntimeError(f"GitLab {method} failed with HTTP {exc.code}") from None


def upload(registry, files):
    # Avoid duplicate files on a retry. Verify already uploaded parts before
    # sending anything else, and read back every new file before publishing.
    missing = []
    for path in files:
        url = registry + "/" + path.name
        existing = request("GET", url)
        if existing is None:
            missing.append((url, path))
        else:
            require(existing == path.read_bytes(), "registry contains different bytes for " + path.name)
    for url, path in missing:
        content = path.read_bytes()
        request("PUT", url, content)
        require(request("GET", url) == content, "registry verification failed for " + path.name)
        print("Uploaded and verified " + path.name)


def unfinished(registry, base, tag):
    """Name a version that holds files from an interrupted release of another commit."""
    sums = request("GET", registry + "/SHA256SUMS")
    if sums is None:
        return
    published = dict(reversed(line.split()) for line in sums.decode().splitlines())
    for name, receipt in packages.receipts(base).items():
        require(published.get(name) == receipt["sha256"],
                f"{tag} holds files from an unfinished release of another commit. "
                "See 'Recover an unfinished version' in .repo-policy/RELEASING.md")


def signed_assets(base, work, keys, plan, existing):
    """Every distribution references the same five checked Go builds."""
    builds = packages.receipts(base)
    version = plan["version"]
    out, layout = work / "assets", work / "oci"
    out.mkdir()
    imagespec = images.build(base, layout, plan)
    (out / "image.json").write_bytes(images.encode(imagespec) + b"\n")
    catalog.package(out, version, imagespec["image"])
    repositories.signed_packages(base, out, keys, version, existing)
    for name, receipt in builds.items():
        shutil.copyfile(base / "bin" / name, out / name)
        require(digest(out / name) == receipt["sha256"], "staging changed " + name)
    for path in sorted(out.iterdir()):
        if path.suffix in ("", ".deb", ".rpm", ".exe", ".tgz"):
            (out / (path.name + ".sha256")).write_text(f"{digest(path)}  {path.name}\n")
    for name in (signing.COSIGN_PUBLIC, signing.GPG_PUBLIC):
        shutil.copyfile(keys.public / name, out / name)
    manifest = dict(version=version, commit=plan["commit"], image=imagespec["image"],
                    binaries={name: info["sha256"] for name, info in builds.items()})
    (out / "releases.json").write_bytes(catalog.envelope(images.encode(manifest), keys, existing))
    provenance = dict(**manifest, builds=builds, nfpm=packages.NFPM, base=images.BASE, openpgp=keys.key,
                      packages={p.name: digest(p) for p in out.iterdir() if p.suffix in (".deb", ".rpm")})
    (out / "provenance.json").write_text(json.dumps(provenance, sort_keys=True, indent=2) + "\n")
    sums = out / "SHA256SUMS"
    sums.write_text("".join(f"{digest(p)}  {p.name}\n" for p in sorted(out.iterdir()) if p != sums))
    signature = out / "SHA256SUMS.asc"
    prior = existing(signature.name)
    if prior is None:
        keys.sign(sums)
    else:
        signature.write_bytes(prior)
        keys.verify(signature, sums)
    repositories.build(work / "repo", out, version, keys)
    return imagespec["image"].split("@")[1]


def rehearse(base):
    plan = packages.plan_at(base)
    with signing.signing_keys(rehearsal=True) as keys, tempfile.TemporaryDirectory() as tmp:
        work = Path(tmp)
        image_digest = signed_assets(base, work, keys, plan, lambda _: None)
        with containers.local_registry() as repo, containers.registry(repo, image_digest, keys) as client:
            client.push(work / "oci", plan["tag"])
            require(client.resolve(plan["tag"]) == image_digest, "incorrect OCI rehearsal reference")
            client.verify()
        destination = base / "trial"
        if destination.exists():
            shutil.rmtree(destination)
        shutil.copytree(work / "repo", destination / "repo")
        (destination / "linux-amd64.sha256").write_text(digest(base / "bin/gantry-linux-amd64") + "\n")
        shutil.copyfile(work / "assets/image.json", destination / "image.json")
        shutil.copyfile(work / "assets/releases.json", destination / "releases.json")
        for arch in packages.ARCHES:
            for fmt, name in packages.coordinates(plan["version"], arch)[2].items():
                package = work / "assets" / name
                require(digest(package) == digest(next((work / "repo").rglob(name))), "repository content mismatch")
    print("Distribution rehearsal passed. No credentials or public registries used for publication.")


def validate_target(base):
    require(protected_branch(), "publication requires a protected GitLab default branch")
    require(os.environ["CI_PROJECT_ID"] == PROJECT and os.environ["CI_REGISTRY_IMAGE"] == images.REPOSITORY
            and os.environ["CI_API_V4_URL"] == "https://gitlab.com/api/v4"
            and os.environ["CI_PROJECT_URL"] == images.SOURCE, "unexpected Gantry release destination")
    require(not run("git", "status", "--porcelain"), "expected a clean checkout")
    plan = packages.plan_at(base)
    tag, sha = plan["tag"], plan["commit"]
    require(sha == os.environ["CI_COMMIT_SHA"] and STABLE.fullmatch(tag) and plan["version"] == tag[1:],
            "wrong commit or version")
    if not plan["publishable"]:
        print("No semantic release required.")
        return None
    branch = "refs/heads/" + os.environ["CI_DEFAULT_BRANCH"]
    ref = "refs/tags/" + tag
    refs = {k: sha for sha, k in (r.split() for r in run("git", "ls-remote", "origin", branch, ref, ref+"^{}").splitlines())}
    require(refs.get(branch) == sha, "a newer default branch commit superseded this pipeline")
    require(refs.get(ref + "^{}", refs.get(ref, sha)) == sha, "tag belongs to another commit")
    return plan


def publish(base):
    plan = validate_target(base)
    if not plan:
        return
    sha, tag = plan["commit"], plan["tag"]
    api = os.environ["CI_API_V4_URL"] + "/projects/" + PROJECT
    registry = f"{api}/packages/generic/{NAME}/{tag}"
    current = request("GET", api + "/releases/" + tag)
    if current:
        result = json.loads(current)
        require(result["commit"]["id"] == sha, "release already exists on another commit")
    notes = (base / "RELEASE_NOTES.md").read_text().strip()
    require(notes, "missing release notes")
    unfinished(registry, base, tag)
    with signing.signing_keys() as keys, tempfile.TemporaryDirectory() as tmp:
        work = Path(tmp)
        image_digest = signed_assets(base, work, keys, plan, lambda name: request("GET", registry + "/" + name))
        require((work / "assets/image.json").read_bytes() == (base / "trial/image.json").read_bytes(),
                "release image differs from the rehearsed image")
        with containers.registry(images.REPOSITORY, image_digest, keys) as client:
            client.login()
            require(client.resolve(tag) in (None, image_digest), "versioned image tag conflict")
            files = sorted((work / "assets").iterdir())
            upload(registry, files)
            client.push(work / "oci", tag)
            validate_target(base)
            repositories.publish(work / "repo", api + "/packages/generic/" + repositories.CHANNEL, request)
            client.tag("latest")
        links = [dict(name=p.name, url=registry + "/" + p.name, link_type="package",
                      direct_asset_path="/" + p.name) for p in files]
        if not current:
            notes += (f"\n\n## Install Gantry {tag}\n\n"
                      "The hub, management UI, controller and CLI share one binary. "
                      "Download it for Linux or macOS (amd64 and arm64) or Windows (amd64). "
                      "Both Linux architectures have signed DEB and RPM packages.\n\n"
                      f"Container for both Linux architectures: `{images.REPOSITORY}@{image_digest}`\n\n"
                      f"[Installation and signature checks]({images.SOURCE}/-/blob/{tag}/docs/packages.md) · "
                      f"[Upgrade guide]({images.SOURCE}/-/blob/{tag}/docs/updates.md) · "
                      f"[Readiness limits]({images.SOURCE}/-/blob/{tag}/docs/readiness.md)\n\n"
                      f"Built from `{sha}` in [GitLab CI]({os.environ['CI_PIPELINE_URL']}).\n")
            payload = dict(name=f"Gantry {tag}", tag_name=tag, tag_message="Release " + tag,
                           ref=sha, description=notes, assets=dict(links=links))
            result = json.loads(request("POST", api + "/releases", json.dumps(payload).encode()))
        require(result["tag_name"] == tag and result["commit"]["id"] == sha, "incorrect GitLab release commit")
        found = {(link["name"], link["url"]) for link in result["assets"]["links"]}
        require(all((link["name"], link["url"]) in found for link in links), "incomplete GitLab release")
        final = base / "published"
        final.mkdir(exist_ok=True)
        for name in ("SHA256SUMS", "SHA256SUMS.asc", "image.json", "releases.json", "provenance.json"):
            shutil.copyfile(work / "assets" / name, final / name)
        print(f"Verified {tag} at {sha}, {len(files)} assets and {image_digest}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=("prepare", "binary", "package", "rehearse", "publish"))
    parser.add_argument("--target", choices=packages.TARGETS)
    args = parser.parse_args()
    if args.command == "prepare":
        prepare(OUTPUT)
    elif args.command == "binary":
        for target in [args.target] if args.target else packages.TARGETS:
            packages.compile_binary(OUTPUT, target)
    elif args.command == "package":
        for arch in packages.ARCHES:
            packages.candidate(OUTPUT, arch)
    elif args.command == "rehearse":
        rehearse(OUTPUT)
    else:
        publish(OUTPUT)


if __name__ == "__main__":
    main()
