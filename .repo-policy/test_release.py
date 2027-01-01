"""Exercise the real release planner and fail-closed publication checks offline."""
import os
from pathlib import Path
import shutil
import tempfile
import unittest
from unittest.mock import patch

import check
import packages
import publish
import release
import repositories
import signing


class Versions(unittest.TestCase):
    def test_real_history(self):
        with tempfile.TemporaryDirectory() as tmp, patch.dict(os.environ, {"GITLAB_CI": "false"}):
            root = Path(tmp)
            out = root / ".dev"
            for name in (".svu.yml", ".chglog.yml"):
                shutil.copyfile(release.ROOT / name, root / name)
            (root / ".gitignore").write_text(".dev/\n")
            with patch.object(release, "ROOT", root), patch.object(publish, "ROOT", root):
                def git(*args):
                    return release.run("git", "-c", "user.name=Release Test", "-c", "user.email=test@example.org",
                                       "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false", *args)
                git("init", "-q", "-b", "main")
                git("add", ".")
                git("commit", "-qm", "feat: ship Gantry")
                plan = publish.prepare(out)
                self.assertEqual(plan["tag"], "v0.1.0")
                self.assertTrue(plan["publishable"])
                self.assertIn("ship Gantry", (out / "RELEASE_NOTES.md").read_text())
                self.assertEqual(git("tag"), "")
                with patch.dict(os.environ, {"GITLAB_CI": "true", "CI_PIPELINE_SOURCE": "merge_request_event",
                                             "CI_PIPELINE_IID": "19"}):
                    mr = publish.prepare(out)
                    self.assertEqual(mr["version"], "0.1.0-dev.19.g" + plan["commit"][:12])
                    self.assertFalse(mr["publishable"])
                git("tag", "-a", "v0.1.0", "-m", "Initial release")
                self.assertEqual(publish.prepare(out), plan)
                git("commit", "--allow-empty", "-qm", "docs: clarify upgrades")
                self.assertFalse(publish.prepare(out)["publishable"])
                git("commit", "--allow-empty", "-qm", "fix: recover a rollout")
                self.assertEqual(publish.prepare(out)["tag"], "v0.1.1")
                self.assertIn("recover a rollout", (out / "RELEASE_NOTES.md").read_text())
                self.assertNotIn("ship Gantry", (out / "RELEASE_NOTES.md").read_text())
                self.assertIn("ship Gantry", (out / "CHANGELOG.md").read_text())
                git("commit", "--allow-empty", "-qm", "feat: verify upgrades")
                self.assertEqual(publish.prepare(out)["tag"], "v0.2.0")
                git("tag", "-a", "v0.2.0", "-m", "Second release")
                git("commit", "--allow-empty", "-qm", "feat!: change the management interface")
                major = publish.prepare(out)
                self.assertEqual(major["tag"], "v1.0.0")
                self.assertTrue(major["publishable"])
                self.assertIn("change the management interface", (out / "RELEASE_NOTES.md").read_text())
                self.assertEqual(git("status", "--porcelain"), "")

    def test_names(self):
        self.assertEqual(packages.binary("windows-amd64"), "gantry-windows-amd64.exe")
        self.assertEqual(packages.coordinates("0.1.0", "arm64")[2], {
            "deb": "gantry_0.1.0-1_arm64.deb", "rpm": "gantry-0.1.0-1.aarch64.rpm"})
        self.assertEqual(packages.coordinates("0.1.0-dev.2.gabcdefabcdef", "amd64")[1], "0.dev.2.gabcdefabcdef")
        for bad in ("v0.1.0", "0.1.0-rc.0", "0.1.0/../0.2.0"):
            with self.assertRaises(ValueError):
                packages.coordinates(bad, "amd64")


