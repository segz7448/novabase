// Native NovaBase Calls browser SDK. No CDN, framework or hosted service required.

export class CallError extends Error {
    constructor(message, status = 0, reason) {
        super(message);
        this.name = "CallError";
        this.status = status;
        this.reason = reason;
    }
}

const TIMEOUT = 12000;
const KINDS = ["audio", "video"];
// Leave connection-pool capacity for signaling when a server or tunnel only
// speaks HTTP/1.1. Other instances keep the existing authenticated polling path.
const rosterFeeds = new Map();
const EMPTY_MEDIA = Object.freeze({ state: "idle", inboundRTP: false, outboundRTP: false, sfuConfirmed: false,
    publishRoute: null, subscribeRoutes: [], participantsReceiving: 0 });

function selectedRoute(report) {
    function route(pair) {
        if (pair?.type !== "candidate-pair" || pair.state !== "succeeded") return null;
        const local = report.get(pair.localCandidateId);
        const remote = report.get(pair.remoteCandidateId);
        if (!local || !remote) return null;
        return local.candidateType === "relay" || remote.candidateType === "relay" ? "turn" : "sfu";
    }
    let transportIdentified = false;
    const selected = [];
    for (const row of report?.values() ?? []) {
        if (row.type === "transport" && row.selectedCandidatePairId) {
            transportIdentified = true;
            const value = route(report.get(row.selectedCandidatePairId));
            if (value) return value;
        } else if (row.type === "candidate-pair" && row.selected === true) {
            selected.push(row);
        }
    }
    // Firefox can expose an explicitly selected pair without a transport row.
    // Nomination alone is not proof that this pair was selected.
    return !transportIdentified && selected.length === 1 ? route(selected[0]) : null;
}

function advanced(report, previous, type, key) {
    if (!previous) return false;
    return [...(report?.values() ?? [])].some((row) => row.type === type && KINDS.includes(row.kind ?? row.mediaType) &&
        row[key] > (previous?.get(row.id)?.[key] ?? 0));
}

function emit(target, name, detail) {
    target.dispatchEvent(new CustomEvent(name, { detail }));
}

function gather(pc) {
    if (pc.iceGatheringState === "complete") return Promise.resolve();
    return new Promise((resolve) => {
        const done = () => {
            clearTimeout(timer);
            pc.removeEventListener("icegatheringstatechange", watch);
            resolve();
        };
        const watch = () => { if (pc.iceGatheringState === "complete") done(); };
        const timer = setTimeout(done, 8000);
        pc.addEventListener("icegatheringstatechange", watch);
    });
}

// Changes require repeated evidence in one direction and a cooldown so a
// browser does not repeatedly tear down subscriptions on transient jitter.
export function videoQualityDecision(previous, sample, now) {
    const p=previous??{quality:"full",pressure:0,healthy:0,changedAt:0};
    if (!sample || !Number.isFinite(sample.loss) || !Number.isFinite(sample.jitterMs) || sample.packets<8) return p;
    const severe=sample.loss>=0.20||sample.jitterMs>=140;
    const pressured=severe||sample.loss>=0.075||sample.jitterMs>=85;
    const stable=sample.loss<0.025&&sample.jitterMs<45;
    const pressure=pressured?p.pressure+1:0;
    const healthy=stable?p.healthy+1:0;
    if (now-p.changedAt<12000) return {...p,pressure,healthy};
    let quality=p.quality;
    if (pressure>=2) {
        if (severe&&sample.audio) quality="audio";
        else if (p.quality==="full"&&sample.layered) quality="base";
    }
    if (healthy>=4) quality=p.quality==="audio"&&sample.layered?"base":"full";
    return quality===p.quality?{...p,pressure,healthy}:{quality,pressure:0,healthy:0,changedAt:now};
}

export class NovaBaseCalls extends EventTarget {
    #root;
    #token;
    #pollMs;
    #forceRelay;
    #turnTransport;
    #device;
    #screen = null;
    #lastSpeaker = null;
    #videoBudget = 1800000;
    #lastBudget = 0;
    #audioOnly = false;
    #scalableVideo;
    #requiresE2EE;
    #keyProvider;
    #protected = null;
    #encryptionMode = "inactive";
    #quality="full";
    #peerQuality=new Map();
    #adaptiveQuality=new Map();
    #session = null;
    #joining = false;
    #leaving = false;
    #timer;
    #controller = null;
    #publisher = null;
    #publishing = false;
    #wantPublish = false;
    #lastPublish = 0;
    #tracks = new Map();
    #muted = new Map();
    #receivers = new Map();
    #receiving = new Set();
    #roster = [];
    #roomFeed = null;
    #feedAt = 0;
    #media = EMPTY_MEDIA;
    #samples = null;
    #wasFlowing = false;
    #recovering = false;
    #rejoinSince = 0;
    #nextRejoin = 0;
    #lastRecovery = 0;

