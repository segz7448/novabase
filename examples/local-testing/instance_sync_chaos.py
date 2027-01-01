#!/usr/bin/env python3
"""Two paired NovaBase processes, writes on both sides, random hard kills, exact convergence.

Usage: instance_sync_chaos.py BINARY [ROUNDS] [SEED]. Each side writes its own
field of shared records and creates records of its own, so no conflict or lost
write is acceptable. Linux, needs openssl. Process kills only, no power loss.
"""
import json, os, random, secrets, shutil, socket, ssl, subprocess, sys, tempfile, threading, time, urllib.request
from pathlib import Path
from urllib.error import HTTPError
import http.client

binary = Path(sys.argv[1]).resolve(strict=True)
ROUNDS = int(sys.argv[2]) if len(sys.argv) > 2 else 20
SEED = int(sys.argv[3]) if len(sys.argv) > 3 else 1
rng = random.Random(SEED)
NET = (OSError, http.client.HTTPException)
with tempfile.TemporaryDirectory(prefix='nb-chaos-') as temp:
    root = Path(temp)
    env = {'HOME': temp, 'TMPDIR': temp, 'NOVABASE_CDC': '*', 'NB_L': secrets.token_urlsafe(32), 'NB_R': secrets.token_urlsafe(32), 'NO_PROXY': '127.0.0.1'}
    crt, key = root/'ca.pem', root/'key.pem'
    subprocess.run(['openssl','req','-x509','-newkey','rsa:2048','-nodes','-days','1','-keyout',key,'-out',crt,'-subj','/CN=localhost','-addext','subjectAltName=IP:127.0.0.1'], check=True, capture_output=True)
    env['SSL_CERT_FILE'] = str(crt)
    ctx = ssl.create_default_context(cafile=str(crt))
    socks = [socket.socket() for _ in range(2)]
    for s in socks: s.bind(('127.0.0.1', 0))
    ports = [s.getsockname()[1] for s in socks]
    for s in socks: s.close()
    data = [root/'l', root/'r']; cfg = [root/'l.json', root/'r.json']; proc = [None, None]
    email, password = 'chaos@example.test', secrets.token_hex(20)
    def run(i, *a): return subprocess.run([binary, *a, '--dir', data[i]], cwd=root, env=env, check=True, capture_output=True)
    def call(i, m, path, body=None, token=''):
        r = urllib.request.Request(f'https://127.0.0.1:{ports[i]}{path}', data=None if body is None else json.dumps(body).encode(), method=m,
            headers={'Content-Type':'application/json','Authorization':token,'Cache-Control':'no-cache'})
        with urllib.request.urlopen(r, timeout=5, context=ctx) as x:
            raw = x.read(); return json.loads(raw) if raw else None
    def start(i, paired=True):
        e = dict(env)
        if paired: e['NOVABASE_INSTANCE_SYNC_CONFIG'] = str(cfg[i])
        with (root/f'{i}.log').open('ab') as log:
            p = subprocess.Popen([binary,'serve','--dir',data[i],'--hooksWatch=false','--https',f'127.0.0.1:{ports[i]}','--tls-cert-file',crt,'--tls-key-file',key], cwd=root, env=e, stdout=log, stderr=log)
        proc[i] = p
        end = time.monotonic() + 20
        while time.monotonic() < end and p.poll() is None:
            try:
                return call(i,'POST','/api/collections/_superusers/auth-with-password',{'identity':email,'password':password})['token']
            except NET: time.sleep(.1)
        raise RuntimeError(f'node {i} did not become healthy: ' + (root/f'{i}.log').read_text(errors='replace')[-1500:])
    try:
        run(0,'superuser','upsert',email,password)
        t = start(0, False)
        col = call(0,'POST','/api/collections',{'name':'notes','type':'base','fields':[{'name':'title','type':'text'},{'name':'body','type':'text'}]}, t)
        base = '/api/collections/notes/records'
        shared = [call(0,'POST',base,{'title':'t0','body':'b0'},t)['id'] for _ in range(20)]
        proc[0].terminate(); proc[0].wait(timeout=15)
        shutil.copytree(data[0], data[1])
        names = ['chaos-instance-left','chaos-instance-right']; creds = ['NB_L','NB_R']
        for i in range(2):
            c = {'node':names[i],'epoch':names[i]+'-epoch','slot':i,'peer':names[1-i],'peerEpoch':names[1-i]+'-epoch','peerOrigin':f'https://127.0.0.1:{ports[1-i]}',
                 'collections':{col['id']:['title','body']},'inboundTokenEnv':creds[i],'outboundTokenEnv':creds[1-i]}
            cfg[i].write_text(json.dumps(c)); c['baselineDigest'] = json.loads(run(i,'instance-sync','fingerprint',cfg[i]).stdout)['digest']; cfg[i].write_text(json.dumps(c))
        tok = [start(0), start(1)]
        field = ['title','body']
        acked = [{}, {}]      # side -> record -> last acknowledged counter
        tried = [{}, {}]      # side -> record -> highest counter sent
        created = [set(), set()]
        counter = [0, 0]; stop = threading.Event(); errors = []
        def writer(i):
            w = random.Random(SEED*10+i)
            while not stop.is_set():
                counter[i] += 1; n = counter[i]
                try:
                    if w.random() < .25:
                        rid = f'{"lr"[i]}{n:014d}'
                        call(i,'POST',base,{'id':rid,'title':f'new-{n}','body':f'new-{n}'},tok[i]); created[i].add(rid)
                    else:
                        rid = w.choice(shared); tried[i][rid] = n
                        call(i,'PATCH',f'{base}/{rid}',{field[i]:f'{field[i]}-{n}'},tok[i]); acked[i][rid] = n
                except HTTPError as e:
                    errors.append(f'side {i} HTTP {e.code} {e.read()[:200]}'); time.sleep(.2)
                except NET:
                    time.sleep(.05)
                time.sleep(.01)
        threads = [threading.Thread(target=writer, args=(i,)) for i in range(2)]
        for th in threads: th.start()
        kills = 0
        try:
            for round_ in range(ROUNDS):
                time.sleep(rng.uniform(.3, 2.5))
                victims = rng.choice([[0],[1],[0,1]])
                for v in victims:
                    assert proc[v].poll() is None, f'node {v} exited on its own'
                    proc[v].kill(); proc[v].wait(); kills += 1
                time.sleep(rng.uniform(0, 2))
                for v in victims: tok[v] = start(v)
        finally:
            stop.set()
            for th in threads: th.join()
        def rows(i):
            out, page = {}, 1
            while True:
                r = call(i,'GET',f'{base}?perPage=500&page={page}&sort=id',token=tok[i])
                for x in r['items']: out[x['id']] = (x['title'], x['body'])
                if page >= r['totalPages']: return out
                page += 1
        end = time.monotonic() + 150
        while True:
            a, b = rows(0), rows(1)
            if a == b: break
            if time.monotonic() > end:
                diff = [k for k in set(a)|set(b) if a.get(k) != b.get(k)]
                raise AssertionError(f'no convergence: {len(a)} vs {len(b)} rows, {len(diff)} differ, e.g. {[(k,a.get(k),b.get(k)) for k in diff[:3]]}')
            time.sleep(1)
        for i in range(2):
            assert created[i] <= set(a), f'side {i} lost {len(created[i]-set(a))} acknowledged creates'
            for rid, n in acked[i].items():
                got = int(a[rid][i].rsplit('-',1)[1])
                assert n <= got <= tried[i][rid], f'side {i} record {rid}: acknowledged {n}, final {got}'
        conflicts = [len(call(i,'GET',f'/api/novabase/instance-sync/v1/admin/conflicts/{col["id"]}',token=tok[i])['items']) for i in range(2)]
        assert conflicts == [0, 0], f'writes to different fields were reported as conflicts: {conflicts}'
        assert not errors, f'writes were rejected: {errors[:3]}'
        print(f'PASS seed {SEED}: {kills} hard kills, {sum(map(len,created))} creates and {sum(counter)} write attempts, {len(a)} identical rows on both, every acknowledged write present, no conflicts')
    finally:
        for p in proc:
            if p and p.poll() is None: p.kill(); p.wait()
