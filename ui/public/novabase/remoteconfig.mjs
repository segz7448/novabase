// Remote config and A/B experiments client. Reads published config values
// and assigns sticky experiment variants per visitor; pairs naturally with
// the analytics module's visitor id.
export function novaBaseRemoteConfig({ visitorId } = {}) {
    const base = "/api/novabase/rc";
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
    return {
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
