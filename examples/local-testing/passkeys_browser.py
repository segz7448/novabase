#!/usr/bin/env python3
"""Exercise real Chromium WebAuthn with an isolated virtual CTAP2 authenticator."""
import argparse
import base64
from contextlib import contextmanager
import errno
import json
import os
import queue
from pathlib import Path
import secrets
import shutil
import sqlite3
import subprocess
import tempfile
import threading
import time
from urllib.request import Request,urlopen
from urllib.error import HTTPError
from smoke import Instance,expect,HOST
from workflows_smoke import free_port,capture_studio


@contextmanager
def temporary_fixture():
 # Chrome helpers can still finish a filesystem operation after the main
 # process exits. Retry only that specific removal race, without swallowing
 # a real cleanup error or marking an uncompleted test as passing.
 root=tempfile.mkdtemp(prefix='novabase-webauthn-')
 try:
  yield root
 finally:
  deadline=time.monotonic()+4
  while True:
   try:
    shutil.rmtree(root)
    break
   except FileNotFoundError:
    if not os.path.exists(root):break
    if time.monotonic()>=deadline:raise
   except OSError as failure:
    if failure.errno!=errno.ENOTEMPTY or time.monotonic()>=deadline:raise
   time.sleep(.08)


class ChromeSession:
 """Keep Chrome on Playwright's private pipe; no free-port or localhost CDP probe."""
 def __init__(self, root, chrome_bin=None, media=False):
  self.log_path=root/'chrome.log'
  self.log=self.log_path.open('w',encoding='utf-8')
  self.proc=None
  self.reader=None
  self.messages=queue.Queue()
  self.seq=0
  try:
   chrome=shutil.which(chrome_bin or os.environ.get('CHROME_BIN','google-chrome'))
   if not chrome:raise RuntimeError('Chrome executable not found')
   bridge=Path(__file__).resolve().parents[2]/'ui'/'tests'/'passkeys-cdp-bridge.mjs'
   self.proc=subprocess.Popen(['node',str(bridge),chrome,'media' if media else 'passkeys'],stdin=subprocess.PIPE,stdout=subprocess.PIPE,stderr=self.log,text=True,encoding='utf-8',bufsize=1)
   self.reader=threading.Thread(target=self.read_responses,daemon=True)
   self.reader.start()
   ready=self.response(10)
   if ready.get('ready') is not True:raise RuntimeError('Playwright did not confirm Chrome startup')
  except BaseException:
   self.close()
   details=self.log_path.read_text(errors='replace')[-2400:]
   if details:print(details)
   raise

 def read_responses(self):
  try:
   for line in self.proc.stdout:
    try:self.messages.put(json.loads(line))
    except ValueError:self.messages.put({'error':'Invalid Playwright protocol response'})
  finally:self.messages.put(None)

 def response(self, timeout):
  try:result=self.messages.get(timeout=timeout)
  except queue.Empty as error:raise RuntimeError('Timed out waiting on Playwright Chrome') from error
  if result is None:raise RuntimeError('Playwright Chrome exited before returning a response')
  return result

 def call(self,method,args=None,timeout=8):
  self.seq+=1
  self.proc.stdin.write(json.dumps({'id':self.seq,'method':method,'args':args or {}})+'\n')
  self.proc.stdin.flush()
  result=self.response(timeout)
  if result.get('id')!=self.seq or 'error' in result:raise RuntimeError(result.get('error','Unexpected Playwright CDP reply'))
  return result.get('result',{})

 def close(self):
  if self.proc:
   try:
    if self.proc.poll() is None:
     try:self.proc.stdin.write('{"stop":true}\n');self.proc.stdin.flush()
     except OSError:pass
     try:self.proc.wait(timeout=4)
     except subprocess.TimeoutExpired:
      self.proc.terminate()
      try:self.proc.wait(timeout=4)
      except subprocess.TimeoutExpired:self.proc.kill();self.proc.wait(timeout=4)
   finally:
    if self.reader:self.reader.join(timeout=1)
    self.proc.stdin.close();self.proc.stdout.close()
  self.log.close()


