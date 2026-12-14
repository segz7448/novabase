#!/usr/bin/env python3
"""Verify private durable app inbox, recipient-scoped realtime, and read state."""
import json
import os
from pathlib import Path
import secrets
import sqlite3
import socket
import subprocess
import sys
import tempfile
import time
from smoke import HOST, Instance, expect, read_event
from workflows_smoke import capture_studio, free_port


def run(binary, shot=None):
 with tempfile.TemporaryDirectory() as tmp:
  root=Path(tmp); port=free_port();api=Instance(port);log=(root/'log').open('wb')
  opts=['--dir',str(root/'data'),'--hooksWatch=false'];admin_email='inbox-admin@example.test';pw=secrets.token_hex(20)
  subprocess.run([binary,'superuser','upsert',admin_email,pw,*opts],check=True,capture_output=True)
  def boot():
   proc=subprocess.Popen([binary,'serve',*opts,'--http',f'{HOST}:{port}'],stdout=log,stderr=subprocess.STDOUT)
   for _ in range(100):
    expect(proc.poll() is None,'server exited')
    try:api.request('GET','/api/health');return proc
    except OSError:time.sleep(.06)
   proc.kill();proc.wait();raise RuntimeError('server did not start')
  proc=boot();base='/api/novabase/inbox';clients=[]
  try:
   admin=api.auth('_superusers',admin_email,pw)
   def user(email):
    row=api.request('POST','/api/collections/users/records',{'email':email,'password':pw,'passwordConfirm':pw},token=admin)
    return row['id'],api.auth('users',email,pw)
   alice,a=user('inbox-alice@example.test');bob,b=user('inbox-bob@example.test')
   def wire(token,status=204):
    conn,res,cid=api.open_realtime();clients.append(conn)
    api.request('POST','/api/realtime',{'clientId':cid,'subscriptions':['novabase-inbox']},token=token,status=status)
    return conn,res
   ca,ra=wire(a);cb,rb=wire(b);wire(None,403)
   api.request('GET',base,status=401);api.request('GET',base,token=admin,status=403)
   def payload(member,title):return {'collection':'users','recipient':member,'kind':'order.ready','title':title,'body':'Your requested order is ready.','data':{'order':19}}
   def send(member,title,key,status=201):return api.request('POST',base+'/publish',payload(member,title),token=admin,key=key,status=status)
   api.request('POST',base+'/publish',payload(alice,'spoof'),token=b,status=403)
   send('missing','Unknown','invalid',404)
   first=send(alice,'Ready for pickup','alice-order');event=read_event(ra)
   expect(event and event[0]=='novabase-inbox' and event[1]=={'changed':True},'missing minimal own SSE invalidation')
   def quiet(conn,res):
    conn.sock.settimeout(.24)
    try:
     event=read_event(res);expect(not event,'unexpected SSE notice '+str(event))
    except (TimeoutError,socket.timeout):pass
    finally:conn.close()
   quiet(cb,rb)
   replay=send(alice,'Ready for pickup','alice-order',200);expect(replay['replayed'] and replay['id']==first['id'],'retry created duplicate')
   quiet(ca,ra)
   send(alice,'Different','alice-order',409)
   send(alice,'Second message','alice-second'); other=send(bob,'Private for Bob','bob-first')
   got=api.request('GET',base+'?limit=1',token=a);expect(got['unreadCount']==2 and got['items'][0]['title']=='Second message' and got['nextCursor'],'bad first page')
   nextpage=api.request('GET',base+'?limit=1&cursor='+got['nextCursor'],token=a);expect(nextpage['items'][0]['id']==first['id'] and not nextpage['nextCursor'],'bad second page')
   expect(api.request('GET',base+'?cursor='+first['id'],token=b)['items']==[],'foreign cursor scoped to another recipient')
   onlybob=api.request('GET',base,token=b);expect([x['id'] for x in onlybob['items']]==[other['id']],'peer read another inbox')
   api.request('PATCH',base+'/'+first['id'],{'read':True},token=b,status=404)
   read=api.request('PATCH',base+'/'+first['id'],{'read':True},token=a)
   expect(read['readAtMs'] and api.request('PATCH',base+'/'+first['id'],{'read':True},token=a)==read,'read time is not idempotent')
   expect(api.request('GET',base+'?unread=1',token=a)['unreadCount']==1,'unread state did not update')
   api.request('PATCH',base+'/'+first['id'],{'read':False},token=a)
   expect(api.request('POST',base+'/read-all',token=a)['changed']==2 and api.request('POST',base+'/read-all',token=a)['changed']==0,'read-all not atomic or idempotent')
   proc.terminate();proc.wait(timeout=8);proc=boot()
   restored=api.request('GET',base,token=a);expect(restored['unreadCount']==0 and len(restored['items'])==2 and restored['items'][1]['data']=={'order':19},'inbox did not survive restart')
   expect(api.request('GET',base,token=b)['unreadCount']==1,'read-all changed peer state')
   if shot:
    who=api.request('GET','/api/collections/_superusers/records',token=admin)['items'][0]
    values=json.dumps({'Auth collection':'users','Recipient record ID':alice,'Notification kind':'order.ready','Notification title':'From Studio','Notification body':'A private fixture notification'})
    capture_studio(root,port,admin,who,shot,'#/studio/app-inbox',
      f"(()=>{{const btn=[...document.querySelectorAll('button')].find(x=>x.textContent==='Publish in-app notification');if(!btn||window.sent)return;window.sent=true;for(const [k,v] of Object.entries({values}))document.querySelector('[aria-label=\"'+k+'\"]').value=v;btn.click();}})()",
      "document.body.innerText.includes('Notification saved:')")
    expect(api.request('GET',base,token=a)['items'][0]['title']=='From Studio','published Studio notice missing from recipient inbox')
   api.request('DELETE','/api/collections/users/records/'+alice,token=admin,status=204)
   api.request('GET',base,token=a,status=401)
   with sqlite3.connect(root/'data'/'data.db',timeout=4) as sql:
    expect(sql.execute('SELECT COUNT(*) FROM _nb_app_inbox WHERE recipient=?',(alice,)).fetchone()[0]==0,'deleted account left live inbox data')
  except BaseException:
   log.flush();print((root/'log').read_text()[-2500:]);raise
  finally:
   for c in clients:c.close()
   if proc.poll() is None:proc.terminate();proc.wait(timeout=8)
   log.close()
 print('PASS private app inbox: guarded realtime isolation, dedupe conflict and replay, cursor pagination, read/read-all, recipient data survives restart and account deletion revokes access')

if __name__=='__main__':run(Path(sys.argv[1]).resolve(strict=True),Path(sys.argv[2]) if len(sys.argv)>2 else None)
