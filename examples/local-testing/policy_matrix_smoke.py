#!/usr/bin/env python3
"""Exercise policy matrices with fixtures, a real deny regression, CLI and Studio."""
import json
from pathlib import Path
import secrets
import subprocess
import sys
import tempfile
import time
from smoke import Instance, expect, HOST
from workflows_smoke import free_port, capture_studio


def run(binary, screenshot=None):
    sample = Path(__file__).parent / 'policy-matrix' / 'notes.json'
    valid = json.loads(sample.read_text())
    with tempfile.TemporaryDirectory() as temp:
        root = Path(temp); data = root/'live'; port = free_port(); api = Instance(port)
        endpoint = '/api/novabase/policy-tests/run'
        def cli(path): return subprocess.run([binary,'policy-test',str(path)],text=True,capture_output=True,timeout=12)
        good=cli(sample);expect(good.returncode==0 and json.loads(good.stdout)['passed']==8,'valid CLI fixture failed')
        broken=json.loads(sample.read_text());broken['schema'][0]['listRule']='';broken['schema'][0]['viewRule']=''
        pth=root/'regression.json';pth.write_text(json.dumps(broken));bad=cli(pth)
        check=json.loads(bad.stdout)
        expect(bad.returncode!=0 and check['failed']==2 and [x['name'] for x in check['results'] if not x['passed']]==['Guest sees no records','Other user cannot open note'],'CLI failed to detect deliberate rule regression')
        password=secrets.token_hex(20);email='matrix-admin@example.test'
        opts=['--dir',str(data),'--hooksWatch=false']
        subprocess.run([binary,'superuser','upsert',email,password,*opts],check=True,capture_output=True)
        p=subprocess.Popen([binary,'serve',*opts,'--http',f'{HOST}:{port}'],stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL)
        try:
            for _ in range(100):
                expect(p.poll() is None,'test server exited')
                try: api.request('GET','/api/health'); break
                except OSError: time.sleep(.06)
            else: raise RuntimeError('server not ready')
            admin=api.auth('_superusers',email,password)
            api.request('POST',endpoint,valid,status=401)
            api.request('POST','/api/collections/users/records',{'email':'policy-real@example.test','password':password,'passwordConfirm':password},token=admin)
            ordinary=api.auth('users','policy-real@example.test',password)
            api.request('POST',endpoint,valid,token=ordinary,status=403)
            schema=valid.pop('schema')
            api.request('POST','/api/collections',schema[0],token=admin)
            live=api.request('POST','/api/collections/matrix_notes/records',{'owner':'policy-real','title':'Real sentinel'},token=admin)
            from_studio=api.request('POST',endpoint,valid,token=admin)
            expect(from_studio['passed']==8 and from_studio['failed']==0,'Studio could not use current schema')
            find=api.request('GET','/api/collections/matrix_notes/records',token=admin)
            expect(find['totalItems']==1 and find['items'][0]['id']==live['id'] and find['items'][0]['title']=='Real sentinel','matrix altered running database')
            if screenshot:
                entry=json.dumps(json.dumps(valid, indent=2)); who=api.request('GET','/api/collections/_superusers/records',token=admin)['items'][0]
                capture_studio(root,port,admin,who,screenshot,'#/studio/policy-tests',
                    f"(()=>{{const el=document.querySelector('textarea[aria-label^=Policy]'); const b=[...document.querySelectorAll('button')].find(b=>b.textContent.trim()==='Run policy matrix'); if(!el||!b||b.disabled||window.matrixRan)return; window.matrixRan=true; el.value={entry}; b.click();}})()",
                    "(()=>{ const done=document.body.innerText.includes('8 passed, 0 failed'); if(done) document.querySelector('[role=status]').scrollIntoView({block:'start'}); return done; })()")
                print('PASS Studio displayed the real eight-case report')
            print('PASS policy matrix: eight passing CRUD cases, loosened rules detected two failures/nonzero exit, ordinary runner denied, live database unchanged')
        finally:
            p.terminate();p.wait(timeout=7)


if __name__=='__main__':run(Path(sys.argv[1]).resolve(strict=True),Path(sys.argv[2]) if len(sys.argv)>2 else None)
