#!/usr/bin/env python3
"""End to end check of change data capture against a real server binary."""
import os
import secrets
import socket
import sqlite3
import subprocess
import sys
import tempfile
import threading
import time
from pathlib import Path

from smoke import HOST, Instance, expect


def main():
    binary = Path(sys.argv[1]).resolve(strict=True)
    with tempfile.TemporaryDirectory() as temp:
        root = Path(temp)
        email, pw = 'cdc-admin@example.test', secrets.token_hex(20)
        opts = ['--dir', str(root / 'data'), '--hooksWatch=false']
        base = {k: v for k, v in os.environ.items() if not k.startswith('NOVABASE_CDC')}
        subprocess.run([binary, 'superuser', 'upsert', email, pw, *opts], cwd=root, env=base, capture_output=True, check=True)
        with socket.socket() as sock:
            sock.bind((HOST, 0))
            port = sock.getsockname()[1]
        api = Instance(port)
        proc = None
        with (root / 'server.log').open('wb') as log:
            def start(extra):
                p = subprocess.Popen([binary, 'serve', *opts, '--http', f'{HOST}:{port}'], cwd=root,
                                     env={**base, **extra}, stdout=log, stderr=subprocess.STDOUT)
                for _ in range(200):
                    expect(p.poll() is None, 'server stopped early')
                    try:
                        api.request('GET', '/api/health')
                        return p
                    except OSError:
                        time.sleep(.05)
                p.kill()
                p.wait()
                raise RuntimeError('server not ready')

            def stop(p, hard=False):
                p.kill() if hard else p.terminate()
                p.wait(timeout=10)

            def feed(token, query):
                return api.request('GET', '/api/novabase/changes?' + query, token=token)

            try:
                proc = start({'NOVABASE_CDC': '*'})
                admin = api.auth('_superusers', email, pw)
                api.request('POST', '/api/collections', {'name': 'orders', 'type': 'base',
                            'fields': [{'name': 'item', 'type': 'text'}, {'name': 'qty', 'type': 'number'}]}, admin)
                rec = api.request('POST', '/api/collections/orders/records', {'item': 'invoice', 'qty': 2}, admin)
                page = feed(admin, 'after=0')
                expect([c['op'] for c in page['items']] == ['insert'], 'insert missing')
                expect(page['items'][0]['data']['item'] == 'invoice' and page['items'][0]['schema'], 'bad insert data')
                cursor = page['cursor']

                # auth record changes are captured without storing or serving credentials
                secret = secrets.token_hex(12)
                api.request('POST', '/api/collections/users/records', {'email': 'u@example.test', 'password': secret, 'passwordConfirm': secret}, admin)
                page = feed(admin, f'after={cursor}&collection=users')
                expect(len(page['items']) == 1, 'auth record missing')
                expect(not {'password', 'tokenKey'} & set(page['items'][0]['data']), 'credential leaked')
                cursor = page['cursor']

                # long poll returns as soon as a write commits
                got = {}

                def wait():
                    began = time.monotonic()
                    got['page'] = feed(admin, f'after={cursor}&wait=20')
                    got['took'] = time.monotonic() - began

                waiter = threading.Thread(target=wait)
                waiter.start()
                time.sleep(.5)
                api.request('PATCH', f"/api/collections/orders/records/{rec['id']}", {'qty': 3}, admin)
                waiter.join(timeout=25)
                expect(got['page']['items'][0]['op'] == 'update' and got['took'] < 2, f'long poll: {got}')
                data = got['page']['items'][0]['data']
                expect(data['qty'] == 3 and 'item' not in data, 'update must hold only changed fields')
                cursor = got['page']['cursor']

                # hard kill, restart WITHOUT the variable: the log survives and capture continues
                stop(proc, hard=True)
                proc = start({})
                admin = api.auth('_superusers', email, pw)
                # a writer outside the server process is captured too
                with sqlite3.connect(root / 'data' / 'data.db', timeout=10) as db:
                    db.execute("UPDATE orders SET item='external' WHERE id=?", (rec['id'],))
                db.close()
                page = feed(admin, f'after={cursor}&wait=5')
                expect([c['data'].get('item') for c in page['items']] == ['external'], 'external write missed')
                cursor = page['cursor']
                api.request('DELETE', f"/api/collections/orders/records/{rec['id']}", token=admin, status=204)
                page = feed(admin, f'after={cursor}')
                expect([c['op'] for c in page['items']] == ['delete'], 'delete missing')

                # bounded paging
                whole = feed(admin, 'after=0')
                first = feed(admin, 'after=0&limit=2')
                rest = feed(admin, f"after={first['cursor']}&until={whole['head']}")
                expect(first['items'] + rest['items'] == whole['items'], 'paging differs')
                api.request('GET', '/api/novabase/changes?after=0', status=401)

                stop(proc)
                proc = start({'NOVABASE_CDC': 'off'})
                admin = api.auth('_superusers', email, pw)
                api.request('POST', '/api/collections/orders/records', {'item': 'x'}, admin)
                with sqlite3.connect(root / 'data' / 'data.db') as db:
                    n = db.execute("SELECT count(*) FROM sqlite_master WHERE type='trigger' AND name LIKE '\\_nb\\_cdc\\_%' ESCAPE '\\'").fetchone()[0]
                    last = db.execute('SELECT max(seq) FROM _nb_changes').fetchone()[0]
                db.close()
                expect(n == 0 and last == whole['head'], 'off must remove capture')
                print(f"PASS change data capture: {len(whole['items'])} changes, long poll {got['took']:.2f}s, "
                      'credential redaction, hard restart, external writer, paging, auth, off switch')
            finally:
                if proc is not None and proc.poll() is None:
                    proc.terminate()
                    proc.wait(timeout=10)


if __name__ == '__main__':
    main()
