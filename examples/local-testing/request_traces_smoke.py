#!/usr/bin/env python3
"""Follow real queue/function/record-webhook traces and verify private metadata stays out."""
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import re
import secrets
import subprocess
import sys
import tempfile
import threading
import time
from urllib.request import Request, urlopen
from smoke import HOST, Instance, expect
from workflows_smoke import capture_studio, free_port


def retry_parent_spans_ready(spans):
 deliveries=[s for s in spans if s['kind']=='record-webhook']
 persisted={s['id'] for s in spans}
 return {s.get('attempt') for s in deliveries}=={1,2} and all(s.get('parentId') in persisted for s in deliveries)


def run(binary, shot=None):
 with tempfile.TemporaryDirectory() as tmp:
  root=Path(tmp);functions=root/'functions';functions.mkdir();port=free_port();api=Instance(port)
  seen=[]
  class Receiver(BaseHTTPRequestHandler):
   def log_message(self,*_):pass
   def do_POST(self):
    seen.append((self.headers.get('X-NovaBase-Delivery-Id'),self.headers.get('X-NovaBase-Trace-Id')))
    self.rfile.read(int(self.headers['Content-Length']));self.send_response(503 if len(seen)==1 else 204);self.end_headers()
  receiver=ThreadingHTTPServer((HOST,0),Receiver)
  threading.Thread(target=receiver.serve_forever,daemon=True).start()
  (functions/'write.js').write_text('const r = new Record($app.findCollectionByNameOrId("trace_orders")); r.set("item", ctx.body.item); $app.save(r); return {status:200,body:{id:r.id}};')
  (functions/'reject.js').write_text('return {status:418,body:{note:"not retained"}};')
  email='traces-admin@example.test';pw=secrets.token_hex(20)
  opts=['--dir',str(root/'data'),'--hooksWatch=false','--functionsDir',str(functions)]
  env={**os.environ,'NOVABASE_TRACE_PERCENT':'100'};base='/api/novabase/request-traces';log=(root/'process.log').open('wb');server=None
  subprocess.run([binary,'superuser','upsert',email,pw,*opts],check=True,env=env,capture_output=True)
  def boot():
   p=subprocess.Popen([binary,'serve',*opts,'--http',f'{HOST}:{port}'],env=env,stdout=log,stderr=subprocess.STDOUT)
   for _ in range(100):
    expect(p.poll() is None,'server exited')
    try:api.request('GET','/api/health');return p
    except OSError:time.sleep(.04)
   p.kill();p.wait();raise RuntimeError('server not ready')
  def post(path,body,claimed=None):
   headers={'Authorization':admin,'Content-Type':'application/json'}
   if claimed:headers['X-NovaBase-Trace-Id']=claimed
   with urlopen(Request(f'http://{HOST}:{port}'+path,json.dumps(body).encode(),headers,method='POST'),timeout=8) as r:
    return r.headers.get('X-NovaBase-Trace-Id'),json.load(r)
  def get_trace(trace_id):
   try:return api.request('GET',base+'/'+trace_id,token=admin)['spans']
   except RuntimeError as e:
    if 'got 404' not in str(e):raise
    return []
  try:
   server=boot();admin=api.auth('_superusers',email,pw)
   api.request('GET',base,status=401)
   user='trace-reader@example.test';api.request('POST','/api/collections/users/records',{'email':user,'password':pw,'passwordConfirm':pw},token=admin)
   api.request('GET',base,token=api.auth('users',user,pw),status=403)
   api.request('POST','/api/collections',{'name':'trace_orders','type':'base','fields':[{'name':'item','type':'text'}]},token=admin)
   api.request('POST','/api/collections/_nb_hooks/records',{'name':'trace fixture','collection':'trace_orders','enabled':True,'kind':'webhook','events':['create'],'url':f'http://{HOST}:{receiver.server_port}/receiver-secret'},token=admin)
   api.request('POST','/api/collections/_nb_queues/records',{'name':'write-orders','handler_type':'function','target':'write'},token=admin)
   marker='private-body-'+secrets.token_hex(15);second='private-query-'+secrets.token_hex(15);claimed='a'*32
   trace,job=post('/api/novabase/queues/write-orders/enqueue?opaque='+second,{'payload':{'item':marker},'delay':3},claimed)
   expect(re.fullmatch('[0-9a-f]{32}',trace) and trace!=claimed,'missing or untrusted trace ID')
   end=time.monotonic()+2
   while time.monotonic()<end:
    if get_trace(trace):break
    time.sleep(.09)
   else:raise RuntimeError('request root did not persist before restart')
   server.kill();server.wait(timeout=6);server=boot()
   end=time.monotonic()+14
   while time.monotonic()<end:
    spans=get_trace(trace)
    # The queue attempt closes after deliverOutbox finishes its child span.
    # The trace writer can flush the child in a separate batch from the parent.
    if retry_parent_spans_ready(spans):break
    time.sleep(.12)
   else:raise RuntimeError('missing post-restart webhook attempts or their persisted queue parent spans: '+json.dumps(spans))
   roots=[s for s in spans if s['kind']=='request'];expect(len(roots)==1 and roots[0]['name']=='POST /api/novabase/queues/{queue}/enqueue','concrete URL appears or incorrect root '+json.dumps(roots))
   function=next(s for s in spans if s['kind']=='function');work=next(s for s in spans if s['id']==function['parentId'])
   expect(work['kind']=='queue' and work['parentId']==roots[0]['id'],'function not linked to persistent job and HTTP root')
   deliveries=sorted((s for s in spans if s['kind']=='record-webhook'),key=lambda s:s['attempt'])
   expect([s['status'] for s in deliveries]==[503,204],'webhook failure or retry missing')
   by_id={s['id']:s for s in spans}
   for delivery in deliveries:
    parent=by_id[delivery['parentId']]
    expect(parent['kind']=='queue' and parent['parentId']==function['id'],'durable outbox lost its persisted queue/function ancestry')
   expect(len(seen)==2 and seen[0][0]==seen[1][0] and all(x[1] is None for x in seen),'trace changed external delivery identity or leaked out');payload=json.dumps(spans)
   expect(all(x not in payload for x in [marker,second,claimed,'receiver-secret',email,pw,job['id']]),'trace leaked request data')
   api.request('GET',base+'/'+trace,token=api.auth('users',user,pw),status=403)
   api.request('POST','/api/novabase/fn/reject',{},token=admin,status=418)
   for _ in range(20):
    err=api.request('GET',base+'?minStatus=400',token=admin)
    if any(s['status']==418 for s in err['requests']):break
    time.sleep(.1)
   else:raise RuntimeError('status-filtered recent list missed failure')
   if shot:
    who=api.request('GET','/api/collections/_superusers/records',token=admin)['items'][0]
    capture_studio(root,port,admin,who,shot,'#/studio/request-traces',
        f"(()=>{{const i=document.querySelector('input[aria-label=\"Trace ID\"]');const b=[...document.querySelectorAll('button')].find(v=>v.textContent==='Find trace');if(i&&b&&!window.clicked){{window.clicked=true;i.value='{trace}';b.click();}}}})()",
        "document.body.innerText.includes('Trace detail') && document.body.innerText.includes('attempt 2')")
  except BaseException:
   log.flush();print((root/'process.log').read_text()[-2700:]);raise
  finally:
   if server and server.poll() is None:server.terminate();server.wait(timeout=8)
   receiver.shutdown();receiver.server_close();log.close()
 print('PASS local traces: sampled HTTP to durable queue, real JS write, durable webhook failure/retry across process restart; status filters, no leaked inputs, private read access')

if __name__=='__main__':run(Path(sys.argv[1]).resolve(strict=True),Path(sys.argv[2]) if len(sys.argv)>2 else None)
