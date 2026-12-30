#!/usr/bin/env python3
"""End to end check of live totals, auto-numbers and conditional batches.

    python3 live_totals_smoke.py /path/to/novabase

Starts the binary on a fresh data directory, restarts it once, and fails on the
first mismatch.
"""
import json, os, queue, socket, subprocess, sys, tempfile, threading, time, urllib.request

binary = sys.argv[1]
data = tempfile.mkdtemp()
env = dict(os.environ, NOVABASE_AGGREGATES="orders.amount")
sock = socket.socket(); sock.bind(("127.0.0.1", 0)); port = sock.getsockname()[1]; sock.close()
base = f"http://127.0.0.1:{port}"
token = ""


def call(method, path, body=None):
    req = urllib.request.Request(base + path, data=None if body is None else json.dumps(body).encode(), method=method)
    req.add_header("Content-Type", "application/json")
    if token:
        req.add_header("Authorization", token)
    with urllib.request.urlopen(req, timeout=10) as res:
        raw = res.read()
        return json.loads(raw) if raw else None


def start():
    p = subprocess.Popen([binary, "serve", "--dir", data, "--http", f"127.0.0.1:{port}", "--automigrate=false"],
                         env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    for _ in range(200):
        try:
            call("GET", "/api/health")
            return p
        except OSError:
            time.sleep(0.05)
    raise SystemExit("server did not start")


def check(label, got, want):
    if got != want:
        raise SystemExit(f"FAIL {label}: got {got!r}, want {want!r}")
    print("ok", label)


subprocess.run([binary, "superuser", "upsert", "smoke@example.test", "smoke-password-123", "--dir", data],
               env=env, check=True, stdout=subprocess.DEVNULL)
server = start()
try:
    def login():
        return call("POST", "/api/collections/_superusers/auth-with-password",
                    {"identity": "smoke@example.test", "password": "smoke-password-123"})["token"]
    token = login()
    call("PATCH", "/api/settings", {"batch": {"enabled": True, "maxRequests": 10}})
    call("POST", "/api/collections", {"name": "orders", "type": "base", "fields": [
        {"name": "number", "type": "number", "autoNumber": True, "min": 1000},
        {"name": "amount", "type": "number", "min": 0},
        {"name": "status", "type": "text"}]})

    events = queue.Queue()
    stream = urllib.request.urlopen(base + "/api/realtime", timeout=60)

    def read():
        name = ""
        try:
            for line in stream:
                line = line.decode().rstrip("\n")
                if line.startswith("event:"):
                    name = line[6:].strip()
                elif line.startswith("data:"):
                    events.put((name, json.loads(line[5:])))
        except Exception:
            pass

    threading.Thread(target=read, daemon=True).start()
    client = events.get(timeout=5)[1]["clientId"]
    topic = "novabase-totals/orders?metrics=amount"
    call("POST", "/api/realtime", {"clientId": client, "subscriptions": [topic]})

    def total(label, count, amount):
        last = None
        deadline = time.time() + 5
        while time.time() < deadline:
            try:
                name, value = events.get(timeout=1)
            except queue.Empty:
                continue
            last = (value["count"], value["fields"]["amount"]["sum"])
            if last == (count, amount):
                return print("ok", label)
        raise SystemExit(f"FAIL {label}: last total {last}")

    total("initial total", 0, 0)
    first = call("POST", "/api/collections/orders/records", {"amount": 10, "number": 5, "status": "open"})
    check("first number comes from min, client value ignored", first["number"], 1000)
    total("push after create", 1, 10)

    url = "/api/collections/orders/records"
    out = call("POST", "/api/batch", {"requests": [
        {"method": "POST", "url": url, "body": {"amount": -1}, "onError": "continue"},
        {"method": "POST", "url": url, "body": {"amount": 500}, "when": {"ok": [0]}},
        {"method": "POST", "url": url, "body": {"amount": 5}, "when": {"failed": [0]}}]})
    check("conditional statuses", [r["status"] for r in out], [400, 424, 200])
    check("failed step used no number", out[2]["body"]["number"], 1001)
    total("push after batch", 2, 15)

    server.terminate(); server.wait(10)
    server = start()
    token = login()
    check("number continues after restart", call("POST", url, {"amount": 1})["number"], 1002)
finally:
    server.kill()
