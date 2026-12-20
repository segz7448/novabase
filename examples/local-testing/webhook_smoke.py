#!/usr/bin/env python3
"""Check stable signed webhook delivery through a forced server restart."""
import hashlib
import hmac
import os
import queue
import secrets
import socket
import subprocess
import sys
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

from smoke import HOST, Instance, expect


def main():
    binary = Path(sys.argv[1]).resolve(strict=True)
    sign_key = secrets.token_hex(20)
    attempts = queue.Queue()

    class Receiver(BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def do_POST(self):
            body = self.rfile.read(int(self.headers['Content-Length']))
            attempts.put((self.headers['X-NovaBase-Delivery-Id'], self.headers['X-NovaBase-Signature'], body))
            self.send_response(204 if getattr(self.server, 'success', False) else 503)
            self.end_headers()

    with ThreadingHTTPServer((HOST, 0), Receiver) as receiver, tempfile.TemporaryDirectory() as temp:
        threading.Thread(target=receiver.serve_forever, daemon=True).start()
        root = Path(temp)
        email, pw = 'webhook-admin@example.test', secrets.token_hex(20)
        opts = ['--dir', str(root / 'data'), '--hooksWatch=false']
        env = {**os.environ, 'NB_CRYPT_KEY': secrets.token_hex(32)}
        subprocess.run([binary, 'superuser', 'upsert', email, pw, *opts], cwd=root, env=env, capture_output=True, check=True)
        with socket.socket() as sock:
            sock.bind((HOST, 0))
            port = sock.getsockname()[1]
        api = Instance(port)
        proc = None
        with (root / 'server.log').open('wb') as log:
            def start():
                p = subprocess.Popen([binary, 'serve', *opts, '--http', f'{HOST}:{port}'], cwd=root, env=env, stdout=log, stderr=subprocess.STDOUT)
                for _ in range(100):
                    expect(p.poll() is None, 'server stopped early')
                    try:
                        api.request('GET', '/api/health')
                        return p
                    except OSError:
                        time.sleep(.05)
                p.kill()
                p.wait()
                raise RuntimeError('server not ready')

            try:
                proc = start()
                admin = api.auth('_superusers', email, pw)
                api.request('POST', '/api/collections', {'name': 'orders', 'type': 'base', 'fields': [{'name': 'item', 'type': 'text'}]}, admin)
                api.request('POST', '/api/collections/_nb_hooks/records', {'name': 'fixture', 'collection': 'orders', 'enabled': True,
                    'kind': 'webhook', 'events': ['create'], 'secret': sign_key, 'url': f'http://{HOST}:{receiver.server_port}/'}, admin)
                rec = api.request('POST', '/api/collections/orders/records', {'item': 'invoice'}, admin)
                first = attempts.get(timeout=10)
                proc.kill()
                proc.wait(timeout=5)
                receiver.success = True
                proc = start()
                second = attempts.get(timeout=25)
                expect(first == second and bool(first[0]), 'retry changed ID, signature or body')
                expected = 'sha256=' + hmac.new(sign_key.encode(), first[2], hashlib.sha256).hexdigest()
                expect(first[1] == expected and rec['id'].encode() in first[2], 'invalid delivery signature or body')
                for _ in range(50):
                    history = api.request('GET', '/api/collections/_nb_hook_deliveries/records', token=admin)['items']
                    if any(r['id'] == first[0] and r['success'] and r['attempts'] >= 2 for r in history):
                        break
                    time.sleep(.1)
                else:
                    raise RuntimeError('successful retry missing from delivery history')
                print('PASS durable record hook: forced server stop after a failed delivery; restart retried the exact same signed body and delivery ID; history recorded success')
            finally:
                if proc is not None and proc.poll() is None:
                    proc.terminate()
                    proc.wait(timeout=10)
                receiver.shutdown()


if __name__ == '__main__':
    main()
