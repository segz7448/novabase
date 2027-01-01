#!/usr/bin/env python3
"""Matched Linux-only quiet-profile proof using real v0.1.9 and candidate binaries."""
import argparse
from collections import Counter
from contextlib import contextmanager
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import secrets
import shutil
import sqlite3
import statistics
import subprocess
import tempfile
import time
from urllib.request import Request, urlopen

from smoke import HOST, Instance, expect, read_event
from workflows_smoke import free_port

QUIET_ENV = {'GOMAXPROCS':'1', 'NOVABASE_ANDROID':'1'}
NOTES = '/api/collections/quiet_notes/records'
CALLS = '/api/calls'
ADMIN = 'quiet-admin@example.test'
USER = 'quiet-user@example.test'
PEER = 'quiet-peer@example.test'
FILE = b'quiet profile protected storage fixture\n'


def port_url(port, path):
    return f'http://{HOST}:{port}{path}'


def traced_server(tracer, binary):
    """The child of strace that runs the server. strace also starts short-lived
    helper children of its own, which must not be mistaken for it."""
    for child in Path(f'/proc/{tracer}/task/{tracer}/children').read_text().split():
        try:
            if os.path.samefile(f'/proc/{child}/exe', binary):
                return int(child)
        except OSError:
            pass
    return None


@contextmanager
def boot(binary, folder, functions, quiet=False, calls=False, trace=None, label='server', env_overrides=None):
    port, profile = free_port(), free_port()
    while profile == port:
        profile = free_port()
    env = {**os.environ, **QUIET_ENV, 'NOVABASE_QUIET':str(int(quiet)), 'NB_PPROF':f'{HOST}:{profile}'}
    if calls:
        env.update(NOVABASE_CALLS='1', NOVABASE_CALLS_LOCAL_DEVELOPMENT='1',
                   NOVABASE_CALLS_MEDIA_PORT='0', NOVABASE_CALLS_TURN_PORT='0',
                   NOVABASE_CALLS_PERSONAL_COLLECTIONS='_pb_users_auth_')
    env.update(env_overrides or {})
    command = [str(binary), 'serve', '--dir', str(folder), '--hooksPool=2', '--hooksWatch=false', '--automigrate=false',
               '--functionsDir', str(functions), '--http', f'{HOST}:{port}']
    if trace:
        command = ['strace','-f','-ttt','-qq','-e','trace=futex,epoll_wait,epoll_pwait,epoll_pwait2,nanosleep,clock_nanosleep',
                   '-o',str(trace),*command]
    api = Instance(port)
    log_path = folder.parent / (label + '.log')
    with log_path.open('wb') as log:
        proc = subprocess.Popen(command, env=env, stdout=log, stderr=log)
        pid = None if trace else proc.pid
        try:
            for _ in range(200):
                expect(proc.poll() is None, 'server exited while starting')
                if trace and pid is None:
                    pid = traced_server(proc.pid, binary)
                try:
                    api.request('GET','/api/health')
                    expect(pid is not None, 'server PID for trace not found')
                    break
                except OSError:
                    time.sleep(.05)
            else:
                raise RuntimeError('server did not start')
            yield api, pid, profile
        except BaseException:
            print(log_path.read_text()[-4500:], flush=True)
            raise
        finally:
            if proc.poll() is None:
                if trace and pid:
                    os.kill(pid, 15)
                else:
                    proc.terminate()
                try:
                    proc.wait(timeout=20)
                except subprocess.TimeoutExpired:
                    if pid:
                        os.kill(pid, 9)
                    proc.kill()
                    proc.wait(timeout=5)
                    raise


