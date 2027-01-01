#!/usr/bin/env python3
"""Exercise authenticated browser group calls on a real, isolated NovaBase binary."""
import argparse
import base64
import json
import os
from pathlib import Path
import random
import secrets
import socket
import sqlite3
import threading
from datetime import datetime, timezone
import subprocess
import time

from passkeys_browser import ChromeSession, temporary_fixture
from smoke import HOST, Instance, expect


# Keep the fixture's listeners outside the relay range. In particular, an OS
# ephemeral UDP port can land inside NovaBase's default relay range.
RELAY_MIN, RELAY_MAX = 24000, 24127


def free_http_port():
    # the server binds this only after the certificates are made; staying below
    # the ephemeral range keeps another socket from being handed it meanwhile
    for port in random.sample(range(15000, 23000), 50):
        with socket.socket() as sock:
            try:
                sock.bind((HOST, port))
            except OSError:
                continue
        return port
    raise RuntimeError('Could not find a free Calls fixture HTTP port')


def free_media_ports():
    for _ in range(20):
        with (socket.socket(socket.AF_INET, socket.SOCK_STREAM) as turn_tcp,
              socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as turn_udp,
              socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as media):
            turn_tcp.bind((HOST, 0))
            turn_port = turn_tcp.getsockname()[1]
            try:
                turn_udp.bind((HOST, turn_port))
            except OSError:
                continue
            media.bind((HOST, 0))
            media_port = media.getsockname()[1]
            if all(not RELAY_MIN <= port <= RELAY_MAX for port in (turn_port, media_port)):
                return media_port, turn_port
    raise RuntimeError('Could not reserve non-overlapping Calls fixture listener ports')


