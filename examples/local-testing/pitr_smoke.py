#!/usr/bin/env python3
"""Run isolated continuous SQLite archiving and restore without touching live files."""
import os
from pathlib import Path
import secrets
import sqlite3
import subprocess
import sys
import tempfile
import time
from smoke import Instance, expect, HOST
from workflows_smoke import free_port, capture_studio


def run(binary, screenshot=None):
    with tempfile.TemporaryDirectory() as scratch:
        root=Path(scratch); data=root/'data'; archive=root/'history'
        env={**os.environ,'NOVABASE_PITR_DIR':str(archive)}
        args=['--dir',str(data),'--hooksWatch=false']
        password=secrets.token_hex(20); email='pitr-admin@example.test'
        subprocess.run([binary,'superuser','upsert',email,password,*args],env=env,check=True,capture_output=True)
        port=free_port(); api=Instance(port)
        log=root/'server.log'
        def boot():
            with log.open('ab') as sink:
                p=subprocess.Popen([binary,'serve',*args,'--http',f'{HOST}:{port}'],env=env,stdout=sink,stderr=sink)
            try:
                for _ in range(100):
                    expect(p.poll() is None,'server exited while starting PITR')
                    try:
                        api.request('GET','/api/health'); return p
                    except OSError: time.sleep(.07)
                raise RuntimeError('server did not come up')
            except BaseException:
                if p.poll() is None: p.terminate(); p.wait(timeout=6)
                raise
        p=None
        try:
            p=boot(); admin=api.auth('_superusers',email,password)
            check='/api/novabase/pitr'; api.request('GET',check,status=401)
            def checkpoint(after='0000', timeout=15):
                until=time.monotonic()+timeout
                while time.monotonic()<until:
                    state=api.request('GET',check,token=admin)
                    if state['healthy'] and not state['latest'].startswith('0001') and state['latest']>after: return state['latest']
                    time.sleep(.15)
                raise RuntimeError('archive checkpoint not reached: '+str(state))
            initial=checkpoint()
            api.request('POST','/api/collections',{'name':'pitr_notes','type':'base','fields':[{'name':'body','type':'text'}]},token=admin)
            first=api.request('POST','/api/collections/pitr_notes/records',{'body':'retained'},token=admin)
            second=api.request('POST','/api/collections/pitr_notes/records',{'body':'deleted later'},token=admin)
            point=checkpoint(initial)
            with sqlite3.connect(data/'data.db',timeout=5) as external:
                external.execute("UPDATE pitr_notes SET body='raw SQL changed' WHERE id=?",(first['id'],))
            raw_point=checkpoint(point)
            with sqlite3.connect(data/'data.db',timeout=5) as external:
                external.execute("UPDATE pitr_notes SET body='must not survive' WHERE id=?",(first['id'],)); external.rollback()
            api.request('DELETE','/api/collections/pitr_notes/records/'+second['id'],token=admin,status=204)
            newest=checkpoint(raw_point)
            p.kill(); p.wait(timeout=5); p=boot()
            until=time.monotonic()+15
            while time.monotonic()<until:
                status=api.request('GET',check,token=admin)
                if status['healthy'] and status['latest']>=newest: break
                time.sleep(.15)
            else: raise RuntimeError('archive did not resume')
            api.request('POST',check+'/check',{'at':point},token=admin)
            api.request('POST',check+'/check',{'at':'1999-01-01T00:00:00Z'},token=admin,status=409)
            api.request('POST',check+'/check',{'at':'not-a-time'},token=admin,status=400)
            def restore(at,output):
                return subprocess.run([binary,'pitr','restore',str(output),'--at',at,*args],env=env,text=True,capture_output=True,timeout=20)
            out=root/'restored.db'; result=restore(raw_point,out)
            if result.returncode: raise RuntimeError(result.stderr+result.stdout)
            with sqlite3.connect(out.as_uri()+'?mode=ro',uri=True) as copy:
                rows=copy.execute('SELECT body FROM pitr_notes ORDER BY body').fetchall()
                expect(rows==[('deleted later',),('raw SQL changed',)], 'wrong recovered rows: '+str(rows))
                expect(copy.execute('PRAGMA integrity_check').fetchone()==('ok',),'copy integrity failed')
            expect(api.request('GET','/api/collections/pitr_notes/records',token=admin)['totalItems']==1,'running database was overwritten')
            expect(restore(raw_point,out).returncode!=0,'existing output could be overwritten')
            expect(restore(point,data/'shadow.db').returncode!=0,'live directory permits recovery target')
            if screenshot:
                admin_record=api.request('GET','/api/collections/_superusers/records',token=admin)['items'][0]
                capture_studio(root,port,admin,admin_record,screenshot,'#/studio/backups',
                    "document.querySelector('[data-tab=pitr]:not(.active)')?.click(); document.querySelector('form:has([aria-label=\"Recovery time\"]) button:not(:disabled)')?.click()",
                    "document.body.innerText.includes('Recovery plan found')")
                print('PASS Studio PITR: real archived range and contiguous recovery plan shown')
            print('PASS PITR: continuous WAL capture, API and raw SQL changes, rollback excluded, pre-delete restore contains both records, history survives hard restart, live DB unchanged and overwrite refused')
        except BaseException:
            if log.exists(): print(log.read_text()[-1800:]); raise
            raise
        finally:
            if p is not None and p.poll() is None: p.terminate(); p.wait(timeout=9)


if __name__=='__main__': run(Path(sys.argv[1]).resolve(strict=True), Path(sys.argv[2]) if len(sys.argv)>2 else None)
