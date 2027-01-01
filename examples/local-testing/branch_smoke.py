#!/usr/bin/env python3
"""An online server branch includes committed writes and then diverges."""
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
import urllib.error
import urllib.request


def main():
    binary = Path(sys.argv[1]).resolve(strict=True)
    env = {key: val for key, val in os.environ.items() if not key.startswith('NOVABASE_')}
    with tempfile.TemporaryDirectory(prefix='nb-branch-') as tmp, socket.socket() as reserve:
        root = Path(tmp)
        parent = root/'source'
        reserve.bind(('127.0.0.1', 0))
        host = f'127.0.0.1:{reserve.getsockname()[1]}'
        reserve.close()
        origin = 'http://' + host
        email = 'branch-test@example.test'
        password = secrets.token_hex(25)

        def cli(*args):
            return subprocess.run([binary, *args, '--dir', parent], env=env, cwd=root,
                                  timeout=15, capture_output=True)

        def call(path, method='GET', body=None, token=''):
            req = urllib.request.Request(origin + path, method=method,
                data=None if body is None else json.dumps(body).encode(),
                headers={'Content-Type':'application/json', 'Authorization':token})
            with urllib.request.urlopen(req, timeout=3) as response:
                return json.load(response)

        upsert = cli('superuser', 'upsert', email, password)
        assert upsert.returncode == 0, upsert.stderr
        with (root/'server.log').open('wb') as logs:
            server = subprocess.Popen([binary, 'serve', '--dir', parent, '--http', host,
                                        '--hooksWatch=false'], env=env, cwd=root, stdout=logs, stderr=logs)
        try:
            for _ in range(60):
                try:
                    call('/api/health')
                    break
                except urllib.error.URLError:
                    time.sleep(.1)
            else:
                raise RuntimeError('parent server did not start')
            token = call('/api/collections/_superusers/auth-with-password','POST',
                         {'identity':email,'password':password})['token']
            call('/api/collections','POST',{'name':'branch_notes','type':'base',
                 'fields':[{'type':'text','name':'note'}]},token)
            route = '/api/collections/branch_notes/records'
            call(route, 'POST', {'note':'before fork'},token)
            target = root/'preview'
            creation = cli('branch','create',target)
            assert creation.returncode == 0, creation.stderr
            result=json.loads(creation.stdout)
            assert result['method'] in ('sqlite-copy','reflink'), result
            assert Path(result['database']) == target/'branch.db'
            duplicate = cli('branch','create',target)
            assert duplicate.returncode != 0
            call(route, 'POST', {'note':'parent only'},token)
            with sqlite3.connect(result['database']) as db:
                assert db.execute('PRAGMA integrity_check').fetchone() == ('ok',)
                assert db.execute('SELECT note FROM branch_notes').fetchall() == [('before fork',)]
                db.execute('UPDATE branch_notes SET note=?', ('child only',))
            assert {r['note'] for r in call(route,token=token)['items']} == {'before fork','parent only'}
            assert not (target/'data.db').exists()
            print(f'PASS: online branch via {result["method"]}; no overwrite, committed snapshot, independent writes')
        except BaseException:
            print((root/'server.log').read_text(errors='replace')[-2000:],file=sys.stderr)
            raise
        finally:
            server.terminate()
            try:
                server.wait(timeout=6)
            except subprocess.TimeoutExpired:
                server.kill()
                server.wait(timeout=6)


if __name__ == '__main__':
    main()
