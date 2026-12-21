// NovaBase wiring for a pinned SFrame library. No keys are sent to NovaBase.
import { FrameCryptor, onMetrics } from "./e2ee-sframe.mjs";

const kinds = ["audio", "video"];
const used = new Set();
const freshnessMs = 4000;

export async function createProtectedMedia(keys, onFatal, signal) {
    if (!globalThis.isSecureContext || typeof globalThis.Worker !== "function" ||
        typeof globalThis.RTCRtpScriptTransform !== "function" ||
        new URL(import.meta.url).origin !== globalThis.location?.origin) throw new Error("Transforms unavailable");
    const sources = [keys?.send?.audio, keys?.send?.video, keys?.receive?.audio, keys?.receive?.video];
    if (!sources.every((key) => key instanceof Uint8Array && key.length === 32)) throw new Error("Invalid media key package");
    const copies = sources.map((key) => new Uint8Array(key));
    const lanes = new Map();
    let closed = false;
    let ready = false;
    let attachmentCount = 0;
    const close = () => {
        if (closed) return;
        closed = true;
        for (const { worker } of lanes.values()) worker.terminate();
        lanes.clear();
    };
    try {
        const keyIDs = await Promise.all(copies.map(async (bytes) =>
            Array.from(new Uint8Array(await crypto.subtle.digest("SHA-256", bytes))).join(",")));
        signal.throwIfAborted();
        // Counters belong to a worker lifetime. A provider must issue fresh keys even
        // across reloads; also refuse any reuse we can observe in this document.
        if (new Set(keyIDs).size !== 4 || keyIDs.some((id) => used.has(id)) || used.size >= 4096) throw new Error("Media keys must be fresh");
        for (const id of keyIDs) used.add(id);
        await Promise.all(copies.map(async (chainKey, i) => {
            const direction = i < 2 ? "send" : "receive";
            const role = direction === "send" ? "sender" : "receiver";
            const label = `${direction}:${kinds[i % 2]}`;
            const worker = new Worker(new URL("./e2ee-worker.mjs", import.meta.url), { type: "module" });
            const lane = { worker, lastFrameAt: -Infinity, failures: 0 };
            lanes.set(label, lane);
            let timer;
            let abort;
            try {
                const loaded = new Promise((resolve, reject) => {
                    const fatal = () => {
                        if (closed) return;
                        if (ready) onFatal();
                        reject(new Error("Media transform failed"));
                    };
                    worker.addEventListener("error", fatal);
                    worker.addEventListener("messageerror", fatal);
                    abort = () => reject(new Error("Media transform stopped"));
                    signal.addEventListener("abort", abort, { once: true });
                    timer = setTimeout(fatal, 5000);
                    lane.cryptor = new FrameCryptor({ worker, role, peerId: "lane", peerIndex: 0, allowTransitOnly: false,
                        onEpochApplied: (epoch) => { if (epoch === 1) resolve(); }, onWorkerError: fatal });
                    worker.postMessage({ type: "set-metrics-enabled", enabled: true });
                    onMetrics(worker, (metric) => {
                        if (metric.kind === (direction === "send" ? "encrypt" : "decrypt") && metric.epoch === 1 && metric.peerIndex === 0 && metric.bytes > 0) {
                            lane.lastFrameAt = performance.now();
                            lane.failures = 0;
                        } else if (direction === "receive" && metric.kind === "decrypt_fail") {
                            lane.lastFrameAt = -Infinity;
                            lane.failures++;
                        }
                    });
                });
                await Promise.all([loaded, lane.cryptor.setEpoch({ epoch: 1, peerIndexMap: { lane: 0 }, chainKey })]);
            } finally {
                clearTimeout(timer);
                if (abort) signal.removeEventListener("abort", abort);
            }
        }));
        signal.throwIfAborted();
        ready = true;
        return {
            attach(direction, kind, endpoint) {
                const lane = lanes.get(`${direction}:${kind}`);
                if (closed || !lane || ++attachmentCount > 64) throw new Error("Media transform unavailable");
                lane.lastFrameAt = -Infinity;
                lane.failures = 0;
                if (direction === "send") lane.cryptor.attachSender(endpoint);
                else lane.cryptor.attachReceiver(endpoint);
                if (!(endpoint.transform instanceof globalThis.RTCRtpScriptTransform)) throw new Error("Media transform not attached");
            },
            resetEvidence() { for (const lane of lanes.values()) { lane.lastFrameAt = -Infinity; lane.failures = 0; } },
            status() {
                let send = false, receive = false, rejected = false;
                const now = performance.now();
                for (const kind of kinds) {
                    const outgoing = lanes.get(`send:${kind}`);
                    const incoming = lanes.get(`receive:${kind}`);
                    send ||= now - outgoing?.lastFrameAt < freshnessMs;
                    receive ||= now - incoming?.lastFrameAt < freshnessMs;
                    rejected ||= (incoming?.failures ?? 0) >= 4;
                }
                return { active: !closed && send && receive && !rejected, rejected };
            },
            close,
        };
    } catch (error) {
        close();
        throw error;
    } finally {
        for (const key of copies) key.fill(0);
    }
}
