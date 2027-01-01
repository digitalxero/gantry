"""Check nFPM signatures against tested packages and create APT and DNF metadata."""
from email.utils import formatdate
import gzip
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
from xml.etree import ElementTree

import packages
from common import digest, output, require
from signing import GPG_PUBLIC, GPG_SECRET

CHANNEL = "gantry-linux/1"
APT = "apt/dists/stable"
INDEX = APT + "/main/binary-"
RPM = "rpm/repodata/repomd.xml"
# These names stay the same from release to release, so each release replaces
# them. The key goes first: a renewed key must be there before the indexes it signs.
PROMOTE = [GPG_PUBLIC]
PROMOTE += [INDEX + arch + "/" + name for arch in packages.ARCHES for name in ("Packages", "Packages.gz")]
PROMOTE += [APT + "/InRelease", RPM, RPM + ".asc"]


def check_deb(keys, path, tested, tmp):
    members = ["debian-binary", "control.tar.gz", "data.tar.gz"]
    require(output("ar", "t", path).splitlines() == members + ["_gpgorigin"], "unexpected DEB signature layout")
    require(path.read_bytes().startswith(tested.read_bytes()), "signing changed the tested DEB")
    signature = tmp / "origin.asc"
    signature.write_bytes(subprocess.check_output(["ar", "p", path, "_gpgorigin"]))
    payload = tmp / "deb-payload"
    with payload.open("wb") as file:
        subprocess.run(["ar", "p", path, *members], stdout=file, check=True)
    keys.verify(signature, payload)


def check_rpm(keys, path, tested, tmp):
    db = tmp / "rpmdb"
    subprocess.run(["rpm", "--dbpath", db, "--import", keys.public / GPG_PUBLIC], check=True)
    result = output("rpmkeys", "--dbpath", db, "--checksig", "--verbose", path)
    require("Signature, key ID" in result and keys.key[-8:].lower() + ": OK" in result,
            "missing RPM signature from the release key")
    # Work only on a disposable copy. This compares the complete header,
    # scripts and payload with the artifact that passed the install job.
    copy = tmp / "test.rpm"
    shutil.copyfile(path, copy)
    subprocess.run(["rpm", "--delsign", copy], check=True)
    require(digest(copy) == digest(tested), "signing changed the tested RPM")


def signed_packages(base, out, keys, version, existing):
    for arch in packages.ARCHES:
        files = packages.build(base, out, arch, signing=(keys.private / GPG_SECRET, keys.password))
        for name in files:
            path = out / name
            # Reuse existing timestamped signatures only after comparing all
            # non-signature bytes with the reproducible installation candidate.
            prior = existing(name)
            if prior is not None:
                path.write_bytes(prior)
            with tempfile.TemporaryDirectory() as tmp:
                check = check_deb if name.endswith(".deb") else check_rpm
                check(keys, path, base / "unsigned" / name, Path(tmp))


def apt_repository(path, signed, version, epoch, keys):
    root, release = path / "apt", path / APT
    metadata = ("Origin: DigitalXero\nLabel: Gantry\nSuite: stable\nCodename: stable\n"
                f"Date: {formatdate(epoch, usegmt=True)}\nArchitectures: amd64 arm64\nComponents: main\n"
                "Acquire-By-Hash: yes\nSHA256:\n")
    for arch in packages.ARCHES:
        index = path / (INDEX + arch)
        deb = signed / packages.coordinates(version, arch)[2]["deb"]
        pool = root / "pool/main" / arch
        pool.mkdir(parents=True)
        shutil.copyfile(deb, pool / deb.name)
        (index / "by-hash/SHA256").mkdir(parents=True)
        packages_file = index / "Packages"
        with packages_file.open("xb") as file:
            subprocess.run(["apt-ftparchive", "packages", pool.relative_to(root)], cwd=root, stdout=file, check=True)
        require(f"Filename: pool/main/{arch}/{deb.name}\n" in packages_file.read_text()
                and "SHA256: " + digest(deb) + "\n" in packages_file.read_text(), "incorrect APT metadata")
        compressed = index / "Packages.gz"
        compressed.write_bytes(gzip.compress(packages_file.read_bytes(), mtime=epoch))
        for item in (packages_file, compressed):
            checksum = digest(item)
            shutil.copyfile(item, index / "by-hash/SHA256" / checksum)
            metadata += f" {checksum} {item.stat().st_size} {item.relative_to(release)}\n"
    with tempfile.TemporaryDirectory() as tmp:
        manifest = Path(tmp) / "Release"
        manifest.write_text(metadata)
        keys.sign(manifest, inline=release / "InRelease")


def rpm_repository(path, signed, version, epoch, keys):
    root = path / "rpm"
    (root / "Packages").mkdir(parents=True)
    for arch in packages.ARCHES:
        rpm = signed / packages.coordinates(version, arch)[2]["rpm"]
        dest = root / "Packages" / rpm.name
        shutil.copyfile(rpm, dest)
        os.utime(dest, (epoch, epoch))
    subprocess.run(["createrepo_c", "--revision", str(epoch), "--set-timestamp-to-revision",
                    "--unique-md-filenames", "--no-database", root], check=True)
    index = path / RPM
    entries = ElementTree.parse(index).findall("{*}data")
    require({"primary", "other", "filelists"} <= {e.get("type") for e in entries}, "missing RPM metadata")
    for entry in entries:
        file = root / entry.find("{*}location").get("href")
        require(file.parent == index.parent and entry.find("{*}checksum").text == digest(file)
                and file.name.startswith(digest(file) + "-"), "incorrect RPM metadata")
    keys.sign(index)


def build(path, signed, version, keys):
    epoch = int(output("git", "show", "-s", "--format=%ct", "HEAD"))
    apt_repository(path, signed, version, epoch, keys)
    rpm_repository(path, signed, version, epoch, keys)
    shutil.copyfile(keys.public / GPG_PUBLIC, path / GPG_PUBLIC)


def publish(path, registry, request):
    files = {str(p.relative_to(path)): p for p in path.rglob("*") if p.is_file()}
    require(set(PROMOTE) <= files.keys(), "incomplete repository")
    for name in [*sorted(files.keys() - set(PROMOTE)), *PROMOTE]:
        url = registry + "/" + name
        data = files[name].read_bytes()
        prior = request("GET", url)
        if prior == data:
            continue
        require(prior is None or name in PROMOTE, "immutable repository file differs: " + name)
        request("PUT", url, data)
        require(request("GET", url) == data, "repository readback failed for " + name)
        print("Uploaded and verified " + name, flush=True)
