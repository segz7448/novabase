#!/usr/bin/env python3
"""Real NovaBase elected hub with delayed links, as between distant regions."""
from contextlib import ExitStack
import json
import os
import queue
import threading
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
import urllib.error
import urllib.request


def delayed(target, delay):
    """Forward TCP to a local port, holding each chunk for a fixed time."""
    server=socket.socket(); server.bind(('127.0.0.1',0)); server.listen(128)
    def pump(src,dst):
        held=queue.Queue()
        def send():
            while True:
                due,chunk=held.get()
                time.sleep(max(0,due-time.monotonic()))
                try:
                    if not chunk: dst.shutdown(socket.SHUT_WR); return
                    dst.sendall(chunk)
                except OSError: return
        threading.Thread(target=send,daemon=True).start()
        while True:
            try: chunk=src.recv(65536)
            except OSError: chunk=b''
            held.put((time.monotonic()+delay,chunk))
            if not chunk: return
    def accept():
        while True:
            client,_=server.accept()
            try: upstream=socket.create_connection(('127.0.0.1',target))
            except OSError: client.close(); continue
            threading.Thread(target=pump,args=(client,upstream),daemon=True).start()
            threading.Thread(target=pump,args=(upstream,client),daemon=True).start()
    threading.Thread(target=accept,daemon=True).start()
    return server.getsockname()[1]


def main():
    binary = Path(sys.argv[1]).resolve(strict=True)
    count = 4
    delay = float(sys.argv[2])/1000 if len(sys.argv)>2 else 0.15
    with tempfile.TemporaryDirectory(prefix='nb-hub-') as temp:
        root = Path(temp)
        env = {k: v for k, v in os.environ.items() if not k.startswith('NOVABASE_')}
        env.update(NOVABASE_CDC='*', NO_PROXY='127.0.0.1')
        for i in range(count+1):
            for j in range(count+1):
                if i!=j:env[f'NB_TEST_{i}_{j}']=secrets.token_urlsafe(32)
        crt, key = root/'ca.pem', root/'key.pem'
        subprocess.run(['openssl', 'req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '1',
                        '-keyout', key, '-out', crt, '-subj', '/CN=localhost',
                        '-addext', 'subjectAltName=IP:127.0.0.1'], check=True, capture_output=True)
        env['SSL_CERT_FILE'] = str(crt)
        context = ssl.create_default_context(cafile=str(crt))
        ports = []
        with ExitStack() as stack:
            for _ in range(count+1):
                sock=stack.enter_context(socket.socket())
                sock.bind(('127.0.0.1',0))
                ports.append(sock.getsockname()[1])
        data=[root/f'data-{i}' for i in range(count+1)]
        config=[root/f'config-{i}.json' for i in range(count+1)]
        proc, logs = [None]*(count+1), [[] for _ in range(count+1)]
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
            token=[None]*(count+1)
            token[0]=start(0,False)
            collection=call(0,'POST','/api/collections',{'name':'sharednotes','type':'base',
                'fields':[{'name':f'field{i}','type':'text'} for i in range(count)]+[{'name':'title','type':'text'},{'name':'file','type':'file','maxSelect':1},
                    {'name':'hits','type':'number','onlyInt':True},{'name':'tags','type':'select','maxSelect':4,'values':['a','b','c','d']}]},token[0])
            records='/api/collections/sharednotes/records'
            record=call(0,'POST',records,{'title':'start'},token[0])
            path=records+'/'+record['id']
            stop(0)
            proxies=[delayed(ports[j],delay) for j in range(count+1)]
            members=[{'node':f'smoke-hub-member-{i}', 'epoch':f'smoke-hub-epoch-{i}'} for i in range(count)]
            for i in range(count):
                if i:
                    shutil.copytree(data[0],data[i])
                links={}
                for j in range(count):
                    if i==j or i>=3 and j>=3:continue
                    links[j]={'origin':f'https://127.0.0.1:{proxies[j]}',
                              'inboundTokenEnv':f'NB_TEST_{j}_{i}',
                              'outboundTokenEnv':f'NB_TEST_{i}_{j}'}
                if i<3:  # a spare link on each voter for slot 4
                    links[count]={'origin':f'https://127.0.0.1:{proxies[count]}',
                                  'inboundTokenEnv':f'NB_TEST_{count}_{i}','outboundTokenEnv':f'NB_TEST_{i}_{count}'}
                c={**members[i],'slot':i,'members':members,'links':links,'failover':True,
                   'collections':{collection['id']:[f'field{n}' for n in range(count)]+['title','file','hits','tags']},
                   'crdt':{collection['id']:{'hits':'counter','tags':'set'}}}
                config[i].write_text(json.dumps(c))
                c['baselineDigest']=json.loads(run(i,'instance-sync','fingerprint',config[i]).stdout)['digest']
                config[i].write_text(json.dumps(c))
            assert len({json.loads(p.read_text())['baselineDigest'] for p in config[:count]})==1
            pristine=root/'pristine'
            shutil.copytree(data[0],pristine)   # the untouched starting copy
            for i in range(count):token[i]=start(i,True)
            admin='/api/novabase/instance-sync/v1/admin/election'
            def view(i):return call(i,'GET',admin,token=token[i])['observedLeaderSlot']
            def leader(excluded=()):
                seen={view(i) for i in range(3) if i not in excluded}
                return seen.pop() if len(seen)==1 and None not in seen and seen.isdisjoint(excluded) else None
            def value(i,key):return call(i,'GET',path,token=token[i])[key]
            wait(lambda:leader() is not None,'no hub over a slow link')
            hub=leader()
            # Writes keep flowing and the hub does not flap while they do.
            started=time.monotonic(); changes=0; n=0
            while time.monotonic()-started<15:
                for i in range(count): call(i,'PATCH',path,{f'field{i}':f'r{n}'},token[i])
                changes+=sum(view(i)!=hub for i in range(3)); n+=1
                time.sleep(.5)
            assert changes==0, f'hub was lost or replaced {changes} times under {delay*1000:.0f} ms one-way delay'
            begun=time.monotonic()
            wait(lambda:all(value(i,f'field{j}')==f'r{n-1}' for i in range(count) for j in range(count)), 'slow group never converged')
            caught=time.monotonic()-begun
            stop(hub,hard=True); begun=time.monotonic()
            wait(lambda:leader((hub,)) is not None,'no replacement hub over a slow link')
            elected=time.monotonic()-begun
            call(3,'PATCH',path,{'field3':'after slow failover'},token[3])
            wait(lambda:all(value(i,'field3')=='after slow failover' for i in range(count) if i!=hub), 'replacement hub did not deliver')
            print(f'PASS: {delay*1000:.0f} ms one-way delay; hub stable for {n} write rounds; converged {caught:.1f}s after last write; replacement agreed in {elected:.1f}s')
        except BaseException:
            for paths in logs:
                for path in paths:
                    print(path.name, path.read_text(errors='replace')[-3000:], file=sys.stderr)
            raise
        finally:
            for i in range(count+1):
                stop(i)


if __name__ == '__main__':
    main()
