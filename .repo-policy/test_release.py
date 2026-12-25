"""Exercise the real release planner and fail-closed publication checks offline."""
import os
from pathlib import Path
import shutil
import tempfile
import unittest
from unittest.mock import patch

import packages
import publish
import release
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
