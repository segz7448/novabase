#!/usr/bin/env python3
"""Exercise opt-in offline sync's wire contract without optional Python deps."""
import json
import os
from pathlib import Path
import secrets
import socket
import subprocess
import sys
import tempfile
import time
from smoke import HOST, Instance, expect


def main():
    binary = Path(sys.argv[1]).resolve(strict=True)
    with tempfile.TemporaryDirectory() as temp:
        root = Path(temp)
        env = {**os.environ, 'NOVABASE_OFFLINE_SYNC': 'notes:content;work_items:owner,text,detail'}
        email = 'sync-ci@example.test'
        pw = secrets.token_hex(20)
        opts = ['--dir', str(root/'data'), '--hooksWatch=false']
        subprocess.run([binary, 'superuser', 'upsert', email, pw, *opts], cwd=root, env=env, capture_output=True, check=True)
        with socket.socket() as sock:
            sock.bind((HOST, 0)); port = sock.getsockname()[1]
        api = Instance(port)
        with (root/'server.log').open('wb') as sink:
            p = subprocess.Popen([binary,'serve',*opts,'--http',f'{HOST}:{port}'], cwd=root, env=env, stdout=sink, stderr=subprocess.STDOUT)
            try:
                for _ in range(100):
                    expect(p.poll() is None, 'server exited early')
                    try:
                        api.request('GET','/api/health'); break
                    except OSError:
                        time.sleep(.05)
                else:
                    raise RuntimeError('server not ready')
                admin = api.auth('_superusers', email, pw)
                api.request('POST', '/api/collections', {'name':'notes','type':'base','viewRule':'@request.auth.id != ""','updateRule':'@request.auth.id != ""','fields':[{'type':'text','name':'content'},{'type':'text','name':'notSynced'}]}, token=admin)
                rec = api.request('POST', '/api/collections/notes/records', {'content':'one','notSynced':'private'}, token=admin)
                endpoint = '/api/novabase/offline-sync/' + rec['id']
                api.request('GET',endpoint,status=401)
                snap=api.request('GET',endpoint,token=admin)
                expect(snap['values']=={'content':'one'},'allowlist failed')
                invalid={'revision':snap['revision'],'changes':{'notSynced':'forbidden'}}
                api.request('PATCH',endpoint,invalid,token=admin,status=400)
                edit={'revision':snap['revision'],'changes':{'content':'two'}}
                success=api.request('PATCH',endpoint,edit,token=admin)
                expect(success['revision']!=snap['revision'] and success['values']=={'content':'two'},'mutation result invalid')
                expect(api.request('PATCH',endpoint,edit,token=admin,status=409)==success,'conflict state invalid')
                user_email, user_pw = 'sync-policy@example.test', secrets.token_hex(20)
                api.request('POST', '/api/collections/users/records', {'email': user_email, 'password': user_pw, 'passwordConfirm': user_pw}, token=admin)
                user = api.auth('users', user_email, user_pw)
                api.request('PATCH', '/api/settings', {'rateLimits': {'enabled': True, 'rules': [
                    {'label':'notes:update','audience':'@auth','duration':60,'maxRequests':1}]}}, token=admin)
                regular = '/api/collections/notes/records/' + rec['id']
                current = api.request('GET', endpoint, token=user)
                api.request('PATCH', endpoint, {'revision':current['revision'],'changes':{'content':'policy budget'}}, token=user)
                api.request('PATCH', regular, {'content':'not applied'}, token=user, status=429)
                expect(api.request('GET', regular, token=user)['content'] == 'policy budget', 'shared collection update limit failed')
                owner = api.request('GET', '/api/collections/users/records', token=admin)['items'][0]['id']
                peer_email, peer_pw = 'other@example.test', secrets.token_hex(20)
                api.request('POST', '/api/collections/users/records', {'email':peer_email,'password':peer_pw,'passwordConfirm':peer_pw}, token=admin)
                peer = api.auth('users', peer_email, peer_pw)
                own = '@request.auth.id != "" && owner = @request.auth.id'
                api.request('POST','/api/collections', {'name':'work_items','type':'base','listRule':own,'viewRule':own,
                    'createRule':'@request.auth.id != "" && @request.body.owner = @request.auth.id',
                    'updateRule':own+' && @request.body.owner:changed = false','deleteRule':own,
                    'fields':[{'name':'owner','type':'text','required':True},{'name':'text','type':'text','required':True},
                        {'name':'private','type':'text','hidden':True},{'name':'detail','type':'text'}]}, token=admin)
                root_path='/api/novabase/sync/work_items'
                args={'id':'offlinerecord01','values':{'owner':owner,'text':'Offline creation'}}
                api.request('GET',root_path,status=401)
                api.request('POST',root_path,args,token=peer,status=400)
                api.request('POST',root_path,{'id':args['id'],'values':{**args['values'],'private':'blocked'}},token=user,status=400)
                created=api.request('POST',root_path,args,token=user)
                expect(created['values']=={**args['values'],'detail':''},'offline create values mismatch')
                expect(api.request('POST',root_path,args,token=user)==created,'create replay mismatch')
                api.request('POST',root_path,{'id':args['id'],'values':{**args['values'],'text':'different'}},token=user,status=400)
                api.request('POST',root_path,args,token=peer,status=400)
                expect(api.request('GET',root_path,token=peer)['items']==[],'peer discovered private record')
                for n in range(50):
                    api.request('POST','/api/collections/work_items/records',{'id':f'fixture{n:08d}','owner':owner,'text':f'Fixture {n}'},token=user)
                first=api.request('GET',root_path,token=user)
                second=api.request('GET',root_path+'?after='+first['nextCursor'],token=user)
                expect(len(first['items'])==50 and second['items']==[created] and second['nextCursor']=='','paging failed')
                record_path=root_path+'/'+created['id']
                newest=api.request('PATCH',record_path,{'revision':created['revision'],'changes':{'text':'Online change'}},token=user)
                api.request('DELETE',record_path,token=peer,status=404,extra_headers={'If-Match':created['revision']})
                stale=api.request('DELETE',record_path,token=user,status=409,extra_headers={'If-Match':created['revision']})
                expect(stale==newest,'stale-delete conflict lost current revision')
                api.request('DELETE',record_path,token=user,status=204,extra_headers={'If-Match':newest['revision']})
                api.request('GET',record_path,token=user,status=404)
                replay=api.request('POST',root_path,args,token=user)
                logs=api.request('GET','/api/collections/_nb_audit/records?filter=collection%3D%22work_items%22%26%26record%3D%22offlinerecord01%22',token=admin)['items']
                expect(len(logs)==3 and all(entry['actor']==owner for entry in logs),'offline audit did not preserve user actor')
                expect(replay['revision']=='' and replay['id']==args['id'],'retry resurrected successfully deleted row')
                api.request('GET',record_path,token=user,status=404)
                if os.environ.get('NOVABASE_DART'):
                    native = Path(__file__).resolve().parents[2] / 'clients' / 'dart'
                    api.request('PATCH','/api/collections/notes',{'listRule':'@request.auth.id != ""','deleteRule':'@request.auth.id != ""','createRule':'@request.auth.id != ""'},token=admin)
                    cmd = [os.environ['NOVABASE_DART'], 'run', 'tool/real_server.dart']
                    subprocess.run(cmd, cwd=native, check=True, input=json.dumps({
                        'token':user, 'account':owner, 'authCollection':api.request('GET','/api/collections/users',token=admin)['id'],
                        'origin':f'http://{HOST}:{port}', 'local':str(root/'native.sqlite'),
                        'item':'fixture00000000', 'remove':rec['id'],
                    }).encode(), timeout=40)
                    final=api.request('GET','/api/collections/work_items/records/fixture00000000',token=user)
                    expect(final['text']=='Remote live Dart update' and final['detail']=='independent Dart device edit','native Dart write or peer detail not stored')
                    expect(api.request('GET','/api/collections/notes/records/dartreceipt0001',token=user)['content']=='atomic Dart receipt','native change set receipt missing')
                    api.request('GET',regular,token=user,status=404)
                print('PASS expanded sync: 2 configured collections, 51 visible records across 2 pages, owner/peer isolation, field allowlist, create replay and delete conflict')
                print('PASS offline sync wire contract: authorization, field allowlist, applied edit, fresh revision and explicit stale conflict, shared update rate limit')
            finally:
                if p.poll() is None:
                    p.terminate(); p.wait(timeout=10)


if __name__=='__main__':
    main()