    /** @param {{baseURL?: string, token: string|(() => string|Promise<string>), pollMs?: number, relayOnly?: boolean, turnTransport?: "udp"|"tcp"|"tls", deviceKey?: string, scalableVideo?: boolean, requireEndToEndEncryption?: boolean, e2eeKeyProvider?: (input: {room: string, signal: AbortSignal}) => Promise<{send: {audio: Uint8Array, video: Uint8Array}, receive: {audio: Uint8Array, video: Uint8Array}}>, videoQuality?: "full"|"base"|"audio"|"auto"}} options */
    constructor({ baseURL = globalThis.location?.origin, token, pollMs = 2000, relayOnly = false, turnTransport, deviceKey, scalableVideo = false, requireEndToEndEncryption = false, e2eeKeyProvider, videoQuality = "full" } = {}) {
        super();
        if (!baseURL || !token) throw new CallError("NovaBase calls require a base URL and an auth token.");
        this.#root = new URL("api/calls/", baseURL.replace(/\/+$/, "") + "/");
        if (!/^https?:$/.test(this.#root.protocol) || this.#root.username || this.#root.password) {
            throw new CallError("Use an HTTP(S) NovaBase base URL without credentials.");
        }
        this.#token = token;
        this.#pollMs = Number.isFinite(pollMs) ? Math.max(1000, Math.min(10000, pollMs)) : 2000;
        this.#forceRelay = !!relayOnly;
        if (turnTransport && !["udp", "tcp", "tls"].includes(turnTransport)) throw new CallError("Unknown TURN transport.");
        this.#turnTransport = turnTransport;
        if (deviceKey && !/^[0-9a-f]{32}$/.test(deviceKey)) throw new CallError("Invalid private device key.");
        this.#device = deviceKey;
        this.#scalableVideo=!!scalableVideo;
        this.#requiresE2EE=!!requireEndToEndEncryption;
        if (e2eeKeyProvider !== undefined && (!this.#requiresE2EE || typeof e2eeKeyProvider !== "function")) {
            throw new CallError("A media key provider requires explicit end-to-end encryption.",0,"e2ee_unavailable");
        }
        this.#keyProvider=e2eeKeyProvider;
        if(!["full","base","audio","auto"].includes(videoQuality))throw new CallError("Unknown video quality.");
        this.#quality=videoQuality;
    }

    #deviceKey() {
        return this.#device ??= Array.from(crypto.getRandomValues(new Uint8Array(16)), (n) => n.toString(16).padStart(2,"0")).join("");
    }

    get id() { return this.#session?.id ?? null; }
    get participants() { return this.#roster.map((item) => ({ ...item })); }
    get mediaEncryption() { return { mode: this.#encryptionMode, endToEnd: this.#encryptionMode === "sframe" }; }

    #setEncryption(mode) {
        if (mode === this.#encryptionMode) return;
        this.#encryptionMode = mode;
        emit(this, "mediaencryption", this.mediaEncryption);
    }

    #protectedFailure(message = "End-to-end media protection stopped. The call closed without an unprotected fallback.") {
        if (!this.#protected) return;
        void this.leave({ stopTracks:true }).catch(() => {});
        this.#setEncryption("e2ee-unavailable");
        emit(this, "error", new CallError(message,0,"e2ee_unavailable"));
    }
    get mediaState() { return { ...this.#media, subscribeRoutes: [...this.#media.subscribeRoutes] }; }
    get localStream() { return new MediaStream([...this.#tracks.values()].filter(Boolean)); }

    async #request(path, { method = "GET", body, signal, keepalive = false } = {}) {
        const token = typeof this.#token === "function" ? await this.#token() : this.#token;
        if (!token) throw new CallError("A current NovaBase auth token is required.", 401);
        const timeout = AbortSignal.timeout(TIMEOUT);
        const response = await fetch(new URL(path, this.#root), {
            method,
            headers: { Authorization: token, ...(body === undefined ? {} : { "Content-Type": "application/json" }) },
            body: body === undefined ? undefined : JSON.stringify(body),
            signal: signal ? AbortSignal.any([signal, timeout]) : timeout,
            keepalive,
            credentials: "omit",
            cache: "no-store",
            redirect: "error",
        });
        if (!response.ok) {
            let detail;
            try { detail = await response.json(); } catch { /* Use status below. */ }
            const reason = detail?.data?.reason;
            throw new CallError(detail?.message ?? `NovaBase call request failed (${response.status}).`, response.status, typeof reason === "string" ? reason : reason?.code);
        }
        return response.status === 204 ? undefined : response.json();
    }

    listRooms() { return this.#request("rooms"); }
    listPersonalCalls({ history = false } = {}) { return this.#request(history ? "personal?history=1" : "personal"); }
    invite(callee, { mode = "voice" } = {}) {
        if (this.#requiresE2EE) return Promise.reject(new CallError("Protected media is available only in a pre-provisioned private room.",0,"e2ee_unavailable"));
        return this.#request("personal", { method: "POST", body: { callee, mode, device: this.#deviceKey() } });
    }
    callAction(id, action) {
        if (!/^[0-9a-f]{32}$/.test(id) || !["ring","answer","decline","cancel","end"].includes(action)) throw new CallError("Invalid personal call action.");
        return this.#request(`personal/${id}/actions`, { method: "POST", body: { action, device: this.#deviceKey() } });
    }

    // The caller owns this AbortSignal for the signed-in view lifetime.
    // Reconnects reconcile from the durable history before waiting for events.
    async watchPersonalCalls(signal) {
        if (!signal) throw new CallError("An AbortSignal is required to watch calls.");
        let delay = 1000;
        while (!signal.aborted) {
            try {
                const auth = typeof this.#token === "function" ? await this.#token() : this.#token;
                if (!auth) throw new CallError("A current NovaBase auth token is required.", 401);
                const res = await fetch(new URL("personal/events", this.#root), { headers: { Authorization: auth }, signal,
                    credentials:"omit", cache:"no-store", redirect:"error" });
                if (!res.ok || !res.body) throw new CallError("Could not open call events.", res.status);
                const stream = res.body.pipeThrough(new TextDecoderStream()).getReader();
                let pending = "";
                try {
                    while (!signal.aborted) {
                        const { value, done } = await stream.read();
                        if (done) break;
                        pending += value;
                        if (pending.length > 4096) throw new CallError("Invalid call event stream.");
                        let end;
                        while ((end = pending.indexOf("\n\n")) >= 0) {
                            const event = pending.slice(0, end);
                            pending = pending.slice(end + 2);
                            if (event === "data: changed") {
                                delay = 1000;
                                const rows = await this.#request("personal", { signal });
                                if (!signal.aborted) emit(this, "personalcalls", rows);
                            }
                        }
                    }
                } finally { await stream.cancel().catch(() => {}); }
            } catch (error) {
                if (signal.aborted) return;
                if ([401,403,404].includes(error.status)) throw error;
                emit(this,"error",error);
            }
            if (!signal.aborted) await new Promise((resolve) => {
                const done = () => { clearTimeout(timer); signal.removeEventListener("abort", done); resolve(); };
                const timer = setTimeout(done,delay);
                signal.addEventListener("abort",done,{once:true});
            });
            delay = Math.min(15000, delay * 2);
        }
    }

    #startSession(room, signal) {
        const body = /^p-[0-9a-f]{32}$/.test(room) ? { device: this.#deviceKey() } :
            this.#requiresE2EE ? { mediaEncryption: "sframe" } : undefined;
        return this.#request(`rooms/${room}/sessions`, { method: "POST", body, signal });
    }

    async join(room, { stream } = {}) {
        if (this.#requiresE2EE && (typeof this.#keyProvider !== "function" || /^p-[0-9a-f]{32}$/.test(room) ||
            !globalThis.isSecureContext || typeof globalThis.RTCRtpScriptTransform !== "function" ||
            typeof globalThis.Worker !== "function")) {
            throw new CallError("Protected media requires a supported browser and an independently provisioned private room.",0,"e2ee_unavailable");
        }
        if (this.#session || this.#joining || this.#leaving) throw new CallError("Leave the current call before joining another.");
        if (!/^[a-z0-9][a-z0-9_-]{0,63}$/.test(room)) throw new CallError("Invalid call room ID.");
        if (!globalThis.RTCPeerConnection || !globalThis.isSecureContext) {
            throw new CallError("Calls require WebRTC in a secure browser context (HTTPS or localhost).");
        }
        this.#joining = true;
        const controller = new AbortController();
        this.#controller = controller;
        try {
            if (this.#requiresE2EE) {
                this.#setEncryption("e2ee-pending");
                try {
                    const signal = AbortSignal.any([controller.signal, AbortSignal.timeout(TIMEOUT)]);
                    const { createProtectedMedia } = await import("./e2ee.mjs");
                    let abort;
                    let keys;
                    try {
                        signal.throwIfAborted();
                        keys = await Promise.race([
                            this.#keyProvider({ room, signal }),
                            new Promise((_, reject) => {
                                abort = () => reject(signal.reason);
                                if (signal.aborted) abort();
                                else signal.addEventListener("abort", abort, { once:true });
                            }),
                        ]);
                    } finally {
                        if (abort) signal.removeEventListener("abort", abort);
                    }
                    signal.throwIfAborted();
                    this.#protected = await createProtectedMedia(keys, () => this.#protectedFailure(), signal);
                } catch {
                    throw new CallError("Could not start end-to-end media protection. No media was sent.",0,"e2ee_unavailable");
                }
            }
            const ticket = await this.#startSession(room, controller.signal);
            this.#session = { ...ticket, room, path: `rooms/${room}/sessions/${encodeURIComponent(ticket.id)}` };
            this.#applyTicket(this.#session, ticket);
            if (this.#forceRelay && !this.#session.iceServers.length) throw new CallError("Relay-only mode needs TURN on this NovaBase server.");
            this.#setMedia({ ...EMPTY_MEDIA, state: "waiting" });
            globalThis.addEventListener?.("online", this.#online, { signal: controller.signal });
            globalThis.navigator?.connection?.addEventListener?.("change", this.#online, { signal: controller.signal });
            if (stream) await this.publish(stream);
            this.#watchRoster(this.#session);
            this.#schedule(0);
            return ticket.id;
        } catch (error) {
            await this.leave().catch(() => {});
            if (this.#requiresE2EE && ["e2ee_unavailable", "e2ee_policy"].includes(error.reason)) this.#setEncryption("e2ee-unavailable");
            throw error;
        } finally {
            this.#joining = false;
        }
    }

    #applyPolicy(audioOnly) {
        const changed=this.#audioOnly!==audioOnly;
        this.#audioOnly=audioOnly;
        if (changed) {
            this.#lastBudget=0;
            emit(this,"mediapolicy", {audioOnly});
        }
    }

    #applyTicket(session, ticket) {
        this.#applyPolicy(ticket.audioOnly===true);
        session.turnExpiresAt = Date.parse(ticket.turnExpiresAt) || 0;
        session.iceServers = ticket.iceServers;
        if (this.#turnTransport) {
            const wanted = this.#turnTransport;
            session.iceServers = ticket.iceServers.map((entry) => ({
                ...entry,
                urls: entry.urls.filter((url) => wanted === "tls" ? url.startsWith("turns:") :
                    url.startsWith("turn:") && url.endsWith(`transport=${wanted}`)),
            })).filter((entry) => entry.urls.length);
        }
    }

    async #refreshIce(session) {
        if (!session.turnExpiresAt || session.turnExpiresAt - Date.now() > 120000 || this.#recovering) return;
        const prior = session.turnExpiresAt;
        const ticket = await this.#request(`${session.path}/ice`, { method: "POST", signal: this.#controller.signal });
        if (session !== this.#session || !ticket.iceServers.length) return;
        if (Date.parse(ticket.turnExpiresAt) <= prior) return;
        const usesTURN = this.#forceRelay || this.#media.publishRoute === "turn" || this.#media.subscribeRoutes.includes("turn");
        this.#applyTicket(session, ticket);
        if (usesTURN) await this.reconnect();
    }

    async capture(constraints = { audio: { echoCancellation: true, noiseSuppression: true, autoGainControl: true }, video: true }) {
        if (!globalThis.navigator?.mediaDevices?.getUserMedia) throw new CallError("Camera and microphone require HTTPS or localhost.");
        return navigator.mediaDevices.getUserMedia(constraints);
    }

    async shareDisplay(constraints = { video: true }) {
        if (!globalThis.navigator?.mediaDevices?.getDisplayMedia) throw new CallError("Screen sharing is not supported by this browser.");
        if (!this.#wantPublish || this.#screen) throw new CallError("Publish first and stop any existing screen share.");
        const previous = this.#tracks.get("video") ?? null;
        const stream = await navigator.mediaDevices.getDisplayMedia(constraints);
        const [track] = stream.getVideoTracks();
        if (!track) { stream.getTracks().forEach((item) => item.stop()); throw new CallError("The shared screen has no video track."); }
        try { await this.replaceTrack("video", track); }
        catch (error) { stream.getTracks().forEach((item) => item.stop()); throw error; }
        const share = { track, previous, stream };
        this.#screen = share;
        track.addEventListener("ended", () => {
            if (this.#screen === share) void this.stopDisplayShare().catch((error) => emit(this,"error",error));
        }, { once: true });
        return stream;
    }

    async stopDisplayShare() {
        const share = this.#screen;
        if (!share) return false;
        this.#screen = null;
        try {
            if (this.#wantPublish && this.#tracks.get("video") === share.track) {
                await this.replaceTrack("video",share.previous?.readyState === "live" ? share.previous : null);
            }
        } finally { share.stream.getTracks().forEach((track) => track.stop()); }
        return true;
    }

    async switchCamera(facingMode) {
        if (this.#screen || !this.#wantPublish || !["user", "environment"].includes(facingMode)) throw new CallError("The camera cannot be changed in the current call state.");
        let stream;
        try { stream = await this.capture({ audio:false, video:{ facingMode:{exact:facingMode} } }); }
        catch { throw new CallError("This camera is unavailable in the current browser or is in use."); }
        const [track] = stream.getVideoTracks();
        const previous = this.#tracks.get("video");
        try { await this.replaceTrack("video",track); }
        catch (error) { stream.getTracks().forEach(t=>t.stop()); throw error; }
        previous?.stop();
        return track;
    }

    async setAudioOutput(mediaElement, deviceId = "") {
        if (typeof mediaElement?.setSinkId !== "function") throw new CallError("Audio output selection is unavailable on this browser.");
        return mediaElement.setSinkId(deviceId);
    }

    async pictureInPicture(video) {
        if (!document.pictureInPictureEnabled || typeof video?.requestPictureInPicture !== "function") throw new CallError("Picture in picture is unavailable on this browser.");
        if (document.pictureInPictureElement === video) { await document.exitPictureInPicture(); return false; }
        await video.requestPictureInPicture();
        return true;
    }

    #attachProtection(direction, kind, endpoint) {
        try {
            if (!this.#protected) throw new Error("No prepared protection");
            this.#protected.attach(direction, kind, endpoint);
        } catch {
            this.#protectedFailure();
            throw new CallError("Could not attach end-to-end media protection.",0,"e2ee_unavailable");
        }
    }

    #newPeer(session) {
        return new RTCPeerConnection({
            iceServers: session.iceServers,
            iceTransportPolicy: this.#forceRelay ? "relay" : "all",
            // Keep both initial media sections usable before BUNDLE is accepted.
            // Firefox can otherwise offer audio/video with port zero on the
            // secondary section, which the bounded SFU offer contract rejects.
            bundlePolicy: "max-compat",
            rtcpMuxPolicy: "require",
        });
    }

    async #offer(session, pc, endpoint, credentials = {}, restart = false) {
        const signal = this.#controller.signal;
        if (restart) pc.setConfiguration({ ...pc.getConfiguration(), iceServers: session.iceServers });
        await pc.setLocalDescription(await pc.createOffer(restart ? { iceRestart: true } : undefined));
        await gather(pc);
        if (signal.aborted || session !== this.#session) throw new CallError("The call was closed.");
        const answer = await this.#request(`${session.path}/${endpoint}`, {
            method: "POST", body: { sdp: pc.localDescription.sdp, ...credentials }, signal,
        });
        await pc.setRemoteDescription(answer);
    }

    async publish(stream) {
        if (!this.#session) throw new CallError("Join a call before publishing.");
        if (this.#publishing) throw new CallError("Publication is already in progress.");
        const tracks = new Map();
        for (const track of stream.getTracks()) {
            if (KINDS.includes(track.kind) && track.readyState === "live" && !tracks.has(track.kind)) tracks.set(track.kind, track);
        }
        if (!tracks.size) throw new CallError("Provide a live audio or video track.");
        this.#tracks = tracks;
        for (const [kind, track] of tracks) track.enabled = !this.#muted.get(kind);
        this.#wantPublish = true;
        try { await this.#publishCurrent(); } catch (error) { this.#wantPublish = false; throw error; }
    }

    async #publishCurrent() {
        const session = this.#session;
        if (!session || !this.#wantPublish || this.#publishing) return;
        this.#publishing = true;
        this.#lastPublish = Date.now();
        this.#publisher?.pc.close();
        const pc = this.#newPeer(session);
        const senders = new Map();
        const state = { pc, senders, since: Date.now() };
        this.#publisher = state;
        try {
            for (const kind of KINDS) {
                const t = pc.addTransceiver(this.#tracks.get(kind) ?? kind, { direction: "sendonly" });
                if (kind==="video"&&this.#scalableVideo&&typeof t.setCodecPreferences==="function") {
                    const supported=globalThis.RTCRtpSender?.getCapabilities?.("video")?.codecs??[];
                    const vp9=supported.filter(c=>c.mimeType.toLowerCase()==="video/vp9"&&(!c.sdpFmtpLine||c.sdpFmtpLine.includes("profile-id=0")));
                    if (vp9.length) t.setCodecPreferences([...vp9,...supported.filter(c=>!vp9.includes(c))]);
                }
                if (this.#requiresE2EE) this.#attachProtection("send", kind, t.sender);
                senders.set(kind, t.sender);
            }
            await this.#offer(session, pc, "publish");
            const video = senders.get("video");
            const params = video.getParameters();
            if (params.encodings?.length) {
                params.encodings[0].maxBitrate = this.#videoBudget;
                if (this.#audioOnly) params.encodings[0].active=false;
                if(this.#scalableVideo&&this.#hasVP9(pc.remoteDescription?.sdp)) {
                    params.encodings[0].scalabilityMode="L1T2";
                    try {
                        await video.setParameters(params);
                        emit(this,"scalablevideo",{configured:video.getParameters().encodings?.[0]?.scalabilityMode==="L1T2",mode:"L1T2"});
                    } catch {delete params.encodings[0].scalabilityMode;await video.setParameters(params).catch(()=>{});emit(this,"scalablevideo",{configured:false});}
                } else {
                    await video.setParameters(params).catch(()=>{});
                    if(this.#scalableVideo)emit(this,"scalablevideo",{configured:false});
                }
            }
        } catch (error) {
            pc.close();
            if (this.#publisher === state) this.#publisher = null;
            throw error;
        } finally {
            this.#publishing = false;
        }
    }

    #hasVP9(sdp) {
        const video=sdp?.split(/\r?\nm=/).map((line)=>line.replace(/^m=/," ").trim()).find((line)=>line.startsWith("video "));
        if(!video)return false;
        const payload=video.split(/\r?\n/,1)[0].split(" ")[3];
        return !!payload&&video.split(/\r?\n/).some((line)=>line.toUpperCase()===`A=RTPMAP:${payload} VP9/90000`);
    }

    #desiredQuality(id) {return this.#peerQuality.get(id)??this.#quality;}
    #qualityFor(id) {const desired=this.#desiredQuality(id);return desired==="auto"?(this.#adaptiveQuality.get(id)?.quality??"full"):desired;}

    // Changing quality re-negotiates only the affected incoming legs. It
    // cannot change another user's camera or alter the room allowlist.
    setVideoQuality(quality, participantId) {
        if (!["full","base","audio","auto"].includes(quality)) throw new CallError("Unknown video quality.");
        if (participantId && !this.#roster.some(p=>p.id===participantId)) throw new CallError("Unknown call participant.");
        if(participantId){this.#peerQuality.set(participantId,quality);this.#adaptiveQuality.delete(participantId);}
        else{this.#quality=quality;this.#peerQuality.clear();this.#adaptiveQuality.clear();}
        for(const [id,state] of this.#receivers){
            if (state.quality===this.#qualityFor(id)) continue;
            state.pc.close();this.#receivers.delete(id);emit(this,"streamexit",{id});
        }
        this.#schedule(0);
    }

    setMuted(kind, muted) {
        if (!KINDS.includes(kind)) throw new CallError("Mute kind must be audio or video.");
        this.#muted.set(kind, !!muted);
        const track = this.#tracks.get(kind);
        if (track) track.enabled = !muted;
    }

    async replaceTrack(kind, track) {
        if (!this.#wantPublish || !KINDS.includes(kind) || track && (track.kind !== kind || track.readyState !== "live")) {
            throw new CallError("Publish first, then pass a live track of the same kind, or null.");
        }
        if (track) track.enabled = !this.#muted.get(kind);
        const sender = this.#publisher?.senders.get(kind);
        if (sender) await sender.replaceTrack(track);
        this.#tracks.set(kind, track);
    }

    async unpublish() {
        if (!this.#session) return;
        this.#wantPublish = false;
        if (this.#screen) await this.stopDisplayShare();
        this.#publisher?.pc.close();
        this.#publisher = null;
        this.#tracks.clear();
        if (this.#requiresE2EE) {
            this.#protected?.resetEvidence();
            this.#setMedia({ ...EMPTY_MEDIA, state:"waiting" });
        }
        await this.#request(`${this.#session.path}/publish`, { method: "DELETE", signal: this.#controller.signal });
    }

    #schedule(delay = this.#pollMs) {
        clearTimeout(this.#timer);
        if (this.#session) this.#timer = setTimeout(() => { void this.#tick(); }, delay);
    }

    #stale(pc, since) {
        const state = pc.connectionState;
        return state === "failed" || state === "closed" || (state !== "connected" && Date.now() - since > 22000);
    }

    async #tick() {
        const session = this.#session;
        if (!session || this.#recovering) return;
        try {
            const rows = this.#feedAt && Date.now()-this.#feedAt<21000 ? this.#roster : await this.#request(`${session.path}/roster`, { signal: this.#controller.signal });
            if (session !== this.#session) return;
            if (this.#requiresE2EE && rows.filter((row) => row.id !== session.id).length > 1) {
                this.#protectedFailure("This protected call supports only one authenticated peer. No unprotected fallback was used.");
                return;
            }
            const activeIDs=new Set(rows.map(row=>row.id));
            for(const id of this.#peerQuality.keys())if(!activeIDs.has(id))this.#peerQuality.delete(id);
            for(const id of this.#adaptiveQuality.keys())if(!activeIDs.has(id))this.#adaptiveQuality.delete(id);
            const self=rows.find(row=>row.id===session.id);
            if (self) this.#applyPolicy(self.audioOnly===true);
            if (JSON.stringify(rows) !== JSON.stringify(this.#roster)) {
                this.#roster = rows;
                emit(this, "roster", this.participants);
            }
            if (this.#wantPublish && !this.#publishing && Date.now() - this.#lastPublish > 4000 &&
                (!this.#publisher || this.#stale(this.#publisher.pc, this.#publisher.since))) {
                void this.#publishCurrent().catch((error) => { if (session === this.#session) emit(this, "error", error); });
            }
            const remote = new Map(rows.filter((p) => p.id !== session.id && p.publication && (p.audio || this.#qualityFor(p.id)!=="audio")).map((p) => [p.id, p]));
            for (const [id, receiver] of this.#receivers) {
                if (remote.get(id)?.publication !== receiver.publication || receiver.quality!==this.#qualityFor(id) || this.#stale(receiver.pc, receiver.since)) {
                    this.#receivers.delete(id);
                    receiver.pc.close();
                    emit(this, "streamexit", { id });
                }
            }
            await this.#sampleMedia(session).catch((error) => { if (session === this.#session) emit(this, "error", error); });
            if (session !== this.#session) return;
            await this.#refreshIce(session);
            if (session !== this.#session) return;
         if (Date.now() - this.#lastRecovery > 6000 && this.#wasFlowing &&
                (this.#publisher?.pc.connectionState === "disconnected" || [...this.#receivers.values()].some(r => r.pc.connectionState === "disconnected"))) {
                await this.reconnect();
                if (session !== this.#session) return;
            }
            for (const [id, participant] of remote) {
                if (this.#receiving.size >= 4) break;
                if (!this.#receivers.has(id) && !this.#receiving.has(id)) void this.#subscribe(session, participant);
            }
        } catch (error) {
            if (session !== this.#session) return;
            if (error.status === 404 && this.#wasFlowing) {
                const now = Date.now();
                if (!this.#rejoinSince) {
                    this.#rejoinSince = now;
                    this.#setMedia({ ...EMPTY_MEDIA, state: "reconnecting" });
                }
                if (now - this.#rejoinSince <= 20000) {
                    if (this.#nextRejoin > now) return;
                    this.#nextRejoin = now + Math.min(5000,1000+now-this.#rejoinSince);
                    try { if (await this.#rejoin(session)) return; }
                    catch (failure) {
                        if (session !== this.#session) return;
                        if (!failure.status || [429,502,503,504].includes(failure.status)) return;
                        // Membership revocation, an ended call and an auth
                        // error are terminal, unlike a temporarily down route.
                    }
                }
            }
            if ([401, 403, 404].includes(error.status)) {
                this.#reset();
                emit(this, "disconnected", error);
                return;
            }
            emit(this, "error", error);
        } finally {
            if (session === this.#session) this.#schedule();
        }
    }

    #watchRoster(session) {
        this.#roomFeed?.abort();
        this.#feedAt = 0;
        const origin=this.#root.origin;
        const active=rosterFeeds.get(origin)??0;
        if(active>=2)return;
        rosterFeeds.set(origin,active+1);
        const controller = new AbortController();
        this.#roomFeed = controller;
        const signal = AbortSignal.any([controller.signal, this.#controller.signal]);
        void (async () => {
            while (!signal.aborted && session === this.#session) {
                try {
                    const token = typeof this.#token === "function" ? await this.#token() : this.#token;
                    if (!token) break;
                    const response = await fetch(new URL(`${session.path}/roster/events`,this.#root), { headers:{ Authorization:token }, signal, credentials:"omit", cache:"no-store", redirect:"error" });
                    if (!response.ok || !response.body) break;
                    const reader = response.body.pipeThrough(new TextDecoderStream()).getReader();
                    let pending = "";
                    try {
                        while (!signal.aborted && session === this.#session) {
                            const { done,value } = await reader.read();
                            if (done) break;
                            pending += value;
                            if (pending.length > 16384) break;
                            let end;
                            while ((end = pending.indexOf("\n\n")) !== -1) {
                                const event = pending.slice(0,end); pending = pending.slice(end+2);
                                if (event === "data: session-gone") { this.#feedAt=0; return; }
                                if (event.startsWith("data: ")) {
                                    const rows = JSON.parse(event.slice(6));
                                    if (!Array.isArray(rows)) continue;
                                    this.#feedAt=Date.now();
                                    if (JSON.stringify(rows) !== JSON.stringify(this.#roster)) {this.#roster=rows;emit(this,"roster",this.participants);}
                                }
                            }
                        }
                    } finally {await reader.cancel().catch(()=>{});}
                } catch { if (signal.aborted) break; }
                // A proxy without streaming may close the request. Throttle the
                // retry and let authenticated polling cover the gap.
                if (!signal.aborted) await new Promise(resolve=>setTimeout(resolve,1500));
            }
            if (this.#session===session) this.#feedAt=0;
        })().finally(()=>{
            const left=(rosterFeeds.get(origin)??1)-1;
            if(left>0)rosterFeeds.set(origin,left);else rosterFeeds.delete(origin);
        });
    }

    async #subscribe(session, participant) {
        const { id, publication } = participant;
        this.#receiving.add(id);
        const pc = this.#newPeer(session);
        const quality=this.#qualityFor(id);
        const state = { pc, publication, quality,since: Date.now() };
        this.#receivers.set(id, state);
        pc.ontrack = ({ track, streams }) => {
            if (this.#receivers.get(id) !== state) return;
            emit(this, "track", { id, participant, track, stream: streams[0] ?? new MediaStream([track]) });
        };
        try {
            for (const kind of KINDS) {
                const { receiver } = pc.addTransceiver(kind, { direction: "recvonly" });
                if (this.#requiresE2EE) this.#attachProtection("receive", kind, receiver);
            }
            await this.#offer(session, pc, `subscribe/${encodeURIComponent(id)}`, { publication,quality });
        } catch (error) {
            pc.close();
            if (this.#receivers.get(id) === state) this.#receivers.delete(id);
            if (session === this.#session && ![404, 409].includes(error.status)) emit(this, "error", error);
        } finally {
            if (session === this.#session) this.#receiving.delete(id);
        }
    }

    async #rejoin(prior) {
        const ticket = await this.#startSession(prior.room, this.#controller.signal);
        if (prior !== this.#session) return false;
        this.#rejoinSince = 0;
        this.#nextRejoin = 0;
        this.#session = { ...ticket, room: prior.room, path: `rooms/${prior.room}/sessions/${encodeURIComponent(ticket.id)}` };
        this.#applyTicket(this.#session, ticket);
        this.#publisher?.pc.close(); this.#publisher=null;
        for (const [id,{pc}] of this.#receivers) { pc.close();emit(this,"streamexit",{id}); }
        this.#receivers.clear(); this.#receiving.clear(); this.#samples=null;
        this.#protected?.resetEvidence();
        this.#setMedia({ ...EMPTY_MEDIA, state:"reconnecting" });
        this.#watchRoster(this.#session);
        emit(this,"sessionreplaced",{ id:ticket.id });
        try { if (this.#wantPublish) await this.#publishCurrent(); }
        catch (error) { if(this.#session?.id===ticket.id)emit(this,"error",error); }
        if (this.#session?.id === ticket.id) this.#schedule(0);
        return true;
    }

    #setMedia(next) {
        const changed = JSON.stringify(this.#media) !== JSON.stringify(next);
        this.#media = next;
        this.#setEncryption(next.state === "idle" ? "inactive" :
            this.#requiresE2EE ? (next.state === "flowing" ? "sframe" : "e2ee-pending") :
            (next.state === "flowing" ? "dtls-srtp" : "inactive"));
        if (changed) emit(this, "mediastate", this.mediaState);
    }

    async #sampleMedia(session) {
        const current = await this.stats();
        if (session !== this.#session || this.#recovering) return;
        const previous = this.#samples;
        this.#samples = current;
        const publishing = selectedRoute(current.publish);
        const routes = new Set();
        const levels = [];
        let bitrate = 0, worstLoss = 0, worstJitter = 0, audioConcealed = 0, jitterBufferDelay = 0, emittedAudio = 0;
        for (const [id, report] of current.subscribe) {
            let level = null, peerLoss = 0, peerJitter = 0, peerPackets = 0;
            for (const stat of report.values()) {
                if (stat.type !== "inbound-rtp") continue;
                if (Number.isFinite(stat.audioLevel)) level=Math.max(level??0,stat.audioLevel);
                const prior=previous?.subscribe.get(id)?.get(stat.id);
                if (!prior || stat.timestamp<=prior.timestamp) continue;
                bitrate += Math.max(0,stat.bytesReceived-prior.bytesReceived)*8000/(stat.timestamp-prior.timestamp);
                const lost=Math.max(0,stat.packetsLost-prior.packetsLost);
                const received=Math.max(0,stat.packetsReceived-prior.packetsReceived);
                if (lost+received>0) {
                    const rate=lost/(lost+received);
                    worstLoss=Math.max(worstLoss,rate);
                    peerLoss=Math.max(peerLoss,rate);
                    peerPackets+=received;
                }
                if (Number.isFinite(stat.jitter)) {worstJitter=Math.max(worstJitter,stat.jitter);peerJitter=Math.max(peerJitter,stat.jitter);}
                if (stat.kind==="audio") {
                    if (Number.isFinite(stat.concealedSamples)&&Number.isFinite(prior.concealedSamples)) audioConcealed+=Math.max(0,stat.concealedSamples-prior.concealedSamples);
                    if (Number.isFinite(stat.jitterBufferDelay)&&Number.isFinite(prior.jitterBufferDelay)&&Number.isFinite(stat.jitterBufferEmittedCount)&&Number.isFinite(prior.jitterBufferEmittedCount)) {
                        jitterBufferDelay+=Math.max(0,stat.jitterBufferDelay-prior.jitterBufferDelay);
                        emittedAudio+=Math.max(0,stat.jitterBufferEmittedCount-prior.jitterBufferEmittedCount);
                    }
                }
            }
            if (level!==null) levels.push({ id, level });
            if (this.#desiredQuality(id)==="auto") {
                const peer=this.#roster.find(row=>row.id===id);
                const previous=this.#adaptiveQuality.get(id);
                const next=videoQualityDecision(previous,{loss:peerLoss,jitterMs:peerJitter*1000,packets:peerPackets,audio:!!peer?.audio,layered:!!peer?.videoLayered},Date.now());
                this.#adaptiveQuality.set(id,next);
                if(next.quality!==(previous?.quality??"full")) emit(this,"incomingquality",{id,quality:next.quality});
            }
        }
        levels.sort((a,b)=>b.level-a.level);
        const activeSpeaker=levels[0]?.level>0.025 ? levels[0].id : null;
        if(activeSpeaker!==this.#lastSpeaker){this.#lastSpeaker=activeSpeaker;emit(this,"speaker",{id:activeSpeaker});}
        if (current.subscribe.size || current.publish) emit(this,"quality",{ bitrate:Math.round(bitrate),loss:worstLoss,jitterMs:worstJitter*1000,
            jitterBufferMs:emittedAudio?jitterBufferDelay*1000/emittedAudio:null, audioConcealed,
            activity:levels.length?(activeSpeaker?"activity":"quiet"):"unknown",levels });
        let receiving = 0;
        for (const [id, report] of current.subscribe) {
            const route = selectedRoute(report);
            if (!route) continue;
            routes.add(route);
            if (advanced(report, previous?.subscribe.get(id), "inbound-rtp", "packetsReceived")) receiving++;
        }
        const inboundRTP = receiving > 0;
        const outboundRTP = !!publishing && advanced(current.publish, previous?.publish, "outbound-rtp", "packetsSent");
        // Remote-inbound RTP rows come from receiver reports on the NovaBase SFU,
        // not from other browsers. This confirms the ingest leg only.
        const sfuConfirmed = !!publishing && [...(current.publish?.values() ?? [])].some((row) =>
            row.type === "remote-inbound-rtp" && KINDS.includes(row.kind ?? row.mediaType) && Number.isFinite(row.packetsLost) &&
            Number.isFinite(row.timestamp) && Date.now() - row.timestamp < Math.max(8000, 2*this.#pollMs+2500));
        const protection = this.#protected?.status();
        const flowing = inboundRTP && outboundRTP && sfuConfirmed && (!this.#requiresE2EE || protection?.active === true);
        if (this.#requiresE2EE && protection?.rejected) {
            this.#protectedFailure("Protected media could not be verified with this call's keys. No unprotected fallback was used.");
            return;
        }
        if (flowing) this.#wasFlowing = true;
        void this.#adaptVideo(current.publish);
        this.#setMedia({ state: flowing ? "flowing" : this.#wasFlowing ? "reconnecting" : "waiting",
            inboundRTP, outboundRTP, sfuConfirmed, publishRoute: publishing, subscribeRoutes: [...routes].sort(), participantsReceiving: receiving });
    }

    async #adaptVideo(report) {
        if (Date.now()-this.#lastBudget < 5000 || !this.#tracks.get("video")) return;
        const rows = [...(report?.values() ?? [])];
        const pair = report?.get(rows.find(row=>row.type==="transport")?.selectedCandidatePairId);
        const sender=this.#publisher?.senders.get("video");
        const params=sender?.getParameters();
        if(!params?.encodings?.length)return;
        const capacity=pair?.availableOutgoingBitrate;
        const estimated=Number.isFinite(capacity);
        const active=!this.#audioOnly&&(!estimated||capacity>=150000||!this.#tracks.get("audio"));
        const cap=estimated?Math.round(Math.min(1800000,Math.max(100000,(capacity-65000)*0.7))):this.#videoBudget;
        if (params.encodings[0].active===active && Math.abs(cap-this.#videoBudget)<100000) return;
        params.encodings[0].active=active;params.encodings[0].maxBitrate=cap;
        this.#lastBudget=Date.now();
        try {await sender.setParameters(params);this.#videoBudget=cap;emit(this,"videoquality",{active,bitrate:cap});} catch { /* Some implementations cannot update an active encoding. */ }
    }

    #online = () => {
        if (!this.#session) return;
        if (this.#publisher?.pc.connectionState !== "connected" || this.#media.state === "reconnecting") {
            void this.reconnect().catch((error) => { if (this.#session) emit(this, "error", error); });
        }
    };

    // Try a true renegotiation on the same peer and tracks first. If the
    // connection no longer supports restart, rebuild that leg only. A relay
    // generation change is recovered separately by creating a fresh session.
    async reconnect() {
        const session = this.#session;
        if (!session) throw new CallError("Join a call before reconnecting.");
        if (this.#recovering || this.#publishing || this.#receiving.size) return false;
        this.#recovering = true;
        this.#lastRecovery = Date.now();
        this.#samples = null;
        this.#protected?.resetEvidence();
        this.#setMedia({ ...EMPTY_MEDIA, state: "reconnecting" });
        const restart = async (pc, endpoint, data) => {
            if (pc.signalingState !== "stable" || ["closed","failed"].includes(pc.connectionState)) return false;
            try { await this.#offer(session,pc,endpoint,data,true); return true; } catch { return false; }
        };
        try {
            let republish = this.#wantPublish && !this.#publisher;
            const publisher=this.#publisher;
            if (publisher && this.#wantPublish) {
                republish = !(await restart(publisher.pc,"publish/restart",{}));
                if (!republish) publisher.since=Date.now();
            }
            if (session !== this.#session) return false;
            const existing = [...this.#receivers];
            for (let i=0;i<existing.length;i+=3) {
                await Promise.all(existing.slice(i,i+3).map(async ([id,state])=>{
                    const ok=await restart(state.pc,`subscribe/${encodeURIComponent(id)}/restart`,{publication:state.publication});
                    if (session!==this.#session || this.#receivers.get(id)!==state) return;
                    if (ok) {state.since=Date.now();return;}
                    this.#receivers.delete(id);state.pc.close();emit(this,"streamexit",{id});
                }));
                if (session !== this.#session) return false;
            }
            if (republish) await this.#publishCurrent();
            return session === this.#session;
        } finally {
            if (session === this.#session) {
                this.#recovering = false;
                this.#schedule(0);
            }
        }
    }

    async stats() {
        const publisher = this.#publisher?.pc;
        const current = [...this.#receivers];
        return {
            publish: publisher ? await publisher.getStats() : null,
            subscribe: new Map(await Promise.all(current.map(async ([id, { pc }]) => [id, await pc.getStats()]))),
        };
    }

    #reset() {
        clearTimeout(this.#timer);
        this.#roomFeed?.abort();
        this.#roomFeed=null; this.#feedAt=0;
        this.#controller?.abort();
        this.#controller = null;
        this.#session = null;
        this.#wantPublish = false;
        this.#publisher?.pc.close();
        this.#publisher = null;
        for (const [id, { pc }] of this.#receivers) {
            pc.close();
            emit(this, "streamexit", { id });
        }
        this.#receivers.clear();
        this.#receiving.clear();
        this.#protected?.close();
        this.#protected = null;
        this.#peerQuality.clear();
        this.#adaptiveQuality.clear();
        this.#roster = [];
        if (this.#screen) {
            this.#screen.stream.getTracks().forEach(track=>track.stop());
            this.#screen = null;
        }
        this.#tracks.clear();
        this.#lastSpeaker = null;
        this.#videoBudget=1800000;
        this.#applyPolicy(false);
        this.#samples = null;
        this.#recovering = false;
        this.#rejoinSince = 0;
        this.#nextRejoin = 0;
        this.#lastRecovery = 0;
        this.#wasFlowing = false;
        this.#setMedia(EMPTY_MEDIA);
    }

    async leave({ stopTracks = false } = {}) {
        if (this.#leaving) return;
        this.#leaving = true;
        const session = this.#session;
        if (stopTracks) {
            for (const track of this.#tracks.values()) track?.stop();
            this.#screen?.previous?.stop();
        }
        this.#reset();
        try {
            if (session) await this.#request(session.path, { method: "DELETE", keepalive: true });
        } catch (error) {
            if (![401, 403, 404].includes(error.status)) throw error;
        } finally {
            this.#leaving = false;
        }
    }
}