def run(binary,shot):
 with temporary_fixture() as tmp:
  root=Path(tmp);port=free_port();api=Instance(port);origin=f'http://localhost:{port}';prefix='/api/novabase/passkeys/users'
  password=secrets.token_hex(20);mail='passkey-admin@example.test'; usermail='passkey-user@example.test'
  env={**os.environ,'NOVABASE_PASSKEY_ORIGIN':origin,'NOVABASE_PASSKEY_COLLECTIONS':'users'}
  live=root/'data';pub=root/'public';pub.mkdir()
  (pub/'passkeys-test.html').write_text('''<!doctype html><meta charset=utf-8><title>NovaBase passkeys integration</title><style>body{background:#14202c;color:#ebf4ff;font:18px system-ui;padding:40px;max-width:660px;margin:auto}li{padding:13px;border-bottom:1px solid #425264}small{color:#83cdff}</style><h1>NovaBase WebAuthn</h1><p>Chromium • CTAP2 virtual authenticator • real NovaBase test server</p><ul id=proof></ul><small>Physical phone and security-key UX were not tested here.</small>''')
  opts=['--dir',str(live),'--hooksWatch=false','--publicDir',str(pub),'--authMaxFailures=3','--authLockoutSec=2']
  subprocess.run([binary,'superuser','upsert',mail,password,*opts],env=env,check=True,capture_output=True)
  log=(root/'server.log').open('wb');proc=subprocess.Popen([binary,'serve',*opts,'--http',f'{HOST}:{port}'],stdout=log,stderr=log,env=env)
  chrome=None
  try:
   for _ in range(100):
    expect(proc.poll() is None,'server exited')
    try: api.request('GET','/api/health');break
    except OSError:time.sleep(.06)
   else:raise RuntimeError('server did not start')
   admin=api.auth('_superusers',mail,password)
   user=api.request('POST','/api/collections/users/records',{'email':usermail,'password':password,'passwordConfirm':password},token=admin)
   token=api.auth('users',usermail,password)
   users=api.request('GET','/api/collections/users',token=admin)
   def req(method,path,payload=None,status=200,auth=None,at=origin):
    h={'Content-Type':'application/json','Origin':at}
    if auth:h['Authorization']=auth
    r=Request(origin+path,data=json.dumps(payload).encode() if payload is not None else None,headers=h,method=method)
    try:res=urlopen(r,timeout=6)
    except HTTPError as error:res=error
    with res:
     raw=res.read();expect(res.code==status,f'{method} {path}: expected {status}, got {res.code} ({raw[:160]!r})');return (json.loads(raw) if raw else None),res.headers
   req('POST',prefix+'/register/begin',{'password':password},401)
   req('POST',prefix+'/register/begin',{'password':password},403,auth=admin)
   req('POST',prefix+'/register/begin',{'password':'wrong'},400,auth=token)
   req('POST',prefix+'/login/begin',{},403,at='https://wrong.example.test')
   req('POST','/api/novabase/passkeys/_superusers/login/begin',{},404)
   req('POST','/api/novabase/passkeys/not_enabled/login/begin',{},404)
   chrome=ChromeSession(root)
   call=chrome.call
   def js(source):
    response=call('Runtime.evaluate',{'expression':f'(async()=>{{{source}}})()','awaitPromise':True,'returnByValue':True})
    if 'exceptionDetails' in response:raise RuntimeError(response.get('result',{}).get('description',response['exceptionDetails']))
    return response['result'].get('value')
   call('Page.navigate',{'url':origin+'/passkeys-test.html'});time.sleep(.5);call('WebAuthn.enable')
   key=call('WebAuthn.addVirtualAuthenticator',{'options':{'protocol':'ctap2','ctap2Version':'ctap2_1','transport':'internal','hasResidentKey':True,'hasUserVerification':True,'isUserVerified':True,'automaticPresenceSimulation':True}})['authenticatorId']
   js(f'''const {{novaBasePasskeys}}=await import('/_/novabase/passkeys.mjs'); window.sdk=novaBasePasskeys('users',()=>{json.dumps(token)}); window.password={json.dumps(password)}; window.api='/api/novabase/passkeys/users';''')
   registered=js("return await sdk.register(password,'Test device');")
   expect(registered['label']=='Test device','credential did not register')
   listed=js('return await sdk.list();');expect(len(listed['credentials'])==1 and listed['credentials'][0]['id']==registered['id'],'credential list mismatch')
   proof=js('return await sdk.login();');expect(proof['record']['id']==user['id'] and proof['token'],'discoverable login returned wrong account')
   js('''window.assertion=async()=>{const o=await fetch(api+'/login/begin',{method:'POST',headers:{'Content-Type':'application/json'},body:'{}'}).then(r=>r.json());const c=await navigator.credentials.get({publicKey:PublicKeyCredential.parseRequestOptionsFromJSON(o.options.publicKey)});return {session:o.session,credential:c.toJSON()};};''')
   replay=js('return await assertion();');req('POST',prefix+'/login/finish',replay);req('POST',prefix+'/login/finish',replay,400)
   origin_test=js('return await assertion();');decoded=json.loads(base64.urlsafe_b64decode(origin_test['credential']['response']['clientDataJSON']+'=='));decoded['origin']='https://wrong.example.test';origin_test['credential']['response']['clientDataJSON']=base64.urlsafe_b64encode(json.dumps(decoded).encode()).decode().rstrip('=')
   req('POST',prefix+'/login/finish',origin_test,400)
   expired=js('return await assertion();')
   with sqlite3.connect(live/'data.db',timeout=6) as db:db.execute('UPDATE _nb_passkey_sessions SET expires=0 WHERE id=?',(expired['session'],))
   req('POST',prefix+'/login/finish',expired,400)
   _,headers=req('POST',prefix+'/login/begin',{},429);expect(headers.get('Retry-After'),'lockout lacks Retry-After')
   req('POST','/api/collections/users/auth-with-password',{'identity':usermail,'password':password},429)
   time.sleep(2.25)
   expect(api.auth('users',usermail,password),'password fallback failed after lockout')
   call('WebAuthn.setUserVerified',{'authenticatorId':key,'isUserVerified':False})
   refused=js("const s=await fetch(api+'/login/begin',{method:'POST',headers:{'Content-Type':'application/json'},body:'{}'}).then(r=>r.json());const p=PublicKeyCredential.parseRequestOptionsFromJSON(s.options.publicKey);p.userVerification='discouraged';const c=await navigator.credentials.get({publicKey:p});return {session:s.session,credential:c.toJSON()};")
   req('POST',prefix+'/login/finish',refused,400)
   call('WebAuthn.setUserVerified',{'authenticatorId':key,'isUserVerified':True})
   expect(api.auth('users',usermail,password),'fallback failed after missing user verification')
   api.request('PATCH','/api/collections/users',{'authRule':'verified = true'},token=admin)
   denial=js('return await assertion();');req('POST',prefix+'/login/finish',denial,403)
   # Configure MFA without touching the enrolled credential. First factor must not mint a token.
   api.request('PATCH','/api/collections/users',{'authRule':'','mfa':{'enabled':True,'duration':180},'otp':{'enabled':True,'duration':180,'length':8}},token=admin)
   mfa=js('return await assertion();');response,_=req('POST',prefix+'/login/finish',mfa,401)
   expect(response.get('mfaId') and not response.get('token'),'passkey bypassed configured MFA')
   same=js('return await assertion();');same['mfaId']=response['mfaId'];req('POST',prefix+'/login/finish',same,400)
   password_with_mfa,_=req('POST','/api/collections/users/auth-with-password',{'identity':usermail,'password':password,'mfaId':response['mfaId']})
   expect(password_with_mfa['record']['id']==user['id'],'normal password second factor failed')
   api.request('PATCH','/api/collections/users',{'mfa':{'enabled':False,'duration':180}},token=admin)
   token=api.auth('users',usermail,password)
   js(f"const {{novaBasePasskeys}}=await import('/_/novabase/passkeys.mjs');window.sdk=novaBasePasskeys('users',()=>{json.dumps(token)});")
   req('DELETE',prefix+'/credentials/'+registered['id'],{'password':'bad'},400,auth=token)
   js(f"await sdk.remove({json.dumps(registered['id'])},password);")
   expect(len(js('return await sdk.list();')['credentials'])==0,'credential not revoked')
   denied=js('return await assertion();');req('POST',prefix+'/login/finish',denied,400)
   expect(api.auth('users',usermail,password),'fallback auth stopped after revocation')
   checks=['Resident passkey registered and signed in','Replay, wrong origin and expired challenge rejected','Shared login lockout blocked passkeys and passwords','Existing authentication rule still denied sign-in','MFA required a distinct password factor','Credential revoked; password fallback still worked']
   js(f"document.getElementById('proof').replaceChildren(...{json.dumps(checks)}.map(x=>Object.assign(document.createElement('li'),{{textContent:x}})));")
   if shot:
    shot.parent.mkdir(parents=True,exist_ok=True);shot.write_bytes(base64.b64decode(call('Page.captureScreenshot',{'format':'png'})['data']))
    who=api.request('GET','/api/collections/_superusers/records',token=admin)['items'][0]
    chrome.close();chrome=None
    capture_studio(root,port,admin,who,shot.with_name('nova-passkey-studio.png'),'#/studio/auth-settings',
      "const s=document.querySelector('select'); if(s){const o=[...s.options].find(x=>x.text.includes('users')&&!x.text.includes('super'));if(o&&s.value!==o.value){s.value=o.value;s.dispatchEvent(new Event('change',{bubbles:true}));}}",
      "(()=>{const e=[...document.querySelectorAll('p')].find(x=>x.textContent.includes('Passkey sign-in enabled for users'));if(e)e.scrollIntoView({block:'center'});return !!e;})()")
  except BaseException:
   log.flush(); print((root/'server.log').read_text()[-1400:]);raise
  finally:
   try:
    if chrome:chrome.close()
   finally:proc.terminate();proc.wait(timeout=7);log.close()
 print('PASS passkeys: browser CTAP2 enrollment/login; wrong password, origin, replay, missing user verification and expiry denied; shared lockout; AuthRule; distinct MFA; revocation and password fallback')

if __name__=='__main__':
 p=argparse.ArgumentParser(description=__doc__);p.add_argument('binary');p.add_argument('--screenshot',type=Path);a=p.parse_args();run(Path(a.binary).resolve(strict=True),a.screenshot)