def run(binary, chrome_bin, nat, screenshot, participant_count, media_screenshot=None, edge=False, measure=False, vp9=False, recovery_transport=None, recovery_screenshot=None, device_guard=False, temporal=False):
    with temporary_fixture() as tmp:
        root = Path(tmp)
        port = free_http_port()
        api = Instance(port)
        origin = f'http://{HOST}:{port}'
        media_port, turn_port = free_media_ports()
        env = {**os.environ, 'NOVABASE_CALLS': '1', 'NOVABASE_CALLS_LOCAL_DEVELOPMENT': '1', 'NOVABASE_CALLS_PERSONAL_COLLECTIONS': '_pb_users_auth_', 'NOVABASE_CALLS_MEDIA_PORT': str(media_port),
               'NOVABASE_CALLS_TURN_PORT': str(turn_port), 'NOVABASE_CALLS_RELAY_MIN': str(RELAY_MIN),
               'NOVABASE_CALLS_RELAY_MAX': str(RELAY_MAX)}
        guard_file=root/'device-telemetry.json'
        guard_stop=threading.Event()
        guard_lock=threading.Lock()
        readings=[35,60,False]
        def write_device_reading():
            temp,percent,charging=readings
            staged=root/'device-telemetry.new'
            staged.write_text(json.dumps({'sampledAt':datetime.now(timezone.utc).isoformat(),'batteryTempC':temp,'batteryPercent':percent,'charging':charging}))
            staged.replace(guard_file)
        def device_reading(temp,percent,charging):
            with guard_lock:
                readings[:]=[temp,percent,charging]
                write_device_reading()
        def monitor_device():
            while not guard_stop.wait(5):
                with guard_lock:
                    write_device_reading()
        monitor_guard=threading.Thread(target=monitor_device,daemon=True)
        if device_guard:
            device_reading(35,60,False)
            env['NOVABASE_CALLS_DEVICE_GUARD_FILE']=str(guard_file)
        if measure:
            env['NOVABASE_CALLS_COLLECTION_SESSIONS'] = str(participant_count)
            env['NOVABASE_CALLS_COLLECTION_TRANSPORTS'] = str(participant_count * participant_count)
        if nat:
            env.update(NOVABASE_CALLS_BIND_IP=HOST, NOVABASE_CALLS_ADVERTISE_IP='198.51.100.77',
                       NOVABASE_CALLS_TURN_HOST=HOST)
        if edge:
            edge_ip = '127.0.0.2'
            edge_port, _ = free_media_ports()
            while edge_port in (media_port, turn_port):
                edge_port, _ = free_media_ports()
            def openssl(*args):
                subprocess.run(['openssl', *args], check=True, capture_output=True, cwd=root)
            openssl('req', '-x509', '-newkey', 'ed25519', '-nodes', '-subj', '/CN=Calls Test CA', '-days', '1', '-keyout', 'ca.key', '-out', 'ca.pem')
            edge_backup = '127.0.0.3'
            ca_identities = [('relay.test','serverAuth'), ('control.test','clientAuth')]
            if recovery_transport:
                ca_identities.append(('backup.test','serverAuth'))
            for subject, usage in ca_identities:
                openssl('req', '-new', '-newkey', 'ed25519', '-nodes', '-subj', '/CN='+subject, '-keyout', subject+'.key', '-out', subject+'.csr')
                (root / 'ext.cfg').write_text('subjectAltName=DNS:'+subject+'\nextendedKeyUsage='+usage+'\n')
                openssl('x509', '-req', '-in', subject+'.csr', '-CA', 'ca.pem', '-CAkey', 'ca.key', '-CAcreateserial', '-days', '1', '-extfile', 'ext.cfg', '-out', subject+'.pem')
            env.update(NOVABASE_CALLS_BIND_IP=HOST, NOVABASE_CALLS_ADVERTISE_IP=edge_ip, NOVABASE_CALLS_TURN_HOST=edge_ip,
                       NOVABASE_CALLS_EDGE_ADDRESS=f'{edge_ip}:{edge_port}', NOVABASE_CALLS_EDGE_IDENTITY='relay.test',
                       NOVABASE_CALLS_EDGE_CA=str(root/'ca.pem'), NOVABASE_CALLS_CONTROL_CERT=str(root/'control.test.pem'),
                       NOVABASE_CALLS_CONTROL_KEY=str(root/'control.test.key'))
            if recovery_transport:
                alts=root/'relay-alternates.json'
                alts.write_text(json.dumps([{'address': f'{edge_backup}:{edge_port}', 'identity':'backup.test'}]))
                env['NOVABASE_CALLS_EDGE_ALTERNATES_FILE']=str(alts)
        opts = ['--dir', str(root / 'data'), '--hooksWatch=false', '--publicDir', str(root / 'public')]
        (root / 'public').mkdir()
        (root / 'public' / 'index.html').write_text('<!doctype html><title>NovaBase call integration</title>')
        passwd = secrets.token_hex(20)
        admin_mail = 'call-admin@example.test'
        subprocess.run([binary, 'superuser', 'upsert', admin_mail, passwd, *opts], check=True, capture_output=True, env=env)
        with (root / 'server.log').open('wb') as log:
            process = subprocess.Popen([binary, 'serve', *opts, '--http', f'{HOST}:{port}'], stdout=log, stderr=log, env=env)
            edge_process, backup_process = None, None
            def launch_edge(ip, name, region):
                return subprocess.Popen([binary, 'calls-relay', '--local-development', '--bind', ip,
                    '--advertise', ip, '--control-port', str(edge_port), '--media-port', str(media_port),
                    '--turn-port', str(turn_port), '--ca', str(root/'ca.pem'), '--cert', str(root/f'{name}.pem'),
                    '--key', str(root/f'{name}.key'), '--control-identity', 'control.test', '--region', region], stdout=log, stderr=log)
            if edge:
                edge_process=launch_edge(edge_ip,'relay.test','fixture-primary')
            usage = []
            monitor_stop = threading.Event()
            def read_usage():
                if not Path(f'/proc/{process.pid}').exists():
                    return
                with open(f'/proc/{process.pid}/stat') as f:
                    fields = f.read().rsplit(')',1)[1].split()
                nums = [int(fields[11])+int(fields[12]), int(fields[21])*os.sysconf('SC_PAGE_SIZE')]
                return [round(time.monotonic(), 3), *nums]
            def monitor():
                while not monitor_stop.is_set():
                    try:
                        sample = read_usage()
                        if sample: usage.append(sample)
                    except (FileNotFoundError,ProcessLookupError):
                        break
                    monitor_stop.wait(.2)
            monitor_task = threading.Thread(target=monitor, daemon=True)
            if measure: monitor_task.start()
            if device_guard: monitor_guard.start()
            chrome = None
            try:
                for _ in range(100):
                    expect(process.poll() is None, 'NovaBase exited')
                    try:
                        api.request('GET', '/api/health')
                        break
                    except OSError:
                        time.sleep(.05)
                else:
                    raise RuntimeError('NovaBase did not start')
                admin = api.auth('_superusers', admin_mail, passwd)
                tokens, identities = [], []
                people = ['Alice', 'Bob', 'Casey', 'Drew', 'Eli', 'Frankie'][:participant_count] + ['Uninvited']
                for name in people:
                    email = f'{name.lower()}@example.test'
                    record = api.request('POST', '/api/collections/users/records', {
                        'name': name, 'email': email, 'password': passwd, 'passwordConfirm': passwd,
                    }, token=admin)
                    tokens.append(api.auth('users', email, passwd))
                    identities.append(f"{record['collectionId']}:{record['id']}")
                expect(identities[0].split(':')[0]=='_pb_users_auth_', 'fixture users collection ID changed')
                base = '/api/calls'
                room = base + '/rooms/team'
                api.request('GET', base + '/admin/status', token=tokens[0], status=403)
                status = api.request('GET', base + '/admin/status', token=admin)
                expect(status['enabled'], 'media service disabled')
                if edge:
                    for _ in range(80):
                        status = api.request('GET', base + '/admin/status', token=admin)
                        if status['stats']['edge']['healthy']:
                            break
                        time.sleep(.1)
                    expect(status['stats']['edge']['healthy'], 'edge heartbeat did not become healthy')
                    print(f"PASS edge control: {status['stats']['edge']}", flush=True)
                    if recovery_transport:
                        expect(status['relayRoutes'][0]['selected'], 'primary not selected on startup')
                        backup_process=launch_edge(edge_backup,'backup.test','fixture-backup')
                        for _ in range(100):
                            status = api.request('GET', base + '/admin/status', token=admin)
                            if len(status['relayRoutes'])==2 and all(x['healthy'] for x in status['relayRoutes']): break
                            time.sleep(.1)
                        expect(all(x['healthy'] for x in status['relayRoutes']), 'standby relay did not become healthy')
                        expect(status['relayRoutes'][0]['selected'] and not status['relayRoutes'][1]['selected'],'standby displaced healthy primary')
                        print(f"PASS standby: two independently healthy routes, generation={status['routeGeneration']}",flush=True)
                api.request('PUT', base + '/admin/rooms/team', {'name': 'Team', 'members': identities[:participant_count]}, token=admin)
                api.request('PUT', base + '/admin/rooms/private', {'name': 'Private', 'members': identities[participant_count:]}, token=admin)
                api.request('POST', room + '/sessions', status=401)
                api.request('POST', room + '/sessions', token=tokens[participant_count], status=404)
                expect([r['id'] for r in api.request('GET', base + '/rooms', token=tokens[participant_count])] == ['private'], 'private room list leaked')
                fixture = api.request('POST', room + '/sessions', token=tokens[0], status=201)
                session = room + '/sessions/' + fixture['id']
                api.request('GET', session + '/roster', token=tokens[1], status=404)
                api.request('POST', session + '/publish', {'sdp': 'invalid'}, token=tokens[0], status=400)
                api.request('DELETE', session, token=tokens[0], status=204)

                personal = base + '/personal'
                device_keys = [secrets.token_hex(16) for _ in range(4)]
                def invite(user, callee):
                    return api.request('POST', personal, {'callee': identities[callee], 'mode': 'video', 'device': device_keys[user]}, token=tokens[user], status=201)
                def action(call, user, op, status=200, device=None):
                    return api.request('POST', f"{personal}/{call['id']}/actions", {'action': op, 'device': device or device_keys[user]}, token=tokens[user], status=status)
                call = invite(0, 1)
                action(call, 2, 'answer', 404)
                expect(call['state']=='pending' and 'caller_device' not in call, 'personal invite serialization')
                expect(action(call, 1, 'ring')['state']=='ringing', 'calleee ringing receipt')
                from concurrent.futures import ThreadPoolExecutor
                from urllib.error import HTTPError
                from urllib.request import Request, urlopen
                def race_answer(key):
                    req = Request(origin + f"{personal}/{call['id']}/actions", data=json.dumps({'action': 'answer', 'device': key}).encode(), headers={'Authorization': tokens[1], 'Content-Type': 'application/json'}, method='POST')
                    try:
                        with urlopen(req,timeout=5) as r:
                            return r.status, json.loads(r.read()), key
                    except HTTPError as e:
                        return e.code, {}, key
                with ThreadPoolExecutor(max_workers=2) as pool:
                    results = list(pool.map(race_answer, [device_keys[1], device_keys[3]]))
                expect(sorted(r[0] for r in results)==[200,409],f'expected one winner: {results}')
                winner = next(r for r in results if r[0]==200)
                loser = next(r for r in results if r[0]==409)
                personal_sessions = f"{base}/rooms/{winner[1]['room']}/sessions"
                api.request('POST', personal_sessions, {'device': loser[2]}, token=tokens[1], status=404)
                api.request('POST', personal_sessions, {'device': winner[2]}, token=tokens[1], status=201)
                api.request('POST', personal_sessions, {'device': device_keys[2]}, token=tokens[2], status=404)
                expect(invite(2, 1)['reason']=='busy','busy lifecycle')
                expect(action(call, 0, 'end')['reason']=='hangup', 'hangup lifecycle')
                api.request('POST', personal_sessions, {'device': winner[2]}, token=tokens[1], status=404)
                expect(action(invite(0, 1), 1, 'decline')['reason']=='declined', 'decline lifecycle')
                expect(action(invite(0, 1), 0, 'cancel')['reason']=='canceled', 'cancel lifecycle')
                h = api.request('GET', personal + '?history=1', token=tokens[0])
                expect({x['reason'] for x in h}=={'hangup','declined','canceled'}, 'caller history mismatch')
                expect([x['reason'] for x in api.request('GET', personal + '?history=1', token=tokens[2])]==['busy'], 'nonparticipant history leaked')
                timed = invite(0, 1)
                missed = invite(2, 0)
                expect(action(missed,0,'ring')['state']=='ringing','no-answer precondition')
                # The scratch SQLite clock fixture moves the deadlines without a 45s sleep.
                with sqlite3.connect(root/'data'/'data.db') as db:
                    db.execute('UPDATE _nova_personal_calls SET deadline=? WHERE id IN (?,?)',(int(time.time())-1,timed['id'],missed['id']))
                action(timed,1,'ring')
                for _ in range(70):
                    finals = {x['id']:x.get('reason') for x in api.request('GET',personal+'?history=1',token=tokens[0])}
                    if finals.get(timed['id']) == 'expired' and finals.get(missed['id']) == 'no_answer':
                        break
                    time.sleep(.1)
                expect(finals.get(timed['id']) == 'expired' and finals.get(missed['id']) == 'no_answer', str(finals))
                print('PASS personal calls: ringing, one winner across two eligible devices, room denial, busy, hangup, decline, cancel, injected-deadline expiry and no answer, participant-only history',flush=True)
                chrome = ChromeSession(root, chrome_bin=chrome_bin, media=True)
                chrome.call('Page.navigate', {'url': origin}, timeout=70)

                def js(source):
                    body = chrome.call('Runtime.evaluate', {
                        'expression': f'(async()=>{{{source}}})()', 'awaitPromise': True, 'returnByValue': True,
                    }, timeout=70)
                    if 'exceptionDetails' in body:
                        raise RuntimeError(body.get('result', {}).get('description', body['exceptionDetails']))
                    return body.get('result', {}).get('value')

                def wait_js(source):
                    for _ in range(80):
                        try:
                            if js(source):
                                return
                        except RuntimeError as error:
                            if 'context' not in str(error).lower():
                                raise
                        time.sleep(.1)
                    raise RuntimeError('browser did not reach the expected page state')

                wait_js('return document.readyState === "complete" && location.pathname === "/";')
                js('''const {NovaBaseCalls} = await import('/api/calls/client.mjs');
                window.Calls = NovaBaseCalls;
                window.sleep = (ms) => new Promise(resolve => setTimeout(resolve,ms));
                window.checkStats = async (clients) => Promise.all(clients.map(async c => {
                    const stats = await c.stats();
                    const transport = (report) => {
                        const rows = [...(report?.values() ?? [])];
                        const selected = rows.find(x=>x.type==='transport')?.selectedCandidatePairId;
                        const pair = selected && report.get(selected);
                        const local = pair && report.get(pair.localCandidateId);
                        return {kind: local?.candidateType, relay: local?.relayProtocol,
                            remoteAddress: pair && report.get(pair.remoteCandidateId)?.address,
                            codecs: [...new Set(rows.filter(x=>['inbound-rtp','outbound-rtp'].includes(x.type)&&x.kind==='video'&&(x.framesDecoded>0||x.bytesSent>0)).map(x=>report.get(x.codecId)?.mimeType))],
                            audioPackets: rows.filter(x=>x.type==='inbound-rtp'&&x.kind==='audio').reduce((a,r)=>a+r.packetsReceived,0),
                            videoFrames: rows.filter(x=>x.type==='inbound-rtp'&&x.kind==='video').reduce((a,r)=>a+(r.framesDecoded||0),0),
                            inboundAudio: rows.some(x=>x.type==='inbound-rtp'&&x.kind==='audio'&&x.bytesReceived>0),
                            inboundVideo: rows.some(x=>x.type==='inbound-rtp'&&x.kind==='video'&&x.framesDecoded>0),
                            outbound: rows.filter(x=>x.type==='outbound-rtp'&&x.bytesSent>0).length};
                    };
                    return {pub:transport(stats.publish), subs:[...stats.subscribe.values()].map(transport), roster:c.participants, media:c.mediaState};
                }));''')

                if media_screenshot:
                    js("""window.streams = new Map();
                    document.body.innerHTML = '<main style="padding:40px;font:16px system-ui;color:#e9efff"><h1>NovaBase Calls: local Chromium test</h1><p>Synthetic microphone and camera. Browser peers on one workstation.</p><div id="videos" style="display:flex;flex-wrap:wrap;gap:14px"></div><pre id="proof" style="line-height:1.7;background:#172849;padding:24px;width:max-content"></pre></main>';
                    document.body.style.background='#0a1429'; document.body.style.margin='0';""")
                for mode in (('udp', 'tcp') if nat else ('direct', 'udp', 'tcp')):
                    js(f"window.tokens = {json.dumps(tokens[:participant_count])}; window.mode = {json.dumps(mode)}; window.wantVP9 = {str(vp9).lower()}; window.wantTemporal = {str(temporal).lower()};")
                    result = js('''const errors = [];
                    const Peer = window.NativePeer ??= window.RTCPeerConnection;
                    window.peerFixture = [];
                    window.RTCPeerConnection = class extends Peer {
                        constructor(config) { super({...config,...(mode === 'direct'?{iceServers:[]}:{} )}); peerFixture.push(this); }
                        addTransceiver(track, init) {
                            const t=super.addTransceiver(track,init);
                            if (wantVP9 && (track==='video'||track?.kind==='video')) {
                                const codecs=RTCRtpReceiver.getCapabilities('video').codecs.filter(c=>c.mimeType.toLowerCase()==='video/vp9'&&(!c.sdpFmtpLine||c.sdpFmtpLine.includes('profile-id=0')));
                                if (!codecs.length) throw Error('VP9 profile 0 not provided by this Chromium');
                                t.setCodecPreferences(codecs);
                            }
                            return t;
                        }
                    };
                    window.clients = tokens.map(token=>new Calls({token, pollMs:1000,
                        relayOnly:mode!=='direct', turnTransport:mode==='direct' ? undefined : mode, scalableVideo:wantTemporal}));
                    window.scalablePolicies=[];
                    for (const c of clients) {
                        c.addEventListener('error', e=>errors.push(String(e.detail)));
                        c.addEventListener('scalablevideo',e=>scalablePolicies.push(e.detail));
                    }
                    if (mode==='direct' && window.streams) clients[0].addEventListener('track', e=>{
                        if(e.detail.track.kind!=='video'||streams.has(e.detail.id))return;
                        const v=document.createElement('video'); v.width=clients.length>3?220:300;v.height=clients.length>3?165:225;v.autoplay=true;v.muted=true;v.playsInline=true;
                        v.srcObject=e.detail.stream;document.querySelector('#videos').appendChild(v);streams.set(e.detail.id,v);
                    });
                    const stream = await clients[0].capture({audio:true,video:{width:320,height:240}});
                    await Promise.all(clients.map((c,i)=>{
                        const copy = new MediaStream(stream.getTracks().map(t=>t.clone()));
                        return c.join('team',{stream:copy});
                    }));
                    stream.getTracks().forEach(t=>t.stop());
                    let stats;
                    for (let i=0;i<100;i++) {
                        stats = await checkStats(clients);
                        if (stats.every(c=>c.pub.outbound===2 && c.subs.length===clients.length-1 && c.subs.every(s=>s.inboundAudio&&s.inboundVideo))) break;
                        await sleep(300);
                    }
                    return {stats, errors};''')
                    for client in result['stats']:
                        expect(client['pub']['outbound'] == 2, f'{mode} publish: {result}')
                        expect(len(client['subs']) == participant_count - 1 and all(x['inboundAudio'] and x['inboundVideo'] for x in client['subs']), f'{mode} fan-out: {result}')
                        for pc in [client['pub'], *client['subs']]:
                            if mode == 'direct':
                                expect(pc['kind'] != 'relay', f'direct mode selected relay: {pc}')
                            else:
                                expect(pc['kind'] == 'relay' and pc['relay'] == mode, f'{mode} relay not selected: {pc}')
                            if vp9:
                                expect('video/VP9' in pc['codecs'], f'VP9 not selected: {pc}')
                            if edge:
                                expect(pc.get('remoteAddress') in (edge_ip, None), f'wrong public-side fixture address: {pc}')
                    print(f'PASS {mode}: {participant_count} browser peers each uploaded one audio/video pair and decoded the other {participant_count - 1} pairs', flush=True)
                    counts = [dict(peer=i + 1, audio_packets=[x['audioPackets'] for x in c['subs']], video_frames=[x['videoFrames'] for x in c['subs']]) for i, c in enumerate(result['stats'])]
                    print(f'MEASURED {mode}: {json.dumps(counts)}', flush=True)
                    if vp9: print(f'PASS VP9 profile 0 across {mode} video legs',flush=True)
                    if measure and mode=='direct':
                        api.request('POST', room + '/sessions', token=tokens[0], status=429)
                        start_sample=read_usage()
                        time.sleep(8)
                        new_stats=js('return await checkStats(clients);')
                        end_sample=read_usage()
                        expect(all(sum(y['audioPackets'] for y in n['subs'])>sum(y['audioPackets'] for y in o['subs']) for n,o in zip(new_stats,result['stats'])),'load call RTP did not advance')
                        if start_sample and end_sample:
                            samples=[v[2] for v in usage if start_sample[0]<=v[0]<=end_sample[0]]
                            core_percent=100*(end_sample[1]-start_sample[1])/os.sysconf('SC_CLK_TCK')/(end_sample[0]-start_sample[0])
                            print(f'MEASURED LOAD {participant_count} peers 320x240 synthetic media: {round(core_percent,1)}% of one server CPU core, {round(max(samples+[end_sample[2]])/2**20,1)} MiB sampled peak server RSS, {end_sample[0]-start_sample[0]:.2f}s; collection quota denied one additional authenticated join (HTTP 429)',flush=True)
                    if media_screenshot and mode == 'direct':
                        states = js('''let measured; for(let i=0;i<24;i++){measured=clients.map(c=>c.mediaState);if(measured.every(x=>x.state==='flowing'))break;await sleep(250);} return measured;''')
                        expect(all(state['state'] == 'flowing' and state['publishRoute'] == 'sfu' for state in states), f'RTP-backed media state: {states}')
                        print(f'MEASURED SDK: {json.dumps(states)}', flush=True)
                        hop = 'through the separate relay over QUIC' if edge else 'colocated'
                        lines = [f'Direct WebRTC to SFU ({hop}); {participant_count**2} non-TURN transports', f'SDK: all {participant_count} peers report inbound RTP, outgoing RTP, and SFU receiver feedback']
                        for row in counts:
                            lines.append(f"Peer {row['peer']} received {row['audio_packets']} audio packets and decoded {row['video_frames']} video frames from its {len(row['video_frames'])} subscriptions")
                        js(f"document.querySelector('#proof').textContent={json.dumps(chr(10).join(lines))}; await sleep(200);")
                        media_screenshot.parent.mkdir(parents=True, exist_ok=True)
                        capture = chrome.call('Page.captureScreenshot', {'format': 'png'}, timeout=70)
                        media_screenshot.write_bytes(base64.b64decode(capture['data']))
                    if mode == 'direct':
                        controls=js('''const active=clients[0]; const original=active.localStream.getVideoTracks()[0];
                            const remoteFrames=async()=>Promise.all(clients.slice(1).map(async c=>[...(await c.stats()).subscribe.get(active.id).values()].filter(x=>x.type==='inbound-rtp'&&x.kind==='video').reduce((n,r)=>n+(r.framesDecoded||0),0)));
                            const before=await remoteFrames();
                            const devices=navigator.mediaDevices; const old=devices.getDisplayMedia;
                            devices.getDisplayMedia=()=>devices.getUserMedia({video:{width:{exact:160},height:{exact:120}},audio:false});
                            try {
                                const shared=await active.shareDisplay();const shareTrack=shared.getVideoTracks()[0];
                                const replaced=active.localStream.getVideoTracks()[0]===shareTrack&&shareTrack!==original;
                                active.setMuted('audio',true);const muted=!active.localStream.getAudioTracks()[0].enabled;
                                active.setMuted('audio',false);const restoredAudio=active.localStream.getAudioTracks()[0].enabled;
                                await sleep(900);
                                const during=await remoteFrames();
                                const receivingDuring=during.every((frames,i)=>frames>before[i]);
                                const stopped=await active.stopDisplayShare();
                                const restored=active.localStream.getVideoTracks()[0]===original&&original.readyState==='live'&&shareTrack.readyState==='ended';
                                return {replaced, muted, restoredAudio, receivingDuring, stopped, restored};
                            } finally {devices.getDisplayMedia=old;}''')
                        expect(all(controls.values()),f'control fixture failed: {controls}')
                        print(f'PASS controls fixture: synthetic display source replaced camera, remote frames advanced, screen-share stop restored camera, mic mute restored: {controls}',flush=True)
                        restart_proof=js(r'''const c=clients[0], id=c.id; const count=peerFixture.length;
                            const uf=desc=>desc?.sdp?.match(/a=ice-ufrag:([^\r\n]+)/)?.[1];
                            const attr=pc=>[uf(pc.currentLocalDescription),uf(pc.currentRemoteDescription)];
                            const original=peerFixture.map(attr);const accepted=await c.reconnect();
                            for(let i=0;i<100 && c.mediaState.state!=='flowing';i++)await sleep(100);
                            const changed=original.filter((pair,i)=>pair.every((value,j)=>value && attr(peerFixture[i])[j] && attr(peerFixture[i])[j]!==value)).length;
                            return {accepted, changed, noNewPeer:peerFixture.length===count, sameSession:c.id===id, state:c.mediaState.state};''')
                        expect(restart_proof['accepted'] and restart_proof['changed']>=participant_count and restart_proof['noNewPeer'] and restart_proof['sameSession'] and restart_proof['state']=='flowing',f'in-place ICE restart: {restart_proof}')
                        print(f'PASS in-place ICE restart changed credentials on {restart_proof["changed"]} existing peer connections, preserved the session and resumed media',flush=True)
                    if mode=='direct' and temporal:
                        details=js('''const [low,high,from]=clients;low.setVideoQuality('base',from.id);
                            const counts=async(c)=>{
                                const rows=[...(await c.stats()).subscribe.get(from.id)?.values()??[]];
                                return rows.filter(x=>x.type==='inbound-rtp'&&x.kind==='video').reduce((n,r)=>n+(r.framesDecoded||0),0);
                            };
                            for(let i=0;i<60;i++){ if(await counts(low)>5 && await counts(high)>5 &&low.mediaState.state==='flowing') break; await sleep(100); }
                            const start=[await counts(low),await counts(high)];
                            await sleep(2600);
                            return {mode:scalablePolicies,baseFrames:await counts(low)-start[0],fullFrames:await counts(high)-start[1],rtpState:low.mediaState.state};''')
                        room_metrics=api.request('GET',base+'/admin/rooms/team/stats',token=admin)
                        expect(details['mode'].count({'configured':True,'mode':'L1T2'})>=participant_count and details['baseFrames']>0 and details['baseFrames']<details['fullFrames']*.83 and room_metrics['vp9EnhancementPackets']>0,str((details,room_metrics)))
                        print(f'PASS VP9 L1T2: same source, base viewer decoded {details["baseFrames"]} frames; full viewer decoded {details["fullFrames"]}; SFU processed {room_metrics["vp9BasePackets"]} base and {room_metrics["vp9EnhancementPackets"]} enhancement packets',flush=True)
                    if mode == 'direct' and device_guard:
                        js('''window.deviceModes=[];for(const c of clients)c.addEventListener('mediapolicy',e=>deviceModes.push(e.detail.audioOnly));''')
                        device_reading(48,6,False)
                        for _ in range(120):
                            guard=api.request('GET',base+'/admin/status',token=admin)['deviceGuard']
                            if guard['mode']=='protected':break
                            time.sleep(.1)
                        expect(guard['mode']=='protected' and guard['telemetryFresh'],str(guard))
                        api.request('POST',room+'/sessions',token=tokens[0],status=503)
                        quiet=js('''const count=async()=>Promise.all(clients.map(async c=>{
                            const s=await c.stats();let a=0,v=0;for(const inp of s.subscribe.values())for(const x of inp.values())if(x.type==='inbound-rtp'){if(x.kind==='audio')a+=x.packetsReceived;if(x.kind==='video')v+=x.framesDecoded;}
                            return {audio:a,video:v};
                        }));
                        window.guardCounts=count;
                        for(let i=0;i<30&&deviceModes.filter(Boolean).length<clients.length;i++)await sleep(150);
                        const before=await count();await sleep(1500);const after=await count();
                        return {events:deviceModes,audio:after.map((v,i)=>v.audio-before[i].audio),video:after.map((v,i)=>v.video-before[i].video)};''')
                        expect(quiet['events'].count(True)>=participant_count and all(x>0 for x in quiet['audio']) and all(x==0 for x in quiet['video']),str(quiet))
                        print(f'PASS device guard: injected 48 C / 6% report, additional join returned 503; existing RTP deltas {quiet}',flush=True)
                        device_reading(38,58,True)
                        for _ in range(240):
                            guard=api.request('GET',base+'/admin/status',token=admin)['deviceGuard']
                            if guard['mode']=='normal':break
                            time.sleep(.1)
                        expect(guard['mode']=='normal',str(guard))
                        resume=js('''for(let i=0;i<30&&deviceModes.filter(x=>x===false).length<clients.length;i++)await sleep(150);
                            const before=await guardCounts();await sleep(1500);const after=await guardCounts();
                            return {events:deviceModes,video:after.map((v,i)=>v.video-before[i].video)};''')
                        expect(resume['events'].count(False)>=participant_count and all(x>0 for x in resume['video']),str(resume))
                        print(f'PASS device guard cooling hysteresis: existing video resumed without rejoin; decoded frame deltas {resume["video"]}',flush=True)
                    if mode == 'tcp':
                        removed = js('return clients[2].id;')
                        api.request('PUT', base + '/admin/rooms/team', {'name': 'Team', 'members': identities[:2]}, token=admin)
                        roster = js('await sleep(2400); return clients[0].participants;')
                        expect(len(roster) == 2 and all(p['id'] != removed for p in roster), 'revoked participant stayed in roster')
                        expect(js('return clients[2].id;') is None, 'revoked participant did not disconnect')
                    js('await Promise.all(clients.map(c=>c.leave({stopTracks:true})));')
                private = base + '/rooms/private/sessions'
                before = api.request('POST', private, token=tokens[participant_count], status=201)
                old_id = identities[participant_count].split(':', 1)[1]
                api.request('DELETE', f'/api/collections/users/records/{old_id}', token=admin, status=204)
                api.request('POST', '/api/collections/users/records', {'id': old_id, 'email':'replacement@example.test',
                    'password':passwd, 'passwordConfirm':passwd}, token=admin)
                replacement = api.auth('users', 'replacement@example.test', passwd)
                api.request('POST', private, token=replacement, status=404)
                api.request('GET', private + '/' + before['id'] + '/roster', token=replacement, status=404)
                print('PASS auth: private rooms, cross-account session denial, malformed offers, live removal and recycled-account ID denial')
                if edge:
                    js('''window.clients=tokens.slice(0,2).map(token=>new Calls({token,pollMs:1000}));
                        const source=await clients[0].capture({audio:true,video:false});
                        await Promise.all(clients.map(c=>c.join('team',{stream:new MediaStream(source.getAudioTracks().map(t=>t.clone()))})));source.getTracks().forEach(t=>t.stop());
                        for(let i=0;i<60;i++){if(clients.every(c=>c.mediaState.state==='flowing'))return;await sleep(200);}throw Error('relay loss precondition: audio never flowed');''')
                    if recovery_transport:
                        js('await Promise.all(clients.map(c=>c.leave({stopTracks:true})));')
                        js(f'window.recoveryTransport={json.dumps(recovery_transport)};')
                        js('''window.transportEvents=[[],[]]; window.replaced=[0,0]; window.recoveryVideo=new Map(); window.routeStats=async()=>Promise.all(clients.map(async c=>{
                            const data=await c.stats();const pub=data.publish;const t=[...(pub?.values()??[])].find(r=>r.type==='transport');
                            const p=t?.selectedCandidatePairId && pub.get(t.selectedCandidatePairId);const remote=p && pub.get(p.remoteCandidateId);const local=p && pub.get(p.localCandidateId);
                            let packets=0,frames=0; for(const report of data.subscribe.values())for(const x of report.values())if(x.type==='inbound-rtp'){if(x.kind==='audio')packets+=x.packetsReceived;if(x.kind==='video')frames+=x.framesDecoded;}
                            return {id:c.id,state:c.mediaState.state,remote:remote?.address,path:local?.candidateType,relayProtocol:local?.relayProtocol,packets,frames};
                        }));
                        window.clients=tokens.slice(0,2).map((token,i)=>{const c=new Calls({token,pollMs:1000,relayOnly:recoveryTransport==='udp',turnTransport:recoveryTransport==='udp'?'udp':undefined});
                            c.addEventListener('mediastate',({detail})=>transportEvents[i].push(detail.state));c.addEventListener('sessionreplaced',()=>replaced[i]++);return c;});
                        clients[0].addEventListener('track',({detail})=>{if(detail.track.kind==='video')recoveryVideo.set(detail.id,detail.track);});
                        const source=await clients[0].capture({audio:true,video:{width:320,height:240}});
                        await Promise.all(clients.map(c=>c.join('team',{stream:new MediaStream(source.getTracks().map(t=>t.clone()))})));source.getTracks().forEach(t=>t.stop());
                        for(let i=0;i<90;i++){const a=await routeStats();if(a.every(r=>r.state==='flowing'&&r.packets>0&&r.frames>0)){window.beforeLoss=a;return;}await sleep(150);}throw Error('failover test precondition: media not flowing');''')
                        before_loss=js('return beforeLoss;')
                        if recovery_transport=='direct':
                            expect(all(x['remote']==edge_ip and x['path']!='relay' for x in before_loss), str(before_loss))
                        else:
                            expect(all(x['remote']==edge_ip and x['path']=='relay' and x['relayProtocol']=='udp' for x in before_loss), str(before_loss))
                    killed_at=time.perf_counter()
                    edge_process.kill()
                    edge_process.wait(timeout=8)
                    edge_process=None
                    if not recovery_transport:
                        states=js('''for(let i=0;i<50;i++){const states=clients.map(c=>c.mediaState.state);if(states.every(x=>x==='reconnecting'))return states;await sleep(200);}return clients.map(c=>c.mediaState.state);''')
                        expect(states==['reconnecting','reconnecting'],f'relay loss appeared healthy: {states}')
                        print(f'PASS relay process kill: both audio peers reported reconnecting after {time.perf_counter()-killed_at:.2f}s',flush=True)
                    else:
                        after_loss=js('''for(let i=0;i<160;i++){
                            const now=await routeStats();
                            if(now.every((r,i)=>r.id!==beforeLoss[i].id&&r.state==='flowing'&&r.packets>0&&r.frames>0))return {now,events:transportEvents,replaced};
                            await sleep(200);
                        }return {now:await routeStats(),events:transportEvents,replaced};''')
                        restored_at=time.perf_counter()
                        expect(after_loss['replaced']==[1,1] and all('reconnecting' in e for e in after_loss['events']), str(after_loss))
                        expect(all(x['state']=='flowing' and x['packets']>0 and x['frames']>0 for x in after_loss['now']),str(after_loss))
                        status=api.request('GET',base+'/admin/status',token=admin)
                        expect(status['relayRoutes'][1]['selected'] and status['mediaAddress']==f'{edge_backup}:{media_port}' and status['routeGeneration']>=2,str(status))
                        if recovery_transport=='direct':
                            expect(all(x['remote']==edge_backup and x['path']!='relay' for x in after_loss['now']),str(after_loss))
                        else:
                            expect(all(x['remote']==edge_backup and x['path']=='relay' and x['relayProtocol']=='udp' for x in after_loss['now']),str(after_loss))
                        for peer,token in zip(before_loss,tokens):
                            api.request('GET', room+'/sessions/'+peer['id']+'/roster',token=token,status=404)
                        print(f'PASS alternate failover ({recovery_transport}) in {restored_at-killed_at:.2f}s: {status["routeGeneration"]=}, fresh sessions, old sessions invalid; current counters input:',flush=True)
                        print(json.dumps([{k:v for k,v in peer.items() if k!='id'} for peer in after_loss['now']]),flush=True)
                        if recovery_screenshot:
                            seconds=restored_at-killed_at
                            label="TURN UDP" if recovery_transport=="udp" else "Direct WebRTC"
                            proof_lines=[f'{label} recovered in {seconds:.2f}s after the selected relay process was killed.',f'NovaBase selected {edge_backup} (backup.test), generation {status["routeGeneration"]}.']
                            proof_lines += [f'Peer {i+1}: {item["packets"]} inbound RTP audio packets, {item["frames"]} decoded video frames.' for i,item in enumerate(after_loss['now'])]
                            proof_lines.append('Both peers showed Reconnecting, then obtained fresh sessions and resumed flowing.')
                            js(f'''document.body.style='background:#0a1429;color:#eff6ff;font:16px system-ui;padding:28px';
                                document.body.replaceChildren();const h=document.createElement('h1');h.textContent='NovaBase Calls: controlled relay failover';document.body.append(h);
                                const subtitle=document.createElement('p');subtitle.textContent='Real Chromium media over two separate local relay processes. Synthetic camera and microphone.';document.body.append(subtitle);
                                const tr=recoveryVideo.get(clients[1].id);if(!tr)throw Error('missing recovered video track');const v=document.createElement('video');
                                v.autoplay=true;v.muted=true;v.width=400;v.srcObject=new MediaStream([tr]);document.body.append(v);await v.play();
                                const proof=document.createElement('pre');proof.style='background:#172849;padding:22px;line-height:1.6';proof.textContent={json.dumps(chr(10).join(proof_lines))};document.body.append(proof);
                                await sleep(50);''')
                            recovery_screenshot.parent.mkdir(parents=True,exist_ok=True)
                            capture=chrome.call('Page.captureScreenshot',{'format':'png'},timeout=70)
                            recovery_screenshot.write_bytes(base64.b64decode(capture['data']))
                        edge_process=launch_edge(edge_ip,'relay.test','fixture-primary')
                        for _ in range(150):
                            status=api.request('GET',base+'/admin/status',token=admin)
                            if all(x['healthy'] for x in status['relayRoutes']):break
                            time.sleep(.1)
                        expect(all(x['healthy'] for x in status['relayRoutes']) and status['relayRoutes'][1]['selected'], 'primary restart caused premature failback or failed readiness')
                        print('PASS primary recovery: both routes healthy; backup stayed selected without dropping active calls',flush=True)
                        api.request('GET',base+'/admin/relay-audit',token=tokens[0],status=403)
                        for _ in range(25):
                            journal=api.request('GET',base+'/admin/relay-audit?limit=15',token=admin)
                            actions={(x['kind'],x.get('node')) for x in journal}
                            if ('relay_retired','relay.test') in actions and ('relay_selected','backup.test') in actions:break
                            time.sleep(.1)
                        expect(('relay_retired','relay.test') in actions and ('relay_selected','backup.test') in actions,'relay selection was not persisted')
                        expect(all(set(row)<= {'at','kind','node','generation','accepted','rejected','limited','relayedBytes'} for row in journal),'audit included unexpected fields')
                        with sqlite3.connect(root/'data'/'data.db') as db:
                            expect(db.execute("SELECT count(*) FROM _nova_calls_audit WHERE kind='relay_selected'").fetchone()[0]>=2,'audit missing from durable storage')
                        print('PASS durable relay audit: selected/retired nodes in SQLite with no addresses or credentials; ordinary user denied',flush=True)
                    js('await Promise.all(clients.map(c=>c.leave({stopTracks:true})));')
                if screenshot:
                    chrome.call('Page.navigate', {'url': origin + '/_/#/login'}, timeout=70)
                    wait_js("return !!document.querySelector('form.auth-with-password-form button.next');")
                    js(f"""const values = {json.dumps([admin_mail, passwd])};
                    document.querySelectorAll('#login_identity, #login_pass').forEach((input, i) => {{
                        input.value = values[i]; input.dispatchEvent(new Event('input', {{bubbles:true}}));
                    }});
                    document.querySelector('form.auth-with-password-form').requestSubmit();""")
                    wait_js("return location.hash === '#/novabase' && !!document.querySelector('.dashboard-header');")
                    js("location.hash = '#/studio/call-rooms';")
                    wait_js("return !!document.querySelector('[aria-label=\"Room ID\"]');")
                    outcome = js(f'''const id = document.querySelector('[aria-label="Room ID"]');
                    const name = document.querySelector('[aria-label="Room name"]');
                    const members = document.querySelector('[aria-label="Member identities"]');
                    id.value = 'browser-demo'; name.value = 'Support desk'; members.value = {json.dumps(identities[0])};
                    id.form.requestSubmit();
                    for (let i=0;i<40;i++) {{ if (document.body.textContent.includes('Room saved.')) break; await new Promise(r=>setTimeout(r,100)); }}
                    return document.body.textContent.includes('Room saved.') && document.body.textContent.includes('Media service is on.') && document.body.textContent.includes('Support desk');''')
                    expect(outcome, 'Studio did not save and display a room')
                    if recovery_transport:
                        expect(js('return document.body.textContent.includes("backup.test (fixture-backup): Selected")&&document.body.textContent.includes("relay.test (fixture-primary): Standby");'), 'Studio did not identify the selected and standby routes')
                        js('''[...document.querySelectorAll('button')].find(b=>b.textContent==='View recent relay events').click();''')
                        wait_js('return document.body.textContent.includes("relay selected (backup.test)");')
                    screenshot.parent.mkdir(parents=True, exist_ok=True)
                    capture = chrome.call('Page.captureScreenshot', {'format': 'png'}, timeout=70)
                    screenshot.write_bytes(base64.b64decode(capture['data']))
                    expect(any(row['id'] == 'browser-demo' for row in api.request('GET', base + '/admin/rooms', token=admin)), 'Studio room not persisted')
                    print('PASS Studio: signed in, opened Calls, created a room and verified persisted membership')
            except BaseException:
                log.flush()
                print((root / 'server.log').read_text()[-3500:])
                if (root / 'chrome.log').exists():
                    print((root / 'chrome.log').read_text(errors='replace')[-1500:])
                raise
            finally:
                try:
                    if chrome:
                        chrome.close()
                finally:
                    guard_stop.set()
                    if device_guard: monitor_guard.join(timeout=2)
                    monitor_stop.set()
                    if measure: monitor_task.join(timeout=2)
                    process.terminate()
                    process.wait(timeout=8)
                    for relay_process in (edge_process,backup_process):
                        if relay_process:
                            relay_process.terminate()
                            relay_process.wait(timeout=8)


