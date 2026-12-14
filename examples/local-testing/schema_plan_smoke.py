#!/usr/bin/env python3
"""Prove a reviewed stable-ID migration renames real SQLite data without loss."""
import copy
import json
from pathlib import Path
import secrets
import sqlite3
import subprocess
import sys
import tempfile
import time
from smoke import Instance,expect,HOST
from workflows_smoke import free_port,capture_studio


def run(binary,shot=None):
 with tempfile.TemporaryDirectory() as d:
  root=Path(d);data=root/'data';rules=root/'migrations';rules.mkdir();port=free_port();api=Instance(port)
  opts=['--dir',str(data),'--hooksWatch=false','--migrationsDir',str(rules)]
  email='schema-plan@example.test';password=secrets.token_hex(20)
  subprocess.run([binary,'superuser','upsert',email,password,*opts],check=True,capture_output=True)
  p=subprocess.Popen([binary,'serve',*opts,'--http',f'{HOST}:{port}'],stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL)
  try:
   for _ in range(100):
    expect(p.poll() is None,'server exited')
    try:api.request('GET','/api/health');break
    except OSError:time.sleep(.06)
   else:raise RuntimeError('server did not start')
   admin=api.auth('_superusers',email,password)
   col=api.request('POST','/api/collections',{'name':'schema_customers','type':'base','fields':[{'name':'email_old','type':'text'},{'name':'first_name','type':'text'}]},token=admin)
   row=api.request('POST','/api/collections/schema_customers/records',{'email_old':'synthetic@example.test','first_name':'Test'},token=admin)
   source=api.request('GET','/api/collections?perPage=200',token=admin)['items']
   desired=copy.deepcopy(source); target=next(x for x in desired if x['id']==col['id']); old=next(x for x in target['fields'] if x['name']=='email_old'); old['name']='contact_email'
   target['fields'].append({'id':'note_field01','name':'note','type':'text'})
   confirmation={'collectionId':col['id'],'fieldId':old['id'],'from':'email_old','to':'contact_email'}
   for name,value in [('current',source),('desired',desired),('renames',[confirmation])]: (root/(name+'.json')).write_text(json.dumps(value))
   endpoint='/api/novabase/schema-plan'
   api.request('POST',endpoint,{'desired':desired},status=401)
   preview=api.request('POST',endpoint,{'desired':desired},token=admin)
   expect(len(preview['blockers'])==1 and 'migration' not in preview,'unconfirmed rename is not blocked')
   ready=api.request('POST',endpoint,{'desired':desired,'renames':[confirmation]},token=admin)
   expect(len(ready['blockers'])==0 and ready.get('migration') and [x['kind'] for x in ready['changes']]==['rename_field','add_field'],'missing executable migration candidate')
   cli=subprocess.run([binary,'schema-plan','--current',str(root/'current.json'),'--desired',str(root/'desired.json'),'--renames',str(root/'renames.json')],check=True,text=True,capture_output=True)
   expect({k:v for k,v in json.loads(cli.stdout).items() if k!='baseline'}=={k:v for k,v in ready.items() if k!='baseline'},'CLI and Studio plan changes disagree '+str((json.loads(cli.stdout).get('changes'),ready.get('changes'),json.loads(cli.stdout).get('blockers'),ready.get('blockers'))))
   blocked=copy.deepcopy(desired);next(x for x in blocked if x['id']==col['id'])['fields'].remove(next(x for x in next(x for x in blocked if x['id']==col['id'])['fields'] if x['name']=='first_name'))
   refused=api.request('POST',endpoint,{'desired':blocked,'renames':[confirmation]},token=admin)
   expect(any(x['risk']=='destructive' for x in refused['changes']) and 'migration' not in refused,'planner emitted destructive migration')
   expect(api.request('GET','/api/collections/schema_customers/records/'+row['id'],token=admin)['email_old']=='synthetic@example.test','read-only plan mutated the running data')
   if shot:
    who=api.request('GET','/api/collections/_superusers/records',token=admin)['items'][0]
    payload=json.dumps(json.dumps({'desired':desired,'renames':[confirmation]}))
    capture_studio(root,port,admin,who,shot,'#/studio/schema-plan',
      f"(()=>{{const el=document.querySelector('textarea[aria-label^=Schema]');const b=[...document.querySelectorAll('button')].find(b=>b.textContent.trim()==='Compare with current schema');if(!el||!b||b.disabled||window.planned)return;window.planned=true;el.value={payload};b.click();}})()",
      "document.body.innerText.includes('contact_email') && document.body.innerText.includes('Download migration')")
   script=rules/'1780000000_reviewed.js';script.write_text(ready['migration'])
   rehearsal=subprocess.run([binary,'rehearse-migrations','--dir',str(data),'--migration-source',str(rules)],capture_output=True,text=True,timeout=20)
   expect(rehearsal.returncode==0,'generated JS failed rehearsal: '+rehearsal.stderr+rehearsal.stdout)
  finally:p.terminate();p.wait(timeout=7)
  result=subprocess.run([binary,'migrate','up',*opts],capture_output=True,text=True,timeout=20)
  expect(result.returncode==0,'generated JS cannot apply to disposable fixture: '+result.stdout+result.stderr)
  with sqlite3.connect(data/'data.db') as db:
   final=db.execute('SELECT contact_email,note FROM schema_customers').fetchall()
   expect(final==[('synthetic@example.test','')],'rename lost data: '+str(final))
   expect('email_old' not in [x[1] for x in db.execute('PRAGMA table_info(schema_customers)')],'old field silently kept')
  print('PASS schema plan: explicit stable-ID rename, safe addition, destructive refusal, current-byte unchanged, CLI/API equality, real rehearsal and row preserved after migration')

if __name__=='__main__':run(Path(sys.argv[1]).resolve(strict=True),Path(sys.argv[2]) if len(sys.argv)>2 else None)
