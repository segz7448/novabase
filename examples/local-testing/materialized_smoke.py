#!/usr/bin/env python3
"""Materialized counts survive API changes, rollback and server restart."""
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
    with tempfile.TemporaryDirectory(prefix='nb-materialized-') as tmp, socket.socket() as reserve:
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
        def wait_server():
            for _ in range(60):
                try:
                    call('/api/health')
                    break
                except urllib.error.URLError:
                    time.sleep(.1)
            else:
                raise RuntimeError('parent server did not start')

        try:
            wait_server()
            token = call('/api/collections/_superusers/auth-with-password','POST',
                         {'identity':email,'password':password})['token']
            call('/api/collections','POST',{'name':'branch_notes','type':'base',
                 'fields':[{'type':'text','name':'note'}]},token)
            route = '/api/collections/branch_notes/records'
            one=call(route, 'POST', {'note':'open'},token)
            two=call(route, 'POST', {'note':'closed'},token)
            created=cli('materialized','create','notes_by_status','branch_notes','note')
            assert created.returncode==0, (created.stdout,created.stderr)
            def counts():
                r=cli('materialized','read','notes_by_status')
                assert r.returncode==0,(r.stdout,r.stderr)
                return {g['key']:g['count'] for g in json.loads(r.stdout)}
            assert counts()=={'open':1,'closed':1}
            call(route+'/'+one['id'],'PATCH',{'note':'closed'},token)
            assert counts()=={'closed':2}
            with sqlite3.connect(parent/'data.db') as db:
                db.execute('UPDATE branch_notes SET note=? WHERE id=?',('not committed',one['id']))
                db.rollback()
            assert counts()=={'closed':2}
            server.kill()
            server.wait(timeout=6)
            with (root/'server.log').open('ab') as logs:
                server = subprocess.Popen([binary, 'serve', '--dir', parent, '--http', host,
                    '--hooksWatch=false'], env=env, cwd=root, stdout=logs, stderr=logs)
            wait_server()
            assert counts()=={'closed':2}
            req=urllib.request.Request(origin+route+'/'+two['id'],method='DELETE',headers={'Authorization':token})
            with urllib.request.urlopen(req,timeout=3) as response:
                assert response.status==204
            call(route, 'POST', {'note':'post restart'},token)
            assert counts()=={'closed':1,'post restart':1}
            dropped=cli('materialized','drop','notes_by_status')
            assert dropped.returncode==0,(dropped.stdout,dropped.stderr)
            assert cli('materialized','read','notes_by_status').returncode!=0
            print('PASS: materialized count backfill, API joins and departures, rolled-back change, hard restart, and removal')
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
