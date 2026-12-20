// Copy to your app. Pass an already authenticated NovaBaseCalls instance.
// This starter never asks for, displays, or stores your NovaBase token.
const node = (tag, text = "") => Object.assign(document.createElement(tag), { textContent: text });

function startSurface(root, calls) {
    const status = node("p", "Not in a call");
    status.setAttribute("role", "status");
    const note = node("p");
    note.setAttribute("role", "status");
    const toolbar = node("div");
    const stage = node("div");
    const roster = node("ul");
    const stop = new AbortController();
    const on = (name, listener) => calls.addEventListener(name, listener, { signal: stop.signal });
    const videos = new Map();
    let mic = true, camera = true, front = true, sharing = false;
    const setNote = (error) => { note.textContent = error?.message || String(error); };
    function button(label, action, available = true, group = toolbar) {
        const b = node("button", label);
        b.type = "button";
        b.disabled = !available;
        if (!available) b.title = "Unavailable in this browser";
        b.onclick = async () => {
            note.textContent = "";
            try { await action(b); } catch (error) { setNote(error); }
        };
        group.append(b);
        return b;
    }
    on("track", ({ detail: {id, track} }) => {
        let v = videos.get(id);
        if (!v) {
            v = node("video");
            Object.assign(v, { autoplay:true, playsInline:true, controls:true, srcObject:new MediaStream() });
            videos.set(id, v);
            stage.append(v);
        }
        if (!v.srcObject.getTracks().includes(track)) v.srcObject.addTrack(track);
        v.play().catch(() => { note.textContent = "Use the video controls to enable playback."; });
    });
    on("streamexit", ({ detail }) => { videos.get(detail.id)?.remove(); videos.delete(detail.id); });
    on("mediastate", ({ detail }) => {
        const route = detail.publishRoute === "turn" ? "TURN" : "NovaBase SFU";
        status.textContent = ({ idle:"Not in a call", waiting:"Waiting for two-way media", reconnecting:"Reconnecting", flowing:`Media flowing via ${route}` })[detail.state];
    });
    on("mediapolicy", ({ detail }) => { note.textContent = detail.audioOnly ? "Server paused video to protect the host. Audio can continue." : "The host can send video again."; });
    on("error", ({ detail }) => setNote(detail));
    on("disconnected", ({ detail }) => setNote(detail));
    on("roster", ({ detail }) => roster.replaceChildren(...detail.map(p => {
        const row = node("li", p.name); row.dataset.participantId = p.id; return row;
    })));
    on("speaker", ({ detail }) => { for (const row of roster.children) row.style.fontWeight = row.dataset.participantId === detail.id ? "bold" : ""; });
    button("Mute mic", b => { mic=!mic;calls.setMuted("audio",!mic);b.textContent=mic?"Mute mic":"Unmute mic"; });
    button("Camera off", async b => {
        if (!calls.id) throw new Error("Join a call first.");
        if (camera && !calls.localStream.getVideoTracks().length) camera=false;
        if (!camera && !calls.localStream.getVideoTracks().length) {
            const source=await calls.capture({ audio:false,video:true });
            try { await calls.replaceTrack("video",source.getVideoTracks()[0]); }
            catch (error) { source.getTracks().forEach(t=>t.stop()); throw error; }
        }
        camera=!camera;calls.setMuted("video",!camera);b.textContent=camera?"Camera off":"Camera on";
    });
    button("Flip camera",async()=>{await calls.switchCamera(front?"environment":"user");front=!front;},!!navigator.mediaDevices?.getUserMedia);
    const share = button("Share screen", async b => {
        if (sharing) { await calls.stopDisplayShare(); sharing=false;b.textContent="Share screen";return; }
        const stream=await calls.shareDisplay();sharing=true;b.textContent="Stop sharing";
        stream.getVideoTracks()[0].addEventListener("ended",()=>{ sharing=false;b.textContent="Share screen"; },{once:true});
    },!!navigator.mediaDevices?.getDisplayMedia);
    button("Audio output",async()=>{
        const device=await navigator.mediaDevices.selectAudioOutput();
        if (!videos.size) throw new Error("There is no remote media to route yet.");
        await Promise.all([...videos.values()].map(v=>calls.setAudioOutput(v,device.deviceId)));
    },!!navigator.mediaDevices?.selectAudioOutput && typeof HTMLMediaElement.prototype.setSinkId === "function");
    button("Picture in picture",async()=>{const v=[...videos.values()].find(v=>v.srcObject.getVideoTracks().length);if(!v)throw new Error("No remote video yet.");await calls.pictureInPicture(v);},!!document.pictureInPictureEnabled);
    button("Minimize video",b=>{stage.hidden=!stage.hidden;b.textContent=stage.hidden?"Restore video":"Minimize video";});
    async function join(room, video) {
        const stream=await calls.capture({ audio:{echoCancellation:true,noiseSuppression:true,autoGainControl:true},video });
        try { await calls.join(room,{stream}); }
        catch (error) { stream.getTracks().forEach(t=>t.stop());throw error; }
        camera=video;
    }
    async function leave() { await calls.leave({stopTracks:true});sharing=false;share.textContent="Share screen"; }
    root.append(status, note, stage, toolbar, roster);
    return { button, join, leave, stop, setNote, on };
}

