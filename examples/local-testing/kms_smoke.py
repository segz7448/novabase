#!/usr/bin/env python3
"""Backups and files protected by an external key manager, and its outages.

The manager here is a local stand-in with the shape of Vault's transit API."""
import base64
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import secrets
import socket
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request


class Manager(BaseHTTPRequestHandler):
    keys, down, calls = {}, False, 0

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        cls = type(self)
        cls.calls += 1
        status, answer = 200, {}
        if cls.down or self.headers.get('X-Vault-Token') != 'smoke-token':
            status = 503 if cls.down else 403
        elif self.path == '/v1/transit/encrypt/app':
            token = 'vault:v1:' + secrets.token_urlsafe(24)
            cls.keys[token] = (body['plaintext'], body['associated_data'])
            answer = {'data': {'ciphertext': token}}
        elif self.path == '/v1/transit/decrypt/app' and cls.keys.get(body['ciphertext'], (0, 0))[1] == body['associated_data']:
            answer = {'data': {'plaintext': cls.keys[body['ciphertext']][0]}}
        else:
            status = 400
        out = json.dumps(answer).encode()
        self.send_response(status)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(out)))
        self.end_headers()
        self.wfile.write(out)

    def log_message(self, *args):
        pass


def main():
    binary = Path(sys.argv[1]).resolve(strict=True)
    manager = ThreadingHTTPServer(('127.0.0.1', 0), Manager)
    threading.Thread(target=manager.serve_forever, daemon=True).start()
    with tempfile.TemporaryDirectory(prefix='nb-kms-') as tmp:
        root = Path(tmp)
        data = root/'data'
        with socket.socket() as s:
            s.bind(('127.0.0.1', 0))
            host = f'127.0.0.1:{s.getsockname()[1]}'
        clean = {k: v for k, v in os.environ.items() if not k.startswith(('NOVABASE_', 'VAULT_'))}
        email, password = 'kms@example.test', secrets.token_hex(24)
        log = root/'server.log'
        server = None

        def cli(*args, env=None, ok=True):
            done = subprocess.run([binary, *args, '--dir', data], env=env or clean, cwd=root,
                                  capture_output=True, text=True, timeout=40)
            assert (done.returncode == 0) == ok, (args, done.stdout, done.stderr)
            return done.stdout + done.stderr

        cli('superuser', 'upsert', email, password)
        cli('encryption', 'keygen', str(root/'local.key'))
        local = dict(clean, NOVABASE_FILE_ENCRYPTION='aes-256-gcm', NOVABASE_FILE_KEY_FILE=str(root/'local.key'))
        external = dict(clean, VAULT_ADDR=f'http://127.0.0.1:{manager.server_port}', VAULT_TOKEN='smoke-token',
                        NOVABASE_FILE_ENCRYPTION='aes-256-gcm', NOVABASE_FILE_KMS_KEY='vault://transit/app',
                        NOVABASE_FILE_KEY_FILE=str(root/'local.key'),
                        NOVABASE_BACKUP_ENCRYPTION='xchacha20-poly1305', NOVABASE_BACKUP_KMS_KEY='vault://transit/app')

        def stop():
            nonlocal server
            if server:
                server.kill()
                server.wait(timeout=10)
                server = None

        def request(path, token='', body=None, method=None, content='application/json'):
            req = urllib.request.Request('http://' + host + path, data=body, method=method,
                                         headers={'Content-Type': content, 'Authorization': token})
            with urllib.request.urlopen(req, timeout=30) as res:
                return res.read()

        def call(path, token='', body=None, method=None):
            out = request(path, token, None if body is None else json.dumps(body).encode(), method)
            return json.loads(out) if out else None

        def start(environment):
            nonlocal server
            stop()
            with log.open('ab') as out:
                server = subprocess.Popen([binary, 'serve', '--dir', data, '--http', host, '--hooksWatch=false'],
                                          env=environment, cwd=root, stdout=out, stderr=out)
            for _ in range(150):
                try:
                    return call('/api/collections/_superusers/auth-with-password',
                                body={'identity': email, 'password': password})['token']
                except OSError:
                    assert server.poll() is None, log.read_text()[-2000:]
                    time.sleep(.1)
            raise RuntimeError('server did not start')

        def upload(token, content):
            boundary = secrets.token_hex(12)
            form = (f'--{boundary}\r\nContent-Disposition: form-data; name="doc"; filename="a.txt"\r\n'
                    'Content-Type: text/plain\r\n\r\n').encode() + content + f'\r\n--{boundary}--\r\n'.encode()
            saved = json.loads(request('/api/collections/docs/records', token, form, 'POST',
                                       f'multipart/form-data; boundary={boundary}'))
            return f'/api/files/docs/{saved["id"]}/{saved["doc"]}', saved

        def fails(fn):
            try:
                fn()
            except (urllib.error.HTTPError, OSError):
                return True
            except Exception as error:  # a truncated answer
                return 'Incomplete' in type(error).__name__
            return False

        try:
            token = start(local)
            call('/api/collections', token, {'name': 'docs', 'type': 'base', 'viewRule': '', 'fields': [
                {'type': 'file', 'name': 'doc', 'maxSelect': 1}]})
            marker = b'private-' + secrets.token_hex(16).encode()
            older, _ = upload(token, marker * 100)
            stop()

            # a server told to use a manager it cannot reach does not start
            serve = ['serve', '--http', host]
            Manager.down = True
            out = cli(*serve, env=external, ok=False)
            assert 'smoke-token' not in out
            Manager.down = False
            cli(*serve, env=dict(external, VAULT_TOKEN='wrong'), ok=False)
            cli(*serve, env=dict(external, VAULT_ADDR='http://vault.example.com'), ok=False)

            token = start(external)
            assert request(older) == marker * 100, 'a file under the local key'
            newer, record = upload(token, marker * 200)
            stored = next((data/'storage').glob(f'*/{record["id"]}/{record["doc"]}')).read_bytes()
            assert stored.startswith(b'NBSEAL') and b'vault:transit/app' in stored[:64] and marker not in stored
            assert request(newer) == marker * 200
            before = Manager.calls
            for _ in range(5):
                assert request(newer) == marker * 200
            assert Manager.calls == before, 'opened keys are remembered'
            call('/api/backups', token, {'name': 'managed.zip'})
            backup = (data/'backups'/'managed.zip').read_bytes()
            assert backup.startswith(b'NBSEAL') and b'vault:transit/app' in backup[:64]

            # outage while running: nothing is stored in the clear, nothing leaks
            token = start(external)
            Manager.down = True
            count = len(list((data/'storage').glob('*/*/*')))
            assert fails(lambda: upload(token, marker * 300)), 'upload during an outage'
            assert len(list((data/'storage').glob('*/*/*'))) == count
            assert fails(lambda: request(newer)), 'download during an outage'
            assert request(older) == marker * 100, 'local keys do not need the manager'
            assert fails(lambda: call('/api/backups', token, {'name': 'outage.zip'}))
            assert not (data/'backups'/'outage.zip').exists()
            Manager.down = False
            assert request(newer) == marker * 200

            # restore a backup whose key is held by the manager
            upload(token, b'made after the backup')
            call('/api/backups/managed.zip/restore', token, method='POST')
            for _ in range(150):
                time.sleep(.2)
                try:
                    token = call('/api/collections/_superusers/auth-with-password',
                                 body={'identity': email, 'password': password})['token']
                    if call('/api/collections/docs/records', token)['totalItems'] == 2:
                        break
                except (OSError, KeyError):
                    pass
            else:
                raise AssertionError('restore failed')
            assert request(newer) == marker * 200
            assert 'smoke-token' not in log.read_text(errors='replace')
            print('PASS: external key manager for files and backups; moved from a local key; outage refuses '
                  'startup, uploads, downloads and backups without storing plaintext; restore; token not logged')
        except BaseException:
            print(log.read_text(errors='replace')[-2000:], file=sys.stderr)
            raise
        finally:
            stop()
            manager.shutdown()


if __name__ == '__main__':
    main()
