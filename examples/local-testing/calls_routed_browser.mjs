import {chromium, firefox} from '../../ui/node_modules/playwright-core/index.mjs';
import assert from 'node:assert/strict';
const [mode='direct'] = process.argv.slice(2);
assert(['direct','udp','tcp'].includes(mode));
const address=process.env.CALLS_FIXTURE_SERVER;
assert.equal(address,'192.88.99.18');
const origin=`https://${address}:8443`;
const sleep=ms=>new Promise(resolve=>setTimeout(resolve,ms));
const password=process.env.FIXTURE_PASSWORD;
const base='/api/collections';
const lab=process.env.LAB;
async function api(method,path,data,auth,expected=200) {
  const headers={};
  if(data) headers['Content-Type']='application/json';
  if(auth) headers.Authorization=auth;
  const r=await fetch(origin+path,{method,headers,body:data && JSON.stringify(data)});
  assert.equal(r.status,expected,`${method} ${path} status`);
  return r.status===204 ? null : r.json();
}
const auth=(col,identity)=>api('POST',`${base}/${col}/auth-with-password`,{identity,password});
const admin=(await auth('_superusers','calls-admin@example.test')).token;
const peers=[];
for (const label of ['alpha','beta','outsider']) {
  const email=`${label}@example.test`;
  const user=await api('POST',`${base}/users/records`,{email,password,passwordConfirm:password,name:label},admin);
  peers.push({identity:`${user.collectionId}:${user.id}`, token:(await auth('users',email)).token});
}
const status=await api('GET','/api/calls/admin/status',undefined,admin);
assert.equal(status.enabled,true);
await api('PUT','/api/calls/admin/rooms/team',{name:'Isolated team',members:peers.slice(0,2).map(x=>x.identity)},admin);
await api('POST','/api/calls/rooms/team/sessions',{},peers[2].token,404);
console.log(JSON.stringify({mode,stage:'authenticated isolated room, outsider denied'}));
const engines=['chromium','firefox'];
const logError=(type,error)=>console.log(JSON.stringify({type,error:String(error).slice(0,360)}));
const browsers=[];
try {
  for(const engine of engines){
    const options={executablePath:`${lab}/${engine}`,timeout:12000,headless:true};
    if(engine==='chromium') options.args=['--no-sandbox','--use-fake-device-for-media-stream','--use-fake-ui-for-media-stream','--disable-features=WebRtcHideLocalIpsWithMdns','--no-proxy-server'];
    else options.firefoxUserPrefs={'media.navigator.streams.fake':true,'media.navigator.permission.disabled':true,'media.peerconnection.ice.obfuscate_host_addresses':false,'network.proxy.type':0};
    browsers.push(await (engine==='chromium'?chromium:firefox).launch(options));
  }
  console.log(JSON.stringify({browsers:engines.map((e,i)=>`${e}/${browsers[i].version()}`)}));
  const pages=await Promise.all(browsers.map(async(b,i)=>{
    const c=await b.newContext({ignoreHTTPSErrors:true,viewport:{width:740,height:680},deviceScaleFactor:1});
    const p=await c.newPage();
    p.on('pageerror',error=>logError(`browser[${i}]`,error));
    await p.goto(origin,{waitUntil:'load',timeout:7000});
    await p.evaluate(async({ token, mode })=>{
      if (!isSecureContext || location.protocol !== 'https:') throw Error('expected isolated HTTPS secure context');
      window.labErrors=[];
      window.labPCs=[];
      window.labOffers=[];
      const Native=window.RTCPeerConnection;
      window.RTCPeerConnection=class extends Native {
        constructor(conf) { super({...conf,...(mode==='direct'?{iceServers:[]}:{})}); window.labPCs.push(this); }
        async createOffer(...args) {const o=await super.createOffer(...args);labOffers.push(o.sdp.split(/\r?\n/).filter(x=>/^m=|^a=group:|^a=bundle-only|^a=mid:/.test(x)));return o;}
      };
      const {NovaBaseCalls} = await import('/api/calls/client.mjs');
      window.labClient=new NovaBaseCalls({token,pollMs:900,relayOnly:mode!=='direct',turnTransport:mode==='direct'?undefined:mode});
      labClient.addEventListener('error',e=>labErrors.push(String(e.detail).slice(0,220)));
      labClient.addEventListener('track',e=>{
        if(e.detail.track.kind!=='video')return;
        const v=document.createElement('video');v.width=320;v.height=240;v.autoplay=true;v.muted=true;v.playsInline=true;v.srcObject=e.detail.stream;document.body.append(v);
      });
      window.labCapture = labClient.capture({audio:true,video:{width:320,height:240}});
    },{token:peers[i].token,mode});
    return p;
  }));
  const joins=await Promise.allSettled(pages.map(p=>p.evaluate(async()=>{
    let timer;
    try {
      await Promise.race([(async()=>{const stream=await labCapture;await labClient.join('team',{stream});})(),new Promise((_,rej)=>{timer=setTimeout(()=>rej(Error('capture/join timeout')),16000);})]);
    } finally { clearTimeout(timer); }
  })));
  console.log(JSON.stringify({stage:'join',results:joins.map(x=>x.status==='fulfilled'?x.status:String(x.reason).slice(0,300))}));
  const take=()=>Promise.all(pages.map((p,idx)=>p.evaluate(async({idx,mode})=>{
    const sdk=await labClient.stats();
    const remoteCandidates=labPCs.flatMap(pc=>{try{return (pc.remoteDescription?.sdp||'').split(/\r?\n/).filter(x=>x.startsWith('a=candidate:')).map(x=>x.split(' ')[4]);}catch{return []}});
    function view(report){
      const rows=[...(report?.values() || [])];
      const selected=rows.find(x=>x.type==='transport')?.selectedCandidatePairId;
      const pair=(selected&&report.get(selected))||rows.find(x=>x.type==='candidate-pair'&&(x.selected||(x.nominated&&x.state==='succeeded')));
      const address=c=>c?.address||c?.ip;
      const local=pair&&report.get(pair.localCandidateId), remote=pair&&report.get(pair.remoteCandidateId);
      const rtp=(dir,kind)=>rows.filter(x=>x.type===dir+'-rtp'&&(x.kind||x.mediaType)===kind);
      return {ice:pair?.state,local:address(local),remote:address(remote),type:local?.candidateType,protocol:local?.protocol,relay:local?.relayProtocol,
        pairStats:rows.filter(x=>x.type==='candidate-pair').map(x=>({nominated:x.nominated,selected:x.selected,state:x.state,bytesSent:x.bytesSent,bytesReceived:x.bytesReceived})),
        transports:rows.filter(x=>x.type==='transport').map(x=>({selected:!!x.selectedCandidatePairId,iceState:x.iceState,dtlsState:x.dtlsState})),
        feedback:rows.filter(x=>x.type==='remote-inbound-rtp').map(x=>({kind:x.kind||x.mediaType,lost:x.packetsLost,age:Date.now()-x.timestamp})),
        sentAudio:rtp('outbound','audio').reduce((s,x)=>s+(x.packetsSent||0),0),sentVideo:rtp('outbound','video').reduce((s,x)=>s+(x.packetsSent||0),0),
        receivedAudio:rtp('inbound','audio').reduce((s,x)=>s+(x.packetsReceived||0),0),videoFrames:rtp('inbound','video').reduce((s,x)=>s+(x.framesDecoded||0),0),
        codecs:rows.filter(x=>x.type==='codec').map(x=>x.mimeType).filter(Boolean)};
    }
    const pcStats=await Promise.all(labPCs.slice(-8).map(async pc=>{try{return {state:pc.connectionState,ice:pc.iceConnectionState,gathering:pc.iceGatheringState,stats:view(await pc.getStats())}}catch{return {state:'closed'}}}));
    const m=labClient.mediaState;
    return {idx,mode,offers:labOffers.slice(0,3),remoteCandidates:[...new Set(remoteCandidates)],state:typeof m==='string'?m:m?.state, sdkMedia:m, pub:view(sdk.publish),subs:[...sdk.subscribe.values()].map(view),pcs:pcStats,errors:labErrors.slice(-6)};
  },{idx,mode})));
  const media=s=>s.every(p=>p.pub.sentAudio>0&&p.pub.sentVideo>0&&p.subs.length===1&&p.subs[0].receivedAudio>0&&p.subs[0].videoFrames>0);
  let samples;
  const timer=Date.now()+24000;
  do {samples=await take(); if(media(samples)&&samples.every(x=>x.state==='flowing'))break; await sleep(600);}while(Date.now()<timer);
  const first=samples;
  await sleep(1800);
  const last=await take();
  console.log(JSON.stringify({stage:'media',first,last}));
  assert.ok(media(first)&&media(last),'audio and decoded video must arrive in both directions');
  for(let i=0;i<2;i++) {
    const sdk=last[i].sdkMedia;
    const intendedRoute=mode==='direct'?'sfu':'turn';
    assert.equal(sdk.state,'flowing');
    assert.ok(sdk.inboundRTP && sdk.outboundRTP && sdk.sfuConfirmed,'SDK must require matching RTP progress and SFU receiver feedback');
    assert.equal(sdk.publishRoute,intendedRoute);
    assert.deepEqual(sdk.subscribeRoutes,[intendedRoute]);
    assert.ok(last[i].subs[0].receivedAudio>first[i].subs[0].receivedAudio && last[i].subs[0].videoFrames>first[i].subs[0].videoFrames,'media counts must keep growing');
    assert.deepEqual(last[i].remoteCandidates,[address],'SDP candidates must contain only the intended nonloopback SFU address');
    for(const t of [last[i].pub,...last[i].subs]) {
      assert.equal(t.remote,address);
      assert.ok(mode==='direct'?['host','prflx'].includes(t.type):t.type==='relay','selected candidate type');
      if(mode==='direct') assert.equal(t.protocol,'udp');
      if(mode==='direct') assert.equal(t.local,`10.77.${i+1}.2`);
      if(mode!=='direct') assert.equal(t.relay,mode);
    }
  }
  const evidence=last.map((item,i)=>({browser:`${engines[i]} ${browsers[i].version()}`,
    audio:[first[i].subs[0].receivedAudio,item.subs[0].receivedAudio],
    frames:[first[i].subs[0].videoFrames,item.subs[0].videoFrames],
    route:item.sdkMedia.publishRoute,host:item.subs[0].remote,feedback:item.sdkMedia.sfuConfirmed}));
  await Promise.all(pages.map(async(p,i)=>{
    await p.waitForFunction(()=>{const v=document.querySelector('video');return v?.videoWidth>0 && v.currentTime>0;},{},{timeout:6000});
    if(!process.env.CALLS_PROOF_DIR)return;
    await p.evaluate(({mode,evidence,i})=>{
      document.body.style.cssText='margin:28px;background:#0e1729;color:#f2f6ff;font:17px system-ui';
      const h=document.querySelector('h1');h.textContent=`Routed Calls: ${mode==='direct'?'Direct SFU':`Forced TURN/${mode.toUpperCase()}`}`;
      const intro=document.createElement('p');intro.textContent=`Viewing ${evidence[i].browser} | ${evidence[i].host} test SFU | synthetic audio and camera`;
      const v=document.querySelector('video');v.style.cssText='display:block;border-radius:8px;border:2px solid #526b99';
      h.after(intro); const stats=document.createElement('pre');stats.style.cssText='background:#1c2a45;padding:15px;border-radius:8px;font:15px/1.55 monospace';
      stats.textContent=evidence.map(p=>`${p.browser}  |  ${p.route.toUpperCase()}\nInbound audio packets: ${p.audio[0]} to ${p.audio[1]}\nDecoded video frames:   ${p.frames[0]} to ${p.frames[1]}\nSFU receiver feedback: confirmed`).join('\n\n');
      v.after(stats);
    },{mode,evidence,i});
    await p.screenshot({path:`${process.env.CALLS_PROOF_DIR}/calls-routed-${mode}-${engines[i]}.png`,fullPage:true});
  }));
  console.log(JSON.stringify({stage:'verified',mode,evidence}));
  console.log(`PASS Chromium and Firefox ${mode}: routed RTP, visible decoded video, honest media state and nonloopback SFU`);
  await Promise.allSettled(pages.map(p=>p.evaluate(async()=>{await labClient.leave();(await labCapture).getTracks().forEach(t=>t.stop());})));
}finally{
  await Promise.allSettled(browsers.map(b=>b.close()));
}