export function mountBusinessMeeting(root, { calls, room }) {
    const heading=node("h1","Business Meeting");
    root.append(heading);
    const ui=startSurface(root,calls);
    ui.button("Join with camera",()=>ui.join(room,true));
    ui.button("Join voice only",()=>ui.join(room,false));
    for (const [label,quality] of [["Auto incoming quality","auto"],["Full incoming video","full"],["Lower-bandwidth incoming video","base"],["Incoming audio only","audio"]]) {
        ui.button(label,()=>calls.setVideoQuality(quality));
    }
    ui.button("Leave meeting",ui.leave);
    return async()=>{ui.stop.abort();await ui.leave();};
}

export function mountPersonalCall(root, { calls, me, callee }) {
    const heading=node("h1","Personal Call");
    const invitation=node("div");
    root.append(heading, invitation);
    const ui=startSurface(root,calls);
    let active = null;
    const ringing = new Set();
    ui.button("Voice call",async()=>{active=await calls.invite(callee,{mode:"voice"});},!!callee);
    ui.button("Video call",async()=>{active=await calls.invite(callee,{mode:"video"});},!!callee);
    ui.button("Cancel or hang up",async()=>{
        if (active && active.state!=="ended") await calls.callAction(active.id,active.state==="answered"?"end":"cancel");
        await ui.leave();
    });
    ui.on("personalcalls",({detail})=>{
        invitation.replaceChildren();
        if (active) active=detail.find(row=>row.id===active.id)||active;
        if (active?.state==="ended") {invitation.append(node("p",`Call ended: ${active.reason}`));void ui.leave().catch(ui.setNote);}
        if (active?.state==="answered"&&!calls.id) {
            ui.button("Join answered call",()=>ui.join(active.room,active.mode==="video"),true,invitation);
        }
        for(const incoming of detail.filter(r=>r.callee===me&&["pending","ringing"].includes(r.state))){
            const row=node("div");row.append(node("p",`Incoming ${incoming.mode} call`));invitation.append(row);
            if (!ringing.has(incoming.id)) {ringing.add(incoming.id);void calls.callAction(incoming.id,"ring").catch(ui.setNote);}
            ui.button("Answer voice",async()=>{active=await calls.callAction(incoming.id,"answer");if(active.room)await ui.join(active.room,false);},true,row);
            if(incoming.mode==="video")ui.button("Answer video",async()=>{active=await calls.callAction(incoming.id,"answer");if(active.room)await ui.join(active.room,true);},true,row);
            ui.button("Decline",()=>calls.callAction(incoming.id,"decline"),true,row);
        }
    });
    void calls.watchPersonalCalls(ui.stop.signal).catch(ui.setNote);
    return async()=>{ui.stop.abort();await ui.leave();};
}
