#!/usr/bin/env python3
"""Real-server smoke for frontend releases, cache, variants, and redirects."""
import argparse
import http.client
import io
import json
import os
from pathlib import Path
import secrets
import socket
import struct
import subprocess
import tempfile
import time
import zipfile
import zlib


def require(value, message):
    if not value:
        raise AssertionError(message)


def png():
    def chunk(name, data):
        return struct.pack('>I', len(data)) + name + data + struct.pack('>I', zlib.crc32(name + data))
    return b'\x89PNG\r\n\x1a\n' + chunk(b'IHDR', struct.pack('>IIBBBBB', 16, 8, 8, 2, 0, 0, 0)) + chunk(b'IDAT', zlib.compress((b'\0' + b'\x20\x60\xe0' * 16) * 8)) + chunk(b'IEND', b'')


def bundle(version, extras=()):
    buffer = io.BytesIO()
    with zipfile.ZipFile(buffer, 'w', compression=zipfile.ZIP_DEFLATED) as archive:
        archive.writestr('index.html', '<html><h1>' + version + '</h1><script>console.log(123)</script></html>')
        archive.writestr('404.html', '<html><h1>Missing from ' + version + '</h1><form action="./"><label>Search<input name="q"></label></form></html>')
        archive.writestr('catalog.html', 'catalog ' + version)
        archive.writestr('guarded.html', 'guarded ' + version)
        archive.writestr('private.html', 'private ' + version)
        archive.writestr('photo.png', png())
        for path, payload in extras:
            archive.writestr(path, payload)
    return buffer.getvalue()


