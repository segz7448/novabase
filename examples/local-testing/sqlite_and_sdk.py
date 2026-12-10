#!/usr/bin/env python3
"""Verify the SQLite replica CLI and Python SDK against an isolated live server."""
import asyncio
import importlib.util
from pathlib import Path
import secrets
import socket
import sqlite3
import subprocess
import sys
import tempfile
import time

from novabase import AsyncNovaBase, NovaBase

source = Path(__file__).with_name("smoke.py")
spec = importlib.util.spec_from_file_location("smoke", source)
smoke = importlib.util.module_from_spec(spec)
spec.loader.exec_module(smoke)
expect = smoke.expect


def main(binary):
    with tempfile.TemporaryDirectory(prefix="novabase-sqlite-sdk-") as work:
        root = Path(work)
        db_dir = root / "main"
        email, password = "local@example.test", secrets.token_hex(16)
        run = lambda *args: subprocess.run([binary, *args], cwd=root, capture_output=True, text=True)
        expect(run("superuser", "upsert", email, password, "--dir", str(db_dir)).returncode == 0, "admin setup failed")
        with socket.socket() as sock:
            sock.bind((smoke.HOST, 0))
            port = sock.getsockname()[1]
        with (root / "runtime.log").open("wb") as log:
            proc = subprocess.Popen([binary, "serve", "--dir", str(db_dir), "--http", f"{smoke.HOST}:{port}"], cwd=root, stdout=log, stderr=subprocess.STDOUT)
            try:
                instance = smoke.Instance(port)
                for _ in range(60):
                    expect(proc.poll() is None, "server exited early")
                    try:
                        instance.request("GET", "/api/health")
                        break
                    except OSError:
                        time.sleep(.1)
                else:
                    raise RuntimeError("server never became healthy")
                admin = instance.auth("_superusers", email, password)
                (owner, token), _ = smoke.verify_rules(instance, admin)
                snap = root / "read-only.sqlite"
                duplicate = root / "does-not-exist"
                result = run("replica", "snapshot", str(snap), "--dir", str(db_dir))
                expect(result.returncode == 0, "replica snapshot failed: " + result.stderr)
                expect(run("replica", "verify", str(snap), "--dir", str(duplicate)).returncode == 0 and not duplicate.exists(), "replica verify incorrectly bootstrapped another instance")
                expect(run("replica", "snapshot", str(snap), "--dir", str(db_dir)).returncode != 0, "snapshot overwrote existing file")
                item = instance.request("GET", "/api/collections/local_notes/records", token=token)["items"][0]["id"]
                instance.request("PATCH", "/api/collections/local_notes/records/"+item, {"text": "live after snapshot"}, token=token)
                with sqlite3.connect(snap.as_uri()+"?mode=ro", uri=True) as db:
                    expect(db.execute("SELECT text FROM local_notes WHERE owner=?", (owner,)).fetchone()[0] != "live after snapshot", "replica followed live data")
                    try:
                        db.execute("DELETE FROM local_notes")
                    except sqlite3.OperationalError:
                        pass
                    else:
                        raise RuntimeError("read-only SQLite connection allowed a write")
                print("PASS SQLite replica: consistent online copy, read-only open, no overwrite, no primary bootstrap")
                instance.request("POST", "/api/collections/_nb_presence_rooms/records", {"name": "sdk", "access_rule": '@request.auth.id != ""'}, token=admin)
                instance.request("PUT", "/api/novabase/flags/sdk", {"defaultEnabled": True, "rolloutEnabled": True, "rolloutPercent": 0, "expectedVersion": 0}, token=admin)
                base = f"http://{smoke.HOST}:{port}"
                with NovaBase(base, token=token) as client:
                    expect(client.evaluate_flag("sdk").enabled, "sync flag evaluation")
                    expect(client.presence("sdk").online == 0, "sync presence roster")
                    client.create_vector_bucket("sdk", dimensions=2)
                    client.put_bucket_vector("sdk", "fixture", [1, 0])
                    expect(client.search_vector_bucket("sdk", [1, 0])[0].key == "fixture", "sync vector bucket search")

                async def check():
                    async with AsyncNovaBase(base, token=token) as client:
                        expect((await client.evaluate_flag("sdk")).version == 1, "async flag version")
                        expect((await client.vector_buckets())[0].name == "sdk", "async vector bucket list")
                        expect((await client.presence("sdk")).users == [], "async presence roster")
                        expect((await client.search_vector_bucket("sdk", [1, 0]))[0].key == "fixture", "async vector bucket search")
                asyncio.run(check())
                print("PASS Python SDK: sync and async presence, flag evaluation, typed vector storage and search")
            finally:
                proc.terminate()
                proc.wait(timeout=10)


if __name__ == "__main__":
    main(str(Path(sys.argv[1]).resolve(strict=True)))
