#!/usr/bin/env python3
"""Test durable workflow checkpoints with an isolated real binary and restart."""
import argparse
import base64
import json
import os
from pathlib import Path
import secrets
import socket
import subprocess
import tempfile
import time
from urllib.request import urlopen
from smoke import HOST, Instance, expect


def free_port():
    with socket.socket() as sock:
        sock.bind((HOST,0))
        return sock.getsockname()[1]


def main(args):
    binary = Path(args.binary).resolve(strict=True)
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        fs = root / 'functions'
        fs.mkdir()
        (fs / 'validate.js').write_text('''// @auth superuser
return ctx.body.input.flag && ctx.body.stepId && (ctx.body.step !== 'finish' || ctx.body.previous.acknowledged === true)
    ? {status:200,body:{ok:true}} : {status:400,body:{ok:false}};
''')
        (fs / 'fail.js').write_text('''return {status:500,body:{error:'private failing payload'}};
''')
        cfg=['--dir',str(root/'data'),'--functionsDir',str(fs),'--hooksWatch=false']
        password=secrets.token_hex(24)
        email='workflow-test@example.test'
        subprocess.run([binary,'superuser','upsert',email,password,*cfg],check=True,stdout=subprocess.PIPE)
        port=free_port()
        api=Instance(port)
        endpoint='/api/novabase/workflows'
        def boot():
            proc=subprocess.Popen([binary,'serve',*cfg,'--http',f'{HOST}:{port}'],stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL)
            try:
                for _ in range(100):
                    expect(proc.poll() is None,'test server exited')
                    try:
                        api.request('GET','/api/health')
                        return proc
                    except OSError:
                        time.sleep(.05)
                raise RuntimeError('server did not become ready')
            except BaseException:
                if proc.poll() is None:
                    proc.terminate(); proc.wait(timeout=4)
                raise
        p=boot()
        try:
            admin=api.auth('_superusers',email,password)
            admin_record=api.request('GET','/api/collections/_superusers/records',token=admin)['items'][0]
            api.request('GET',endpoint,status=401)
            api.request('POST','/api/collections/users/records',{'email':'regular@example.test','password':password,'passwordConfirm':password},token=admin)
            ordinary=api.auth('users','regular@example.test',password)
            api.request('GET',endpoint,token=ordinary,status=403)
            api.request('POST',endpoint,{'name':'bad','steps':[{'name':'x','kind':'wait','seconds':0}]},token=admin,status=400)
            api.request('POST','/api/collections/_nb_queues/records',{'name':'workflow.jobs','handler_type':'pull'},token=admin)
            def start(name, steps):
                return api.request('POST',endpoint,{'name':name,'steps':steps,'input':{'flag':True}},token=admin,status=201)['id']
            def detail(id):
                return api.request('GET',endpoint+'/'+id,token=admin)
            def wait(id,state,deadline=9):
                until=time.monotonic()+deadline
                while time.monotonic()<until:
                    d=detail(id)
                    if d['run']['state']==state: return d
                    if d['run']['state'] in ('completed','failed','rejected','cancelled'):
                        raise RuntimeError(f'unexpected workflow state: {d}')
                    time.sleep(.1)
                raise RuntimeError(f'workflow never reached {state}: {detail(id)}')
            steps=[{'name':'check','kind':'function','target':'validate'}, {'name':'cooldown','kind':'wait','seconds':1},
                   {'name':'human','kind':'approval'},{'name':'handoff','kind':'queue','target':'workflow.jobs'},
                   {'name':'finish','kind':'function','target':'validate'}]
            mid=start('restart-proof',steps)
            before=wait(mid,'approval')
            expect(before['run']['cursor']==2,'wrong approval step')
            p.kill(); p.wait(timeout=4); p=boot()
            after=wait(mid,'approval')
            expect(before==after,'approval checkpoint did not survive process termination')
            version=after['run']['version']
            api.request('POST',endpoint+'/'+mid+'/decision',{'version':version,'decision':'approve'},token=ordinary,status=403)
            api.request('POST',endpoint+'/'+mid+'/decision',{'version':version,'decision':'approve'},token=admin,status=204)
            api.request('POST',endpoint+'/'+mid+'/decision',{'version':version,'decision':'approve'},token=admin,status=409)
            jobrun=wait(mid,'queue')
            jobs=api.request('POST','/api/novabase/queues/workflow.jobs/dequeue',{'n':1},token=admin)['jobs']
            expect(len(jobs)==1 and jobs[0]['id']==jobrun['run']['queueJobId'] and jobs[0]['payload']['stepId']==mid+':handoff' and jobs[0]['payload']['previous']=={'ok':True},'queue checkpoint or stable key wrong')
            api.request('POST','/api/novabase/jobs/'+jobs[0]['id']+'/ack',{'result':{'acknowledged':True}},token=admin)
            done=wait(mid,'completed')
            events=[x['kind'] for x in done['history']]
            expect(events.count('function_completed')==2 and events.count('approved')==1 and events.count('queue_completed')==1 and 'timer_elapsed' in events,'workflow history incomplete')
            fail=start('retry-proof',[{'name':'retry','kind':'function','target':'fail','attempts':2}])
            failed=wait(fail,'failed')
            expect([x['kind'] for x in failed['history']].count('function_failed')==2 and 'private failing payload' not in json.dumps(failed),'failure retry or redaction wrong')
            end=start('cancel-proof',[{'name':'hold','kind':'approval'},{'name':'skip','kind':'function','target':'validate'}])
            hold=wait(end,'approval')
            api.request('POST',endpoint+'/'+end+'/cancel',{'version':hold['run']['version']},token=admin,status=204)
            expect(detail(end)['run']['state']=='cancelled' and all(x['kind']!='function_started' for x in detail(end)['history']),'cancel allowed a future step')
            print('PASS durable workflow: 5 ordered steps, real timer, SIGKILL/restart checkpoint, one approval, real queue acknowledgment, 2-retry failure, cancelled future step, guest/ordinary denial')
            if args.screenshot:
                screenshot(root,port,admin,admin_record,mid,Path(args.screenshot))
        finally:
            p.terminate(); p.wait(timeout=5)


