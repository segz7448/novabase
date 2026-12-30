#!/usr/bin/env python3
"""Drive a real NovaBase process on a dedicated, already-mounted small tmpfs."""
import errno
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
from urllib.error import HTTPError
from urllib.request import Request, urlopen

from smoke import HOST, Instance, expect


def main():
    binary = Path(sys.argv[1]).resolve(strict=True)
    mount = Path(sys.argv[2]).resolve(strict=True)
    size = os.statvfs(mount)
    expect(os.path.ismount(mount) and size.f_blocks * size.f_frsize <= 32 << 20,
           'supply a dedicated test mount no larger than 32 MiB')
    expect(not any(mount.iterdir()), 'test mount must be empty')
    pad = mount / 'temporary-fill'
    db = mount / 'data'
    env = {k: v for k, v in os.environ.items() if not k.startswith('NOVABASE_')}
    env.update(NOVABASE_CDC='*')
    email, password = 'disk-fault@example.test', secrets.token_hex(20)
    with tempfile.TemporaryDirectory() as temp:
        subprocess.run([binary, 'superuser', 'upsert', email, password, '--dir', db], cwd=temp,
                       env=env, check=True, capture_output=True)
        with socket.socket() as sock:
            sock.bind((HOST, 0))
            port = sock.getsockname()[1]
        api = Instance(port)
        with (Path(temp)/'server.log').open('wb') as log:
            process = subprocess.Popen([binary, 'serve', '--dir', db, '--http', f'{HOST}:{port}',
                '--hooksWatch=false', '--automigrate=false'], cwd=temp, env=env,
                stdout=log, stderr=subprocess.STDOUT)
            try:
                for _ in range(150):
                    expect(process.poll() is None, 'test server stopped on launch')
                    try:
                        api.request('GET', '/api/health')
                        break
                    except OSError:
                        time.sleep(.05)
                else:
                    raise RuntimeError('test server failed health check')
                auth = api.auth('_superusers', email, password)
                api.request('POST', '/api/collections', {'name':'faultcheck', 'type':'base',
                    'fields':[{'name':'payload','type':'json','maxSize':4194304}]}, auth)
                path = '/api/collections/faultcheck/records'
                initial = api.request('POST', path, {'payload':{'state':'before full'}}, auth)
                head = api.request('GET', '/api/novabase/changes?after=0', token=auth)['head']
                wal = (db / 'data.db-wal').stat().st_size
                expect(wal < (2 << 20), 'fixture WAL is too large to prove forced extension')
                payload = json.dumps({'id':'diskfault000001','payload':{'blob':'x' * (2 << 20)}}).encode()
                with pad.open('wb') as file:
                    avail = os.statvfs(mount)
                    os.posix_fallocate(file.fileno(), 0, avail.f_bavail * avail.f_frsize)
                    try:
                        os.write(file.fileno(), b'x')
                    except OSError as err:
                        expect(err.errno == errno.ENOSPC, f'expected kernel ENOSPC, got {err.errno}')
                    else:
                        # posix_fallocate does not advance the offset.
                        os.lseek(file.fileno(), 0, os.SEEK_END)
                        try:
                            os.write(file.fileno(), b'x')
                        except OSError as err:
                            expect(err.errno == errno.ENOSPC, f'expected kernel ENOSPC, got {err.errno}')
                        else:
                            raise RuntimeError('test mount still has writable blocks')
                request = Request(f'http://{HOST}:{port}{path}', data=payload, method='POST',
                                  headers={'Authorization':auth,'Content-Type':'application/json'})
                try:
                    with urlopen(request, timeout=12):
                        raise RuntimeError('record write succeeded on exhausted test mount')
                except HTTPError as error:
                    expect(error.code in (400, 500, 503, 507), f'unexpected rejection status {error.code}')
                finally:
                    pad.unlink()
                expect(process.poll() is None, 'server died after full-disk write')
                api.request('GET', path+'/diskfault000001', token=auth, status=404)
                expect(api.request('GET', path+'/'+initial['id'], token=auth)['payload']==initial['payload'],
                       'previous record changed under ENOSPC')
                feed = api.request('GET', f'/api/novabase/changes?after={head}', token=auth)
                expect(feed['head']==head and not feed['items'], 'failed write left a CDC event')
                with urlopen(request, timeout=12) as response:
                    expect(response.status==200, 'exact write did not retry after freeing space')
                after = api.request('GET', f'/api/novabase/changes?after={head}', token=auth)
                expect(len(after['items'])==1 and after['items'][0]['recordId']=='diskfault000001',
                       'successful retry did not commit exactly one event')
                process.kill(); process.wait(timeout=5)
                with sqlite3.connect(db/'data.db') as connection:
                    expect(connection.execute('PRAGMA quick_check').fetchone()==('ok',),'bad data integrity')
                    expect(connection.execute('SELECT count(*) FROM faultcheck').fetchone()==(2,), 'durable row count mismatch')
                print('PASS: kernel ENOSPC on isolated tmpfs; NovaBase stayed live; record/CDC rollback; exact retry committed once; quick_check after process kill')
            finally:
                if pad.exists():
                    pad.unlink()
                if process.poll() is None:
                    process.terminate(); process.wait(timeout=10)


if __name__ == '__main__':
    main()
