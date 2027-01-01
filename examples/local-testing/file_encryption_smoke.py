#!/usr/bin/env python3
"""Opt-in file encryption through real uploads, downloads, ranges and restore."""
import io
import json
import os
from pathlib import Path
import secrets
import socket
import struct
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
import zlib

CHUNK = 64 << 10


def png(width=120, height=90):
    def chunk(kind, data):
        return struct.pack('>I', len(data)) + kind + data + struct.pack('>I', zlib.crc32(kind + data))
    rows = b''.join(b'\x00' + os.urandom(width * 3) for _ in range(height))
    return (b'\x89PNG\r\n\x1a\n' + chunk(b'IHDR', struct.pack('>IIBBBBB', width, height, 8, 2, 0, 0, 0))
            + chunk(b'IDAT', zlib.compress(rows)) + chunk(b'IEND', b''))


def main():
    binary = Path(sys.argv[1]).resolve(strict=True)
    with tempfile.TemporaryDirectory(prefix='nb-filecrypt-') as tmp:
        root = Path(tmp)
        data = root/'data'
        with socket.socket() as s:
            s.bind(('127.0.0.1', 0))
            host = f'127.0.0.1:{s.getsockname()[1]}'
        clean = {k: v for k, v in os.environ.items() if not k.startswith('NOVABASE_')}
        clean['NOVABASE_FILE_VERSION_FIELD'] = 'docs.doc'
        email, password = 'files@example.test', secrets.token_hex(24)
        log = root/'server.log'
        server = None

        def cli(*args, env=None, ok=True):
            done = subprocess.run([binary, *args, '--dir', data], env=env or clean, cwd=root,
                                  capture_output=True, text=True, timeout=30)
            assert (done.returncode == 0) == ok, (args, done.stdout, done.stderr)

        cli('superuser', 'upsert', email, password)
        cli('encryption', 'keygen', str(root/'first.key'))
        cli('encryption', 'keygen', str(root/'second.key'))

        def env(algorithm=None, *keys):
            out = dict(clean)
            if algorithm:
                out['NOVABASE_FILE_ENCRYPTION'] = algorithm
            if keys:
                out['NOVABASE_FILE_KEY_FILE'] = ','.join(str(root/k) for k in keys)
            return out

        def stop():
            nonlocal server
            if server:
                server.kill()
                server.wait(timeout=10)
                server = None

        def request(path, token='', body=None, method=None, content='application/json', headers=None):
            req = urllib.request.Request('http://' + host + path, data=body, method=method,
                                         headers={'Content-Type': content, 'Authorization': token, **(headers or {})})
            with urllib.request.urlopen(req, timeout=30) as res:
                return res.status, res.headers, res.read()

        def call(path, token='', body=None, method=None):
            _, _, out = request(path, token, None if body is None else json.dumps(body).encode(), method)
            return json.loads(out) if out else None

        def start(environment):
            nonlocal server
            stop()
            with log.open('ab') as out:
                server = subprocess.Popen([binary, 'serve', '--dir', data, '--http', host, '--hooksWatch=false'],
                                          env=environment, cwd=root, stdout=out, stderr=out)
            for _ in range(150):
                try:
                    return call('/api/collections/_superusers/auth-with-password',
                                body={'identity': email, 'password': password})['token']
                except OSError:
                    assert server.poll() is None, log.read_text()[-2000:]
                    time.sleep(.1)
            raise RuntimeError('server did not start')

        def upload(token, content, name, record=None):
            boundary = secrets.token_hex(12)
            form = (f'--{boundary}\r\nContent-Disposition: form-data; name="doc"; filename="{name}"\r\n'
                    'Content-Type: application/octet-stream\r\n\r\n').encode() + content + f'\r\n--{boundary}--\r\n'.encode()
            path = '/api/collections/docs/records' + (f'/{record}' if record else '')
            _, _, out = request(path, token, form, 'PATCH' if record else 'POST',
                                f'multipart/form-data; boundary={boundary}')
            saved = json.loads(out)
            return saved['id'], saved['doc']

        def url(item):
            return f'/api/files/docs/{item[0]}/{item[1]}'

        def stored(item, thumb=''):
            base = next((data/'storage').glob(f'*/{item[0]}'))
            if thumb:
                return (base/f'thumbs_{item[1]}'/f'{thumb}_{item[1]}').read_bytes()
            return (base/item[1]).read_bytes()

        def check(item, want):
            status, headers, got = request(url(item))
            assert status == 200 and got == want and int(headers['Content-Length']) == len(want), (item, len(got), len(want))
            _, headers, _ = request(url(item), method='HEAD')
            assert int(headers['Content-Length']) == len(want)
            for first, last in ((0, 9), (CHUNK - 5, CHUNK + 5), (2 * CHUNK, 2 * CHUNK + 99), (len(want) - 7, len(want) - 1)):
                if last >= len(want) or first < 0:
                    continue
                status, headers, got = request(url(item), headers={'Range': f'bytes={first}-{last}'})
                assert status == 206 and got == want[first:last + 1], (first, last, status, len(got))
                assert headers['Content-Range'] == f'bytes {first}-{last}/{len(want)}'

        def damaged(item, want):
            """A damaged file is never delivered as if it were the content."""
            try:
                _, _, got = request(url(item))
            except (urllib.error.HTTPError, http_error, OSError):
                return
            assert got != want and len(got) < len(want), len(got)

        import http.client
        http_error = http.client.HTTPException

        try:
            token = start(env())
            call('/api/collections', token, {'name': 'docs', 'type': 'base', 'listRule': '', 'viewRule': '', 'fields': [
                {'type': 'file', 'name': 'doc', 'maxSelect': 1, 'maxSize': 5 << 20, 'thumbs': ['40x40']}]})
            marker = ('private-' + secrets.token_hex(16) + '\n').encode()
            big = marker * 5000
            old = upload(token, big, 'old.txt')
            assert stored(old) == big, 'off by default means stored as is'
            stop()

            serve = ['serve', '--http', host]
            cli(*serve, env=env('aes-256-gcm'), ok=False)
            cli(*serve, env=env('rot13', 'first.key'), ok=False)
            cli(*serve, env=env('aes-256-gcm', 'missing.key'), ok=False)
            (data/'inside.key').write_bytes((root/'first.key').read_bytes())
            (data/'inside.key').chmod(0o600)
            cli(*serve, env=env('aes-256-gcm', 'data/inside.key'), ok=False)
            (data/'inside.key').unlink()

            items = {}
            for algorithm in ('aes-256-gcm', 'xchacha20-poly1305', 'aegis-256'):
                token = start(env(algorithm, 'first.key'))
                item = upload(token, big, algorithm + '.txt')
                raw = stored(item)
                assert raw.startswith(b'NBSEAL\x00\x01') and marker[:-1] not in raw, algorithm
                check(item, big)
                items[algorithm] = item
            check(old, big)

            picture = png()
            image = upload(token, picture, 'photo.png')
            assert stored(image).startswith(b'NBSEAL')
            check(image, picture)
            _, headers, thumb = request(url(image) + '?thumb=40x40')
            assert thumb.startswith(b'\x89PNG') and thumb != picture and headers['Content-Type'] == 'image/png'
            assert stored(image, '40x40').startswith(b'NBSEAL')

            # replaced content is kept in version history, encrypted there too
            item = items['aes-256-gcm']
            replaced = upload(token, b'second version ' * 100, 'next.txt', item[0])
            history = list((data/'file_versions').glob('*'))
            assert history and all(p.read_bytes().startswith(b'NBSEAL') for p in history)
            versions = call(f'/api/novabase/file-versions/{item[0]}', token)['versions']
            assert versions[0]['size'] == len(big)
            restored = call(f'/api/novabase/file-versions/{item[0]}/{versions[0]["id"]}/restore', token, {}, 'POST')
            item = (item[0], restored['file'])
            assert stored(item).startswith(b'NBSEAL')
            check(item, big)

            # new key first, old key kept; new algorithm
            token = start(env('xchacha20-poly1305', 'second.key', 'first.key'))
            fresh = upload(token, big, 'fresh.txt')
            for each in (items['aegis-256'], fresh, old):
                check(each, big)

            # encryption turned off but keys kept: still readable, new files plain
            token = start(env(None, 'second.key', 'first.key'))
            check(fresh, big)
            after = upload(token, big, 'after.txt')
            assert stored(after) == big

            # the wrong key or damage never yields content
            start(env(None, 'first.key'))
            damaged(fresh, big)
            start(env(None, 'second.key', 'first.key'))
            path = next((data/'storage').glob(f'*/{fresh[0]}'))/fresh[1]
            good = path.read_bytes()
            flipped = bytearray(good)
            flipped[len(good)//2] ^= 1
            path.write_bytes(bytes(flipped))
            damaged(fresh, big)
            path.write_bytes(good[:-500])
            damaged(fresh, big)
            path.write_bytes(good)
            check(fresh, big)

            # a backup carries the files still encrypted, and restores them
            token = start(env('aes-256-gcm', 'second.key', 'first.key'))
            call('/api/backups', token, {'name': 'files.zip'})
            import zipfile
            with zipfile.ZipFile(data/'backups'/'files.zip') as z:
                inside = [n for n in z.namelist() if n.endswith(fresh[1])]
                assert inside and z.read(inside[0]) == good
            call(f'/api/collections/docs/records/{fresh[0]}', token, method='DELETE')
            call('/api/backups/files.zip/restore', token, method='POST')
            for _ in range(150):
                time.sleep(.2)
                try:
                    check(fresh, big)
                    break
                except (OSError, AssertionError, http_error):
                    pass
            else:
                raise AssertionError('restore did not bring the file back')
            print('PASS: stored as is by default; three algorithms; ranges, thumbnails and version history; '
                  'rotation; off with old keys; wrong key and damage refused; backup and restore')
        except BaseException:
            print(log.read_text(errors='replace')[-2000:], file=sys.stderr)
            raise
        finally:
            stop()


if __name__ == '__main__':
    main()
