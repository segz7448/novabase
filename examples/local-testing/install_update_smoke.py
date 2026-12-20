"""Disposable Linux installer, update and local first-admin regression checks."""

import hashlib
import os
from pathlib import Path
import pty
import select
import shutil
import socket
import sqlite3
import stat
import subprocess
import sys
import tempfile
import termios
import time
import urllib.error
import urllib.request
import zipfile


ROOT = Path(__file__).resolve().parents[2]
INSTALLER = ROOT / "deploy/install.sh"
TAG = "novabase-v99.0.0"  # synthetic version, no network requested
EMAIL = "fixture-admin@example.test"
PASSWORD = "fixture-only-77-password"  # generated fixture, never used outside this test


def run(args, **kwargs):
    return subprocess.run(args, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                          text=True, timeout=30, **kwargs)


def executable(path, content):
    path.write_text(content)
    path.chmod(0o700)


def check_installer(tmp, binary):
    tools = tmp / "tools"
    tools.mkdir()
    zip_path = tmp / "fixture.zip"
    with zipfile.ZipFile(zip_path, "w", compression=zipfile.ZIP_DEFLATED) as archive:
        archive.write(binary, "novabase")
    sha = hashlib.sha256(zip_path.read_bytes()).hexdigest()
    prefix = tmp / "new install"
    curl_log = tmp / "curl.log"
    arch = {"x86_64": "amd64", "aarch64": "arm64", "armv7l": "armv7",
            "s390x": "s390x", "ppc64le": "ppc64le"}[os.uname().machine]
    env = {
        **os.environ, "PATH": f"{tools}:{os.defpath}", "NOVABASE_PREFIX": str(prefix),
        "FIXTURE_ARCHIVE": str(zip_path), "FIXTURE_CURL_LOG": str(curl_log),
        "FIXTURE_URL": "https://github.com/segz7448/novabase/releases/download/"
                       f"{TAG}/novabase_99.0.0_linux_{arch}.zip",
        "FIXTURE_UID": "1000",
    }
    executable(tools / "id", '#!/bin/sh\n[ "$1" = -u ] || exit 97\nprintf "%s\\n" "$FIXTURE_UID"\n')
    executable(tools / "curl", '''#!/bin/sh
set -eu
[ "$1" = -q ]
printf '%s\\n' "$@" >> "$FIXTURE_CURL_LOG"
while [ "$1" != --output ]; do shift; done
[ "$3" = "$FIXTURE_URL" ]
cp -- "$FIXTURE_ARCHIVE" "$2"
''')

    def install(args, settings=None):
        return run(["sh", INSTALLER, *args], env=env | (settings or {}))

    failures = [
        ([], {}, "usage"),
        (["novabase", sha], {}, "exact NovaBase release tag"),
        ([f"{TAG}\nextra", sha], {}, "Invalid release tag"),
        ([TAG, "deadbeef"], {}, "trusted 64-digit SHA-256"),
        (["novabase-v0.1.3", sha], {}, "includes the security fixes"),
        ([TAG, sha], {"FIXTURE_UID": "0"}, "Do not run under root"),
    ]
    for args, settings, expected in failures:
        res = install(args, settings)
        assert res.returncode != 0 and expected in res.stdout, res.stdout
        assert not prefix.exists() and not curl_log.exists()
    print("PASS: missing/unpinned/invalid/legacy release inputs and root refused before download")

    res = install([TAG, "0" * 64])
    assert res.returncode != 0 and "SHA-256 did not match" in res.stdout, res.stdout
    assert not prefix.exists(), "checksum mismatch must not create an install directory"
    transport_args = curl_log.read_text().splitlines()
    assert transport_args[:1] == ["-q"] and transport_args[-1] == env["FIXTURE_URL"]
    assert all(transport_args[transport_args.index(option) + 1] == "=https"
               for option in ("--proto", "--proto-redir"))
    print("PASS: mismatched archive refused without writes; HTTPS-only pinned release request")

    wrong_member = tmp / "missing-executable.zip"
    with zipfile.ZipFile(wrong_member, "w") as archive:
        archive.writestr("NOTICE", "synthetic release fixture without a binary")
    wrong_member_sha = hashlib.sha256(wrong_member.read_bytes()).hexdigest()
    res = install([TAG, wrong_member_sha], {"FIXTURE_ARCHIVE": str(wrong_member)})
    assert res.returncode != 0 and "Expected exactly one novabase executable" in res.stdout
    assert not prefix.exists()
    print("PASS: an archive with a correct digest but no executable is refused")

    res = install([TAG, sha.upper()])
    assert res.returncode == 0, res.stdout
    assert "Nothing was started" in res.stdout and "serve --http=127.0.0.1:8090" in res.stdout
    assert "0.0.0.0" not in res.stdout and "pbinstall" not in res.stdout
    assert hashlib.sha256((prefix / "novabase").read_bytes()).digest() == hashlib.sha256(binary.read_bytes()).digest()
    for path in (prefix, prefix / "data", prefix / "novabase"):
        assert stat.S_IMODE(path.stat().st_mode) == 0o700 and path.stat().st_uid == os.getuid(), path
    before = curl_log.stat().st_size
    res = install([TAG, sha])
    assert res.returncode != 0 and "already exists" in res.stdout and curl_log.stat().st_size == before
    print("PASS: matching archive installs privately without starting; existing install left intact")
    return prefix / "novabase"