def run(binary):
    public = 'content.novabase.test'
    prefix = '/api/novabase/web'
    site = '/sites/shop'
    env = {**os.environ, 'NOVABASE_FRONTEND_HOST': public}
    with tempfile.TemporaryDirectory(prefix='novabase-frontend-') as tmp:
        db = Path(tmp) / 'db'
        policy = Path(tmp) / 'request-policy.json'
        policy.write_text(json.dumps({'firewall': [{'id': 'uncached-guarded-asset', 'action': 'allow', 'match': {'hosts': [public], 'paths': ['/sites/shop/guarded.html']}}]}), encoding='utf-8')
        env['NOVABASE_REQUEST_POLICY'] = str(policy)
        email, password = 'web-admin@example.test', secrets.token_hex(24)
        subprocess.run([binary, '--dir', str(db), 'superuser', 'upsert', email, password], check=True, env=env, capture_output=True)
        with socket.socket() as probe:
            probe.bind(('127.0.0.1', 0))
            port = probe.getsockname()[1]
        log = Path(tmp) / 'server.log'
        token = ''

        def request(method, route, status=200, payload=None, auth=False, host=None, headers=None):
            h = dict(headers or {})
            if auth:
                h['Authorization'] = token
            if host:
                h['Host'] = host
            if isinstance(payload, (dict, list)):
                h['Content-Type'] = 'application/json'
                payload = json.dumps(payload).encode()
            elif isinstance(payload, bytes):
                h['Content-Type'] = 'application/zip'
            conn = http.client.HTTPConnection('127.0.0.1', port, timeout=10)
            try:
                conn.request(method, route, body=payload, headers=h)
                res = conn.getresponse()
                data = res.read()
                require(res.status == status, f'{method} {route}: expected {status}, got {res.status}: {data[:220]!r}')
                return data, res.headers
            finally:
                conn.close()

        def json_request(*args, **kwargs):
            return json.loads(request(*args, **kwargs)[0])

        def start_server(log_target):
            proc = subprocess.Popen([binary, '--dir', str(db), 'serve', '--http', f'127.0.0.1:{port}'], env=env, stdout=log_target, stderr=log_target)
            try:
                for _ in range(100):
                    require(proc.poll() is None, 'test server exited')
                    try:
                        request('GET', '/api/health')
                        return proc
                    except OSError:
                        time.sleep(.05)
                raise RuntimeError('test server startup timed out')
            except BaseException:
                proc.terminate()
                proc.wait(timeout=10)
                raise

        with log.open('wb') as log_target:
            proc = start_server(log_target)
            try:
                token = json_request('POST', '/api/collections/_superusers/auth-with-password', payload={'identity': email, 'password': password})['token']
                request('GET', prefix, 401)
                request('GET', prefix, 404, auth=True, host=public)
                request('GET', '/_/', 404, host=public)
                request('GET', '/api/health', 404, host=public)
                request('POST', site + '/', 404, host=public)
                request('GET', site + '/', 404)
                settings = {
                    'spa': True,
                    'notFoundPage': '/404.html',
                    'cache': [{'path': '/', 'subtree': True, 'ttl': 60}, {'path': '/private.html', 'ttl': 0}],
                    'redirects': [{'from': '/old', 'to': '/catalog.html', 'code': 308, 'keepQuery': True}],
                    'images': [{'name': 'phone', 'width': 8, 'height': 4, 'fit': 'cover', 'format': 'auto', 'quality': 73}],
                }
                request('POST', prefix, 400, {'name': 'shop'}, auth=True)
                request('POST', prefix, payload={'name': 'shop', 'settings': settings}, auth=True)
                request('POST', prefix, 400, {'name': 'shop', 'settings': {'notFoundPage':'//not-owned.example/404.html'}}, auth=True)
                for redirects in ([{'from': '/x', 'to': '//evil.example', 'code': 302}], [{'from': '/x', 'to': '/y', 'code': 302}, {'from': '/y', 'to': '/x', 'code': 302}]):
                    request('POST', prefix, 400, {'name': 'shop', 'settings': {'redirects': redirects}}, auth=True)
                request('POST', prefix + '/shop/releases', 400, bundle('bad', [('../outside.txt', 'no')]), auth=True)
                request('POST', prefix + '/shop/releases', 400, bundle('bad', [('CATALOG.HTML', 'no')]), auth=True)
                request('POST', prefix + '/shop/releases', 400, bundle('bad', [('assets/.env.local', 'no')]), auth=True)
                r1 = json_request('POST', prefix + '/shop/releases', 201, bundle('first'), auth=True, headers={'X-Nova-Release-Label': 'first'})
                r2 = json_request('POST', prefix + '/shop/releases', 201, bundle('second'), auth=True)
                request('GET', site + '/', 404, host=public)
                request('POST', prefix + '/shop/activate', 400, {}, auth=True)
                request('POST', prefix + '/shop/activate', payload={'release': r1['id']}, auth=True)
                request('DELETE', prefix + '/shop/releases/' + r1['id'], 400, auth=True)
                _, h = request('GET', site + '/old?ref=a%20b', 308, host=public)
                require(h['Location'] == site + '/catalog.html?ref=a+b', 'wrong redirect destination or query')
                preview = json_request('POST', prefix + '/shop/preview', payload={'path': '/old'}, auth=True)
                require(preview['redirectCode'] == 308 and preview['redirectTo'] == '/catalog.html', 'bad preview')
                sim = json_request('POST', '/api/request-policy/simulate', payload={'host': public, 'path': site + '/catalog.html', 'method': 'GET', 'site': 'shop', 'sitePath': '/catalog.html'}, auth=True)
                adapters = sim['adapters']
                require(adapters[0]['decision']['nominalCacheTTL'] == 60, 'frontend simulator did not use stored cache rule')
                _, h = request('GET', site + '/guarded.html', host=public)
                require(h['X-Nova-Cache'] == 'BYPASS' and 'no-store' in h['Cache-Control'], 'route firewall did not suppress shared frontend caching')
                body, h = request('GET', site + '/catalog.html', host=public)
                require(body == b'catalog first' and h['X-Nova-Cache'] == 'MISS', 'expected fresh first release')
                _, h = request('GET', site + '/catalog.html', host=public)
                require(h['X-Nova-Cache'] == 'HIT', 'cache did not hit')
                request('GET', site + '/catalog.html', 304, host=public, headers={'If-None-Match': h['ETag']})
                _, h = request('GET', site + '/catalog.html', host=public, headers={'Cookie': 'private=1'})
                require(h['X-Nova-Cache'] == 'BYPASS' and h['Cache-Control'] == 'no-store', 'credential-bearing fetch cached')
                _, h = request('GET', site + '/private.html', host=public)
                require(h['X-Nova-Cache'] == 'BYPASS', 'most-specific bypass ignored')
                request('POST', prefix + '/shop/purge', payload={}, auth=True)
                _, h = request('HEAD', site + '/catalog.html', host=public)
                require(h['X-Nova-Cache'] == 'MISS', 'purge did not remove the entry')
                data, h = request('GET', site + '/photo.png?variant=phone', host=public, headers={'Accept': 'image/webp'})
                require(data.startswith(b'RIFF') and data[8:12] == b'WEBP' and h['Content-Type'] == 'image/webp' and h['Vary'] == 'Accept', 'did not encode WebP')
                data, h = request('GET', site + '/photo.png?variant=phone', host=public, headers={'Accept': 'image/webp;q=0,image/jpeg'})
                require(data.startswith(b'\xff\xd8') and h['Content-Type'] == 'image/jpeg', 'did not respect image negotiation')
                request('GET', site + '/photo.png?variant=missing', 404, host=public)
                request('GET', site + '/catalog.html?variant=phone', 400, host=public)
                data, _ = request('GET', site + '/client/route', host=public, headers={'Accept': 'text/html'})
                require(b'first' in data, 'SPA fallback missed active release')
                data, h = request('GET', site + '/missing.html', 404, host=public)
                require(b'Missing from first' in data and b'name="q"' in data and h['Cache-Control'] == 'no-store', 'branded page did not preserve a real uncached 404')
                head_body, h = request('HEAD', site + '/missing.html', 404, host=public)
                require(not head_body and h['Content-Length'] == str(len(data)), 'branded 404 HEAD semantics incorrect')
                _, head = request('HEAD', site + '/', host=public)
                html_etag = head['ETag']
                guard = '/api/novabase/script-guard/shop'
                request('PUT', guard, payload={'mode': 'enforce', 'approved': []}, auth=True)
                _, head = request('HEAD', site + '/', host=public, headers={'If-None-Match': html_etag})
                require('nonce-' in head['Content-Security-Policy'] and head['Cache-Control'] == 'no-store' and not head.get('ETag'), 'HTML enforcement did not suppress stale conditional caching')
                data, head = request('GET', site + '/client/another', host=public, headers={'Accept': 'text/html'})
                require('nonce-' in head['Content-Security-Policy'] and b'<script>console.log(123)</script>' in data and b'<script nonce=' not in data, 'SPA fallback bypassed script protection')
                request('DELETE', guard, 204, auth=True)
                request('POST', prefix + '/shop/activate', payload={'release': r2['id']}, auth=True)
                data, _ = request('GET', site + '/catalog.html', host=public)
                require(data == b'catalog second', 'stale after publish')
                request('POST', prefix + '/shop/activate', payload={'release': r1['id']}, auth=True)
                data, _ = request('GET', site + '/catalog.html', host=public)
                require(data == b'catalog first', 'rollback did not restore first release')
                proc.terminate()
                proc.wait(timeout=10)
                proc = start_server(log_target)
                data, _ = request('GET', site + '/catalog.html', host=public)
                require(data == b'catalog first', 'active release did not survive restart')
                request('POST', prefix + '/shop/activate', payload={'release': ''}, auth=True)
                request('GET', site + '/', 404, host=public)
                request('DELETE', prefix + '/shop', 204, auth=True)
                require(not json_request('GET', prefix, auth=True)['sites'], 'site was not removed')
                require('panic' not in log.read_text(errors='replace').lower(), 'test server logged a panic')
            except BaseException:
                print(log.read_text(errors='replace')[-4500:])
                raise
            finally:
                if proc.poll() is None:
                    proc.terminate()
                    proc.wait(timeout=10)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('binary')
    args = parser.parse_args()
    run(str(Path(args.binary).resolve()))
    print('PASS: isolated host, release persistence/rollback, cache, WebP and redirects')
