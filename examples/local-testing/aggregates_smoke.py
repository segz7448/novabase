#!/usr/bin/env python3
"""Validate SQLite computed aggregates for multiple non-admin identities."""
import json
import os
from pathlib import Path
import secrets
import subprocess
import sys
import tempfile
import time
from urllib.parse import urlencode
from smoke import HOST, Instance, expect
from workflows_smoke import capture_studio, free_port


def run(binary, shot=None):
 with tempfile.TemporaryDirectory() as tmp:
  root=Path(tmp);port=free_port();api=Instance(port)
  opts=['--dir',str(root/'data'),'--hooksWatch=false']
  env={**os.environ,'NOVABASE_AGGREGATES':'invoice_totals.amount,invoice_totals.quantity,invoice_totals.hidden_num,restricted_totals.*'}
  password=secrets.token_hex(20);email='aggregates@example.test'
  subprocess.run([binary,'superuser','upsert',email,password,*opts],check=True,env=env,capture_output=True)
  log=(root/'server.log').open('wb')
  proc=subprocess.Popen([binary,'serve',*opts,'--http',f'{HOST}:{port}'],env=env,stdout=log,stderr=subprocess.STDOUT)
  try:
   for _ in range(100):
    expect(proc.poll() is None,'server exited')
    try:api.request('GET','/api/health');break
    except OSError:time.sleep(.06)
   else:raise RuntimeError('server did not start')
   admin=api.auth('_superusers',email,password)
   def user(mail):
    row=api.request('POST','/api/collections/users/records',{'email':mail,'password':password,'passwordConfirm':password},token=admin)
    return row['id'],api.auth('users',mail,password)
   alice,token_a=user('alicia@example.test');bob,token_b=user('bobby@example.test');_,outsider=user('outsider@example.test')
   def collection(name,fields,rule=None):
    return api.request('POST','/api/collections',{'name':name,'type':'base','fields':fields,'listRule':rule},token=admin)
   collection('aggregate_memberships',[{'name':'group_name','type':'text'},{'name':'member','type':'text'}])
   fields=[{'name':k,'type':'number','hidden':k=='hidden_num'} for k in ['amount','quantity','hidden_num','not_allowed']]+[{'name':'group_name','type':'text'}]
   rule='@request.auth.id != "" && @collection.aggregate_memberships.group_name ?= group_name && @collection.aggregate_memberships.member ?= @request.auth.id'
   col=collection('invoice_totals',fields,rule);collection('restricted_totals',[]);collection('unconfigured_totals',[],'')
   def add(c,data):return api.request('POST','/api/collections/'+c+'/records',data,token=admin)
   for group,member in [('blue',alice),('blue',alice),('red',bob)]:add('aggregate_memberships',{'group_name':group,'member':member})
   for group,amount,qty in [('blue',10.25,2),('blue',10.25,5),('red',900.0,18),('other',3500.0,1)]:
    add('invoice_totals',{'group_name':group,'amount':amount,'quantity':qty,'hidden_num':123,'not_allowed':456})
   path='/api/novabase/aggregates/invoice_totals'
   def agg(token=None,fields='amount,quantity',f=None,status=200,p=path):
    q={'metrics':fields}
    if f is not None:q['filter']=f
    return api.request('GET',p+'?'+urlencode(q),token=token,status=status)
   result=agg(token_a);expect(result=={'count':2,'fields':{'amount':{'sum':20.5,'avg':10.25,'min':10.25,'max':10.25},'quantity':{'sum':7,'avg':3.5,'min':2,'max':5}}},'duplicate join or unauthorized amounts affected result '+json.dumps(result))
   real_list=api.request('GET','/api/collections/invoice_totals/records',token=token_a)
   expect(real_list['totalItems']==result['count'],'record-list rule and aggregate disagree')
   expect(agg(token_b)['fields']['amount']['sum']==900,'peer sum includes unrelated record')
   zero={'count':0,'fields':{'amount':{'sum':0,'avg':None,'min':None,'max':None}}}
   expect(agg(None,'amount')==zero and agg(outsider,'amount')==zero and agg(token_a,'amount','group_name="red"')==zero,'unmatched identity/filter observed row')
   expect(agg(token_a,'amount','quantity >= 4')['count']==1 and agg(token_a,'')=={'count':2,'fields':{}},'filter/count result wrong')
   expect(agg(token_a,'amount',p='/api/novabase/aggregates/'+col['id'])['count']==2,'stable collection ID not accepted')
   for field in ['hidden_num','not_allowed','amount,amount','amount)']:agg(token_a,field,status=400)
   for f in ['hidden_num=123','@collection.aggregate_memberships.member="x"','group_name:lower="blue"']:agg(token_a,'amount',f,status=400)
   agg(token_a,'',p='/api/novabase/aggregates/restricted_totals',status=403)
   agg(token_a,'',p='/api/novabase/aggregates/unconfigured_totals',status=404)
   expect(agg(admin,'amount')['count']==4,'superuser preview does not count all rows')
   if shot:
    who=api.request('GET','/api/collections/_superusers/records',token=admin)['items'][0]
    capture_studio(root,port,admin,who,shot,'#/studio/api',
     "(()=>{const select=document.querySelector('select');if(!select)return;const o=[...select.options].find(x=>x.textContent.includes('invoice_totals'));if(!o)return;if(select.value!==o.value){select.value=o.value;select.dispatchEvent(new Event('change',{bubbles:true}));return;}if(!document.querySelector('input[aria-label=\"Aggregate fields\"]')){[...document.querySelectorAll('button')].find(x=>x.textContent==='Aggregates')?.click();return;}const ai=document.querySelector('input[aria-label=\"Aggregate fields\"]');const b=[...document.querySelectorAll('button')].find(x=>x.textContent==='Run aggregate preview');if(ai&&b&&!window.executed){window.executed=true;ai.value='amount,quantity';b.click();}})()",
     "(()=>{const h=[...document.querySelectorAll('h3')].find(x=>x.textContent==='Collection aggregates');if(h&&document.body.innerText.includes('4 matching records')){h.scrollIntoView({block:'center'});return true}return false})()")
  except BaseException:
   log.flush();print((root/'server.log').read_text()[-2300:]);raise
  finally:proc.terminate();proc.wait(timeout=8);log.close()
 print('PASS SQLite aggregates: list-rule join deduplicated; owner and peer totals isolated; guest and no matches empty; filters, count, hidden/unconfigured denial, superuser preview')

if __name__=='__main__':run(Path(sys.argv[1]).resolve(strict=True),Path(sys.argv[2]) if len(sys.argv)>2 else None)
