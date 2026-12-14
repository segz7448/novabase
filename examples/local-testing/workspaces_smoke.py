#!/usr/bin/env python3
"""Run real workspace auth and storage isolation checks with synthetic data."""
import os
import json
from pathlib import Path
import secrets
import subprocess
import sys
import tempfile
import time
from urllib.request import Request,urlopen
from urllib.error import HTTPError
from smoke import Instance,expect,HOST
from workflows_smoke import free_port,capture_studio


def run(binary, screenshot=None):
 with tempfile.TemporaryDirectory() as tmp:
    root=Path(tmp);port=free_port();api=Instance(port);log=root/'server.log';domain=f'http://{HOST}:{port}'
    adminmail='workspace-admin@example.test';password=secrets.token_hex(24)
    flags=['--dir',str(root/'data'),'--hooksWatch=false']
    subprocess.run([binary,'superuser','upsert',adminmail,password,*flags],check=True,capture_output=True)
    with log.open('ab') as sink:
      p=subprocess.Popen([binary,'serve',*flags,'--http',f'{HOST}:{port}'],stdout=sink,stderr=sink)
    base='/api/novabase/workspaces'
    try:
      for _ in range(100):
        expect(p.poll() is None,'server exited');
        try: api.request('GET','/api/health'); break
        except OSError: time.sleep(.05)
      else: raise RuntimeError('server not ready')
      admin=api.auth('_superusers',adminmail,password)
      api.request('POST','/api/collections',{'type':'auth','name':'partners','fields':[]},token=admin)
      def user(name,id,collection='users'):
        email=name+'@example.test'
        row=api.request('POST',f'/api/collections/{collection}/records',{'id':id,'email':email,'password':password,'passwordConfirm':password},token=admin)
        return row,api.auth(collection,email,password)
      alice,at=user('alice','sameidentity001'); bob,bt=user('bob','secondmember001'); carol,ct=user('carol','viewerrecord001')
      cousin,xt=user('cousin','partnerident001','partners')
      api.request('POST',base,{'name':'unauthorized'},token=at,status=403)
      def provision(name,row):
        return api.request('POST',base,{'name':name,'authCollection':row['collectionId'],'account':row['id']},token=admin,status=201)['id']
      w=provision('Workspace Alpha',alice); other=provision('Workspace Beta',cousin); path=base+'/'+w; otherpath=base+'/'+other
      api.request('GET',path,status=401);api.request('GET',path,token=xt,status=404);api.request('GET',otherpath,token=at,status=404)
      expect(api.request('GET',base,token=at)['workspaces'][0]['id']==w,'owner workspace list incorrect')
      api.request('GET',path+'/documents',token=xt,status=404)
      def makeinv(row,role):
        return api.request('POST',path+'/invites',{'authCollection':row['collectionId'],'account':row['id'],'role':role,'hours':24},token=at,status=201)
      first=makeinv(bob,'editor'); second=makeinv(carol,'viewer'); revoked=makeinv(cousin,'viewer')
      listinv=api.request('GET',path+'/invites',token=at)
      expect(first['code'] not in json.dumps(listinv) and len(listinv['invites'])==3,'secret leaked in invite list')
      api.request('DELETE',path+'/invites/'+revoked['id'],token=at,status=204)
      api.request('POST',base+'/join',{'code':revoked['code']},token=xt,status=404)
      api.request('POST',base+'/join',{'code':first['code']},token=xt,status=404)
      for code,tok in ((first['code'],bt),(second['code'],ct)):
        expect(api.request('POST',base+'/join',{'code':code},token=tok)['workspaceId']==w,'invite scope mismatch')
        api.request('POST',base+'/join',{'code':code},token=tok,status=404)
      api.request('GET',path+'/members',token=bt,status=403)
      doc=api.request('POST',path+'/documents',{'key':'team-note','body':{'value':7}},token=bt,status=201); dp=path+'/documents/'+doc['id']
      api.request('GET',dp,token=xt,status=404); api.request('GET',otherpath+'/documents/'+doc['id'],token=xt,status=404)
      expect(api.request('GET',dp,token=ct)['body']=={'value':7},'viewer read failed')
      api.request('PATCH',dp,{'key':'team-note','body':{},'revision':doc['revision']},token=ct,status=403)
      new=api.request('PATCH',dp,{'key':'team-note','body':{'value':8},'revision':doc['revision']},token=bt)
      api.request('DELETE',dp,token=bt,status=409,extra_headers={'If-Match':doc['revision']})
      def request(method,route,token,status,data=None):
        r=Request(domain+route,method=method,data=data,headers={'Authorization':token,'Content-Type':'application/octet-stream','X-NovaBase-File-Name':'team-notes.txt'})
        try: response=urlopen(r,timeout=5)
        except HTTPError as error: response=error
        with response:
          expect(response.status==status,f'{method} {route}: {response.status}, wanted {status}')
          return response.read(),response.headers
      payload=b'private team file\n'; raw,_=request('POST',path+'/files',bt,201,payload); fid=json.loads(raw)['id']; fp=path+'/files/'+fid
      received,h=request('GET',fp,ct,200);expect(received==payload and h.get('Content-Disposition','').startswith('attachment') and 'no-store' in h.get('Cache-Control',''),'file changed or unsafe headers')
      request('GET',fp,xt,404); request('GET',otherpath+'/files/'+fid,xt,404)
      owner_path=path+'/members/'+alice['collectionId']+'/'+alice['id']; editor_path=path+'/members/'+bob['collectionId']+'/'+bob['id']; view_path=path+'/members/'+carol['collectionId']+'/'+carol['id']
      api.request('DELETE',owner_path,token=at,status=409)
      api.request('PATCH',editor_path,{'role':'admin'},token=at,status=204)
      api.request('PATCH',owner_path,{'role':'viewer'},token=bt,status=403)
      api.request('DELETE',view_path,token=bt,status=204);request('GET',fp,ct,404)
      expect(api.request('GET',dp,token=bt)['revision']==new['revision'],'final saved revision changed unexpectedly')
      if screenshot:
        admin_record=api.request('GET','/api/collections/_superusers/records',token=admin)['items'][0]
        capture_studio(root,port,admin,admin_record,screenshot,'#/studio/workspaces',
            "[...document.querySelectorAll('button')].find(b=>b.textContent.includes('Workspace Alpha'))?.click()",
            "document.body.innerText.includes('team-note') && document.body.innerText.includes('team-notes.txt')")
      api.request('DELETE','/api/collections/users/records/'+alice['id'],token=admin,status=204)
      api.request('GET',path,token=bt,status=404)
      api.request('PATCH',editor_path,{'role':'owner'},token=admin,status=204)
      api.request('GET',path,token=bt)
      api.request('DELETE',path,token=bt,status=204)
      api.request('GET',path,token=bt,status=404)
      api.request('GET',otherpath,token=xt)
      print('PASS workspaces: 2 tenants, independent principals in separate auth collections, 3 invite paths, replay denied, tenant file & document isolation, stale revision, last-owner protection, revocation, recovery, and cascaded deletion')
    except BaseException:
      print(log.read_text()[-1600:]);raise
    finally:
      if p.poll() is None: p.terminate();p.wait(timeout=7)

if __name__=='__main__':run(Path(sys.argv[1]).resolve(strict=True),Path(sys.argv[2]) if len(sys.argv)>2 else None)
