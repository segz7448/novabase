#!/usr/bin/env python3
"""Chromium offline integration: pip install websocket-client; requires Chrome."""
import base64, json, os, secrets, socket, subprocess, sys, tempfile, time
from pathlib import Path
from urllib.request import urlopen
from websocket import create_connection
from smoke import Instance, expect, HOST

def free_port():
    with socket.socket() as s:
        s.bind((HOST,0)); return s.getsockname()[1]

def connect(url, timeout=10):
    until=time.monotonic()+timeout
    while time.monotonic()<until:
        try:
            with urlopen(url, timeout=2) as f: return f.read()
        except OSError: time.sleep(.1)
    raise RuntimeError('service did not start')

binary = Path(sys.argv[1]).resolve(strict=True)
shots = Path(sys.argv[2]).resolve() if len(sys.argv) > 2 else None
if shots: shots.mkdir(parents=True, exist_ok=True)

with tempfile.TemporaryDirectory() as d:
    root=Path(d); port=free_port(); cport=free_port(); api=Instance(port)
    pw=secrets.token_hex(20); mail='offline-browser@example.test'
    data=root/'data'; public=root/'static'; public.mkdir()
    (public/'offline.html').write_text('''<!doctype html><meta charset=utf-8><meta name=viewport content="width=device-width,initial-scale=1"><title>NovaBase Browser Sync Test</title><style>body{background:#111923;color:#e9f1ff;font:17px system-ui;padding:26px;margin:auto;max-width:570px}p{line-height:1.45}article{background:#1c2a3b;border:1px solid #354b68;border-radius:13px;padding:20px}li{margin:14px 0}small{color:#9bd3ff}</style><h1>NovaBase offline sync</h1><p>Chromium • real loopback NovaBase binary • synthetic records</p><article><h2 id=phase>Starting</h2><ul id=rows></ul><small id=foot></small></article>''')
    env={**os.environ,'NOVABASE_OFFLINE_SYNC':'notes:owner,title,body;tasks:owner,title'}
    cmd=[str(binary)]; opts=['--dir',str(data),'--hooksWatch=false','--publicDir',str(public)]
    subprocess.run(cmd+['superuser','upsert',mail,pw,'--dir',str(data)],env=env,stdout=subprocess.PIPE,check=True)
    with (root/'server.log').open('wb') as logs, (root/'chrome.log').open('wb') as clog:
        srv=subprocess.Popen(cmd+['serve',*opts,'--http',f'{HOST}:{port}'],env=env,stdout=logs,stderr=subprocess.STDOUT)
        chrome=None
        try:
            origin=f'http://{HOST}:{port}'; connect(origin+'/api/health'); admin=api.auth('_superusers',mail,pw)
            account=api.request('POST','/api/collections/users/records',{'email':'client@example.test','password':pw,'passwordConfirm':pw},token=admin)
            token=api.auth('users','client@example.test',pw)
            own='@request.auth.id != "" && owner = @request.auth.id'
            for collection in ('notes','tasks'):
                api.request('POST','/api/collections',{'name':collection,'type':'base','listRule':own,'viewRule':own,'createRule':'@request.body.owner = @request.auth.id','updateRule':own+' && @request.body.owner:changed = false','deleteRule':own,'fields':[{'name':'owner','type':'text','required':True},{'name':'title','type':'text','required':True},{'name':'body','type':'text'}]},token=admin)
            def add(title): return api.request('POST','/api/collections/notes/records',{'owner':account['id'],'title':title},token=token)['id']
            update_id=add('Online draft'); remove_id=add('Remove after reconnect'); conflict_id=add('Separate device edit')
            chrome=subprocess.Popen([os.environ.get('CHROME_BIN', 'google-chrome'),'--headless','--disable-dev-shm-usage','--disable-background-networking',f'--user-data-dir={root}/chrome',f'--remote-debugging-port={cport}','--window-size=500,760',origin+'/offline.html'],stdout=clog,stderr=subprocess.STDOUT)
            targets=json.loads(connect(f'http://{HOST}:{cport}/json/list')); target=next(t for t in targets if t['type']=='page'); ws=create_connection(target['webSocketDebuggerUrl'],timeout=12,suppress_origin=True); seq=0
            def call(method, params=None):
                global seq
                seq+=1; ws.send(json.dumps({'id':seq,'method':method,'params':params or {}}))
                while True:
                    r=json.loads(ws.recv())
                    if r.get('id')==seq:
                        if 'error' in r: raise RuntimeError(r['error'])
                        return r.get('result',{})
            def run(expr):
                r=call('Runtime.evaluate',{'expression':f'(async()=>{{{expr}}})()','awaitPromise':True,'returnByValue':True})
                if 'exceptionDetails' in r: raise RuntimeError(r.get('result',{}).get('description',str(r['exceptionDetails'])))
                return r['result'].get('value')
            def png(name):
                if shots: (shots/name).write_bytes(base64.b64decode(call('Page.captureScreenshot',{'format':'png'})['data']))
            call('Page.navigate',{'url':origin+'/offline.html'}); time.sleep(.4)
            run(f'''const {{OfflineCollection}}=await import('/_/novabase/offline.mjs'); window.auth={json.dumps(token)}; window.config={{authCollectionId:{json.dumps(account['collectionId'])},accountId:{json.dumps(account['id'])},getToken:()=>window.auth}}; window.notes=new OfflineCollection({{...config,collection:'notes'}}); window.tasks=new OfflineCollection({{...config,collection:'tasks'}}); await notes.sync(); await tasks.sync(); window.slice=new OfflineCollection({{...config,collection:'notes',slice:{{field:'title',equals:'Online draft'}}}}); await slice.sync(); if ((await slice.list()).length!==1) throw new Error('Slice went outside its scope'); window.paint=(title,rows,footer)=>{{phase.textContent=title; document.getElementById('rows').replaceChildren(...rows.map(r=>Object.assign(document.createElement('li'),{{textContent:r}}))); foot.textContent=footer;}};''')
            call('Network.enable'); call('Network.emulateNetworkConditions',{'offline':True,'latency':0,'downloadThroughput':0,'uploadThroughput':0})
            offline=run(f'''window.created=await notes.create({{owner:config.accountId,title:'Created with no connection'}}); await notes.update('{update_id}',{{title:'Edited with no connection'}}); await notes.remove('{remove_id}'); await notes.update('{conflict_id}',{{title:'Edited on this device'}}); await tasks.create({{owner:config.accountId,title:'Queued in a second collection'}}); const nr=await notes.list(); const ts=await tasks.list(); let failed=false; try {{await notes.sync();}} catch {{failed=true;}} window.paint('Offline: changes saved on device',[...nr,...ts].map(r=>`${{r.values.title}} (${{r.status}})`),`Network unavailable: ${{failed}}. One deletion queued.`); return [failed,nr.length,ts.length,nr.some(x=>x.id==='{remove_id}')];''')
            expect(offline==[True,3,1,False],str(offline)); png('nova-offline-browser-queued.png')
            api.request('PATCH','/api/collections/notes/records/'+conflict_id,{'title':'Edited on another device'},token=token)
            api.request('PATCH','/api/collections/notes/records/'+update_id,{'body':'Disjoint edit from a second device'},token=token)
            call('Network.emulateNetworkConditions',{'offline':False,'latency':0,'downloadThroughput':-1,'uploadThroughput':-1})
            online=run('''const a=await notes.sync(), b=await tasks.sync(); const rs=[...(await notes.list()),...(await tasks.list())]; paint('Reconnected: changes synced',rs.map(r=>`${r.values.title} (${r.status})`),`${a.applied+b.applied} changes applied. ${a.conflicts} conflict requires review.`); return {a,b,created,conflict:rs.find(r=>r.status==='conflict')?.conflict.values.title};''')
            expect(online['a']=={'applied':3,'conflicts':1} and online['b']=={'applied':1,'conflicts':0} and online['conflict']=='Edited on another device',str(online)); png('nova-offline-browser-reconnected.png')
            api.request('GET','/api/collections/notes/records/'+remove_id,token=token,status=404)
            expect(api.request('GET','/api/collections/notes/records/'+online['created'],token=token)['title']=='Created with no connection','no server persistence')
            merged=api.request('GET','/api/collections/notes/records/'+update_id,token=token)
            expect(merged['body']=='Disjoint edit from a second device' and merged['title']=='Edited with no connection','disjoint merge lost a device write')
            expect(run('await slice.sync(); return (await slice.list()).length;')==0,'old slice cached a record that left it')
            expect(run('await notes.purge(); await slice.purge(); return (await notes.list()).length;')==0,'cache not purged')
            administrator=api.request('GET','/api/collections/_superusers/records',token=admin)['items'][0]
            call('Page.navigate',{'url':origin+'/_/#/login'}); time.sleep(.7)
            def wait_for(js):
                until=time.monotonic()+8
                while time.monotonic()<until:
                    if run(js): return
                    time.sleep(.1)
                raise RuntimeError('Studio test did not find expected UI')
            wait_for("return !!window.app?.pb?.authStore;")
            run(f"app.pb.authStore.save({json.dumps(admin)},{json.dumps(administrator)}); location.hash='#/studio/platform';")
            wait_for("const b=[...document.querySelectorAll('button')].find(b=>b.textContent.trim()==='History and sync'); if (!b) return false; b.click(); return true;")
            wait_for("const b=[...document.querySelectorAll('button')].find(b=>b.textContent.trim()==='Check first page'); if (!b) return false; b.click(); return true;")
            wait_for("return document.body.innerText.includes('3 records on the first page');")
            run("[...document.querySelectorAll('h3')].find(h=>h.textContent==='Offline sync').scrollIntoView({block:'center'});")
            png('nova-offline-studio.png')
            print('PASS Studio: embedded History and sync page fetched a real first page and displayed 3 records')
            print('PASS Chromium offline browser: real network disconnected, 2 IndexedDB collection caches, 4 replayed writes, disjoint merge, same-field conflict, scoped slice and cache purge.')
        except BaseException:
            print((root/'chrome.log').read_text()[-1800:]); raise
        finally:
            if chrome:
                chrome.terminate(); chrome.wait(timeout=5)
            srv.terminate(); srv.wait(timeout=5)
