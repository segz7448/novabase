#!/usr/bin/env python3
"""Exercise opt-in offline sync's wire contract without optional Python deps."""
import os
from pathlib import Path
import secrets
import socket
import subprocess
import sys
import tempfile
import time
from smoke import HOST, Instance, expect


def main():
    binary = Path(sys.argv[1]).resolve(strict=True)
    with tempfile.TemporaryDirectory() as temp:
        root = Path(temp)
        env = {**os.environ, 'NOVABASE_OFFLINE_SYNC': 'notes:content'}
        email = 'sync-ci@example.test'
        pw = secrets.token_hex(20)
        opts = ['--dir', str(root/'data'), '--hooksWatch=false']
        subprocess.run([binary, 'superuser', 'upsert', email, pw, *opts], cwd=root, env=env, capture_output=True, check=True)
        with socket.socket() as sock:
            sock.bind((HOST, 0)); port = sock.getsockname()[1]
        api = Instance(port)
        with (root/'server.log').open('wb') as sink:
            p = subprocess.Popen([binary,'serve',*opts,'--http',f'{HOST}:{port}'], cwd=root, env=env, stdout=sink, stderr=subprocess.STDOUT)
            try:
                for _ in range(100):
                    expect(p.poll() is None, 'server exited early')
                    try:
                        api.request('GET','/api/health'); break
                    except OSError:
                        time.sleep(.05)
                else:
                    raise RuntimeError('server not ready')
                admin = api.auth('_superusers', email, pw)
                api.request('POST', '/api/collections', {'name':'notes','type':'base','fields':[{'type':'text','name':'content'},{'type':'text','name':'notSynced'}]}, token=admin)
                rec = api.request('POST', '/api/collections/notes/records', {'content':'one','notSynced':'private'}, token=admin)
                endpoint = '/api/novabase/offline-sync/' + rec['id']
                api.request('GET',endpoint,status=401)
                snap=api.request('GET',endpoint,token=admin)
                expect(snap['values']=={'content':'one'},'allowlist failed')
                invalid={'revision':snap['revision'],'changes':{'notSynced':'forbidden'}}
                api.request('PATCH',endpoint,invalid,token=admin,status=400)
                edit={'revision':snap['revision'],'changes':{'content':'two'}}
                success=api.request('PATCH',endpoint,edit,token=admin)
                expect(success['revision']!=snap['revision'] and success['values']=={'content':'two'},'mutation result invalid')
                expect(api.request('PATCH',endpoint,edit,token=admin,status=409)==success,'conflict state invalid')
                print('PASS offline sync wire contract: authorization, field allowlist, applied edit, fresh revision and explicit stale conflict')
            finally:
                if p.poll() is None:
                    p.terminate(); p.wait(timeout=10)


if __name__=='__main__':
    main()
