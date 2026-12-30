#!/usr/bin/env python3
"""Verify offline SQLite edits, reconnection, conflicts and access rules."""
import os
from pathlib import Path
import secrets
import socket
import subprocess
import sys
import tempfile
import time

from novabase import NovaBase, NovaBaseError, OfflineStore
from smoke import HOST, Instance, expect


def main():
    binary = Path(sys.argv[1]).resolve(strict=True)
    env = {**os.environ, 'NOVABASE_OFFLINE_SYNC':'notes:content,detail'}
    with tempfile.TemporaryDirectory() as temp:
        root = Path(temp)
        admin_email, admin_pw = 'offline-admin@example.test', secrets.token_hex(20)
        opts = ['--dir', str(root/'data'), '--hooksWatch=false']
        subprocess.run([binary, 'superuser', 'upsert', admin_email, admin_pw, *opts], env=env, cwd=root, capture_output=True, check=True)
        with socket.socket() as sock:
            sock.bind((HOST,0)); port = sock.getsockname()[1]
        api = Instance(port)
        with (root/'server.log').open('wb') as sink:
            def start():
                p = subprocess.Popen([binary,'serve',*opts,'--http',f'{HOST}:{port}'], env=env, cwd=root, stdout=sink, stderr=subprocess.STDOUT)
                for _ in range(100):
                    expect(p.poll() is None, 'temporary server stopped early')
                    try:
                        api.request('GET','/api/health'); return p
                    except OSError:
                        time.sleep(.05)
                p.kill(); p.wait()
                raise RuntimeError('temporary server not ready')
            p = start()
            try:
                admin = api.auth('_superusers',admin_email,admin_pw)
                def user(name):
                    addr, pwd = name+'@example.test', secrets.token_hex(20)
                    r = api.request('POST','/api/collections/users/records',{'email':addr,'password':pwd,'passwordConfirm':pwd},token=admin)
                    return r['id'],api.auth('users',addr,pwd)
                owner_id, owner = user('owner')
                _, stranger = user('stranger')
                rule = 'owner = @request.auth.id && @request.auth.id != ""'
                api.request('POST','/api/collections',{'name':'notes','type':'base','listRule':rule,'viewRule':rule,'updateRule':rule,'fields':[
                    {'name':'owner','type':'text'},{'name':'content','type':'text'},{'name':'detail','type':'text'},{'name':'privateHint','type':'text'}]},token=admin)
                r = api.request('POST','/api/collections/notes/records',{'owner':owner_id,'content':'initial','privateHint':'not synced'},token=admin)
                key = r['id']
                sync_path = '/api/novabase/offline-sync/'+key
                regular_path = '/api/collections/notes/records/'+key
                api.request('GET',sync_path,token=stranger,status=404)
                api.request('GET',sync_path,status=401)
                with NovaBase(f'http://{HOST}:{port}',token=owner,timeout=2) as client:
                    file = root/'device.sqlite'
                    store = OfflineStore(file,client,account=owner_id,collection='notes')
                    second = OfflineStore(root/'other-device.sqlite',client,account=owner_id,collection='notes')
                    try:
                        start_snapshot = store.refresh(key)
                        expect(start_snapshot['values']=={'content':'initial','detail':''}, 'non-allowlisted fields leaked')
                        second.refresh(key)
                        with_slice=OfflineStore(root/'slice.sqlite',client,account=owner_id,collection='notes',slice_selector={'field':'content','equals':'initial'})
                        try:
                            expect(len(with_slice.refresh_slice())==1,'slice did not select matching authorized row')
                        finally:
                            with_slice.close()
                        p.terminate(); p.wait(timeout=10)
                        store.queue(key,{'content':'written while offline'})
                        expect(store.flush()[0]['state']=='pending', 'offline edit was lost')
                        store.close(); store = OfflineStore(file,client,account=owner_id,collection='notes')
                        expect(store.cached(key)['changes']['content']=='written while offline','pending edit did not survive reopening')
                        p = start()
                        expect(store.flush()[0]['state']=='applied','queued write not applied')
                        expect(api.request('GET',regular_path,token=owner)['content']=='written while offline','record mismatch')
                        second.queue(key,{'content':'stale edit'})
                        expect(second.flush()[0]['state']=='conflict','stale edit overwrote newer value')
                        expect(second.cached(key)['values']['content']=='written while offline','conflict did not include current allowed values')
                        second.discard(key); second.refresh(key)
                        second.queue(key,{'detail':'second device detail'})
                        api.request('PATCH',regular_path,{'content':'different field edit'},token=owner)
                        expect(second.flush()[0]['state']=='applied','disjoint fields did not merge')
                        expect(second.cached(key)['values']=={'content':'different field edit','detail':'second device detail'},'merged values wrong')
                        store.refresh(key)
                        store.queue(key,{'content':'queued before server edit'})
                        api.request('PATCH',regular_path,{'content':'normal API edit'},token=owner)
                        expect(store.flush()[0]['state']=='conflict','normal API update did not invalidate revision')
                        api.request('PATCH',regular_path,{'owner':'someone-else'},token=admin)
                        try:
                            store.refresh(key)
                        except NovaBaseError as exc:
                            expect(exc.status==404, 'unexpected denial status')
                        else:
                            raise RuntimeError('ownership change did not revoke sync access')
                        expect(store.cached(key) is None, 'revoked record remained in cache')
                        print('PASS offline sync: private SQLite queue survived disconnect and reopen, reconnect applied edit, stale revisions conflicted, disjoint merge and slice worked, ordinary API writes invalidated revisions, revocation cleared cache')
                    finally:
                        store.close(); second.close()
            finally:
                if p.poll() is None:
                    p.terminate(); p.wait(timeout=10)


if __name__=='__main__':
    main()
