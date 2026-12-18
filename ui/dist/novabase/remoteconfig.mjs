// Remote config and A/B experiments client. Reads published config values
// and assigns sticky experiment variants per visitor; pairs naturally with
// the analytics module's visitor id.
export function novaBaseRemoteConfig({ visitorId, client, baseURL = client?.baseURL ?? '' } = {}) {
    const base = baseURL.replace(/\/$/, '') + "/api/novabase/rc";
    const key = "nb-analytics-id"; // shared with the analytics module
    const visitor = () => {
        if (visitorId) return visitorId;
        let id = null;
        try {
            id = localStorage.getItem(key);
            if (!id) {
                id = "v-" + Array.from(crypto.getRandomValues(new Uint8Array(12)), (b) => b.toString(16).padStart(2, "0")).join("");
                localStorage.setItem(key, id);
            }
        } catch (err) {
            id = "v-ephemeral-" + Math.random().toString(16).slice(2);
        }
        return id;
    };
    const get = (path) => fetch(base + path).then((r) => (r.ok ? r.json() : Promise.reject(r)));
    function watch(name, onAvailable, {fallback, onError} = {}) {
        if (!client?.realtime) throw new Error('A NovaBase client is required to watch remote config');
        if (!/^[a-z][a-z0-9_.-]{0,63}$/.test(name)) throw new Error('Invalid config name');
        let active = {version: 0, value: structuredClone(fallback)};
        let staged, timer, period, closeTopic, closeConnect, running = false, dirty = false, closed = false;
        const abort = new AbortController();
        const current = () => structuredClone(active);
        const pending = () => structuredClone(staged);
        function activate(version = staged?.version) {
            if (closed || !staged || staged.version !== version || version <= active.version) return false;
            active = staged;
            staged = undefined;
            return true;
        }
        async function fetchVersion() {
            if (closed || running || globalThis.document?.visibilityState === 'hidden') return;
            dirty = false;
            running = true;
            try {
                const r = await fetch(base + '/config/' + encodeURIComponent(name), {cache: 'no-store', signal: abort.signal});
                if (r.status === 404 || closed) return;
                if (!r.ok) throw new Error(`Remote Config could not update (${r.status})`);
                const data = await r.json();
                if (!closed && Number.isSafeInteger(data.version) && data.version > Math.max(active.version, staged?.version ?? 0)) {
                    staged = {version: data.version, value: data.value};
                    onAvailable(pending());
                }
            } catch (error) { if (!closed) onError?.(error); }
            finally { running = false; if (dirty) refresh(); }
        }
        function refresh() {
            if (closed) return;
            dirty = true;
            if (!running && !timer) timer = setTimeout(() => { timer = undefined; void fetchVersion(); }, 30);
        }
        async function stop() {
            if (closed) return;
            closed = true;
            abort.abort();
            clearTimeout(timer);
            clearInterval(period);
            globalThis.removeEventListener?.('online', refresh);
            globalThis.document?.removeEventListener('visibilitychange', refresh);
            await Promise.allSettled([closeTopic?.(), closeConnect?.()]);
        }
        globalThis.addEventListener?.('online', refresh);
        globalThis.document?.addEventListener('visibilitychange', refresh);
        period = setInterval(refresh, 30000);
        const ready = (async () => {
            // Start listening before the initial read, then catch up again
            // when subscription completes or the connection comes back.
            refresh();
            try {
                closeConnect = await client.realtime.subscribe('PB_CONNECT', refresh);
                if (closed) { await closeConnect(); return; }
                closeTopic = await client.realtime.subscribe('novabase-rc/' + name, refresh);
                if (closed) { await closeTopic(); return; }
                refresh();
            } catch (error) { if (!closed) onError?.(error); }
        })();
        return {current, pending, activate, refresh, stop, ready};
    }
    return {
        watch,
        // published config value, or the fallback when missing
        get: (name, fallback) =>
            get("/config/" + encodeURIComponent(name)).then((r) => r.value).catch(() => fallback),
        // sticky variant for this visitor: { experiment, variant, payload }
        variant: (name) => get("/experiment/" + encodeURIComponent(name) + "/variant?distinctId=" + encodeURIComponent(visitor())),
        // attribute a metric to the visitor's assigned variant
        track: (name, metric) =>
            fetch(base + "/experiment/" + encodeURIComponent(name) + "/event", {
                method: "POST",
                headers: { "Content-Type": "application/json" },
                body: JSON.stringify({ distinctId: visitor(), metric }),
                keepalive: true,
            }).then((r) => r.json()).catch(() => null),
        visitor,
    };
}
