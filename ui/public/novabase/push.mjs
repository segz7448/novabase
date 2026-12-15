// Web Push client. Pass an authenticated NovaBase/PocketBase client.
// Registers the served service worker, subscribes with the server's VAPID
// key, and stores the subscription against the signed-in app user.
export function novaBasePush(client, { serviceWorker = "/nb-push-sw.js" } = {}) {
    const api = (path, options = {}) => client.send("/api/novabase/push" + path, { ...options, requestKey: null });
    const toKey = (b64) => {
        const padding = "=".repeat((4 - (b64.length % 4)) % 4);
        const raw = atob((b64 + padding).replace(/-/g, "+").replace(/_/g, "/"));
        return Uint8Array.from(raw, (c) => c.charCodeAt(0));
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
                void api("/subscriptions", { method: "POST", body: event.data.subscription }).catch(() => {});
            }
        });
    };
    return {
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
            const { publicKey } = await api("/vapid-key");
            await navigator.serviceWorker.register(serviceWorker);
            // register() resolves before the worker is active; subscribing
            // against an inactive worker fails, so wait for readiness
            const reg = await navigator.serviceWorker.ready;
            const sub = await reg.pushManager.subscribe({
                userVisibleOnly: true,
                applicationServerKey: toKey(publicKey),
            });
            const saved = await api("/subscriptions", { method: "POST", body: sub.toJSON() });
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
