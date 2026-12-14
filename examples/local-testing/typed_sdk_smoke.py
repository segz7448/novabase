#!/usr/bin/env python3
"""Generate, type-check and exercise the typed SDK against a real loopback server."""
import json
import os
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


def run(binary,screenshot=None):
    with tempfile.TemporaryDirectory() as tmp:
        root=Path(tmp); port=free_port(); api=Instance(port); origin=f'http://{HOST}:{port}'; endpoint='/api/novabase/sdk/typescript'
        password=secrets.token_hex(20);email='sdk-test@example.test';opts=['--dir',str(root/'data'),'--hooksWatch=false']
        subprocess.run([binary,'superuser','upsert',email,password,*opts],check=True,capture_output=True)
        p=subprocess.Popen([binary,'serve',*opts,'--http',f'{HOST}:{port}'],stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL)
        try:
            for _ in range(100):
                expect(p.poll() is None,'server exited')
                try:api.request('GET','/api/health');break
                except OSError:time.sleep(.05)
            else:raise RuntimeError('server not ready')
            admin=api.auth('_superusers',email,password)
            fields=[{'name':'price','type':'number','required':True},{'name':'status','type':'select','required':True,'values':['new','sent']},{'name':'credential','type':'text','hidden':True}]
            order=api.request('POST','/api/collections',{'name':'orders','type':'base','listRule':'','viewRule':'','fields':fields},token=admin)
            view=api.request('POST','/api/collections',{'name':'totals','type':'view','listRule':'','viewRule':'','viewQuery':'SELECT id, price FROM orders'},token=admin)
            schema=root/'schema.json';schema.write_text(json.dumps([view,order]))
            def gen(path):return subprocess.run([binary,'sdk-ts',str(path)],check=True,capture_output=True).stdout
            generated=gen(schema);schema.write_text(json.dumps([order,view]));expect(gen(schema)==generated,'SDK order is not deterministic')
            try:
                urlopen(origin+endpoint,timeout=5).close(); raise RuntimeError('guest SDK generation should fail')
            except HTTPError as error:
                expect(error.code==401,'guest SDK failure not 401')
            with urlopen(Request(origin+endpoint,headers={'Authorization':admin}),timeout=5) as res:
                live=res.read();expect(res.headers.get('Cache-Control')=='no-store' and b'"orders"' in live and b'"credential"' not in live and b'_superusers' not in live,'unsafe SDK response')
            (root/'sdk.ts').write_bytes(generated)
            (root/'types.ts').write_text('''import { novaBaseClient, type Row } from './sdk';
const api = novaBaseClient('https://example.test');
void api.create('orders',{price:12,status:'new'});
void api.update('orders','abc',{price:23});
void api.get('totals','abc');
// @ts-expect-error wrong price type
void api.create('orders',{price:'12',status:'new'});
// @ts-expect-error unknown value
void api.update('orders','abc',{status:'paid'});
// @ts-expect-error hidden input
void api.update('orders','abc',{credential:'private'});
// @ts-expect-error nonexistent collection
void api.list('renamed_orders');
// @ts-expect-error view is read only
void api.remove('totals','abc');
// @ts-expect-error missing required value
void api.create('orders',{price:12});
// @ts-expect-error hidden result
const hidden: keyof Row<'orders'> = 'credential';
''')
            (root/'run.cjs').write_text('''const {novaBaseClient,NovaBaseSDKError}=require('./sdk');
let input='';process.stdin.on('data',c=>input+=c);process.stdin.on('end',async()=>{
  try {const info=JSON.parse(input);const db=novaBaseClient(info.origin,{token:()=>info.token});
  const row=await db.create('orders',{price:21,status:'new'});
  const updated=await db.update('orders',row.id,{status:'sent'});
  const fetched=await db.get('orders',row.id);
  const list=await db.list('orders',{filter:'price = 21',perPage:10});
  if (updated.status!=='sent'||fetched.price!==21||list.items.length!==1) throw Error('CRUD response mismatch');
  await db.remove('orders',row.id);
  try {await db.get('orders',row.id);throw Error('deleted record exists');}
  catch (e) {if (!(e instanceof NovaBaseSDKError)||e.status!==404) throw e;}
  } catch (e) { console.error(e); process.exitCode=1; }
});''')
            subprocess.run([os.environ.get('TSC_BIN','tsc'),'--strict','--target','es2022','--module','commonjs','sdk.ts','types.ts'],cwd=root,check=True,timeout=30)
            subprocess.run(['node','run.cjs'],input=json.dumps({'origin':origin,'token':admin}),text=True,cwd=root,check=True,timeout=14)
            if screenshot:
                who=api.request('GET','/api/collections/_superusers/records',token=admin)['items'][0]
                capture_studio(root,port,admin,who,screenshot,'#/studio/api',
                    "[...document.querySelectorAll('button')].find(b=>b.textContent==='Generate TypeScript SDK' && !b.disabled)?.click()",
                    "document.body.innerText.includes('Generated TypeScript SDK') && document.body.innerText.includes('price')")
                print('PASS Studio generated schema types from the running API')
            print('PASS typed SDK: deterministic generation, 7 compile-time invalid cases rejected, actual create/update/get/list/delete and 404, private schema filtering')
        finally:
            p.terminate();p.wait(timeout=7)

if __name__=='__main__':run(Path(sys.argv[1]).resolve(strict=True),Path(sys.argv[2]) if len(sys.argv)>2 else None)