def seed(stock, root, shape, functions, password):
    data = root / ('seed-' + shape)
    subprocess.run([stock,'superuser','upsert',ADMIN,password,'--dir',str(data),'--hooksWatch=false','--hooksPool=2'],
                   check=True, capture_output=True, env={**os.environ, **QUIET_ENV})
    with boot(stock, data, functions, label='seed-'+shape, env_overrides={'NB_WAL_BG':'0'}) as (api,_,_):
        token = api.auth('_superusers', ADMIN, password)
        accounts = [api.request('POST','/api/collections/users/records',
                                {'email':addr,'password':password,'passwordConfirm':password},token=token)
                    for addr in (USER,PEER)]
        notes = api.request('POST','/api/collections', {'name':'quiet_notes','type':'base','listRule':'','viewRule':'',
                          'fields':[{'name':'label','type':'text'}, {'name':'expires','type':'date'},
                                    {'name':'attachment','type':'file','maxSelect':1,'maxSize':4096,'protected':True}]},token=token)
        for index in range(30 if shape == 'tenant' else 8):
            api.request('POST', NOTES, {'label':f'{shape}-{index:03d}'},token=token)
        if shape == 'desk':
            for tab in ('apps','releases','status','system_logs'):
                api.request('POST','/api/collections',{'name':'desk_'+tab,'type':'base',
                            'fields':[{'name':'value','type':'text'}]},token=token)
                for n in range(12):
                    api.request('POST',f'/api/collections/desk_{tab}/records',{'value':f'{tab}-{n}'},token=token)
        boundary = 'quiet-measurement-file-fixture'
        blob = (f'--{boundary}\r\nContent-Disposition: form-data; name="attachment"; filename="fixture.txt"\r\n'
                f'Content-Type: text/plain\r\n\r\n'.encode() + FILE + f'\r\n--{boundary}--\r\n'.encode())
        req = Request(port_url(api.port,NOTES),method='POST',data=blob,
                      headers={'Authorization':token,'Content-Type':f'multipart/form-data; boundary={boundary}'})
        with urlopen(req,timeout=5) as res:
            record = json.load(res)
    return data, notes['id'], record, [(r['collectionId'], r['id']) for r in accounts]


def fingerprint(directory):
    return {p.relative_to(directory).as_posix():hashlib.sha256(p.read_bytes()).hexdigest()
            for p in sorted(directory.rglob('*')) if p.is_file() and p.name not in {'data.db-shm','auxiliary.db-shm'}}


