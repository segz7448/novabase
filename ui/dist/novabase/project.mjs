import { novaBasePush } from "./push.mjs";

// Initializes a public NovaBase Web project. User credentials and provider
// configuration are supplied separately, not inferred from the manifest.
export function initializeNovaBase(config, { fetch: fetcher = globalThis.fetch } = {}) {
    if (!config || config.schema !== "novabase.web.v1" || !/^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/.test(config.appId)
        || typeof config.authCollection !== "string" || !config.authCollection) throw new Error("Invalid NovaBase Web configuration.");
    const url = new URL(config.serverUrl);
    const loopback = ["localhost", "127.0.0.1", "[::1]"].includes(url.hostname);
    if (url.username || url.password || url.search || url.hash || !(url.protocol === "https:" || (loopback && url.protocol === "http:"))) throw new Error("Use your HTTPS NovaBase app URL.");
    const base = url.href.replace(/\/$/, "");
    let token = "";
    const client = {
        async send(path, { method = "GET", body, query = {} } = {}) {
            if (typeof path !== "string" || !path.startsWith("/api/")) throw new Error("Expected a NovaBase API path.");
            const target = new URL(base + path);
            if (target.origin !== url.origin) throw new Error("Invalid NovaBase request path.");
            for (const [k, v] of Object.entries(query)) if (v != null && v !== "") target.searchParams.set(k, String(v));
            const headers = {};
            if (token) headers.Authorization = token;
            if (config.publicClientKey && (path === config.paths?.subscription || path === config.paths?.device)) {
                headers["X-NovaBase-Client-Key"] = config.publicClientKey;
            }
            if (body !== undefined) headers["Content-Type"] = "application/json";
            const response = await fetcher(target, { method, headers, body: body === undefined ? undefined : JSON.stringify(body), redirect: "error" });
            if (response.status === 204) return null;
            const result = await response.json();
            if (!response.ok) throw Object.assign(new Error(result.message || "NovaBase request failed."), { status: response.status, response: result });
            return result;
        },
    };
    return {
        projectId: config.projectId,
        appId: config.appId,
        projectNumber:config.projectNumber,
        services:config.services || {},
        client,
        setAuthToken(value) { token = typeof value === "string" ? value : ""; },
        async signIn(identity, password) {
            const result = await client.send("/api/collections/" + encodeURIComponent(config.authCollection) + "/auth-with-password", { method: "POST", body: { identity, password } });
            token = result.token;
            return result.record;
        },
        async signOut({ unsubscribe = false } = {}) {
            try { if (unsubscribe) await this.messaging().unsubscribe(); } finally { token = ""; }
        },
        messaging({ receipts = false, serviceWorker = "/nb-push-sw.js" } = {}) {
            if (globalThis.location && location.origin !== url.origin) throw new Error("Serve this Web Push app on its NovaBase origin.");
            return novaBasePush(client, { appId: config.appId, receipts, serviceWorker });
        },
    };
}
