#!/usr/bin/env python3
"""Real NovaBase hub and spokes: verified TLS, offline writes, and hard restarts."""
from contextlib import ExitStack
from concurrent.futures import ThreadPoolExecutor
import json
import os
from pathlib import Path
import statistics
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
    count = int(sys.argv[2]) if len(sys.argv)>2 else 3
    assert 3 <= count <= 8
    with tempfile.TemporaryDirectory(prefix='nb-hub-') as temp:
        root = Path(temp)
        env = {k: v for k, v in os.environ.items() if not k.startswith('NOVABASE_')}
        env.update(NOVABASE_CDC='*', NO_PROXY='127.0.0.1')
        for i in range(1,count):
            for flow in ('HUB','SPOKE'):
                env[f'NB_TEST_{flow}_{i}']=secrets.token_urlsafe(32)
        crt, key = root/'ca.pem', root/'key.pem'
        subprocess.run(['openssl', 'req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '1',
                        '-keyout', key, '-out', crt, '-subj', '/CN=localhost',
                        '-addext', 'subjectAltName=IP:127.0.0.1'], check=True, capture_output=True)
        env['SSL_CERT_FILE'] = str(crt)
        context = ssl.create_default_context(cafile=str(crt))
        ports = []
        with ExitStack() as stack:
            for _ in range(count):
                sock=stack.enter_context(socket.socket())
                sock.bind(('127.0.0.1',0))
                ports.append(sock.getsockname()[1])
        data=[root/f'data-{i}' for i in range(count)]
        config=[root/f'config-{i}.json' for i in range(count)]
        proc, logs = [None]*count, [[] for _ in range(count)]
        email, password = 'sync-admin@example.test', secrets.token_hex(20)

        def run(i, *args):
            return subprocess.run([binary, *args, '--dir', data[i]], cwd=root,
                                  env=env, check=True, capture_output=True)

        def request(i, method, path, data=None, token='', content_type='application/json'):
            req = urllib.request.Request(f'https://127.0.0.1:{ports[i]}{path}',
                data=data, method=method, headers={'Content-Type':content_type,'Authorization':token})
            with urllib.request.urlopen(req, timeout=4, context=context) as response:
                return response.read()

        def call(i, method, path, body=None, token=''):
            result=request(i,method,path,None if body is None else json.dumps(body).encode(),token)
            return json.loads(result) if result else None

        def upload(i,path,token,content):
            boundary=secrets.token_hex(16)
            head=(f'--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="receipt.txt"\r\n'
                  'Content-Type: text/plain\r\n\r\n').encode()
            return json.loads(request(i,'PATCH',path,head+content+f'\r\n--{boundary}--\r\n'.encode(),
                                      token,'multipart/form-data; boundary='+boundary))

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

        def wait(check, why):
            deadline=time.monotonic()+30
            while time.monotonic()<deadline:
                if check():
                    return
                time.sleep(.2)
            raise RuntimeError(why)

        try:
            run(0,'superuser','upsert',email,password)
            token=[None]*count
            token[0]=start(0,False)
            collection=call(0,'POST','/api/collections',{'name':'sharednotes','type':'base',
                'fields':[{'name':f'field{i}','type':'text'} for i in range(count)]+[{'name':'title','type':'text'},{'name':'file','type':'file','maxSelect':1}]},token[0])
            records='/api/collections/sharednotes/records'
            record=call(0,'POST',records,{'title':'start'},token[0])
            path=records+'/'+record['id']
            stop(0)
            members=[{'node':f'smoke-hub-member-{i}', 'epoch':f'smoke-hub-epoch-{i}'} for i in range(count)]
            for i in range(count):
                if i:
                    shutil.copytree(data[0],data[i])
                links={}
                for j in range(1,count) if i==0 else [0]:
                    edge=i or j
                    mine,theirs=('HUB','SPOKE') if i==0 else ('SPOKE','HUB')
                    links[j]={'origin':f'https://127.0.0.1:{ports[j]}',
                              'inboundTokenEnv':f'NB_TEST_{mine}_{edge}',
                              'outboundTokenEnv':f'NB_TEST_{theirs}_{edge}'}
                c={**members[i],'slot':i,'members':members,'links':links,
                   'collections':{collection['id']:[f'field{n}' for n in range(count)]+['title','file']}}
                config[i].write_text(json.dumps(c))
                c['baselineDigest']=json.loads(run(i,'instance-sync','fingerprint',config[i]).stdout)['digest']
                config[i].write_text(json.dumps(c))
            assert len({json.loads(p.read_text())['baselineDigest'] for p in config})==1
            # Make all writes before any participant can see another's edit.
            for i in range(count):
                token[i]=start(i,True)
                call(i,'PATCH',path,{f'field{i}':f'value-{i}','title':f'title-{i}'},token[i])
                stop(i,hard=True)
            last=count-1
            content=b'attachment written at the disconnected spoke\n'
            token[last]=start(last,True)
            filename=upload(last,path,token[last],content)['file']
            stop(last,hard=True)
            # Keep the last spoke offline and prove other peers converge anyway.
            with ThreadPoolExecutor(count-1) as pool:
                for i,t in enumerate(pool.map(lambda i: start(i,True),range(last))):
                    token[i]=t
            def agreed(nodes,slots):
                return all(all(row[f'field{k}']==f'value-{k}' for k in slots)
                           for row in (call(i,'GET',path,token=token[i]) for i in nodes))
            wait(lambda:agreed(range(last),range(last)),'one offline spoke blocked another')
            stop(0,hard=True)
            token[0]=start(0,True)
            token[last]=start(last,True)
            wait(lambda:agreed(range(count),range(count)),'offline edits did not converge after restart')
            get_file=f'/api/files/{collection["id"]}/{record["id"]}/{filename}'
            wait(lambda:all(call(i,'GET',path,token=token[i])['file']==filename for i in range(count)),
                 'offline file did not reach all nodes')
            assert all(request(i,'GET',get_file,token=token[i])==content for i in range(count))
            admin=f'/api/novabase/instance-sync/v1/admin/conflicts/{collection["id"]}'
            def conflicts(i):
                return call(i,'GET',admin,token=token[i])['items']
            wait(lambda:all(len(conflicts(i))==1 and sum(v is not None for v in conflicts(i)[0]['fields']['title']['live'])==count for i in range(count)),
                 'concurrent versions were not retained on all participants')
            conflict=conflicts(0)[0]
            call(0,'POST',admin+'/'+record['id'],{'revision':conflict['revision'],'choices':{'title':last}},token[0])
            wait(lambda:all(call(i,'GET',path,token=token[i])['title']==f'title-{last}' and not conflicts(i) for i in range(count)),
                 'resolution did not converge')
            def drained():
                for i in range(count):
                    with sqlite3.connect(data[i]/'data.db',timeout=2) as db:
                        if db.execute('SELECT COUNT(*) FROM _nb_instance_outbox').fetchone()!=(0,):
                            return False
                return True
            wait(drained,'acknowledged windows were not pruned')
            if '--bulk' in sys.argv[3:]:
                stop(last,hard=True)
                n=1000
                lat=[]
                def insert(j):
                    t=time.monotonic()
                    call(1,'POST',records,{'title':f'bulk-{j}'},token[1])
                    lat.append((time.monotonic()-t)*1000)
                started=time.monotonic()
                with ThreadPoolExecutor(8) as pool:
                    list(pool.map(insert,range(n)))
                writes=n/(time.monotonic()-started)
                def complete(nodes):
                    return all(call(i,'GET',records+'?perPage=1',token=token[i])['totalItems']==n+1 for i in nodes)
                wait(lambda:complete(range(last)), 'connected spokes did not receive bulk writes')
                live_delay=time.monotonic()-started
                token[last]=start(last,True)
                restarted=time.monotonic()
                wait(lambda:complete([last]),'offline spoke did not catch up')
                q=statistics.quantiles(lat,n=100)
                print(f'{count} nodes: {writes:.0f} committed writes/s, p50/p95/p99 {q[49]:.2f}/{q[94]:.2f}/{q[98]:.2f} ms, '
                      f'{live_delay:.2f}s from first write to connected convergence, {time.monotonic()-restarted:.2f}s to catch up after restart')
                wait(drained,'bulk windows not pruned')
            detached=root/'recovery.db'
            run(0,'instance-sync','recovery-snapshot',detached)
            with sqlite3.connect(detached) as db:
                assert db.execute('PRAGMA integrity_check').fetchone()==('ok',)
                assert db.execute("SELECT count(*) FROM sqlite_master WHERE name GLOB '_nb_instance_*'").fetchone()==(0,)
                assert db.execute('SELECT title FROM sharednotes').fetchone()==(f'title-{last}',)
            print(f'PASS: {count} real TLS processes; isolated writes, hard restarts, independent catch-up, file bytes, all conflict values retained, resolution, spool drain and detached recovery')
        except BaseException:
            for paths in logs:
                for path in paths:
                    print(path.name, path.read_text(errors='replace')[-3000:], file=sys.stderr)
            raise
        finally:
            for i in range(count):
                stop(i)


if __name__ == '__main__':
    main()
