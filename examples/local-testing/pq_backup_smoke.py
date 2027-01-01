#!/usr/bin/env python3
"""Post-quantum backups: sealed to a public key, and signed."""
import json
import os
from pathlib import Path
import secrets
import socket
import subprocess
import sys
import tempfile
import time
import urllib.request
import zipfile


def main():
    binary = Path(sys.argv[1]).resolve(strict=True)
    with tempfile.TemporaryDirectory(prefix='nb-pq-') as tmp:
        root = Path(tmp)
        data, backups = root/'data', root/'data'/'backups'
        with socket.socket() as s:
            s.bind(('127.0.0.1', 0))
            host = f'127.0.0.1:{s.getsockname()[1]}'
        clean = {k: v for k, v in os.environ.items() if not k.startswith('NOVABASE_')}
        email, password = 'pq@example.test', secrets.token_hex(24)
        log = root/'server.log'
        server = None

        def cli(*args, env=None, ok=True):
            done = subprocess.run([binary, *args, '--dir', data], env=env or clean, cwd=root,
                                  capture_output=True, text=True, timeout=40)
            assert (done.returncode == 0) == ok, (args, done.stdout, done.stderr)
            return done.stdout + done.stderr

        cli('superuser', 'upsert', email, password)
        cli('encryption', 'keygen-recipient', str(root/'owner'))
        cli('encryption', 'keygen-recipient', str(root/'owner2'), '--algorithm', 'mlkem1024-p384')
        signers = {'ml-dsa-65': 'sig65', 'ml-dsa-87': 'sig87', 'slh-dsa-sha2-128s': 'slh'}
        for algorithm, name in signers.items():
            cli('encryption', 'keygen-signing', str(root/name), '--algorithm', algorithm)
        cli('encryption', 'keygen-signing', str(root/'stranger'))

        def env(**settings):
            names = {'encrypt': 'ENCRYPTION', 'key': 'KEY_FILE', 'to': 'RECIPIENT', 'sign': 'SIGN_KEY', 'verify': 'VERIFY_KEY'}
            out = dict(clean)
            for short, value in settings.items():
                if short != 'encrypt':
                    value = ','.join(str(root/v) for v in value.split(','))
                out['NOVABASE_BACKUP_' + names[short]] = value
            return out

        def stop():
            nonlocal server
            if server:
                server.kill()
                server.wait(timeout=10)
                server = None

        def request(path, token='', body=None, method=None, content='application/json'):
            req = urllib.request.Request('http://' + host + path, data=body, method=method,
                                         headers={'Content-Type': content, 'Authorization': token})
            with urllib.request.urlopen(req, timeout=40) as res:
                out = res.read()
                return json.loads(out) if out else None

        def call(path, token='', body=None, method=None):
            return request(path, token, None if body is None else json.dumps(body).encode(), method)

        def login():
            return call('/api/collections/_superusers/auth-with-password',
                        body={'identity': email, 'password': password})['token']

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

        def notes(token):
            return [r['body'] for r in call('/api/collections/notes/records?sort=body', token)['items']]

        def must_not_restore(environment, name, why):
            token = start(environment)
            before = notes(token)
            call(f'/api/backups/{name}/restore', token, method='POST')
            for _ in range(100):  # server logs are written in batches
                found = json.dumps(call('/api/logs?perPage=100&sort=-created', token)['items'])
                if why in found and name in found:
                    break
                time.sleep(.2)
            else:
                raise AssertionError((name, why, found[:1500]))
            assert notes(login()) == before, name

        def restore(environment, name, want):
            token = start(environment)
            call(f'/api/backups/{name}/restore', token, method='POST')
            for _ in range(150):
                time.sleep(.2)
                try:
                    if notes(login()) == want:
                        return
                except (OSError, KeyError):
                    pass
            raise AssertionError((name, log.read_text()[-3000:]))

        def change():
            token = login()
            call('/api/collections/notes/records', token, {'body': secrets.token_hex(6)})

        try:
            token = start(env())
            call('/api/collections', token, {'name': 'notes', 'type': 'base', 'fields': [{'type': 'text', 'name': 'body'}]})
            call('/api/collections/notes/records', token, {'body': 'original'})
            call('/api/backups', token, {'name': 'plain.zip'})

            serve = ['serve', '--http', host]
            cli(*serve, env=env(to='owner.pub'), ok=False)  # a recipient without an algorithm
            cli(*serve, env=env(encrypt='aes-256-gcm', to='missing.pub'), ok=False)
            cli(*serve, env=env(sign='sig65.pub'), ok=False)  # signing with a public key
            cli(*serve, env=env(verify='owner.pub'), ok=False)  # not a signing key

            # the server holds only the public key: it writes what it cannot read
            public_only = env(encrypt='aes-256-gcm', to='owner.pub')
            token = start(public_only)
            call('/api/backups', token, {'name': 'sealed.zip'})
            raw = (backups/'sealed.zip').read_bytes()
            assert raw.startswith(b'NBSEAL') and b'pq-' in raw[:64] and b'data.db' not in raw
            change()
            must_not_restore(public_only, 'sealed.zip', 'private key')
            cli('encryption', 'decrypt', str(backups/'sealed.zip'), str(root/'open.zip'), env=env(key='owner'))
            with zipfile.ZipFile(root/'open.zip') as z:
                assert z.testzip() is None and 'data.db' in z.namelist()
            cli('encryption', 'decrypt', str(backups/'sealed.zip'), str(root/'no.zip'), env=env(key='owner2'), ok=False)
            assert not (root/'no.zip').exists()
            restore(env(key='owner'), 'sealed.zip', ['original'])

            trusted = ','.join(n + '.pub' for n in signers.values())
            for algorithm, name in signers.items():
                token = start(env(encrypt='xchacha20-poly1305', to='owner2.pub', sign=name))
                backup = f'{name}.zip'
                call('/api/backups', token, {'name': backup})
                raw = (backups/backup).read_bytes()
                assert raw.startswith(b'NBSIGN\x00\x01NBSEAL') and raw.endswith(b'NBSIGEND'), algorithm
                assert 'signed: yes' in cli('encryption', 'info', str(backups/backup))
                change()
                restore(env(key='owner2', verify=trusted), backup, ['original'])

            good = (backups/'sig65.zip').read_bytes()
            flipped = bytearray(good)
            flipped[len(good)//2] ^= 1
            (backups/'flipped.zip').write_bytes(bytes(flipped))
            (backups/'short.zip').write_bytes(good[:-64])
            change()
            strict = env(key='owner2', verify='sig65.pub')
            must_not_restore(strict, 'flipped.zip', 'signature does not match')
            must_not_restore(strict, 'short.zip', 'signature does not match')
            must_not_restore(strict, 'sig87.zip', 'not trusted')
            must_not_restore(strict, 'plain.zip', 'requires a signature')
            cli('encryption', 'decrypt', str(backups/'flipped.zip'), str(root/'no.zip'), env=strict, ok=False)
            cli('verify-backup', str(backups/'sig65.zip'), env=strict)
            cli('verify-backup', str(backups/'plain.zip'), env=strict, ok=False)
            assert not (root/'no.zip').exists()

            # signed without encryption, uploaded again through the API
            token = start(env(sign='sig65'))
            call('/api/backups', token, {'name': 'signedonly.zip'})
            signed_only = (backups/'signedonly.zip').read_bytes()
            assert signed_only.startswith(b'NBSIGN\x00\x01PK')
            boundary = secrets.token_hex(12)
            form = (f'--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="again.zip"\r\n'
                    'Content-Type: application/octet-stream\r\n\r\n').encode() + signed_only + f'\r\n--{boundary}--\r\n'.encode()
            request('/api/backups/upload', token, form, 'POST', f'multipart/form-data; boundary={boundary}')
            want = notes(login())
            change()
            restore(env(verify='sig65.pub'), 'again.zip', want)
            print('PASS: sealed to a public key that cannot open it; three signature schemes; changed, short, '
                  'unsigned and untrusted refused without changes; signed upload and restore')
        except BaseException:
            print(log.read_text(errors='replace')[-2000:], file=sys.stderr)
            raise
        finally:
            stop()


if __name__ == '__main__':
    main()
