#!/usr/bin/env python3
"""Run pinned prompt tests against immutable SQLite suites and persisted history."""
from hashlib import sha256
import json
from pathlib import Path
import secrets
import subprocess
import sys
import tempfile
import time
from smoke import HOST, Instance, expect
from workflows_smoke import capture_studio, free_port


def run(binary, shot=None):
 with tempfile.TemporaryDirectory() as tmp:
  root=Path(tmp);port=free_port();api=Instance(port);log=(root/'log').open('wb')
  opts=['--dir',str(root/'data'),'--hooksWatch=false'];email='prompt-testing@example.test';password=secrets.token_hex(20)
  subprocess.run([binary,'superuser','upsert',email,password,*opts],check=True,capture_output=True)
  def boot():
   proc=subprocess.Popen([binary,'serve',*opts,'--http',f'{HOST}:{port}'],stdout=log,stderr=subprocess.STDOUT)
   for _ in range(100):
    expect(proc.poll() is None,'server exited')
    try:api.request('GET','/api/health');return proc
    except OSError:time.sleep(.06)
   proc.kill();proc.wait();raise RuntimeError('server did not start')
  proc=boot()
  try:
   admin=api.auth('_superusers',email,password);name='summary';prompt='/api/novabase/prompts/'+name;base='/api/novabase/prompt-regressions/'+name
   user='prompt-user@example.test';api.request('POST','/api/collections/users/records',{'email':user,'password':password,'passwordConfirm':password},token=admin)
   ordinary=api.auth('users',user,password)
   for text in ['Summarize {{order}} in JSON.','Summarize {{order}} as text.','Summarize {{order}} in strict JSON.','Summarize {{order}} in short JSON.']:
    api.request('POST',prompt,{'template':text,'defaults':{'order':'synthetic'}},token=admin)
   def hash_of(x):return sha256(x.encode()).hexdigest()
   shape={'type':'object','properties':{'quantity':{'type':'integer'},'sku':{'type':'string'}},'required':['quantity','sku'],'additionalProperties':False}
   source={'cases':[{'name':'format','renderContains':['JSON.']},{'name':'replay','responseSchema':shape,'replay':{
      hash_of('Summarize synthetic in JSON.'):{'quantity':1,'sku':'private-replay-only'},
      hash_of('Summarize synthetic in strict JSON.'):{'quantity':'one','sku':'bad'},
    }}]}
   api.request('GET',base+'/suites',status=401);api.request('POST',base+'/suites',source,token=ordinary,status=403)
   api.request('POST',base+'/suites',{'cases':[{'name':'no','responseSchema':{**shape,'$ref':'https://never-fetch.test'}}]},token=admin,status=400)
   s1=api.request('POST',base+'/suites',source,token=admin,status=201)
   s2=api.request('POST',base+'/suites',{'cases':[{'name':'wrong','renderContains':['nothing here']}]},token=admin,status=201)
   expect(s1['revision']==1 and s2['revision']==2 and s1['sha256']!=s2['sha256'],'suites were not revisioned')
   expect(api.request('GET',base+'/suites/1',token=admin)['suite']==source,'saved suite does not load exactly')
   def test(version,rev=1):
    body={'suiteRevision':rev,'candidate':version}
    if version!=1:body['baseline']=1
    return api.request('POST',base+'/run',body,token=admin)
   good=test(1);expect(good['passed'] and good['suiteSha256']==s1['sha256'],'correct replay and rendering failed')
   bad=test(2);expect(not bad['passed'] and bad['baseline']['passed'] and bad['candidate']['cases'][0]['failure']=='render_mismatch','baseline pass or candidate regression missing')
   expect(test(3)['candidate']['cases'][1]['failure']=='response_schema_mismatch','incorrect replay schema passed')
   expect(test(4)['candidate']['cases'][1]['failure']=='missing_replay_for_render','changed render reused old output')
   expect(not test(1,2)['passed'] and test(1,1)['passed'],'versioned suite was overwritten')
   expect('private-replay-only' not in json.dumps(api.request('GET',base+'/runs',token=admin)),'report leaked response replay')
   proc.terminate();proc.wait(timeout=8);proc=boot()
   expect(len(api.request('GET',base+'/runs',token=admin)['runs'])==6,'suite report history did not persist')
   if shot:
    who=api.request('GET','/api/collections/_superusers/records',token=admin)['items'][0]
    capture_studio(root,port,admin,who,shot,'#/studio/prompt-tests',
      "(()=>{const ip=n=>document.querySelector('input[aria-label=\"'+n+'\"]');const b=[...document.querySelectorAll('button')].find(x=>x.textContent==='Run prompt tests');if(!b||window.haveRun)return;window.haveRun=true;ip('Prompt name').value='summary';ip('Suite revision').value='1';ip('Candidate version').value='2';ip('Baseline version').value='1';b.click();})()",
      "(()=>{const report=[...document.querySelectorAll('article')].find(x=>x.textContent.includes('Candidate v2: Failed'));if(report&&report.textContent.includes('Baseline v1: Passed')){report.scrollIntoView({block:'center'});return true}return false})()")
  except BaseException:
   log.flush();print((root/'log').read_text()[-2600:]);raise
  finally:
   if proc.poll() is None:proc.terminate();proc.wait(timeout=8)
   log.close()
 print('PASS prompt regression: pinned versions and suites, rendering failure, missing replay, typed JSON failure, baseline passing, private response history survives restart')

if __name__=='__main__':run(Path(sys.argv[1]).resolve(strict=True),Path(sys.argv[2]) if len(sys.argv)>2 else None)