def proc_sample(pid):
    p = Path(f'/proc/{pid}')
    stat = (p/'stat').read_text().rsplit(')',1)[1].split()
    result = {'ticks':int(stat[11])+int(stat[12]), 'rss_kib':int(stat[21])*os.sysconf('SC_PAGE_SIZE')//1024}
    voluntary, involuntary = 0, 0
    for task in (p/'task').iterdir():
        try:
            for ln in (task/'status').read_text().splitlines():
                if ln.startswith('voluntary_ctxt_switches:'):
                    voluntary += int(ln.split()[-1])
                if ln.startswith('nonvoluntary_ctxt_switches:'):
                    involuntary += int(ln.split()[-1])
        except (FileNotFoundError,ProcessLookupError):
            continue
    result.update(voluntary=voluntary, involuntary=involuntary)
    return result


def trace_counts(trace, first, last):
    counts = Counter()
    for line in trace.read_text().splitlines():
        m = re.match(r'^\s*(?:\d+\s+)?(\d+\.\d+)\s+(\w+)\(', line)
        if m and first <= float(m[1]) <= last:
            counts[m[2]] += 1
    return dict(counts)


def measure(binary, root, seed_path, functions, shape, name, quiet, seconds, traced):
    mode = 'quiet' if quiet else 'stock'
    label = f'{name}-{mode}'
    data = root / (label+'-data')
    shutil.copytree(seed_path,data)
    expect(fingerprint(seed_path) == fingerprint(data), 'fixture copy mismatch')
    with boot(binary,data,functions,quiet,calls=name=='calls-idle',label=label) as (api,pid,profile):
        # Startup readiness and warmup never enter the sampled window.
        time.sleep(4)
        first=proc_sample(pid)
        begin=time.monotonic()
        end=begin+seconds
        requests=0
        rss=[first['rss_kib']]
        while time.monotonic()<end:
            if name in ('health-only','light-api'):
                if name=='light-api':
                    api.request('GET',NOTES+'?perPage=4&sort=label')
                else:
                    api.request('GET','/api/health')
                requests += 1
                time.sleep(max(0,min(1,end-time.monotonic())))
            else:
                time.sleep(max(0,min(30,end-time.monotonic())))
            rss.append(proc_sample(pid)['rss_kib'])
        last=proc_sample(pid)
        elapsed=time.monotonic()-begin
        with urlopen(port_url(profile,'/debug/pprof/goroutine?debug=2'),timeout=5) as reply:
            stacks=reply.read().decode()
        (root/(label+'-goroutines.txt')).write_text(stacks)
    out={'shape':shape,'requests':requests,'seconds':round(elapsed,3),
         'cpu_pct_one_core':round(100*(last['ticks']-first['ticks'])/os.sysconf('SC_CLK_TCK')/elapsed,4),
         'cpu_ticks':last['ticks']-first['ticks'],'rss_kib_start_end_peak':[rss[0],last['rss_kib'],max(rss)],
         'voluntary_thread_switch_delta':last['voluntary']-first['voluntary'],
         'involuntary_thread_switch_delta':last['involuntary']-first['involuntary']}
    if traced:
        trace = root/(label+'-strace.txt')
        with boot(binary,data,functions,quiet,calls=name=='calls-idle',trace=trace,label=label+'-trace'):
            time.sleep(4)
            started = time.time()
            time.sleep(traced)
            stopped = time.time()
        out.update(trace_seconds=round(stopped-started,3), trace_syscall_counts=trace_counts(trace,started,stopped))
    print(label, json.dumps(out,sort_keys=True), flush=True)
    return out


def timer_owners(root):
    regex = re.compile(r'github\.com/segz7448/novabase/(.+)')
    names = re.compile(r'loop|walLoop|startWorker|register|Cron|persistCallAudit|RateLimiter|initLogger|scheduler',re.I)
    result={}
    for p in sorted(root.glob('*-goroutines.txt')):
        matches = Counter()
        for block in p.read_text().split('\n\n'):
            for ln in block.splitlines()[1:]:
                m=regex.search(ln)
                if m and names.search(m[1]):
                    matches[m[1].split('(')[0]]+=1
                    break
        result[p.stem]=dict(matches.most_common(15))
    return result


def quantiles(values):
    v=sorted(values)
    return {'samples':len(v),'p50_ms':round(statistics.median(v),3),
            'p95_ms':round(v[min(len(v)-1,(95*len(v)+99)//100-1)],3),'max_ms':round(v[-1],3)}


def latency(binary,root,fixture,functions,password,quiet):
    seed_path,col,record,accounts = fixture
    mode = 'quiet' if quiet else 'stock'
    data=root/('latency-'+mode)
    shutil.copytree(seed_path,data)
    results={k:[] for k in ('auth','list_read','storage_file','admin_collections','realtime_event','call_start_signaling')}
    def timed(label,read):
        start=time.perf_counter_ns(); value=read(); results[label].append((time.perf_counter_ns()-start)/1e6); return value
    with boot(binary,data,functions,quiet,calls=True,label='latency-'+mode) as (api,_,_):
        admin=api.auth('_superusers',ADMIN,password)
        user=api.auth('users',USER,password)
        expect(api.request('GET',CALLS+'/admin/status',token=admin)['enabled'],'Calls not enabled')
        api.request('PUT',CALLS+'/admin/rooms/quiet-fixture',
                    {'name':'Quiet fixture','members':[c+':'+u for c,u in accounts]},token=admin)
        key=api.request('POST','/api/files/token',{},token=admin)['token']
        conn,stream,client=api.open_realtime()
        try:
            api.request('POST','/api/realtime',{'clientId':client,'subscriptions':['quiet_notes']},status=204)
            for n in range(10):
                timed('auth',lambda:api.auth('users',USER,password))
                expect(timed('list_read',lambda:api.request('GET',NOTES+'?sort=label&perPage=10',token=user))['items'],'list returned no records')
                expect(timed('admin_collections',lambda:api.request('GET','/api/collections',token=admin))['items'],'admin collections empty')
                def file_read():
                    with urlopen(port_url(api.port,f'/api/files/{col}/{record["id"]}/{record["attachment"]}?token={key}'),timeout=5) as f:
                        return f.read()
                expect(timed('storage_file',file_read)==FILE,'stored file bytes changed')
                def realtime():
                    wanted=api.request('POST',NOTES,{'label':f'realtime-{n}'},token=admin)
                    topic,ev=read_event(stream)
                    expect(topic=='quiet_notes' and ev['record']['id']==wanted['id'],'unexpected realtime event')
                timed('realtime_event',realtime)
                url=CALLS+'/rooms/quiet-fixture/sessions'
                session=timed('call_start_signaling',lambda:api.request('POST',url,{},token=user,status=201))
                api.request('DELETE',url+'/'+session['id'],token=user,status=204)
        finally:
            stream.close(); conn.close()
    out={k:quantiles(v) for k,v in results.items()}
    print('latency-'+mode,json.dumps(out,sort_keys=True),flush=True)
    return out


def snapshot(data):
    result={}
    for file in ('data.db','auxiliary.db'):
        with sqlite3.connect((data/file).as_uri()+'?mode=ro',uri=True) as conn:
            expect(conn.execute('PRAGMA integrity_check').fetchall()==[('ok',)], 'SQLite integrity check failed: '+file)
            expect(not conn.execute('PRAGMA foreign_key_check').fetchall(), 'SQLite foreign-key check failed: '+file)
            result[file]={table:conn.execute('SELECT count(*) FROM "'+table.replace('"','""')+'"').fetchone()[0]
                          for (table,) in conn.execute("SELECT name FROM sqlite_schema WHERE type='table' AND name NOT LIKE 'sqlite_%'")}
    return result


def upgrade(stock,candidate,root,fixture,functions,password):
    source,_,record,_=fixture
    data=root/'rollback'
    shutil.copytree(source,data)
    before=snapshot(data)
    with boot(candidate,data,functions,True,label='upgrade') as (api,_,_):
        token=api.auth('_superusers',ADMIN,password)
        expect(api.request('GET',NOTES+'/'+record['id'],token=token)['attachment']==record['attachment'],'file metadata changed')
        made=api.request('POST',NOTES,{'label':'written-by-candidate'},token=token)
    after=snapshot(data)
    with boot(stock,data,functions,label='rollback') as (api,_,_):
        token=api.auth('_superusers',ADMIN,password)
        expect(api.request('GET',NOTES+'/'+made['id'],token=token)['label']=='written-by-candidate','candidate write lost on rollback')
        expect(api.request('GET',NOTES+'/'+record['id'],token=token)['attachment']==record['attachment'],'original file metadata lost on rollback')
    rolled=snapshot(data)
    for db in before:
        for table,count in before[db].items():
            expect(after[db].get(table,-1)>=count and rolled[db].get(table,-1)>=count,f'row count fell: {db} {table}')
    expected=before['data.db']['quiet_notes']+1
    expect(after['data.db']['quiet_notes']==rolled['data.db']['quiet_notes']==expected,'unexpected record counts')
    return {'before':before,'after':after,'rollback':rolled,'integrity_check':'ok for both DBs at all three stages',
            'foreign_key_check':'empty at all three stages','stock_file_metadata_retained':True,'candidate_write_retained':True}


def background(binary,root,fixture,functions,password):
    data=root/'background'
    shutil.copytree(fixture[0],data)
    with boot(binary,data,functions,True,label='background') as (api,_,_):
        admin=api.auth('_superusers',ADMIN,password)
        queues='/api/collections/_nb_queues/records'
        jobs='/api/collections/_nb_jobs/records/'
        api.request('POST',queues,{'name':'quiet-task','handler_type':'function','target':'quiet_job'},token=admin)
        enqueue='/api/novabase/queues/quiet-task/enqueue'
        def wait(until, check):
            while time.monotonic()<until:
                if check(): return time.monotonic()
                time.sleep(.1)
            raise RuntimeError('background deadline missed')
        start=time.monotonic()
        job=api.request('POST',enqueue,{'payload':{'fixture':True}},token=admin,status=200)
        finished=wait(start+1,lambda:api.request('GET',jobs+job['id'],token=admin)['status']=='done')
        later=api.request('POST',enqueue,{'payload':{'fixture':True},'delay':2},token=admin,status=200)
        delayed_start=time.monotonic()
        delayed_finish=wait(delayed_start+7.4,lambda:api.request('GET',jobs+later['id'],token=admin)['status']=='done')
        expect(delayed_finish-delayed_start>=1.8,'future queue job ran early')
        workflow='/api/novabase/workflows'
        begin=time.monotonic()
        run=api.request('POST',workflow,{'name':'quiet-timer','steps':[{'kind':'wait','name':'wait','seconds':1}]},token=admin,status=201)
        complete=wait(begin+6.4,lambda:api.request('GET',workflow+'/'+run['id'],token=admin)['run']['state']=='completed')
        expect(complete-begin>=1,'workflow timer ran early')
        api.request('PUT','/api/novabase/ttl/rules',{'collection':'quiet_notes','field':'expires'},token=admin,status=201)
        expired=api.request('POST',NOTES,{'label':'expired','expires':'2000-01-01 00:00:00.000Z'},token=admin)
        before=time.monotonic()
        removed=wait(before+65.4,lambda:not api.request('GET',NOTES+f'?filter=id%3D%22{expired["id"]}%22',token=admin)['items'])
        return {'immediate_queue_ms':round((finished-start)*1000,3),'delayed_queue_seconds':round(delayed_finish-delayed_start,3),
                'workflow_timer_seconds':round(complete-begin,3),'ttl_sweep_seconds':round(removed-before,3)}


def main(args):
    stock,candidate=(Path(p).resolve(strict=True) for p in (args.stock,args.candidate))
    root=Path(args.output).resolve(); root.mkdir(parents=True,exist_ok=True)
    with tempfile.TemporaryDirectory(prefix='novabase-quiet-') as directory:
        scratch=Path(directory)
        functions=scratch/'functions'; functions.mkdir()
        (functions/'quiet_job.js').write_text('return {status:200,body:{ok:true}};\n')
        password=secrets.token_hex(24)
        fixtures={shape:seed(stock,scratch,shape,functions,password) for shape in ('tenant','desk')}
        data={'host':platform.platform(),'cpu_model':next((l.split(':',1)[-1].strip() for l in Path('/proc/cpuinfo').read_text().splitlines() if l.startswith('model name')),'unknown'),
              'clock_ticks_per_second':os.sysconf('SC_CLK_TCK'), 'conditions':QUIET_ENV,'windows':{},
              'stock_sha256':hashlib.sha256(stock.read_bytes()).hexdigest(),'candidate_sha256':hashlib.sha256(candidate.read_bytes()).hexdigest()}
        try:
            if args.measure:
                for name,shape in [('tenant-idle','tenant'),('desk-idle','desk'),('calls-idle','tenant'),('health-only','tenant'),('light-api','tenant')]:
                    seconds=args.idle_seconds if name=='tenant-idle' else args.extra_seconds
                    data['windows'][name]={}
                    for mode,binary in [('stock',stock),('quiet',candidate)]:
                        data['windows'][name][mode]=measure(binary,scratch,fixtures[shape][0],functions,shape,name,mode=='quiet',seconds,args.trace_seconds if name in ('tenant-idle','desk-idle','calls-idle') else 0)
                data['timer_owners']=timer_owners(scratch)
            if args.functional:
                data['latency']={mode:latency(binary,scratch,fixtures['tenant'],functions,password,mode=='quiet')
                                  for mode,binary in [('stock',stock),('quiet',candidate)]}
                data['upgrade']=upgrade(stock,candidate,scratch,fixtures['tenant'],functions,password)
                data['background']=background(candidate,scratch,fixtures['tenant'],functions,password)
            if args.measure and not args.smoke:
                for name in ('tenant-idle','desk-idle','calls-idle'):
                    stats=data['windows'][name]['quiet']
                    expect(stats['cpu_pct_one_core']<.1,f'{name} missed <0.1% on this Linux runner: {stats}')
        finally:
            for mask in ('*.log','*-goroutines.txt','*-strace.txt'):
                for p in scratch.glob(mask):
                    shutil.copyfile(p,root/p.name)
            (root/'summary.json').write_text(json.dumps(data,indent=2,sort_keys=True)+'\n')
            print('See proof summary.json for evidence and raw diagnostics.',flush=True)

if __name__=='__main__':
    p=argparse.ArgumentParser(description=__doc__)
    p.add_argument('stock');p.add_argument('candidate');p.add_argument('output')
    p.add_argument('--idle-seconds',type=int,default=600)
    p.add_argument('--extra-seconds',type=int,default=60)
    p.add_argument('--trace-seconds',type=int,default=15)
    p.add_argument('--measure',action='store_true')
    p.add_argument('--functional',action='store_true')
    p.add_argument('--smoke',action='store_true',help='Allow short diagnostic windows and report but do not enforce CPU target.')
    args=p.parse_args()
    if args.measure and not args.smoke:
        expect(args.idle_seconds>=600 and args.extra_seconds>=30 and args.trace_seconds>=10,'invalid proof duration')
    expect(args.measure or args.functional,'select --measure, --functional, or both')
    main(args)