def screenshot(root,port,token,record,run,path):
    capture_studio(root, port, token, record, path, '#/studio/workflows',
        "[...document.querySelectorAll('button')].find(b=>b.textContent.includes('restart-proof'))?.click()",
        "document.body.innerText.includes('function_completed') && document.body.innerText.includes('queue_completed')")
    print('PASS Studio workflow history read and screenshot captured')


def capture_studio(root,port,token,record,path,route,act,ready):
    from websocket import create_connection
    cp=free_port()
    origin=f'http://{HOST}:{port}'
    base=origin+'/_/'+route
    proc=subprocess.Popen([os.environ.get('CHROME_BIN','google-chrome'),'--headless','--disable-dev-shm-usage','--disable-background-networking',f'--user-data-dir={root}/chrome',f'--remote-debugging-port={cp}','--window-size=940,880',base],stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL)
    ws=None
    try:
        for _ in range(100):
            try:
                with urlopen(f'http://{HOST}:{cp}/json/list',timeout=1) as resp:
                    tab=next(t for t in json.load(resp) if t['type']=='page')
                break
            except (OSError,StopIteration): time.sleep(.1)
        else: raise RuntimeError('Chrome did not start')
        ws=create_connection(tab['webSocketDebuggerUrl'],timeout=10,suppress_origin=True)
        counter=0
        def cmd(method,params=None):
            nonlocal counter
            counter+=1; ws.send(json.dumps({'id':counter,'method':method,'params':params or {}}))
            while True:
                r=json.loads(ws.recv())
                if r.get('id')==counter:
                    if 'error' in r: raise RuntimeError(r['error'])
                    return r['result']
        def js(expr):
            result=cmd('Runtime.evaluate',{'expression':expr,'returnByValue':True})
            if 'exceptionDetails' in result: raise RuntimeError(result['exceptionDetails'])
            return result['result'].get('value')
        cmd('Page.navigate',{'url':base})
        for _ in range(50):
            if js(f'location.origin === {json.dumps(origin)} && document.readyState !== \"loading\"'): break
            time.sleep(.10)
        else: raise RuntimeError('Studio origin did not load')
        js('localStorage.setItem("__pb_superusers__/_",'+json.dumps(json.dumps({'token':token,'record':record}))+')')
        cmd('Page.navigate',{'url':base}); time.sleep(.7)
        for _ in range(60):
            if js(ready): break
            js(act)
            time.sleep(.12)
        else: raise RuntimeError('Studio did not display the verified result')
        path.parent.mkdir(parents=True,exist_ok=True)
        path.write_bytes(base64.b64decode(cmd('Page.captureScreenshot',{'format':'png'})['data']))
    finally:
        if ws: ws.close()
        proc.terminate(); proc.wait(timeout=5)


if __name__=='__main__':
    parser=argparse.ArgumentParser(__doc__)
    parser.add_argument('binary')
    parser.add_argument('--screenshot')
    main(parser.parse_args())
