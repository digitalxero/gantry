"""Sign and verify the exact OCI manifest before attaching any public-facing tags."""
from contextlib import contextmanager
import os
from pathlib import Path
import re
import subprocess
import tempfile
import time

from common import require
from signing import COSIGN_PUBLIC, COSIGN_SECRET


@contextmanager
def local_registry():
    # crane logs every request to stderr after announcing its port. An unread
    # pipe can fill up and stall the second image push. Read the announcement
    # without moving the writer's file offset.
    with tempfile.TemporaryFile() as log:
        process = subprocess.Popen(["crane", "registry", "serve", "--address", "127.0.0.1:0"], stderr=log)
        try:
            deadline = time.monotonic() + 15
            while process.poll() is None and time.monotonic() < deadline:
                match = re.search(rb"serving on port (\d+)\n", os.pread(log.fileno(), 4096, 0))
                if match:
                    yield f"127.0.0.1:{int(match[1])}/gantry"
                    return
                time.sleep(0.02)
            raise ValueError("could not start the temporary registry")
        finally:
            process.terminate()
            try:
                process.wait(timeout=10)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait()


class Registry:
    def __init__(self, repo, digest, keys, work):
        self.repo, self.digest, self.keys = repo, digest, keys
        self.ref = repo + "@" + digest
        self.env = {**os.environ, "DOCKER_CONFIG": str(work)}
        # Keep the signature bundle in the registry without
        # submitting names or digests to a public transparency log or TSA.
        self.config = work / "signing-config.json"
        self.config.write_bytes(subprocess.check_output(["cosign", "signing-config", "create"], env=self.env))

    def login(self):
        host = os.environ["CI_REGISTRY"]
        require(self.repo.startswith(host + "/"), "wrong container registry")
        subprocess.run(["crane", "auth", "login", host, "-u", os.environ["CI_REGISTRY_USER"], "--password-stdin"],
                       input=os.environ["CI_REGISTRY_PASSWORD"].encode(), env=self.env, check=True)

    def resolve(self, tag):
        result = subprocess.run(["crane", "digest", self.repo + ":" + tag], capture_output=True, text=True,
                                env=self.env)
        if result.returncode and any(e in result.stderr for e in ("NAME_UNKNOWN:", "MANIFEST_UNKNOWN:")):
            return None
        result.check_returncode()
        return result.stdout.strip()

    def verify(self):
        subprocess.run(["cosign", "verify", "--key", self.keys.public / COSIGN_PUBLIC,
                        "--insecure-ignore-tlog=true", self.ref], check=True, env=self.env, stdout=subprocess.DEVNULL)

    def push(self, layout, tag):
        current = self.resolve(tag)
        require(current in (None, self.digest), "refusing to replace another release image")
        if current is None:
            subprocess.run(["crane", "push", "--index", layout, self.ref], check=True, env=self.env)
        subprocess.run(["crane", "validate", "--remote", self.ref], check=True, env=self.env)
        if current is None:
            subprocess.run(["cosign", "sign", "--yes", "--signing-config", self.config,
                            "--registry-referrers-mode", "oci-1-1", "--key", self.keys.private / COSIGN_SECRET,
                            self.ref], env={**self.keys.cosign_env(), "DOCKER_CONFIG": self.env["DOCKER_CONFIG"]},
                           check=True)
        self.verify()
        if current is None:
            self.tag(tag)

    def tag(self, name):
        subprocess.run(["crane", "tag", self.ref, name], check=True, env=self.env)
        require(self.resolve(name) == self.digest, "registry did not retain the signed digest for " + name)


@contextmanager
def registry(repo, digest, keys):
    with tempfile.TemporaryDirectory() as work:
        yield Registry(repo, digest, keys, Path(work))
