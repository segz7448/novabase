#!/usr/bin/env python3
"""A saved SQL query pushes new rows after API and outside writes, and after a restart."""
import json
import os
from pathlib import Path
import queue
import secrets
import socket
import sqlite3
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.parse
import urllib.request


def main():
    binary = Path(sys.argv[1]).resolve(strict=True)
    with tempfile.TemporaryDirectory(prefix='nb-reactive-') as tmp:
        root = Path(tmp)
        data = root/'data'
        with socket.socket() as s:
            s.bind(('127.0.0.1', 0))
            host = f'127.0.0.1:{s.getsockname()[1]}'
        env = {k: v for k, v in os.environ.items() if not k.startswith('NOVABASE_')}
        email, password = 'live@example.test', secrets.token_hex(24)
        subprocess.run([binary, 'superuser', 'upsert', email, password, '--dir', data],
                       env=env, cwd=root, check=True, capture_output=True, timeout=20)

        def call(path, body=None, token='', method=None):
            req = urllib.request.Request('http://' + host + path, data=None if body is None else json.dumps(body).encode(),
                                         headers={'Content-Type': 'application/json', 'Authorization': token}, method=method)
            with urllib.request.urlopen(req, timeout=10) as res:
                raw = res.read()
                return json.loads(raw) if raw else None

        def serve():
            with (root/'server.log').open('ab') as log:
                proc = subprocess.Popen([binary, 'serve', '--dir', data, '--http', host, '--hooksWatch=false'],
                                        env=env, cwd=root, stdout=log, stderr=log)
            for _ in range(100):
                try:
                    call('/api/health')
                    return proc
                except OSError:
                    time.sleep(.1)
            raise RuntimeError('server did not start')

        def refused(code, fn):
            try:
                fn()
            except urllib.error.HTTPError as error:
                assert error.code == code, (code, error.code)
                return
            raise AssertionError('request was allowed')

        def watch(topic, token, ids=None):
            """Open a realtime stream, subscribe, and queue each pushed payload."""
            stream = urllib.request.urlopen('http://' + host + '/api/realtime', timeout=30)
            events = queue.Queue()

            def lines():
                name = ''
                try:
                    for raw in stream:
                        line = raw.decode().rstrip('\n')
                        if line.startswith('event:'):
                            name = line[6:].strip()
                        elif line.startswith('data:'):
                            events.put((name, json.loads(line[5:])))
                except (OSError, ValueError, AttributeError):
                    pass
            threading.Thread(target=lines, daemon=True).start()
            name, hello = events.get(timeout=5)
            assert name == 'PB_CONNECT'
            call('/api/realtime', {'clientId': hello['clientId'], 'subscriptions': [topic]}, token)
            if ids is not None:
                ids.append(hello['clientId'])
            return events

        def until(events, want):
            deadline = time.monotonic() + 8
            seen = None
            while time.monotonic() < deadline:
                try:
                    _, seen = events.get(timeout=1)
                except queue.Empty:
                    continue
                if seen == want:
                    return
            raise AssertionError((want, seen))

        server = serve()
        try:
            def login(collection, identity, secret):
                return call(f'/api/collections/{collection}/auth-with-password', {'identity': identity, 'password': secret})
            admin = login('_superusers', email, password)['token']
            user_password = secrets.token_hex(12)
            user = call('/api/collections/users/records', {'email': 'u@example.test', 'password': user_password,
                                                           'passwordConfirm': user_password})
            user_token = login('users', 'u@example.test', user_password)['token']
            call('/api/collections', {'name': 'orders', 'type': 'base', 'fields': [
                {'type': 'text', 'name': 'owner'}, {'type': 'number', 'name': 'total'}]}, admin)
            for name, access, sql in (
                ('mine', 'signedIn', 'SELECT count(*) AS n, coalesce(sum(total),0) AS total FROM orders WHERE owner=:auth_id'),
                ('everything', 'superuser', 'SELECT count(*) AS n FROM orders'),
            ):
                call('/api/collections/_nb_queries/records', {'name': name, 'access': access, 'sql': sql}, admin)

            # a second account, from a different auth collection
            call('/api/collections', {'name': 'staff', 'type': 'auth'}, admin)
            other_password = secrets.token_hex(12)
            other = call('/api/collections/staff/records', {'email': 's@example.test', 'password': other_password,
                                                            'passwordConfirm': other_password}, admin)
            other_token = login('staff', 's@example.test', other_password)['token']

            # only a superuser can create, read, change or delete saved queries
            saved = call('/api/collections/_nb_queries/records', token=admin)['items'][0]['id']
            path = '/api/collections/_nb_queries/records'
            for token in ('', user_token, other_token):
                refused(403, lambda: call(path, token=token))
                refused(403, lambda: call(path, {'name': 'theirs', 'access': 'signedIn', 'sql': 'SELECT 1'}, token))
                refused(403, lambda: call(path + '/' + saved, {'access': 'signedIn'}, token, 'PATCH'))
                refused(403, lambda: call(path + '/' + saved, token=token, method='DELETE'))

            for token in ('', user_token):
                try:
                    watch('novabase-query/everything', token)
                    raise AssertionError('subscribed to a superuser query')
                except urllib.error.HTTPError as error:
                    assert error.code == 403

            def rows(n, total):
                return {'rows': [{'n': n, 'total': total}]}
            mine = watch('novabase-query/mine', user_token)
            every = watch('novabase-query/everything', admin)
            until(mine, rows(0, 0))
            until(every, {'rows': [{'n': 0}]})
            call('/api/collections/orders/records', {'owner': user['id'], 'total': 5}, admin)
            until(mine, rows(1, 5))
            until(every, {'rows': [{'n': 1}]})
            # someone else's row changes only the unfiltered query
            call('/api/collections/orders/records', {'owner': 'someone', 'total': 9}, admin)
            until(every, {'rows': [{'n': 2}]})
            assert mine.empty(), mine.get()
            # two accounts watch the same query at once and each gets only its own rows,
            # even when one asks to be treated as the other
            theirs_ids = []
            spoof = 'novabase-query/mine?options=' + urllib.parse.quote(json.dumps(
                {'query': {'auth_id': user['id']}, 'headers': {'auth_id': user['id']}}))
            theirs = watch(spoof, other_token, theirs_ids)
            until(theirs, rows(0, 0))
            call('/api/collections/orders/records', {'owner': other['id'], 'total': 70}, admin)
            until(theirs, rows(1, 70))
            call('/api/collections/orders/records', {'owner': 'someone', 'total': 1}, admin)
            time.sleep(.5)
            assert mine.empty() and theirs.empty(), 'rows crossed accounts'
            # nor can one account attach itself to another's open connection
            refused(403, lambda: call('/api/realtime', {'clientId': theirs_ids[0],
                                                        'subscriptions': ['novabase-query/mine']}, user_token))
            # a write by another process, which no server hook sees
            with sqlite3.connect(data/'data.db', timeout=10) as db:
                db.execute('UPDATE orders SET total=40 WHERE owner=?', (user['id'],))
            until(mine, rows(1, 40))

            server.kill()
            server.wait(timeout=6)
            with sqlite3.connect(data/'data.db', timeout=10) as db:
                db.execute('UPDATE orders SET total=41 WHERE owner=?', (user['id'],))
            server = serve()
            mine = watch('novabase-query/mine', user_token)
            until(mine, rows(1, 41))
            print('PASS: reactive query access, two accounts isolated by :auth_id, API and outside writes, unchanged rows not resent, restart')
        except BaseException:
            print((root/'server.log').read_text(errors='replace')[-2000:], file=sys.stderr)
            raise
        finally:
            server.kill()
            server.wait(timeout=6)


if __name__ == '__main__':
    main()
