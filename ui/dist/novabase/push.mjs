// Web Push client. Pass an authenticated NovaBase client.
// Registers the served service worker, subscribes with the server's VAPID
// key, and stores the subscription against the signed-in app user.
export function novaBasePush(client, { serviceWorker = "/nb-push-sw.js", receipts = false, appId = "" } = {}) {
    const api = (path, options = {}) => client.send("/api/novabase/push" + path, { ...options, requestKey: null });
    const toKey = (b64) => {
        const padding = "=".repeat((4 - (b64.length % 4)) % 4);
        const raw = atob((b64 + padding).replace(/-/g, "+").replace(/_/g, "/"));
        return Uint8Array.from(raw, (c) => c.charCodeAt(0));
    };
    const sameKey = (current, expected) => {
        if (!current || current.byteLength !== expected.byteLength) return false;
        return new Uint8Array(current).every((byte, index) => byte === expected[index]);
    };
    let listening = false;
    const listen = () => {
        if (listening || !("serviceWorker" in navigator)) {
            return;
        }
        listening = true;
        // the service worker asks an open window to store a rotated subscription
        navigator.serviceWorker.addEventListener("message", (event) => {
            if (event.data?.type === "nb-push-resubscribe" && event.data.subscription) {
                void api("/subscriptions", { method: "POST", body: { ...event.data.subscription, appId } }).catch(() => {});
            }
            if (receipts && event.data?.type === "nb-push-receipt") {
                const { deliveryId, deviceId, event: kind } = event.data;
                void api("/receipts", { method: "POST", body: { deliveryId, deviceId, event: kind } }).catch(() => {});
            }
        });
    };
    return {
        listen, // call after auth if opted-in receipts are wanted without resubscribing
        supported: () =>
            typeof window !== "undefined" && "serviceWorker" in navigator && "PushManager" in window
            && "Notification" in window,
        permission: () => ("Notification" in window ? Notification.permission : "unsupported"),
        // The browser's current subscription, or null.
        current: async () => {
            if (!("serviceWorker" in navigator)) {
                return null;
            }
            const reg = await navigator.serviceWorker.getRegistration(serviceWorker);
            return reg ? reg.pushManager.getSubscription() : null;
        },
        // Ask permission, register the service worker and store the
        // subscription. Safe to call on every app load: the server upserts
        // by endpoint, which also repairs a rotated subscription.
        subscribe: async () => {
            listen();
            let paths = serviceWorker;
            let key;
            if (appId) {
                try {
                    key = await api("/apps/" + encodeURIComponent(appId) + "/vapid-key");
                    const workerURL = new URL(serviceWorker, location.origin);
                    if (workerURL.origin !== location.origin) throw new Error("NovaBase requires a same-origin service worker.");
                    workerURL.searchParams.set("novabaseApp", appId);
                    paths = workerURL.href;
                } catch (err) { if (err.status !== 404) throw err; } // legacy app registrations use the host key
            }
            const { publicKey } = key || await api("/vapid-key");
            await navigator.serviceWorker.register(paths);
            // register() resolves before the worker is active; subscribing
            // against an inactive worker fails, so wait for readiness
            const reg = await navigator.serviceWorker.ready;
            const applicationServerKey = toKey(publicKey);
            let sub = await reg.pushManager.getSubscription();
            if (sub && !sameKey(sub.options?.applicationServerKey, applicationServerKey)) {
                const oldEndpoint = sub.endpoint;
                if (!(await sub.unsubscribe())) throw new Error("Could not retire the old browser subscription.");
                try {
                    await api("/subscriptions", { method: "DELETE", query: { endpoint: oldEndpoint } });
                } catch (err) {
                    if (err?.status !== 404 && err?.response?.status !== 404) throw err;
                }
                sub = null;
            }
            sub ||= await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey });
            const saved = await api("/subscriptions", {
                method: "POST",
                body: { ...sub.toJSON(), applicationServerKey: publicKey, appId },
            });
            return { id: saved.id, subscription: sub };
        },
        // Remove the subscription on the server, then in the browser.
        unsubscribe: async () => {
            const reg = await navigator.serviceWorker.getRegistration(serviceWorker);
            const sub = reg && (await reg.pushManager.getSubscription());
            if (!sub) {
                return false;
            }
            try {
                await api("/subscriptions", { method: "DELETE", query: { endpoint: sub.endpoint } });
            } catch (err) {
                // still drop the browser subscription below
            }
            return sub.unsubscribe();
        },
    };
}
