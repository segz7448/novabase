#!/usr/bin/env python3
"""Run NOVABASE integration checks in an isolated, loopback-only test instance."""

import argparse
import http.client
import json
from pathlib import Path
import secrets
import socket
import subprocess
import tempfile
import time
from urllib.error import HTTPError
from urllib.request import Request, urlopen

HOST = "127.0.0.1"


def expect(condition, message):
    if not condition:
        raise RuntimeError(message)


class Instance:
    def __init__(self, port):
        self.port = port

    def request(self, method, path, data=None, token=None, status=200):
        headers = {"Content-Type": "application/json"}
        if token:
            headers["Authorization"] = token
        r = Request(
            f"http://{HOST}:{self.port}{path}",
            data=json.dumps(data).encode() if data is not None else None,
            headers=headers,
            method=method,
        )
        try:
            response = urlopen(r, timeout=6)
        except HTTPError as error:
            response = error
        with response:
            raw = response.read()
            expect(response.status == status, f"{method} {path}: expected {status}, got {response.status}")
            return json.loads(raw) if raw else None

    def auth(self, collection, email, password):
        return self.request("POST", f"/api/collections/{collection}/auth-with-password", {
            "identity": email, "password": password,
        })["token"]

    def attach(self, topic):
        conn = http.client.HTTPConnection(HOST, self.port, timeout=6)
        try:
            conn.request("GET", "/api/realtime")
            stream = conn.getresponse()
            expect(stream.status == 200, "SSE did not open")
            event, data = read_event(stream)
            expect(event == "PB_CONNECT", "SSE connection handshake missing")
            self.request("POST", "/api/realtime", {"clientId": data["clientId"], "subscriptions": [topic]}, status=204)
        except BaseException:
            conn.close()
            raise
        return conn, stream


def read_event(stream):
    fields = {}
    while True:
        raw = stream.readline()
        expect(raw, "SSE closed before expected notification")
        line = raw.decode().rstrip("\r\n")
        if not line:
            if fields:
                return fields["event"], json.loads(fields["data"])
            continue
        name, _, value = line.partition(":")
        fields[name] = value.lstrip()


def verify_rules(server, admin):
    accounts = []
    for label in ("owner", "peer"):
        email = f"{label}@example.test"
        password = secrets.token_hex(20)
        user = server.request("POST", "/api/collections/users/records", {
            "email": email, "password": password, "passwordConfirm": password,
        }, token=admin)
        accounts.append((user["id"], server.auth("users", email, password)))
    owner, owner_token = accounts[0]
    _, peer_token = accounts[1]
    own = '@request.auth.id != "" && owner = @request.auth.id'
    server.request("POST", "/api/collections", {
        "name": "local_notes", "type": "base",
        "fields": [
            {"name": "owner", "type": "text", "required": True},
            {"name": "text", "type": "text", "required": True},
        ],
        "listRule": own, "viewRule": own,
        "createRule": '@request.auth.id != "" && @request.body.owner = @request.auth.id',
        "updateRule": own + " && @request.body.owner:changed = false", "deleteRule": own,
    }, token=admin)
    path = "/api/collections/local_notes/records"
    note = server.request("POST", path, {"owner": owner, "text": "Local fixture"}, token=owner_token)
    record = path + "/" + note["id"]
    expect(server.request("GET", path, token=owner_token)["totalItems"] == 1, "owner cannot list note")
    expect(server.request("GET", path, token=peer_token)["totalItems"] == 0, "peer could list someone else's note")
    expect(server.request("GET", path)["totalItems"] == 0, "guest could list a private note")
    server.request("GET", record, token=owner_token)
    server.request("GET", record, status=404)
    server.request("PATCH", record, {"text": "should not save"}, token=peer_token, status=404)
    server.request("POST", path, {"owner": owner, "text": "should not save"}, token=peer_token, status=400)
    server.request("PATCH", record, {"text": "Updated by owner"}, token=owner_token)
    print("PASS rules: owner can create/read/update; peer and guest cannot access the private record")


def verify_reconnect(server, admin):
    topic = "broadcast/local_fixture"
    server.request("POST", "/api/collections/_nb_channels/records", {"name": "local_fixture", "history": 4}, token=admin)
    path = "/api/novabase/broadcast/local_fixture"

    def publish(payload):
        return server.request("POST", path, {"event": "fixture", "payload": payload})["id"]

    conn, stream = server.attach(topic)
    try:
        first = publish("true")
        event, message = read_event(stream)
        expect(event == topic and message["id"] == first and message["payload"] == "true", "live event did not match publish")
    finally:
        stream.close()
        conn.close()
    second, third = publish(2), publish(3)
    conn, stream = server.attach(topic)
    try:
        fourth = publish(4)
        _, live = read_event(stream)
        page = server.request("GET", f"{path}/history?after={first}&limit=1")
        expect([x["id"] for x in page["messages"]] == [second] and page["hasMore"], "first recovery page lost a message")
        page = server.request("GET", f"{path}/history?after={page['nextCursor']}")
        expect([x["id"] for x in page["messages"]] == [third, fourth] and not page["hasMore"], "second recovery page was incomplete")
        expect(live["id"] == fourth, "live and replay messages cannot be deduplicated")
        publish(5)
        gap = server.request("GET", f"{path}/history?after={first}", status=409)
        expect(gap["data"]["code"] == "history_gap", "unavailable cursor did not report a gap")
    finally:
        stream.close()
        conn.close()
    print("PASS realtime: real SSE disconnect and reconnect, ordered replay, duplicate ID and explicit history gap")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binary", type=Path, help="path to the NOVABASE binary built from ./examples/base")
    args = parser.parse_args()
    binary = args.binary.resolve(strict=True)
    email, password = "test-admin@example.test", secrets.token_hex(20)
    with tempfile.TemporaryDirectory(prefix="novabase-smoke-") as temp:
        root = Path(temp)
        data = root / "data"
        hooks, migrations, functions = (root / name for name in ("hooks", "migrations", "functions"))
        for directory in (hooks, migrations, functions):
            directory.mkdir()
        options = ["--dir", str(data), "--hooksDir", str(hooks), "--migrationsDir", str(migrations), "--functionsDir", str(functions), "--hooksWatch=false"]
        setup = subprocess.run([str(binary), "superuser", "upsert", email, password, *options], cwd=root, capture_output=True)
        expect(setup.returncode == 0, "failed to initialize the temporary test instance")
        with socket.socket() as sock:
            sock.bind((HOST, 0))
            port = sock.getsockname()[1]
        log = root / "server.log"
        with log.open("wb") as sink:
            process = subprocess.Popen([str(binary), "serve", *options, "--http", f"{HOST}:{port}"], cwd=root, stdout=sink, stderr=subprocess.STDOUT)
            try:
                server = Instance(port)
                for _ in range(60):
                    expect(process.poll() is None, "temporary server exited before becoming healthy")
                    try:
                        server.request("GET", "/api/health")
                        break
                    except OSError:
                        time.sleep(0.1)
                else:
                    raise RuntimeError("temporary server did not become healthy")
                admin = server.auth("_superusers", email, password)
                verify_rules(server, admin)
                verify_reconnect(server, admin)
            finally:
                if process.poll() is None:
                    process.terminate()
                    try:
                        process.wait(timeout=5)
                    except subprocess.TimeoutExpired:
                        process.kill()
                        process.wait()
    print("PASS isolated instance stopped and temporary data removed")


if __name__ == "__main__":
    main()