class Publishing(unittest.TestCase):
    def test_forks_unprotected_refs_and_merge_requests_cannot_release(self):
        base = {"GITLAB_CI": "true", "CI_COMMIT_BRANCH": "main", "CI_DEFAULT_BRANCH": "main",
                "CI_COMMIT_REF_PROTECTED": "true", "CI_PIPELINE_SOURCE": "push", "CI_PROJECT_ID": "fork"}
        with patch.dict(os.environ, base, clear=True):
            self.assertTrue(publish.protected_branch())
            with self.assertRaisesRegex(ValueError, "destination"):
                publish.validate_target(Path("."))
            for change in ({"CI_COMMIT_TAG": "v0.1.0"}, {"CI_COMMIT_BRANCH": "change"},
                           {"CI_COMMIT_REF_PROTECTED": "false"}, {"CI_PIPELINE_SOURCE": "merge_request_event"}):
                with patch.dict(os.environ, change):
                    self.assertFalse(publish.protected_branch())
                    with self.assertRaisesRegex(ValueError, "protected"):
                        publish.validate_target(Path("."))

    def test_non_release_jobs_cannot_consume_signing_keys(self):
        with patch.dict(os.environ, {"GANTRY_COSIGN_PASSWORD": "fixture"}, clear=True):
            with self.assertRaisesRegex(ValueError, "rehearsal"), signing.signing_keys(rehearsal=True):
                self.fail("unexpected production keys")
        with patch.dict(os.environ, {}, clear=True):
            with self.assertRaisesRegex(ValueError, "protected"), signing.signing_keys():
                self.fail("expected missing key failure")

    def test_upload_reads_back_retries_and_refuses_conflicts(self):
        stored = {}
        writes = []

        def registry(method, url, data=None):
            if method == "PUT":
                writes.append(url)
                stored[url] = data
            return stored.get(url)

        with tempfile.TemporaryDirectory() as tmp, patch.object(publish, "request", registry):
            base = Path(tmp)
            files = [base / "gantry-linux-amd64", base / "gantry-linux-arm64"]
            for path in files:
                path.write_bytes(path.name.encode())
            publish.upload("registry", files)
            self.assertEqual(len(writes), 2)
            publish.upload("registry", files)
            self.assertEqual(len(writes), 2)
            stored.pop(writes[0])
            stored[writes[1]] = b"another release"
            with self.assertRaisesRegex(ValueError, "different bytes"):
                publish.upload("registry", files)
            self.assertEqual(len(writes), 2)

    def test_upload_stops_when_the_registry_stores_other_bytes(self):
        writes = []

        def registry(method, url, data=None):
            if method == "PUT":
                writes.append(url)
            return b"damaged in transit" if writes else None

        with tempfile.TemporaryDirectory() as tmp, patch.object(publish, "request", registry):
            files = [Path(tmp) / "gantry-linux-amd64", Path(tmp) / "gantry-linux-arm64"]
            for path in files:
                path.write_bytes(path.name.encode())
            with self.assertRaisesRegex(ValueError, "verification failed for gantry-linux-amd64"):
                publish.upload("registry", files)
            self.assertEqual(len(writes), 1)

    def test_a_version_left_unfinished_by_another_commit_is_named(self):
        builds = {"gantry-linux-amd64": {"sha256": "a" * 64}, "gantry-linux-arm64": {"sha256": "b" * 64}}
        same = "".join(f"{b['sha256']}  {name}\n" for name, b in builds.items()) + "c" * 64 + "  image.json\n"
        cases = ((None, None), (same.encode(), None), (same.replace("a" * 64, "d" * 64).encode(), "unfinished"),
                 (b"", "unfinished"))
        for sums, problem in cases:
            with patch.object(publish, "request", lambda method, url: sums), \
                    patch.object(packages, "receipts", lambda base: builds):
                if problem is None:
                    publish.unfinished("registry", Path("."), "v0.1.1")
                    continue
                with self.assertRaisesRegex(ValueError, "v0.1.1 holds files from an unfinished release"):
                    publish.unfinished("registry", Path("."), "v0.1.1")

    def test_repository_keeps_packages_and_replaces_the_key_and_indexes(self):
        stored = {}
        writes = []

        def registry(method, url, data=None):
            if method == "PUT":
                writes.append(url.removeprefix("channel/"))
                stored[url] = data
            return stored.get(url)

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            package = "apt/pool/main/amd64/gantry_0.1.0-1_amd64.deb"
            for name in (*repositories.PROMOTE, package):
                (root / name).parent.mkdir(parents=True, exist_ok=True)
                (root / name).write_text("first " + name)
            repositories.publish(root, "channel", registry)
            self.assertEqual(writes, [package, *repositories.PROMOTE])
            self.assertEqual(writes[1], signing.GPG_PUBLIC)
            # A renewed key and new indexes replace the earlier ones.
            del writes[:]
            for name in repositories.PROMOTE:
                (root / name).write_text("second " + name)
            repositories.publish(root, "channel", registry)
            self.assertEqual(writes, repositories.PROMOTE)
            self.assertEqual(stored["channel/" + signing.GPG_PUBLIC], b"second " + signing.GPG_PUBLIC.encode())
            # A published package never changes.
            (root / package).write_text("rebuilt")
            with self.assertRaisesRegex(ValueError, "immutable repository file differs: " + package):
                repositories.publish(root, "channel", registry)
            self.assertEqual(stored["channel/" + package], b"first " + package.encode())


class Policy(unittest.TestCase):
    def test_a_draft_marker_is_not_part_of_the_title(self):
        for title in ("Draft: fix(hub): drain requests", "[Draft] fix(hub): drain requests",
                      "(draft) fix(hub): drain requests", "fix(hub): drain requests"):
            self.assertEqual(check.merge_title(title), "fix(hub): drain requests")
        self.assertIsNone(check.merge_title(None))
        # Only a leading marker is removed, and what remains is still checked.
        self.assertEqual(check.merge_title("fix(hub): Draft: drain"), "fix(hub): Draft: drain")
        for title in ("Draft: drain requests", "Draft:", "Draft: Draft: fix: drain"):
            self.assertFalse(check.valid_subject(check.merge_title(title)), title)