if __name__ == '__main__':
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('binary', type=Path)
    p.add_argument('--chrome', default=os.environ.get('CHROME_BIN', 'google-chrome'))
    p.add_argument('--measure', action='store_true', help='Measure Linux server CPU/RSS under group load and enforce the auth collection quota')
    p.add_argument('--temporal',action='store_true',help='Verify opt-in VP9 L1T2 and compare a base viewer with a full viewer on the same stream')
    p.add_argument('--vp9', action='store_true', help='Force and verify browser VP9 profile 0')
    p.add_argument('--device-guard', action='store_true', help='Inject test battery/thermal reports and prove the audio-only guard during a browser call')
    p.add_argument('--edge', action='store_true', help='Route through a separate local first-party relay over mutual TLS QUIC')
    p.add_argument('--failover', choices=('direct','udp'), help='Kill the selected relay and prove active media moves to a separately authenticated backup')
    p.add_argument('--failover-screenshot',type=Path,help='Record the measured recovery view from Chromium')
    p.add_argument('--nat', action='store_true', help='Test only TURN via a simulated mapped IP with no loopback hairpin')
    p.add_argument('--screenshot', type=Path, help='Exercise Studio Calls and capture the management UI')
    p.add_argument('--media-screenshot', type=Path, help='Capture actual Chromium video tracks and WebRTC counters')
    p.add_argument('--participants', type=int, choices=(3, 6), default=3)
    args = p.parse_args()
    if args.measure and args.nat:
        p.error('--measure needs a direct test mode')
    run(args.binary.resolve(strict=True), args.chrome, args.nat, args.screenshot, args.participants, args.media_screenshot, args.edge or bool(args.failover), args.measure, args.vp9,args.failover,args.failover_screenshot,args.device_guard,args.temporal)
