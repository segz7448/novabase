#!/usr/bin/env python3
"""Exercise private single-file version history with two account identities."""
from pathlib import Path
from urllib.request import Request, urlopen
import json
import os
import secrets
import socket
import subprocess
import sys
import tempfile
import time

from smoke import HOST, Instance, expect


def main():
    binary = Path(sys.argv[1]).resolve(strict=True)
    env = {**os.environ, 'NOVABASE_FILE_VERSION_FIELD': 'documents.document'}
    with tempfile.TemporaryDirectory() as temp:
        root = Path(temp)
        email, pw = 'versions-admin@example.test', secrets.token_hex(20)
        opts = ['--dir', str(root / 'data'), '--hooksWatch=false']
        subprocess.run([binary, 'superuser', 'upsert', email, pw, *opts], env=env, cwd=root, capture_output=True, check=True)
        with socket.socket() as sock:
            sock.bind((HOST, 0))
            port = sock.getsockname()[1]
        api = Instance(port)
        base = f'http://{HOST}:{port}'
        with (root / 'server.log').open('wb') as log:
            proc = subprocess.Popen([binary, 'serve', *opts, '--http', f'{HOST}:{port}'], env=env, cwd=root, stdout=log, stderr=subprocess.STDOUT)
            try:
                for _ in range(100):
                    expect(proc.poll() is None, 'temporary server stopped early')
                    try:
                        api.request('GET', '/api/health')
                        break
                    except OSError:
                        time.sleep(.05)
                else:
                    raise RuntimeError('temporary server not healthy')
                admin = api.auth('_superusers', email, pw)
                def new_user(name):
                    address = name + '@example.test'
                    secret = secrets.token_hex(16)
                    user = api.request('POST', '/api/collections/users/records', {'email':address, 'password':secret, 'passwordConfirm':secret}, token=admin)
                    return user['id'], api.auth('users', address, secret)
                owner_id, owner = new_user('owner')
                _, peer = new_user('peer')
                rule = 'owner = @request.auth.id && @request.auth.id != ""'
                api.request('POST','/api/collections', {'name':'documents','type':'base','viewRule':rule,'updateRule':rule,'fields':[
                    {'name':'owner','type':'text'}, {'name':'document','type':'file','maxSelect':1,'maxSize':1048576,'protected':True}]}, token=admin)
                rec = api.request('POST','/api/collections/documents/records', {'owner':owner_id}, token=admin)
                endpoint = '/api/collections/documents/records/' + rec['id']
                history = '/api/novabase/file-versions/' + rec['id']
                def upload(body):
                    boundary = 'file-version-fixture-' + secrets.token_hex(12)
                    data = f'--{boundary}\r\nContent-Disposition: form-data; name="document"; filename="fixture.txt"\r\nContent-Type: text/plain\r\n\r\n'.encode()+body+f'\r\n--{boundary}--\r\n'.encode()
                    req = Request(base+endpoint, data=data, method='PATCH', headers={'Authorization':owner,'Content-Type':f'multipart/form-data; boundary={boundary}'})
                    with urlopen(req, timeout=10) as response:
                        return json.load(response)
                initial = b'first fixture revision'
                first = upload(initial)
                expect(not api.request('GET', history, token=owner)['versions'], 'first upload created history')
                upload(b'second fixture revision')
                rows = api.request('GET', history, token=owner)['versions']
                expect(len(rows)==1 and rows[0]['name']==first['document'], 'previous version not recorded')
                restore_path = history+'/'+rows[0]['id']+'/restore'
                api.request('GET', history, token=peer, status=404)
                api.request('POST', restore_path, {}, token=peer, status=404)
                api.request('GET', history, status=401)
                restore = api.request('POST', restore_path, {}, token=owner)
                expect(restore['file']!=first['document'], 'restore did not create a fresh filename')
                file_token = api.request('POST', '/api/files/token', {}, token=owner)['token']
                file_url = f"{base}/api/files/documents/{rec['id']}/{restore['file']}?token={file_token}"
                with urlopen(file_url, timeout=10) as response:
                    expect(response.read()==initial, 'restored bytes differ')
                for n in range(10):
                    upload(f'fixture revision {n}'.encode())
                expect(len(api.request('GET', history, token=owner)['versions'])==10, 'retention cap not enforced')
                api.request('DELETE', endpoint, token=admin, status=204)
                api.request('GET', history, token=owner, status=404)
                expect(not list((root/'data'/'file_versions').iterdir()), 'deleted record left history blobs')
                print('PASS local file versions: opt-in history, owner-only access, replacement, byte-exact restore, retention cap, record deletion cleanup')
            finally:
                if proc.poll() is None:
                    proc.terminate()
                    proc.wait(timeout=10)


if __name__ == '__main__':
    main()
