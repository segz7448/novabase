#!/usr/bin/env python3
"""Opt-in backup encryption, end to end, with the ways it can go wrong."""
import io
import json
import os
from pathlib import Path
import secrets
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
import zipfile

ALGORITHMS = ('aes-256-gcm', 'xchacha20-poly1305', 'aegis-256')


def main():
    binary = Path(sys.argv[1]).resolve(strict=True)
    with tempfile.TemporaryDirectory(prefix='nb-backupcrypt-') as tmp:
        root = Path(tmp)
        data, backups = root/'data', root/'data'/'backups'
        with socket.socket() as s:
            s.bind(('127.0.0.1', 0))
            host = f'127.0.0.1:{s.getsockname()[1]}'
        clean = {k: v for k, v in os.environ.items() if not k.startswith('NOVABASE_')}
        email, password = 'backup@example.test', secrets.token_hex(24)
        marker = 'private-' + secrets.token_hex(12)
        log = root/'server.log'

        def cli(*args, env=None, ok=True):
            done = subprocess.run([binary, *args, '--dir', data], env=env or clean, cwd=root,
                                  capture_output=True, text=True, timeout=30)
            assert (done.returncode == 0) == ok, (args, done.stdout, done.stderr)
            return done.stdout + done.stderr

        cli('superuser', 'upsert', email, password)
        for name in ('first.key', 'second.key'):
            cli('encryption', 'keygen', str(root/name))
        cli('encryption', 'keygen', str(root/'first.key'), ok=False)

        def env(algorithm=None, *keys):
            out = dict(clean)
            if algorithm:
                out['NOVABASE_BACKUP_ENCRYPTION'] = algorithm
            if keys:
                out['NOVABASE_BACKUP_KEY_FILE'] = ','.join(str(root/k) for k in keys)
            return out

        server = None

        def stop():
            nonlocal server
            if server:
                server.kill()
                server.wait(timeout=10)
                server = None

        def start(environment):
            nonlocal server
            stop()
            with log.open('ab') as out:
                server = subprocess.Popen([binary, 'serve', '--dir', data, '--http', host, '--hooksWatch=false'],
                                          env=environment, cwd=root, stdout=out, stderr=out)
            for _ in range(150):
                try:
                    return login()
                except OSError:
                    assert server.poll() is None, log.read_text()[-2000:]
                    time.sleep(.1)
            raise RuntimeError('server did not start')

        def call(path, body=None, token='', method=None, raw=None, content='application/json'):
            if body is not None:
                raw = json.dumps(body).encode()
            req = urllib.request.Request('http://' + host + path, data=raw, method=method,
                                         headers={'Content-Type': content, 'Authorization': token})
            with urllib.request.urlopen(req, timeout=30) as res:
                out = res.read()
                return json.loads(out) if out else None

        def login():
            return call('/api/collections/_superusers/auth-with-password',
                        {'identity': email, 'password': password})['token']

        def notes(token):
            return [r['body'] for r in call('/api/collections/notes/records?sort=body', token=token)['items']]

        def backup(token, name):
            call('/api/backups', {'name': name}, token)
            return (backups/name).read_bytes()

        def must_not_restore(environment, name, why):
            """The restore is attempted, reports why, and changes nothing."""
            token = start(environment)
            before = notes(token)
            call(f'/api/backups/{name}/restore', token=token, method='POST')
            for _ in range(100):  # server logs are written in batches
                found = json.dumps(call('/api/logs?perPage=100&sort=-created', token=token)['items'])
                if why in found and name in found:
                    break
                time.sleep(.2)
            else:
                raise AssertionError((name, why, found[:2000]))
            assert notes(login()) == before, name

        def restore(environment, name, want):
            token = start(environment)
            call(f'/api/backups/{name}/restore', token=token, method='POST')
            for _ in range(150):
                time.sleep(.2)
                try:
                    if notes(login()) == want:
                        return
                except (OSError, KeyError):
                    pass
            raise AssertionError((name, log.read_text()[-3000:]))

        try:
            # off by default: an ordinary zip, and no key anywhere
            token = start(env())
            call('/api/collections', {'name': 'notes', 'type': 'base', 'listRule': '',
                                      'fields': [{'type': 'text', 'name': 'body'}]}, token)
            call('/api/collections/notes/records', {'body': marker}, token)
            plain = backup(token, 'plain.zip')
            assert zipfile.is_zipfile(io.BytesIO(plain)) and not plain.startswith(b'NBSEAL')
            stop()

            # a choice that cannot be honored must stop the server, not write plain backups
            serve = ['serve', '--http', host]
            cli(*serve, env=env('aes-256-gcm'), ok=False)
            cli(*serve, env=env('rot13', 'first.key'), ok=False)
            cli(*serve, env=env('aes-256-gcm', 'missing.key'), ok=False)
            (root/'open.key').write_bytes((root/'first.key').read_bytes())
            (root/'open.key').chmod(0o644)
            cli(*serve, env=env('aes-256-gcm', 'open.key'), ok=False)
            (data/'inside.key').write_bytes((root/'first.key').read_bytes())
            (data/'inside.key').chmod(0o600)
            cli(*serve, env=env('aes-256-gcm', 'data/inside.key'), ok=False)
            (data/'inside.key').unlink()

            sealed = {}
            for algorithm in ALGORITHMS:
                token = start(env(algorithm, 'first.key'))
                name = algorithm.replace('-', '_') + '.zip'
                sealed[name] = backup(token, name)
                assert sealed[name].startswith(b'NBSEAL\x00\x01'), algorithm
                assert not zipfile.is_zipfile(io.BytesIO(sealed[name])), algorithm
                assert b'data.db' not in sealed[name] and marker.encode() not in sealed[name]
                info = cli('encryption', 'info', str(backups/name))
                assert f'algorithm: {algorithm}' in info, info
                temp = data/'.pb_temp_to_delete'
                assert not list(temp.glob('nb_backup_*')), 'an archive was left behind'

            token = start(env('aes-256-gcm', 'first.key'))
            call('/api/collections/notes/records', {'body': 'written later'}, token)

            good = sealed['aes_256_gcm.zip']
            flipped = bytearray(good)
            flipped[len(flipped)//2] ^= 1
            (backups/'flipped.zip').write_bytes(bytes(flipped))
            (backups/'short.zip').write_bytes(good[:len(good) - 100])

            must_not_restore(env(), 'aes_256_gcm.zip', 'no backup key is configured')
            must_not_restore(env(None, 'second.key'), 'aes_256_gcm.zip', 'not configured')
            must_not_restore(env(None, 'first.key'), 'flipped.zip', 'damaged, incomplete')
            must_not_restore(env(None, 'first.key'), 'short.zip', 'damaged, incomplete')

            # the offline command opens a good backup and leaves nothing for a bad one
            key_env = env(None, 'first.key')
            cli('encryption', 'decrypt', str(backups/'aegis_256.zip'), str(root/'opened.zip'), env=key_env)
            with zipfile.ZipFile(root/'opened.zip') as z:
                assert z.testzip() is None and 'data.db' in z.namelist()
            cli('encryption', 'decrypt', str(backups/'aegis_256.zip'), str(root/'opened.zip'), env=key_env, ok=False)
            cli('encryption', 'decrypt', str(backups/'short.zip'), str(root/'bad.zip'), env=key_env, ok=False)
            assert not (root/'bad.zip').exists() and not list(root.glob('.nb-decrypt-*'))
            verified = cli('verify-backup', str(backups/'aegis_256.zip'), env=key_env)
            cli('verify-backup', str(backups/'short.zip'), env=key_env, ok=False)
            assert verified

            # an encrypted backup can be uploaded again through the API
            token = start(env('aes-256-gcm', 'first.key'))
            boundary = secrets.token_hex(12)
            form = (f'--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="uploaded.zip"\r\n'
                    'Content-Type: application/octet-stream\r\n\r\n').encode() + good + f'\r\n--{boundary}--\r\n'.encode()
            call('/api/backups/upload', token=token, raw=form, content=f'multipart/form-data; boundary={boundary}')
            assert (backups/'uploaded.zip').read_bytes() == good

            # rotate the key and change the algorithm: the old backup still restores
            restore(env('xchacha20-poly1305', 'second.key', 'first.key'), 'uploaded.zip', [marker])
            token = login()
            newer = backup(token, 'rotated.zip')
            assert newer.startswith(b'NBSEAL')
            call('/api/collections/notes/records', {'body': 'written later'}, token)
            must_not_restore(env(None, 'first.key'), 'rotated.zip', 'not configured')
            restore(env(None, 'second.key'), 'rotated.zip', [marker])

            # killed in the middle of a backup: no half file is offered
            token = start(env('aes-256-gcm', 'first.key'))
            with (data/'storage_filler.bin').open('wb') as f:
                for _ in range(300):
                    f.write(os.urandom(1 << 20))
            request = subprocess.Popen([sys.executable, '-c', (
                'import sys,urllib.request,json;'
                'urllib.request.urlopen(urllib.request.Request(sys.argv[1],data=json.dumps({"name":"killed.zip"}).encode(),'
                'headers={"Authorization":sys.argv[2],"Content-Type":"application/json"}),timeout=60)'),
                f'http://{host}/api/backups', token], stderr=subprocess.DEVNULL)
            temp = data/'.pb_temp_to_delete'
            for _ in range(500):
                if any(p.stat().st_size > 1 << 20 for p in temp.glob('nb_backup_*')):
                    break
                time.sleep(.01)
            else:
                raise AssertionError('the backup was not caught in progress')
            partial = next(temp.glob('nb_backup_*')).read_bytes()
            assert partial.startswith(b'NBSEAL')
            stop()
            request.wait(timeout=60)
            assert not (backups/'killed.zip').exists()
            (data/'storage_filler.bin').unlink()
            token = start(env('aes-256-gcm', 'first.key'))
            assert notes(token) == [marker]
            assert 'killed.zip' not in [b['key'] for b in call('/api/backups', token=token)]
            print('PASS: plain by default; three algorithms; wrong, missing, damaged and short refused '
                  'without changes; rotation; upload; offline decrypt; kill mid-backup')
        except BaseException:
            print(log.read_text(errors='replace')[-2500:], file=sys.stderr)
            raise
        finally:
            stop()


if __name__ == '__main__':
    main()
