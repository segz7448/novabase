#!/usr/bin/env python3
"""Check sampled real list reads and the SQLite planner before/after an index."""
import json
import os
from pathlib import Path
import secrets
import sqlite3
import subprocess
import sys
import tempfile
import time
from urllib.parse import urlencode
from smoke import Instance, expect, HOST
from workflows_smoke import free_port, capture_studio


def run(binary, shot=None):
 with tempfile.TemporaryDirectory() as tmp:
  root=Path(tmp); data=root/'data'; port=free_port(); api=Instance(port)
  opts=['--dir',str(data),'--hooksWatch=false']; env={**os.environ,'NOVABASE_SQLITE_ADVISOR':'1'}
  email='advisor@example.test'; password=secrets.token_hex(20)
  subprocess.run([binary,'superuser','upsert',email,password,*opts],check=True,capture_output=True,env=env)
  server=subprocess.Popen([binary,'serve',*opts,'--http',f'{HOST}:{port}'],env=env,stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL)
  try:
   for _ in range(100):
    expect(server.poll() is None,'server exited')
    try:api.request('GET','/api/health');break
    except OSError:time.sleep(.06)
   else:raise RuntimeError('server did not start')
   admin=api.auth('_superusers',email,password)
   api.request('POST','/api/collections',{'name':'advisor_items','type':'base','fields':[{'name':'category','type':'text'},{'name':'score','type':'number'}]},token=admin)
   entries='/api/collections/advisor_items/records';endpoint='/api/novabase/sqlite-advisor'; marker='private-'+secrets.token_hex(16)
   with sqlite3.connect(data/'data.db',timeout=6) as db:
    db.executemany('INSERT INTO advisor_items(id,category) VALUES(?,?)',[(f'fixture{i:08d}',marker if i==0 else f'other-{i}') for i in range(4000)])
   api.request('GET',endpoint,status=401)
   initial=api.request('GET',endpoint,token=admin);expect(initial['enabled'] and not initial['findings'],'initial report not empty')
   filter_api=entries+'?'+urlencode({'filter':f'category = "{marker}"','skipTotal':'1'})
   for _ in range(9):
    expect(len(api.request('GET',filter_api,token=admin,extra_headers={'Cache-Control':'no-cache'})['items'])==1,'real filter found wrong rows')
   report=api.request('GET',endpoint,token=admin); matches=[f for f in report['findings'] if f['collection']=='advisor_items' and f['field']=='category']
   expect(len(matches)==1,'missing observed SQLite read '+json.dumps(report)); match=matches[0]
   expect(match['count']==9 and match['sample']==9 and match['p95Micros']>0 and match['status']=='scan' and match['suggestion'].startswith('CREATE INDEX '),'incorrect scan evidence '+json.dumps(match))
   expect(marker not in json.dumps(report),'filter value was disclosed')
   ordered_api=entries+'?'+urlencode({'filter':'category = \"common\"','sort':'-score','perPage':'6','skipTotal':'1'})
   expected=list(range(90,84,-1))
   def check_order():
    rows=api.request('GET',ordered_api,token=admin,extra_headers={'Cache-Control':'no-cache'})['items']
    expect([x['score'] for x in rows]==expected,'wrong descending records')
   with sqlite3.connect(data/'data.db',timeout=6) as db:
    db.executemany('INSERT INTO advisor_items(id,category,score) VALUES(?,?,?)',[(f'ordered{i:08d}','common',i) for i in range(1,91)])
   for _ in range(6): check_order()
   ordered=next((f for f in api.request('GET',endpoint,token=admin)['findings'] if f.get('sortField')=='score'),None)
   expect(ordered is not None and ordered['direction']=='DESC' and ordered['status']=='sort','missing ordered plan '+json.dumps(ordered))
   expect(' (\"category\", \"score\");' in ordered['suggestion'] and ordered['count']==6,'wrong ordered candidate '+json.dumps(ordered))
   if shot:
    who=api.request('GET','/api/collections/_superusers/records',token=admin)['items'][0]
    capture_studio(root,port,admin,who,shot,'#/studio/sqlite-advisor','void 0',"document.body.innerText.includes('Full scan on probe') && document.body.innerText.includes('advisor_items.category sorted by score DESC')")
   with sqlite3.connect(data/'data.db',timeout=6) as db:
    expect(not any(row[3]=='c' for row in db.execute('PRAGMA index_list(advisor_items)')),'advisor created an index')
    db.execute(match['suggestion'])
    db.execute(ordered['suggestion'])
   check_order()
   report=api.request('GET',endpoint,token=admin);indexed=next(f for f in report['findings'] if f['collection']=='advisor_items' and f['field']=='category' and not f.get('sortField'))
   covered=next(f for f in report['findings'] if f.get('sortField')=='score')
   expect(covered['status']=='indexed' and 'suggestion' not in covered,'ordered candidate not covered')
   expect(indexed['status']=='indexed' and 'suggestion' not in indexed,'already indexed filter still suggested')
  finally:server.terminate();server.wait(timeout=7)
 print('PASS SQLite advisor: real SQLite filter reads, minimum sample and p95, superuser only, no values, scan candidate, no auto-apply, candidate withdrawn after index')

if __name__=='__main__':run(Path(sys.argv[1]).resolve(strict=True),Path(sys.argv[2]) if len(sys.argv)>2 else None)