def check_runtime(tmp, binary):
    env = {key: val for key, val in os.environ.items() if not key.startswith(("NOVABASE_", "NB_"))}
    wd = tmp / "run"
    wd.mkdir()
    clean_data = tmp / "update-must-not-bootstrap"
    before = hashlib.sha256(binary.read_bytes()).digest()
    for backup in (True, False):
        res = run([binary, f"--dir={clean_data}", "update", f"--backup={str(backup).lower()}"],
                  cwd=wd, env=env)
        assert res.returncode != 0 and "automatic updates are disabled" in res.stdout, res.stdout
        assert not clean_data.exists() and hashlib.sha256(binary.read_bytes()).digest() == before
    print("PASS: shipped updater refuses both legacy flag modes; no bootstrap or binary changes")

    with socket.socket() as allocate:
        allocate.bind(("127.0.0.1", 0))
        port = allocate.getsockname()[1]
    url = f"http://127.0.0.1:{port}"
    data = tmp / "runtime-data"
    log = tmp / "startup.log"
    arguments = [binary, f"--dir={data}"]
    with log.open("w") as sink:
        proc = subprocess.Popen([*arguments, "serve", f"--http=127.0.0.1:{port}"],
                                cwd=wd, env=env, stdout=sink, stderr=subprocess.STDOUT)
        try:
            for _ in range(200):
                assert proc.poll() is None, log.read_text()
                try:
                    with urllib.request.urlopen(url + "/api/health", timeout=0.5) as response:
                        if response.status == 200 and "Create the first administrator locally" in log.read_text():
                            break
                except urllib.error.URLError:
                    pass
                time.sleep(0.05)
            else:
                raise AssertionError(log.read_text())
            listeners = [row.split() for row in Path(f"/proc/{proc.pid}/net/tcp").read_text().splitlines()[1:]]
            matched = [row[1] for row in listeners if row[3] == "0A" and row[1].split(":")[1] == f"{port:04X}"]
            assert matched == [f"0100007F:{port:04X}"], matched
            assert "pbinstall" not in log.read_text() and PASSWORD not in log.read_text()
            with sqlite3.connect(data / "data.db") as db:
                assert db.execute('SELECT count(*) FROM "_superusers"').fetchone() == (0,)
        finally:
            proc.terminate()
            proc.wait(timeout=10)
    print("PASS: first boot listens on IPv4 loopback, logs no setup link, and creates no privileged account")

    res = run([*arguments, "superuser", "create", "--password-stdin", EMAIL],
              input=PASSWORD + "\n", cwd=wd, env=env)
    assert res.returncode == 0 and PASSWORD not in res.stdout, res.stdout.replace(PASSWORD, "[redacted]")
    with sqlite3.connect(data / "data.db") as db:
        assert db.execute('SELECT email FROM "_superusers"').fetchall() == [(EMAIL,)]
    print("PASS: local CLI bootstrap creates only the named administrator without echoing password")


    terminal_admin = "fixture-terminal@example.test"
    check_interactive_password([*arguments, "superuser", "create", terminal_admin], wd, env)
    with sqlite3.connect(data / "data.db") as db:
        assert db.execute('SELECT email FROM "_superusers" ORDER BY email').fetchall() == [(EMAIL,), (terminal_admin,)]
    print("PASS: live terminal prompt disables echo twice, restores it, and creates the named admin")


def check_interactive_password(arguments, wd, env):
    master, slave = pty.openpty()
    try:
        with subprocess.Popen(arguments, stdin=slave, stdout=slave, stderr=slave, cwd=wd, env=env) as proc:
            observed = bytearray()

            def collect():
                if select.select([master], [], [], 0.04)[0]:
                    observed.extend(os.read(master, 4096))

            try:
                for prompt in (b"Password: ", b"Confirm password: "):
                    deadline = time.monotonic() + 5
                    while time.monotonic() < deadline and proc.poll() is None:
                        collect()
                        if prompt in observed and not termios.tcgetattr(slave)[3] & termios.ECHO:
                            os.write(master, PASSWORD.encode() + b"\n")
                            break
                    else:
                        raise AssertionError("secure password prompt not reached")
                assert proc.wait(timeout=10) == 0
                while select.select([master], [], [], 0)[0]:
                    collect()
                assert PASSWORD.encode() not in observed, "terminal echoed the password"
                assert termios.tcgetattr(slave)[3] & termios.ECHO, "terminal echo was not restored"
            finally:
                if proc.poll() is None:
                    proc.kill()
    finally:
        os.close(slave)
        os.close(master)


def main():
    binary = Path(sys.argv[1]).resolve()
    assert binary.is_file(), "pass the path to a locally built NovaBase executable"
    assert shutil.which("unzip") and shutil.which("sha256sum")
    with tempfile.TemporaryDirectory(prefix="novabase-install-smoke-") as dirname:
        tmp = Path(dirname)
        installed = check_installer(tmp, binary)
        check_runtime(tmp, installed)


if __name__ == "__main__":
    main()
