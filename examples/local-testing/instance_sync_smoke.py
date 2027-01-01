#!/usr/bin/env python3
"""Two actual NovaBase processes, verified TLS, offline writes, hard restart."""
from concurrent.futures import ThreadPoolExecutor
import json
import os
from pathlib import Path
import secrets
import shutil
import socket
import sqlite3
import ssl
import subprocess
import sys
import tempfile
import time
import urllib.request


def main():
    binary = Path(sys.argv[1]).resolve(strict=True)
    with tempfile.TemporaryDirectory(prefix='nb-pair-') as temp:
        root = Path(temp)
        env = {k: v for k, v in os.environ.items() if not k.startswith('NOVABASE_')}
        env.update(NOVABASE_CDC='*', NB_TEST_LEFT=secrets.token_urlsafe(32),
                   NB_TEST_RIGHT=secrets.token_urlsafe(32), NO_PROXY='127.0.0.1')
        crt, key = root/'ca.pem', root/'key.pem'
        subprocess.run(['openssl', 'req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '1',
                        '-keyout', key, '-out', crt, '-subj', '/CN=localhost',
                        '-addext', 'subjectAltName=IP:127.0.0.1'], check=True, capture_output=True)
        env['SSL_CERT_FILE'] = str(crt)
        context = ssl.create_default_context(cafile=str(crt))
        ports = []
        with socket.socket() as a, socket.socket() as b:
            for sock in (a, b):
                sock.bind(('127.0.0.1', 0))
                ports.append(sock.getsockname()[1])
        data = [root/'left', root/'right']
        config = [root/'left.json', root/'right.json']
        proc, logs = [None, None], [[], []]
        email, password = 'sync-admin@example.test', secrets.token_hex(20)

        def run(i, *args):
            return subprocess.run([binary, *args, '--dir', data[i]], cwd=root,
                                  env=env, check=True, capture_output=True)

        def call(i, method, path, body=None, token=''):
            request = urllib.request.Request(f'https://127.0.0.1:{ports[i]}{path}',
                data=None if body is None else json.dumps(body).encode(), method=method,
                headers={'Content-Type': 'application/json', 'Authorization': token})
            with urllib.request.urlopen(request, timeout=3, context=context) as response:
                return json.load(response)

        def stop(i, hard=False):
            p = proc[i]
            if not p:
                return
            p.kill() if hard else p.terminate()
            try:
                p.wait(timeout=8)
            except subprocess.TimeoutExpired:
                p.kill()
                p.wait()
            proc[i] = None

        def start(i, paired):
            local = dict(env)
            if paired:
                local['NOVABASE_INSTANCE_SYNC_CONFIG'] = str(config[i])
            path = root/f'node-{i}-{len(logs[i])}.log'
            logs[i].append(path)
            with path.open('wb') as log:
                p = subprocess.Popen([binary, 'serve', '--dir', data[i], '--hooksWatch=false',
                   '--https', f'127.0.0.1:{ports[i]}', '--tls-cert-file', crt,
                   '--tls-key-file', key], cwd=root, env=local, stdout=log, stderr=subprocess.STDOUT)
            proc[i] = p
            deadline = time.monotonic() + 12
            while time.monotonic() < deadline and p.poll() is None:
                try:
                    call(i, 'GET', '/api/health')
                    return call(i, 'POST', '/api/collections/_superusers/auth-with-password',
                                {'identity': email, 'password': password})['token']
                except OSError:
                    time.sleep(.1)
            raise RuntimeError(f'NovaBase node {i} never became healthy via verified TLS')

        try:
            run(0, 'superuser', 'upsert', email, password)
            admin = start(0, False)
            collection = call(0, 'POST', '/api/collections', {'name':'sharednotes', 'type':'base',
                'fields':[{'name':'title','type':'text'},{'name':'body','type':'text'}]}, admin)
            path = '/api/collections/sharednotes/records'
            record = call(0, 'POST', path, {'title':'start title','body':'start body'}, admin)
            path += '/' + record['id']
            stop(0)
            shutil.copytree(data[0], data[1])
            nodes = ['smoke-instance-left', 'smoke-instance-right']
            credentials = ['NB_TEST_LEFT', 'NB_TEST_RIGHT']
            for i in range(2):
                c = {'node':nodes[i], 'epoch':nodes[i]+'-epoch', 'slot':i,
                     'peer':nodes[1-i], 'peerEpoch':nodes[1-i]+'-epoch',
                     'peerOrigin':f'https://127.0.0.1:{ports[1-i]}',
                     'collections':{collection['id']:['title','body']},
                     'inboundTokenEnv':credentials[i], 'outboundTokenEnv':credentials[1-i]}
                config[i].write_text(json.dumps(c))
                c['baselineDigest'] = json.loads(run(i,'instance-sync','fingerprint',config[i]).stdout)['digest']
                config[i].write_text(json.dumps(c))
            assert json.loads(config[0].read_text())['baselineDigest'] == json.loads(config[1].read_text())['baselineDigest']
            if '--burst' in sys.argv[2:]:
                # The peer stays away long enough for delivery retries to slow to a
                # minute, then the node takes more than one window of writes.
                token = start(0, True)
                records = '/api/collections/sharednotes/records'
                call(0, 'PATCH', path, {'title': 'pending before burst'}, token)
                time.sleep(65)
                with ThreadPoolExecutor(8) as pool:
                    list(pool.map(lambda n: call(0, 'POST', records, {'title': f'burst-{n}', 'body': 'x' * 4900}, token), range(4200)))
                right = start(1, True)
                deadline = time.monotonic() + 150
                while call(1, 'GET', records + '?perPage=1', token=right)['totalItems'] != 4201:
                    if time.monotonic() > deadline:
                        raise RuntimeError('offline burst never reached the peer')
                    time.sleep(1)
                print('PASS: 4,200 records (about 20 MiB) written while the peer was offline all reached it')
                return
            token = start(0, True)
            call(0, 'PATCH', path, {'title':'left offline edit'}, token)
            stop(0, hard=True)
            right = start(1, True)
            call(1, 'PATCH', path, {'body':'right offline edit'}, right)
            left = start(0, True)
            deadline = time.monotonic()+12
            while time.monotonic()<deadline:
                rows = [call(i, 'GET', path, token=t) for i, t in enumerate((left, right))]
                if all(r['title']=='left offline edit' and r['body']=='right offline edit' for r in rows):
                    break
                time.sleep(.1)
            else:
                raise RuntimeError('offline process edits did not converge after hard restart')
            detached = root/'recovery.db'
            run(0,'instance-sync','recovery-snapshot',detached)
            with sqlite3.connect(detached) as db:
                assert db.execute('PRAGMA integrity_check').fetchone()==('ok',)
                assert db.execute("SELECT count(*) FROM sqlite_master WHERE name GLOB '_nb_instance_*'").fetchone()==(0,)
                assert db.execute('SELECT title,body FROM sharednotes').fetchone()==('left offline edit','right offline edit')
            print('PASS: two process verified TLS, matching logical baseline, offline writes, hard restart, convergence, detached integrity and data')
        except BaseException:
            for paths in logs:
                for path in paths:
                    print(path.name, path.read_text(errors='replace')[-3000:], file=sys.stderr)
            raise
        finally:
            stop(0)
            stop(1)


if __name__ == '__main__':
    main()
