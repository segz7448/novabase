#!/usr/bin/env python3
"""Run a real server with before-images, restart it without the variable, and
check the feed keeps reporting what writes replaced."""
import json
import os
import socket
import subprocess
import sys
import tempfile
import time
import urllib.request
from pathlib import Path

binary = str(Path(sys.argv[1]).resolve(strict=True))
with socket.socket() as s:
    s.bind(("127.0.0.1", 0))
    port = s.getsockname()[1]
base = f"http://127.0.0.1:{port}"


def call(method, path, body=None, token=None):
    req = urllib.request.Request(base + path, method=method,
                                 data=None if body is None else json.dumps(body).encode())
    req.add_header("Content-Type", "application/json")
    if token:
        req.add_header("Authorization", token)
    with urllib.request.urlopen(req, timeout=20) as r:
        raw = r.read()
        return json.loads(raw) if raw else None


with tempfile.TemporaryDirectory() as temp:
    opts = [f"--dir={temp}/pb_data"]
    env = {k: v for k, v in os.environ.items() if not k.startswith("NOVABASE_CDC")}
    subprocess.run([binary, "superuser", "upsert", "c@example.com", "before-smoke-pass", *opts],
                   cwd=temp, env=env, check=True, capture_output=True)

    def start(extra):
        server = subprocess.Popen([binary, "serve", *opts, "--http", f"127.0.0.1:{port}"], cwd=temp,
                                  env={**env, **extra}, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        for _ in range(100):
            try:
                call("GET", "/api/health")
                return server
            except OSError:
                time.sleep(0.1)
        server.kill()
        raise RuntimeError("server not ready")

    def login():
        return call("POST", "/api/collections/_superusers/auth-with-password",
                    {"identity": "c@example.com", "password": "before-smoke-pass"})["token"]

    server = start({"NOVABASE_CDC": "*", "NOVABASE_CDC_BEFORE": "1"})
    try:
        token = login()
        call("POST", "/api/collections", {"name": "orders", "type": "base",
                                          "fields": [{"name": "item", "type": "text"}]}, token)
        rec = call("POST", "/api/collections/orders/records", {"item": "invoice"}, token)
        path = "/api/collections/orders/records/" + rec["id"]
        call("PATCH", path, {"item": "paid"}, token)
        server.terminate()
        server.wait(10)
        server = start({})  # the saved choice must survive
        token = login()
        call("DELETE", path, token=token)
        items = call("GET", "/api/novabase/changes?after=0&limit=100", token=token)["items"]
        assert [i["op"] for i in items] == ["insert", "update", "delete"], items
        assert "before" not in items[0], items[0]
        assert items[1]["before"] == {"item": "invoice"} and items[1]["data"] == {"item": "paid"}, items[1]
        assert items[2]["before"]["item"] == "paid" and items[2]["before"]["id"] == rec["id"], items[2]
        print("cdc before-images passed: update and delete report replaced values, across a restart")
    finally:
        server.terminate()
        server.wait(10)
