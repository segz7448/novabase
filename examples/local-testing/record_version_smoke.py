#!/usr/bin/env python3
"""Run a real server and check that If-Match stops lost updates, including when
responses come from the cache and writers race each other."""
import concurrent.futures
import json
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request

binary = sys.argv[1]
with socket.socket() as s:
    s.bind(("127.0.0.1", 0))
    port = s.getsockname()[1]
base = f"http://127.0.0.1:{port}"


def call(method, path, body=None, token=None, headers=None):
    req = urllib.request.Request(base + path, method=method,
                                 data=None if body is None else json.dumps(body).encode())
    req.add_header("Content-Type", "application/json")
    if token:
        req.add_header("Authorization", token)
    for k, v in (headers or {}).items():
        req.add_header(k, v)
    try:
        with urllib.request.urlopen(req, timeout=20) as r:
            raw = r.read()
            return r.status, r.headers, json.loads(raw) if raw else None
    except urllib.error.HTTPError as e:
        return e.code, e.headers, json.loads(e.read() or b"null")


with tempfile.TemporaryDirectory() as temp:
    data = temp + "/pb_data"  # keeps generated migrations inside the temp dir
    subprocess.run([binary, f"--dir={data}", "superuser", "upsert", "v@example.com", "version-smoke-pass"],
                   check=True, capture_output=True)
    server = subprocess.Popen([binary, f"--dir={data}", "serve", "--http", f"127.0.0.1:{port}"],
                              stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    try:
        for _ in range(100):
            try:
                if call("GET", "/api/health")[0] == 200:
                    break
            except OSError:
                time.sleep(0.1)
        status, _, auth = call("POST", "/api/collections/_superusers/auth-with-password",
                               {"identity": "v@example.com", "password": "version-smoke-pass"})
        assert status == 200, status
        token = auth["token"]
        status, _, body = call("POST", "/api/collections", {
            "name": "counters", "type": "base", "fields": [{"name": "n", "type": "number"}],
            "viewRule": "", "updateRule": "",
        }, token)
        assert status == 200, body
        status, _, record = call("POST", "/api/collections/counters/records", {"n": 0}, token)
        assert status == 200, record
        path = "/api/collections/counters/records/" + record["id"]

        assert call("GET", path)[1]["ETag"] is None
        versioned = path + "?etag=1"
        first = call("GET", versioned)[1]["ETag"]
        cached = call("GET", versioned)
        assert first and cached[1]["ETag"] == first, (first, cached[1]["ETag"])
        assert cached[1]["X-NovaBase-Cache"] == "hit", cached[1]["X-NovaBase-Cache"]

        cors = call("GET", versioned, headers={"Origin": "https://app.example.com"})[1]
        assert "etag" in (cors["Access-Control-Expose-Headers"] or "").lower()

        conflicts = []

        def worker(_):
            done = 0
            while done < 10:
                _, head, row = call("GET", versioned)
                status = call("PATCH", path, {"n": row["n"] + 1}, headers={"If-Match": head["ETag"]})[0]
                if status == 200:
                    done += 1
                else:
                    assert status == 412, status
                    conflicts.append(1)

        with concurrent.futures.ThreadPoolExecutor(8) as pool:
            list(pool.map(worker, range(8)))
        final = call("GET", path)[2]["n"]
        assert final == 80, final
        assert call("PATCH", path, {"n": 0}, headers={"If-Match": first})[0] == 412
        print(f"record versions passed: 80 guarded increments, {len(conflicts)} conflicts retried, none lost")
    finally:
        server.terminate()
        server.wait(10)
