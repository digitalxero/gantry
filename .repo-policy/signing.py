"""Use isolated keyrings for distribution signing. No private files belong in the build tree."""
import base64
from contextlib import contextmanager
import os
from pathlib import Path
import secrets
import subprocess
import tempfile

from common import ROOT, require

PUBLIC = ROOT / "internal/gantry/keys"
GPG_PUBLIC = "gantry.asc"
COSIGN_PUBLIC = "cosign.pub"
GPG_SECRET = "release.gpg"
COSIGN_SECRET = "cosign.key"
VARIABLES = {
    "GANTRY_GPG_KEY_B64": GPG_SECRET,
    "GANTRY_GPG_PASSWORD": "gpg.pass",
    "GANTRY_COSIGN_KEY_B64": COSIGN_SECRET,
    "GANTRY_COSIGN_PASSWORD": "cosign.pass",
}


@contextmanager
def isolated_home():
    with tempfile.TemporaryDirectory() as tmp:
        home = Path(tmp)
        try:
            yield home
        finally:
            subprocess.run(["gpgconf", "--homedir", home, "--kill", "gpg-agent"], check=True)


def gpg(home, *args, password=None):
    command = ["gpg", "--batch", "--homedir", home, "--no-auto-key-retrieve"]
    if password is not None:
        command += ["--pinentry-mode", "loopback", "--passphrase-fd", "0"]
    return subprocess.check_output([*command, *args], input=password)


def fingerprint(home, public):
    listing = gpg(home, "--with-colons", "--show-keys", public).decode()
    key, = [line.split(":")[9] for line in listing.splitlines() if line.startswith("fpr:")]
    return key


def generate(private, public, passwords, uid, expiry):
    for directory in (private, public, passwords):
        directory.mkdir(mode=0o700, parents=True)
    for name in ("gpg.pass", "cosign.pass"):
        (passwords / name).write_bytes(secrets.token_hex(32).encode())
    password = (passwords / "gpg.pass").read_bytes()
    with isolated_home() as home:
        gpg(home, "--quick-generate-key", uid, "rsa3072", "sign", expiry, password=password)
        (public / GPG_PUBLIC).write_bytes(gpg(home, "--armor", "--export"))
        key = fingerprint(home, public / GPG_PUBLIC)
        (private / GPG_SECRET).write_bytes(gpg(home, "--export-secret-keys", key, password=password))
        (private / "revocation.rev").write_bytes((home / "openpgp-revocs.d" / (key + ".rev")).read_bytes())
    subprocess.run(["cosign", "generate-key-pair", "--output-key-prefix", private / "cosign"],
                   env={**os.environ, "COSIGN_PASSWORD": (passwords / "cosign.pass").read_text()}, check=True)
    (public / COSIGN_PUBLIC).write_bytes((private / COSIGN_PUBLIC).read_bytes())
    (private / COSIGN_PUBLIC).unlink()
    return key


class Keys:
    def __init__(self, home, public, private, passwords):
        self.home, self.public, self.private = home, public, private
        self.password = (passwords / "gpg.pass").read_bytes()
        self.cosign_password = (passwords / "cosign.pass").read_text()
        require(self.password and self.cosign_password, "missing release key passwords")
        self.key = fingerprint(home, public / GPG_PUBLIC)
        gpg(home, "--import", private / GPG_SECRET, password=self.password)
        require(gpg(home, "--armor", "--export") == (public / GPG_PUBLIC).read_bytes(),
                "OpenPGP release key differs from internal/gantry/keys")
        actual = subprocess.check_output(["cosign", "public-key", "--key", private / COSIGN_SECRET],
                                         env=self.cosign_env())
        require(actual.strip() == (public / COSIGN_PUBLIC).read_bytes().strip(),
                "Cosign release key differs from internal/gantry/keys")

    def cosign_env(self):
        return {**os.environ, "COSIGN_PASSWORD": self.cosign_password, "COSIGN_EXPERIMENTAL": "1"}

    def sign(self, path, *, inline=None):
        dest = inline or path.with_name(path.name + ".asc")
        gpg(self.home, "--armor", "--local-user", self.key, "--digest-algo", "SHA256", "--output", dest,
            "--clearsign" if inline else "--detach-sign", path, password=self.password)
        self.verify(dest, None if inline else path)
        return dest

    def verify(self, signature, payload=None):
        files = [signature] if payload is None else [signature, payload]
        # NOTATION_DATA may contain raw binary salt from nFPM.
        status = gpg(self.home, "--status-fd=1", "--verify", *files)
        valid = [line.split()[-1] for line in status.splitlines() if line.startswith(b"[GNUPG:] VALIDSIG ")]
        require(valid == [self.key.encode()] and not any(b"[GNUPG:] " + state in status for state in
                (b"EXPKEYSIG", b"REVKEYSIG", b"EXPSIG", b"BADSIG")), "unexpected or invalid OpenPGP signature")


@contextmanager
def signing_keys(*, rehearsal=False):
    # Pop the four job variables before starting any subprocess. Only the
    # signing tools receive their own passwords, never on the command line.
    values = {name: os.environ.pop(name, "") for name in VARIABLES}
    if rehearsal:
        require(not any(values.values()), "release secrets must not be present in a rehearsal")
    else:
        require(all(values.values()), "missing protected release variables")
    with isolated_home() as home:
        public, private, passwords = PUBLIC, home / "private", home / "passwords"
        if rehearsal:
            public = home / "public"
            generate(private, public, passwords, "Gantry temporary CI key", "1d")
        else:
            private.mkdir(mode=0o700)
            passwords.mkdir(mode=0o700)
            for key, file in VARIABLES.items():
                if key.endswith("_B64"):
                    (private / file).write_bytes(base64.b64decode(values[key], validate=True))
                else:
                    (passwords / file).write_text(values[key])
        yield Keys(home, public, private, passwords)
