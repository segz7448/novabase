#!/usr/bin/env python3
"""An angular vector index never answers from stale data, across a hard kill."""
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
    with tempfile.TemporaryDirectory(prefix='nb-angular-') as tmp, socket.socket() as reserve:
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
            call('/api/collections','POST',{'name':'angular_docs','type':'base',
                 'fields':[{'type':'json','name':'embedding','maxSize':100000}]},token)
            route = '/api/collections/angular_docs/records'
            def vec(i, sign=1.0):
                return [sign*(1.0 if j != i else 3.0) for j in range(48)]
            ids=[call(route,'POST',{'embedding':vec(i)},token)['id'] for i in range(24)]
            call('/api/collections/_nb_vector_fields/records','POST',{'collection':'angular_docs',
                 'field':'embedding','dims':48,'metric':'cosine','index':'angular12'},token)
            def top(query, exact=False):
                out=call('/api/novabase/vector/angular_docs/search','POST',
                         {'vector':query,'limit':3,'exact':exact},token)
                assert out['index']=='angular12' and out['approximate']==(not exact), out
                return [item['record']['id'] for item in out['items']]
            assert top(vec(5))[0]==ids[5]
            def pending():
                with sqlite3.connect(parent/'data.db') as db:
                    return db.execute('SELECT count(*) FROM _nb_vector_pending__nbv_angular_docs__embedding').fetchone()[0]
            assert pending()==0
            # A commit that no indexing hook sees, then a hard kill.
            with sqlite3.connect(parent/'data.db', timeout=5) as db:
                db.execute('UPDATE angular_docs SET embedding=? WHERE id=?',(json.dumps(vec(5,-1.0)),ids[5]))
            assert pending()==1
            assert ids[5] not in top(vec(5))
            assert top(vec(5,-1.0))[0]==ids[5]
            server.kill()
            server.wait(timeout=6)
            with (root/'server.log').open('ab') as logs:
                server = subprocess.Popen([binary, 'serve', '--dir', parent, '--http', host,
                    '--hooksWatch=false'], env=env, cwd=root, stdout=logs, stderr=logs)
            wait_server()
            assert pending()==0
            assert top(vec(5,-1.0))[0]==ids[5]
            assert top(vec(5,-1.0), exact=True)[0]==ids[5]
            call(route+'/'+ids[7],'PATCH',{'embedding':vec(5,-1.0)},token)
            assert pending()==0
            assert set(top(vec(5,-1.0))[:2])=={ids[5],ids[7]}
            print('PASS: angular index source fallback on an unindexed commit, hard restart replay, and later writes')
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
