#!/usr/bin/env python3
"""Real NovaBase elected hub: verified TLS, hard failure, quorum loss and recovery."""
from contextlib import ExitStack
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
import urllib.error
import urllib.request


def main():
    binary = Path(sys.argv[1]).resolve(strict=True)
    count = 4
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
            members=[{'node':f'smoke-hub-member-{i}', 'epoch':f'smoke-hub-epoch-{i}'} for i in range(count)]
            for i in range(count):
                if i:
                    shutil.copytree(data[0],data[i])
                links={}
                for j in range(count):
                    if i==j or i>=3 and j>=3:continue
                    links[j]={'origin':f'https://127.0.0.1:{ports[j]}',
                              'inboundTokenEnv':f'NB_TEST_{j}_{i}',
                              'outboundTokenEnv':f'NB_TEST_{i}_{j}'}
                if i<3:  # a spare link on each voter for slot 4
                    links[count]={'origin':f'https://127.0.0.1:{ports[count]}',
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
            def leader(excluded=()):
                observed=[]
                for i in range(3):
                    if i in excluded:continue
                    observed.append(call(i,'GET',admin,token=token[i])['observedLeaderSlot'])
                return observed[0] if observed and observed[0] is not None and observed[0] not in excluded and len(set(observed))==1 else None
            wait(lambda:leader() is not None,'initial hub not elected')
            old=leader()
            health='/api/novabase/instance-sync/v1/admin/health'
            def status(i): return call(i,'GET',health,token=token[i])
            try: call(old,'GET',health)
            except urllib.error.HTTPError as e: assert e.code in (401,403),e.code
            else: raise AssertionError('anonymous client read health')
            initial=status(old)
            assert initial['role']=='hub' and initial['observedLeaderSlot']==old, initial
            assert initial['local']['queuedWriteWindows']==0, initial
            assert status(3)['role']=='writer' and status(3)['relay'] is None
            call(3,'PATCH',path,{'field3':'before outage'},token[3])
            def value(i,key):return call(i,'GET',path,token=token[i])[key]
            wait(lambda:all(value(i,'field3')=='before outage' for i in range(count)), 'first hub did not deliver')
            # Replication endpoints refuse anything but the assigned link.
            def refused(want,i,method,endpoint,body=None,bearer=''):
                try: request(i,method,'/api/novabase/instance-sync/v3/'+endpoint,body,bearer)
                except urllib.error.HTTPError as e:
                    assert e.code==want,(endpoint,e.code,want); return
                raise AssertionError(('accepted',endpoint))
            good='Bearer '+env['NB_TEST_3_0']
            for endpoint,method in (('3/feed?after=0','GET'),('3/submit','POST'),('3/ack','POST'),('1/raft','POST')):
                refused(401,0,method,endpoint)
                refused(401,0,method,endpoint,bearer='Bearer '+'x'*43)
            refused(401,0,'GET','1/feed?after=0',bearer=good)  # another writer's slot
            refused(403,0,'POST','3/raft',b'',good)            # non-voter cannot vote
            voter='Bearer '+env['NB_TEST_1_0']
            refused(400,0,'POST','1/raft',b'\x00\x00\x00\x09abc',voter)  # truncated batch
            refused(400,0,'GET','3/feed?after=-1',bearer=good)
            hub=next(i for i in range(3) if i==old)
            link='Bearer '+env[f'NB_TEST_3_{hub}']
            refused(503,hub,'POST','3/ack',b'{"position":999999}',link)
            refused(400,hub,'POST','3/ack',b'{"position":0}',link)
            refused(400,hub,'POST','3/submit',b'{"slot":1}',link)
            refused(400,hub,'POST','3/submit',b'{"slot":3,"records":[]}',link)
            refused(401,0,'GET','3/feed?after=0',bearer='Bearer '+env['NB_TEST_3_1'])
            # Enough separate windows that every voter discards its old copies
            # before the hub dies.
            for n in range(12):
                for i in range(count): call(i,'PATCH',path,{f'field{i}':f'round {n}'},token[i])
                time.sleep(1.1)
            wait(lambda:all(value(i,f'field{j}')==f'round 11' for i in range(count) for j in range(count)), 'burst did not converge')
            def relay(i):
                with sqlite3.connect(data[i]/'instance_raft.db',timeout=5) as db:
                    return db.execute('SELECT floor,head,(SELECT count(*) FROM _nb_instance_raft_feed),(SELECT count(*) FROM _nb_instance_raft_log) FROM _nb_instance_raft_progress').fetchone()
            wait(lambda:all(relay(i)[0]>=16 for i in range(3)), 'voters never discarded applied frames')
            for i in range(3):
                floor,head,frames,entries=relay(i)
                assert frames==head-floor and frames<32 and entries<128, relay(i)
                view=call(i,'GET',admin,token=token[i])
                assert view['relay']['head']>=head and len(view['relay']['confirmedBySlot'])==count and view['appliedPosition']>0, view
                print(f'voter {i}: head {head}, discarded through {floor}, {frames} frames and {entries} log entries kept')
            stop(old,hard=True)
            wait(lambda:leader((old,)) not in (None,old),'spare hub not elected')
            replacement=leader((old,))
            call(3,'PATCH',path,{'field3':'while old hub down'},token[3])
            wait(lambda:all(value(i,'field3')=='while old hub down' for i in range(count) if i!=old), 'new hub did not deliver')
            filename=upload(3,path,token[3],b'attachment through elected hub')['file']
            wait(lambda:all(value(i,'file')==filename for i in range(count) if i!=old), 'new hub did not relay attachment')
            stop(replacement,hard=True)
            remaining=next(i for i in range(3) if i not in (old,replacement))
            call(3,'PATCH',path,{'field3':'without quorum'},token[3])
            time.sleep(3)
            assert value(3,'field3')=='without quorum'
            assert value(remaining,'field3')=='while old hub down', 'a lone voter advanced remote data'
            token[old]=start(old,True)
            wait(lambda:value(remaining,'field3')=='without quorum' and value(old,'field3')=='without quorum', 'pending write not relayed when quorum returned')
            token[replacement]=start(replacement,True)
            wait(lambda:all(value(i,'field3')=='without quorum' and value(i,'file')==filename for i in range(count)), 'restarted nodes did not agree')
            # Counters and multiple selects: copies change the same fields while
            # they cannot reach each other, and all of it survives.
            def row(i):return call(i,'GET',path,token=token[i])
            def combined(hits,tags):
                return all(row(i)['hits']==hits and sorted(row(i)['tags'])==sorted(tags) for i in range(count))
            call(0,'PATCH',path,{'hits':10,'tags':['a','b']},token[0])
            wait(lambda:combined(10,['a','b']), 'starting values did not spread')
            stop(1,hard=True); stop(2,hard=True)   # no quorum: nothing can sync
            call(0,'PATCH',path,{'hits+':1,'tags+':['c']},token[0])
            call(3,'PATCH',path,{'hits+':100,'tags+':['d'],'tags-':['a']},token[3])
            assert row(0)['hits']==11 and row(3)['hits']==110
            token[1]=start(1,True); token[2]=start(2,True)
            wait(lambda:combined(111,['b','c','d']), 'offline counter and set edits did not combine')
            for i in range(count): call(i,'PATCH',path,{'hits+':-(i+1)},token[i])
            wait(lambda:combined(101,['b','c','d']), 'concurrent decrements were lost')
            assert not call(0,'GET','/api/novabase/instance-sync/v1/admin/conflicts/'+collection['id'],token=token[0])['items']
            # A writer that is away holds its frames, then drains them.
            held=relay(0)[0]
            stop(3,hard=True)
            for n in range(20):
                call(1,'PATCH',path,{'field1':f'away {n}'},token[1]); time.sleep(1.1)
            wait(lambda:all(value(i,'field1')=='away 19' for i in range(3)), 'voters stalled while a writer was away')
            floor,head,frames,_=relay(0)
            assert frames==head-floor and frames>=15, ('dropped frames an offline writer needs',relay(0))
            held_view=status(0)
            held_writer=next(x for x in held_view['replicas'] if x['slot']==3)
            assert held_writer['framesBehind']>=15 and held_writer['holdsHistory'] and not held_writer['voter'], held_writer
            assert held_view['relay']['head']-held_writer['confirmedPosition']==held_writer['framesBehind']
            assert held_view['local']['appliedPosition']>=held_view['local']['durablePosition']
            token[3]=start(3,True)
            wait(lambda:value(3,'field1')=='away 19', 'returning writer did not catch up')
            wait(lambda:all(relay(i)[0]>held and relay(i)[2]<32 for i in range(3)), 'cleanup did not resume')
            wait(lambda:next(x for x in status(0)['replicas'] if x['slot']==3)['framesBehind']==0,'health did not reflect catch-up')
            get_file=f'/api/files/{collection["id"]}/{record["id"]}/{filename}'
            assert all(request(i,'GET',get_file,token=token[i])==b'attachment through elected hub' for i in range(count))
            with sqlite3.connect(data[3]/'data.db',timeout=2) as db:
                wait(lambda:db.execute('SELECT COUNT(*) FROM _nb_instance_outbox').fetchone()==(0,), 'writer queue did not drain')
            # Add a fifth member while the group keeps writing, and lose the
            # hub right after the addition is confirmed.
            newcomer={'node':'smoke-hub-member-late','epoch':'smoke-hub-epoch-late0'}
            manage='/api/novabase/instance-sync/v1/admin/members'
            wait(lambda:leader() is not None,'no hub before the addition')
            hub=leader()
            def rejected(want,i,body):
                try: call(i,'POST',manage,body,token[i])
                except urllib.error.HTTPError as e:
                    assert e.code==want,(body,e.code,want); return
                raise AssertionError(('membership change accepted',body))
            try:
                run(hub,'instance-sync','join-copy',newcomer['node'],root/'too-early')
                raise AssertionError('copied for a member that was never added')
            except subprocess.CalledProcessError:
                assert not (root/'too-early').exists()
            rejected(409,(hub+1)%3,{'slot':count,**newcomer})   # not the hub
            rejected(400,hub,{'slot':1,'remove':True})          # a voter
            rejected(400,hub,{'slot':3,**newcomer})             # taken
            rejected(400,hub,{'slot':5,**newcomer})             # no link configured
            call(hub,'POST',manage,{'slot':count,**newcomer},token[hub])
            stop(hub,hard=True)
            call(3,'PATCH',path,{'field3':'while joining'},token[3])
            wait(lambda:all(value(i,'field3')=='while joining' for i in range(count) if i!=hub), 'no progress after adding a member')
            token[hub]=start(hub,True)
            donor=(hub+1)%3
            def copied():
                try: run(donor,'instance-sync','join-copy',newcomer['node'],data[count]); return True
                except subprocess.CalledProcessError as e:
                    print(e.stderr.decode()[-400:], file=sys.stderr); return False
            wait(copied,'join copy never became available')
            call(2 if donor!=2 else 0,'PATCH',path,{'field2':'after the copy'},token[2 if donor!=2 else 0])
            joined=json.loads(config[3].read_text())
            joined.update(newcomer, slot=count, links={j:{'origin':f'https://127.0.0.1:{ports[j]}',
                'inboundTokenEnv':f'NB_TEST_{j}_{count}','outboundTokenEnv':f'NB_TEST_{count}_{j}'} for j in range(3)})
            config[count].write_text(json.dumps(joined))
            token[count]=start(count,True)
            wait(lambda:value(count,'field2')=='after the copy' and value(count,'field3')=='while joining', 'new member did not catch up')
            assert request(count,'GET',get_file,token=token[count])==b'attachment through elected hub'
            call(count,'PATCH',path,{'title':'from the new member'},token[count])
            wait(lambda:all(value(i,'title')=='from the new member' for i in range(count+1)), 'new member edit did not spread')
            # Restart it, then remove it: its access and its writes stop.
            stop(count,hard=True)
            token[count]=start(count,True)
            call(count,'PATCH',path,{'title':'after restart'},token[count])
            wait(lambda:all(value(i,'title')=='after restart' for i in range(count+1)), 'restarted new member did not resume')
            wait(lambda:leader() is not None,'no hub before the removal')
            hub=leader()
            call(hub,'POST',manage,{'slot':count,'remove':True},token[hub])
            late='Bearer '+env[f'NB_TEST_{count}_{hub}']
            refused(403,hub,'GET',f'{count}/feed?after=0',bearer=late)
            call(count,'PATCH',path,{'title':'removed member edit'},token[count])
            call(1,'PATCH',path,{'field1':'after removal'},token[1])
            wait(lambda:all(value(i,'field1')=='after removal' for i in range(count)), 'group stalled after removal')
            time.sleep(4)
            assert all(value(i,'title')=='after restart' for i in range(count)), 'a removed member still wrote to the group'
            stop(count)
            # Its disk is lost. Rebuild it from the untouched starting copy and
            # a snapshot from a voter: the feed no longer holds the history.
            shutil.rmtree(data[count])
            call(0,'PATCH',path,{'hits+':7,'title':'while rebuilding'},token[0])
            wait(lambda:all(row(i)['hits']==108 for i in range(count)), 'counter before rebuild')
            assert relay(0)[0]>0, 'history was never discarded, so this would not prove a snapshot'
            shutil.copytree(pristine,data[count])
            rebuilt={**joined,'epoch':'smoke-hub-epoch-late1'}
            config[count].write_text(json.dumps(rebuilt))
            def catch_up():
                return subprocess.run([binary,'instance-sync','catch-up',config[count],'--dir',data[count]],
                                      cwd=root,env=env,capture_output=True,timeout=60)
            assert catch_up().returncode!=0, 'caught up a member the group has not added'
            shutil.rmtree(data[count]); shutil.copytree(pristine,data[count])
            wait(lambda:leader() is not None,'no hub before the rebuild')
            hub=leader()
            call(hub,'POST',manage,{'slot':count,'node':newcomer['node'],'epoch':rebuilt['epoch']},token[hub])
            # Serving first would let it write before it knows the group's history.
            early=dict(env,NOVABASE_INSTANCE_SYNC_CONFIG=str(config[count]))
            refused_start=subprocess.run([binary,'serve','--dir',data[count],'--hooksWatch=false','--https',f'127.0.0.1:{ports[count]}',
                '--tls-cert-file',crt,'--tls-key-file',key],cwd=root,env=early,capture_output=True,timeout=20)
            assert b'catch-up' in refused_start.stdout+refused_start.stderr, refused_start.stderr[-500:]
            def caught():
                done=catch_up()
                if done.returncode: print(done.stderr.decode()[-500:],file=sys.stderr)
                return done.returncode==0
            wait(caught,'snapshot never imported')
            token[count]=start(count,True)
            wait(lambda:all(value(count,k)==value(0,k) for k in ['title','hits','file','field0','field1','field2','field3']), 'rebuilt member differs')
            assert sorted(value(count,'tags'))==['b','c','d']
            assert request(count,'GET',get_file,token=token[count])==b'attachment through elected hub'
            call(count,'PATCH',path,{'hits+':1000,'title':'rebuilt writes'},token[count])
            wait(lambda:all(row(i)['hits']==1108 and row(i)['title']=='rebuilt writes' for i in range(count+1)), 'rebuilt member cannot write')
            call(1,'PATCH',path,{'field1':'to the rebuilt member'},token[1])
            wait(lambda:value(count,'field1')=='to the rebuilt member', 'rebuilt member is not following the feed')
            stop(count)
            # Permanently lose one voter after its own writes and compaction.
            # Keep a data.db without its consensus state to check fail-closed
            # restart; the actual replacement is copied from a survivor.
            lost=1
            call(lost,'PATCH',path,{'field1':'last committed in the lost region'},token[lost])
            wait(lambda:all(value(i,'field1')=='last committed in the lost region' for i in range(count)), 'last writer edit was not committed')
            stop(lost,hard=True)
            assert relay(lost)[0]>0
            fenced=root/'lost-without-consensus'
            os.rename(data[lost],fenced)
            for file in fenced.glob('instance_raft.db*'):
                file.unlink()
            failed_env=dict(env,NOVABASE_INSTANCE_SYNC_CONFIG=str(config[lost]))
            failed=subprocess.run([binary,'serve','--dir',fenced,'--hooksWatch=false','--https',f'127.0.0.1:{ports[lost]}',
                '--tls-cert-file',crt,'--tls-key-file',key],cwd=root,env=failed_env,capture_output=True,timeout=20)
            assert b'consensus database is missing' in failed.stdout+failed.stderr, failed.stderr[-500:]
            assert not list(fenced.glob('instance_raft.db*'))
            wait(lambda:leader((lost,)) is not None,'no hub to prepare a replacement')
            hub=leader((lost,))
            call(3,'PATCH',path,{'field3':'while the voter directory is gone'},token[3])
            wait(lambda:value(hub,'field3')=='while the voter directory is gone','two voters did not continue after disk loss')
            seed=None
            def prepared():
                nonlocal seed
                try: seed=json.loads(run(hub,'instance-sync','voter-copy',config[hub],str(lost),data[lost]).stdout); return True
                except subprocess.CalledProcessError as e:
                    print((e.stdout+e.stderr).decode()[-600:], file=sys.stderr); return False
            wait(prepared,'surviving voter could not prepare a new directory')
            assert seed['oldID']==lost+1 and seed['newID']!=seed['oldID'] and seed['restoredWriterHead']>0, seed
            assert value(hub,'field1')=='last committed in the lost region'
            token[lost]=start(lost,True)
            g=call(lost,'GET',admin,token=token[lost])
            assert g['voterID']==seed['newID'] and not g['voting'],g
            replace='/api/novabase/instance-sync/v1/admin/voters/replace'
            swap={key:seed[key] for key in ('oldID','newID','restoredWriterHead')}
            try: call(hub,'POST',replace,{**swap,'restoredWriterHead':0},token[hub])
            except urllib.error.HTTPError as e: assert e.code==503,e.code
            else: raise AssertionError('admitted a stale restored writer head')
            call(hub,'POST',replace,swap,token[hub])
            wait(lambda:all(seed['newID'] in call(i,'GET',admin,token=token[i])['voters'] for i in range(3)), 'new quorum was not persisted on all members')
            old_link='Bearer '+env[f'NB_TEST_{lost}_{hub}']
            refused(403,hub,'POST',f'{lost}/ack',b'{"position":1}',old_link)
            assert value(lost,'field1')=='last committed in the lost region'
            assert request(lost,'GET',get_file,token=token[lost])==b'attachment through elected hub'
            assert row(lost)['hits']==1108
            stop(lost,hard=True)
            token[lost]=start(lost,True)
            stop(hub,hard=True)  # no quorum without the replacement
            wait(lambda:leader((hub,)) is not None,'replacement did not participate in election after restart')
            call(lost,'PATCH',path,{'field1':'replacement quorum writes'},token[lost])
            wait(lambda:all(value(i,'field1')=='replacement quorum writes' for i in range(count) if i!=hub), 'replacement could not form a quorum or resume its writer sequence')
            token[hub]=start(hub,True)
            wait(lambda:all(value(i,'field1')=='replacement quorum writes' for i in range(count)), 'returning voter did not catch up to replacement')
            print('PASS: lost consensus state was fenced, private voter copy admitted under a new ID, replacement restarted and formed quorum')
            detached=root/'recovery.db'
            run(old,'instance-sync','recovery-snapshot',detached)
            with sqlite3.connect(detached) as db:
                assert db.execute('PRAGMA integrity_check').fetchone()==('ok',)
                assert db.execute("SELECT count(*) FROM sqlite_master WHERE name GLOB '_nb_instance_*'").fetchone()==(0,)
            print(f'PASS: voter {old} killed; voter {replacement} relayed; no progress on one voter; local writes, quorum restore, file bytes and detached recovery, late member join, hub loss during it, removal and snapshot rebuild passed')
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
