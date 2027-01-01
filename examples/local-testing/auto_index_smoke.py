#!/usr/bin/env python3
"""A slow, frequent filter gets an index on a live server, and it survives a hard kill."""
import json
import os
from pathlib import Path
import secrets
import socket
import sqlite3
import subprocess
import sys
import tempfile
import time
import urllib.parse
import urllib.request


def main():
    binary = Path(sys.argv[1]).resolve(strict=True)
    with tempfile.TemporaryDirectory(prefix='nb-autoindex-') as tmp:
        root = Path(tmp)
        data = root/'data'
        with socket.socket() as s:
            s.bind(('127.0.0.1', 0))
            host = f'127.0.0.1:{s.getsockname()[1]}'
        env = {k: v for k, v in os.environ.items() if not k.startswith('NOVABASE_')}
        env.update(NOVABASE_AUTO_INDEX='1', NOVABASE_QUERY_PROFILE='1')
        email, password = 'index@example.test', secrets.token_hex(24)
        subprocess.run([binary, 'superuser', 'upsert', email, password, '--dir', data],
                       env=env, cwd=root, check=True, capture_output=True, timeout=20)

        def call(path, body=None, token=''):
            req = urllib.request.Request('http://' + host + path, data=None if body is None else json.dumps(body).encode(),
                                         headers={'Content-Type': 'application/json', 'Authorization': token})
            with urllib.request.urlopen(req, timeout=10) as res:
                return json.load(res)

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

        server = serve()
        try:
            token = call('/api/collections/_superusers/auth-with-password', {'identity': email, 'password': password})['token']
            call('/api/collections', {'name': 'events', 'type': 'base', 'fields': [
                {'type': 'text', 'name': 'kind'}, {'type': 'text', 'name': 'note'}]}, token)
            with sqlite3.connect(data/'data.db', timeout=10) as db:
                db.executemany('INSERT INTO events(id,kind,note) VALUES(?,?,?)',
                               ((f'{i:015d}', f'k{i % 3000}', 'x' * 200) for i in range(150_000)))
            # Distinct filters, so each request reaches the database and not the response cache.
            def read(value):
                route = '/api/collections/events/records?skipTotal=1&filter=' + urllib.parse.quote(f"kind='{value}'")
                assert len(call(route, token=token)['items']) == 30
            for i in range(60):
                read(f'k{i + 100}')
            for _ in range(100):
                report = call('/api/novabase/sqlite-advisor', token=token)
                if report['autoIndexes']:
                    break
                time.sleep(1)
            assert report['autoIndexes'], ('no automatic index', report['findings'])
            made = report['autoIndexes'][0]
            assert made['state'] == 'active' and made['field'] == 'kind', made
            assert report['profile'] and 'k100' not in json.dumps(report['profile']), report['profile']
            server.kill()
            server.wait(timeout=6)
            server = serve()
            read('k77')
            assert call('/api/novabase/sqlite-advisor', token=token)['autoIndexes'][0]['state'] == 'active'
            with sqlite3.connect(data/'data.db', timeout=10) as db:
                plan = db.execute("EXPLAIN QUERY PLAN SELECT * FROM events WHERE kind=?", ('k77',)).fetchall()
                assert made['name'] in str(plan), plan
                assert db.execute('PRAGMA integrity_check').fetchone() == ('ok',)
            print('PASS: slow filter indexed on a live server, profile holds no values, index survives a hard kill')
        except BaseException:
            print((root/'server.log').read_text(errors='replace')[-2000:], file=sys.stderr)
            raise
        finally:
            server.kill()
            server.wait(timeout=6)


if __name__ == '__main__':
    main()
