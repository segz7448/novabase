// Native NovaBase Calls browser SDK. No CDN, framework or hosted service required.

export class CallError extends Error {
    constructor(message, status = 0) {
        super(message);
        this.name = "CallError";
        this.status = status;
    }
}

const TIMEOUT = 12000;
const KINDS = ["audio", "video"];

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

export class NovaBaseCalls extends EventTarget {
    #root;
    #token;
    #pollMs;
    #forceRelay;
    #turnTransport;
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

    /** @param {{baseURL?: string, token: string|(() => string|Promise<string>), pollMs?: number, relayOnly?: boolean, turnTransport?: "udp"|"tcp"|"tls"}} options */
    constructor({ baseURL = globalThis.location?.origin, token, pollMs = 2000, relayOnly = false, turnTransport } = {}) {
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
    }

    get id() { return this.#session?.id ?? null; }
    get participants() { return this.#roster.map((item) => ({ ...item })); }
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
            throw new CallError(detail?.message ?? `NovaBase call request failed (${response.status}).`, response.status);
        }
        return response.status === 204 ? undefined : response.json();
    }

    listRooms() { return this.#request("rooms"); }

    async join(room, { stream } = {}) {
        if (this.#session || this.#joining || this.#leaving) throw new CallError("Leave the current call before joining another.");
        if (!/^[a-z0-9][a-z0-9_-]{0,63}$/.test(room)) throw new CallError("Invalid call room ID.");
        if (!globalThis.RTCPeerConnection || !globalThis.isSecureContext) {
            throw new CallError("Calls require WebRTC in a secure browser context (HTTPS or localhost).");
        }
        this.#joining = true;
        const controller = new AbortController();
        this.#controller = controller;
        try {
            const ticket = await this.#request(`rooms/${room}/sessions`, { method: "POST", signal: controller.signal });
            this.#session = { ...ticket, path: `rooms/${room}/sessions/${encodeURIComponent(ticket.id)}` };
            if (this.#turnTransport) {
                const wanted = this.#turnTransport;
                this.#session.iceServers = ticket.iceServers.map((entry) => ({
                    ...entry,
                    urls: entry.urls.filter((url) => wanted === "tls" ? url.startsWith("turns:") :
                        url.startsWith("turn:") && url.endsWith(`transport=${wanted}`)),
                })).filter((entry) => entry.urls.length);
            }
            if (this.#forceRelay && !this.#session.iceServers.length) throw new CallError("Relay-only mode needs TURN on this NovaBase server.");
            if (stream) await this.publish(stream);
            this.#schedule(0);
            return ticket.id;
        } catch (error) {
            await this.leave().catch(() => {});
            throw error;
        } finally {
            this.#joining = false;
        }
    }

    async capture(constraints = { audio: true, video: true }) {
        if (!globalThis.navigator?.mediaDevices?.getUserMedia) throw new CallError("Camera and microphone require HTTPS or localhost.");
        return navigator.mediaDevices.getUserMedia(constraints);
    }

    async shareDisplay(constraints = { video: true }) {
        if (!globalThis.navigator?.mediaDevices?.getDisplayMedia) throw new CallError("Screen sharing is not supported by this browser.");
        const previous = this.#tracks.get("video") ?? null;
        const stream = await navigator.mediaDevices.getDisplayMedia(constraints);
        const [track] = stream.getVideoTracks();
        if (!track) { stream.getTracks().forEach((item) => item.stop()); throw new CallError("The shared screen has no video track."); }
        try {
            if (!this.#wantPublish) await this.publish(new MediaStream([track]));
            else await this.replaceTrack("video", track);
        } catch (error) { stream.getTracks().forEach((item) => item.stop()); throw error; }
        track.addEventListener("ended", () => {
            if (this.#tracks.get("video") === track) this.replaceTrack("video", previous?.readyState === "live" ? previous : null)
                .catch((error) => emit(this, "error", error));
            stream.getTracks().forEach((item) => item.stop());
        }, { once: true });
        return stream;
    }

    #newPeer(session) {
        return new RTCPeerConnection({
            iceServers: session.iceServers,
            iceTransportPolicy: this.#forceRelay ? "relay" : "all",
            bundlePolicy: "max-bundle",
            rtcpMuxPolicy: "require",
        });
    }

    async #offer(session, pc, endpoint, credentials = {}) {
        const signal = this.#controller.signal;
        await pc.setLocalDescription(await pc.createOffer());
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
                senders.set(kind, t.sender);
            }
            await this.#offer(session, pc, "publish");
            const video = senders.get("video");
            const params = video.getParameters();
            if (params.encodings?.length) {
                params.encodings[0].maxBitrate = 1800000;
                await video.setParameters(params).catch(() => {});
            }
        } catch (error) {
            pc.close();
            if (this.#publisher === state) this.#publisher = null;
            throw error;
        } finally {
            this.#publishing = false;
        }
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
        this.#publisher?.pc.close();
        this.#publisher = null;
        this.#tracks.clear();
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
        if (!session) return;
        try {
            const rows = await this.#request(`${session.path}/roster`, { signal: this.#controller.signal });
            if (session !== this.#session) return;
            if (JSON.stringify(rows) !== JSON.stringify(this.#roster)) {
                this.#roster = rows;
                emit(this, "roster", this.participants);
            }
            if (this.#wantPublish && !this.#publishing && Date.now() - this.#lastPublish > 4000 &&
                (!this.#publisher || this.#stale(this.#publisher.pc, this.#publisher.since))) {
                void this.#publishCurrent().catch((error) => { if (session === this.#session) emit(this, "error", error); });
            }
            const remote = new Map(rows.filter((p) => p.id !== session.id && p.publication).map((p) => [p.id, p]));
            for (const [id, receiver] of this.#receivers) {
                if (remote.get(id)?.publication !== receiver.publication || this.#stale(receiver.pc, receiver.since)) {
                    this.#receivers.delete(id);
                    receiver.pc.close();
                    emit(this, "streamexit", { id });
                }
            }
            for (const [id, participant] of remote) {
                if (this.#receiving.size >= 4) break;
                if (!this.#receivers.has(id) && !this.#receiving.has(id)) void this.#subscribe(session, participant);
            }
        } catch (error) {
            if (session !== this.#session) return;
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

    async #subscribe(session, participant) {
        const { id, publication } = participant;
        this.#receiving.add(id);
        const pc = this.#newPeer(session);
        const state = { pc, publication, since: Date.now() };
        this.#receivers.set(id, state);
        pc.ontrack = ({ track, streams }) => {
            if (this.#receivers.get(id) !== state) return;
            emit(this, "track", { id, participant, track, stream: streams[0] ?? new MediaStream([track]) });
        };
        try {
            for (const kind of KINDS) pc.addTransceiver(kind, { direction: "recvonly" });
            await this.#offer(session, pc, `subscribe/${encodeURIComponent(id)}`, { publication });
        } catch (error) {
            pc.close();
            if (this.#receivers.get(id) === state) this.#receivers.delete(id);
            if (session === this.#session && ![404, 409].includes(error.status)) emit(this, "error", error);
        } finally {
            if (session === this.#session) this.#receiving.delete(id);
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
        this.#roster = [];
        this.#tracks.clear();
    }

    async leave({ stopTracks = false } = {}) {
        if (this.#leaving) return;
        this.#leaving = true;
        const session = this.#session;
        if (stopTracks) for (const track of this.#tracks.values()) track?.stop();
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
