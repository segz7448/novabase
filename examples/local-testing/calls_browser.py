#!/usr/bin/env python3
"""Exercise authenticated browser group calls on a real, isolated NovaBase binary."""
import argparse
import base64
import json
import os
from pathlib import Path
import secrets
import socket
import subprocess
import time
from urllib.request import urlopen

from passkeys_browser import stop_chrome, temporary_fixture
from smoke import HOST, Instance, expect
from websocket import create_connection
from workflows_smoke import free_port


def free_turn_port():
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as tcp, socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as udp:
        tcp.bind((HOST, 0))
        port = tcp.getsockname()[1]
        udp.bind((HOST, port))
        return port


def run(binary, chrome_bin, nat, screenshot, participant_count):
    with temporary_fixture() as tmp:
        root = Path(tmp)
        port, chrome_port = free_port(), free_port()
        api = Instance(port)
        origin = f'http://{HOST}:{port}'
        env = {**os.environ, 'NOVABASE_CALLS': '1', 'NOVABASE_CALLS_MEDIA_PORT': '0',
               'NOVABASE_CALLS_TURN_PORT': str(free_turn_port())}
        if nat:
            env.update(NOVABASE_CALLS_BIND_IP=HOST, NOVABASE_CALLS_ADVERTISE_IP='198.51.100.77',
                       NOVABASE_CALLS_TURN_HOST=HOST)
        opts = ['--dir', str(root / 'data'), '--hooksWatch=false', '--publicDir', str(root / 'public')]
        (root / 'public').mkdir()
        (root / 'public' / 'index.html').write_text('<!doctype html><title>NovaBase call integration</title>')
        passwd = secrets.token_hex(20)
        admin_mail = 'call-admin@example.test'
        subprocess.run([binary, 'superuser', 'upsert', admin_mail, passwd, *opts], check=True, capture_output=True, env=env)
        with (root / 'server.log').open('wb') as log, (root / 'chrome.log').open('wb') as browser_log:
            process = subprocess.Popen([binary, 'serve', *opts, '--http', f'{HOST}:{port}'], stdout=log, stderr=log, env=env)
            chrome = ws = None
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
                base = '/api/calls'
                room = base + '/rooms/team'
                api.request('GET', base + '/admin/status', token=tokens[0], status=403)
                status = api.request('GET', base + '/admin/status', token=admin)
                expect(status['enabled'], 'media service disabled')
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

                flags = ['--headless', '--disable-dev-shm-usage', '--disable-background-networking',
                         '--use-fake-device-for-media-stream', '--use-fake-ui-for-media-stream', '--no-sandbox',
                         '--window-size=1400,1290', f'--user-data-dir={root}/chrome', f'--remote-debugging-port={chrome_port}', origin]
                chrome = subprocess.Popen([chrome_bin, *flags], stdout=browser_log, stderr=browser_log)
                for _ in range(100):
                    try:
                        with urlopen(f'http://{HOST}:{chrome_port}/json/list', timeout=1) as res:
                            tab = next(row for row in json.load(res) if row['type'] == 'page')
                            break
                    except (OSError, StopIteration):
                        time.sleep(.1)
                else:
                    raise RuntimeError('Chrome did not start')
                ws = create_connection(tab['webSocketDebuggerUrl'], timeout=70, suppress_origin=True)
                seq = 0

                def js(source):
                    nonlocal seq
                    seq += 1
                    ws.send(json.dumps({'id': seq, 'method': 'Runtime.evaluate', 'params': {
                        'expression': f'(async()=>{{{source}}})()', 'awaitPromise': True, 'returnByValue': True,
                    }}))
                    while True:
                        response = json.loads(ws.recv())
                        if response.get('id') == seq:
                            body = response.get('result', {})
                            if 'exceptionDetails' in body or 'error' in response:
                                raise RuntimeError(body.get('result', {}).get('description', response))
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
                            inboundAudio: rows.some(x=>x.type==='inbound-rtp'&&x.kind==='audio'&&x.bytesReceived>0),
                            inboundVideo: rows.some(x=>x.type==='inbound-rtp'&&x.kind==='video'&&x.framesDecoded>0),
                            outbound: rows.filter(x=>x.type==='outbound-rtp'&&x.bytesSent>0).length};
                    };
                    return {pub:transport(stats.publish), subs:[...stats.subscribe.values()].map(transport), roster:c.participants};
                }));''')

                for mode in (('udp', 'tcp') if nat else ('direct', 'udp', 'tcp')):
                    js(f"window.tokens = {json.dumps(tokens[:participant_count])}; window.mode = {json.dumps(mode)};")
                    result = js('''const errors = [];
                    window.clients = tokens.map(token=>new Calls({token, pollMs:1000,
                        relayOnly:mode!=='direct', turnTransport:mode==='direct' ? undefined : mode}));
                    for (const c of clients) c.addEventListener('error', e=>errors.push(String(e.detail)));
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
                    print(f'PASS {mode}: {participant_count} browser peers each uploaded one audio/video pair and decoded the other {participant_count - 1} pairs', flush=True)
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
                if screenshot:
                    record = api.request('GET', '/api/collections/_superusers/records', token=admin)['items'][0]
                    auth = json.dumps({'token': admin, 'record': record})
                    js(f"localStorage.setItem('__pb_superusers__/_',{json.dumps(auth)});")
                    js("setTimeout(() => { location.href='/_/#/studio/call-rooms'; }, 0);")
                    wait_js("return !!document.querySelector('[aria-label=\"Room ID\"]');")
                    outcome = js(f'''const id = document.querySelector('[aria-label="Room ID"]');
                    const name = document.querySelector('[aria-label="Room name"]');
                    const members = document.querySelector('[aria-label="Member identities"]');
                    id.value = 'browser-demo'; name.value = 'Support desk'; members.value = {json.dumps(identities[0])};
                    id.form.requestSubmit();
                    for (let i=0;i<40;i++) {{ if (document.body.textContent.includes('Room saved.')) break; await new Promise(r=>setTimeout(r,100)); }}
                    return document.body.textContent.includes('Room saved.') && document.body.textContent.includes('Media service is on.') && document.body.textContent.includes('Support desk');''')
                    expect(outcome, 'Studio did not save and display a room')
                    screenshot.parent.mkdir(parents=True, exist_ok=True)
                    seq += 1
                    ws.send(json.dumps({'id': seq, 'method': 'Page.captureScreenshot', 'params': {'format': 'png'}}))
                    while True:
                        packet = json.loads(ws.recv())
                        if packet.get('id') == seq:
                            screenshot.write_bytes(base64.b64decode(packet['result']['data']))
                            break
                    expect(any(row['id'] == 'browser-demo' for row in api.request('GET', base + '/admin/rooms', token=admin)), 'Studio room not persisted')
                    print('PASS Studio: signed in, opened Calls, created a room and verified persisted membership')
            except BaseException:
                log.flush()
                browser_log.flush()
                print((root / 'server.log').read_text()[-3500:])
                print((root / 'chrome.log').read_text()[-1500:])
                raise
            finally:
                try:
                    stop_chrome(chrome, ws)
                finally:
                    process.terminate()
                    process.wait(timeout=8)


if __name__ == '__main__':
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('binary', type=Path)
    p.add_argument('--chrome', default=os.environ.get('CHROME_BIN', 'google-chrome'))
    p.add_argument('--nat', action='store_true', help='Test only TURN via a simulated mapped IP with no loopback hairpin')
    p.add_argument('--screenshot', type=Path, help='Exercise Studio Calls and capture the management UI')
    p.add_argument('--participants', type=int, choices=(3, 6), default=3)
    args = p.parse_args()
    run(args.binary.resolve(strict=True), args.chrome, args.nat, args.screenshot, args.participants)
