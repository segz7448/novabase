package push

import (
	"net/http"

	"github.com/segz7448/novabase/core"
)

// serviceWorkerJS is the ready-made service worker served at /nb-push-sw.js.
// It shows every incoming push as a notification, focuses or opens the
// target page on click, and asks open app windows to re-register when the
// browser rotates a subscription. No template literals: this file is a Go
// raw string.
const serviceWorkerJS = `// NovaBase web push service worker (/nb-push-sw.js).
self.addEventListener("install", () => self.skipWaiting());
self.addEventListener("activate", (event) => event.waitUntil(self.clients.claim()));

self.addEventListener("push", (event) => {
    if (!event.data) {
        return;
    }
    let notice = {};
    try {
        notice = event.data.json();
    } catch (err) {
        notice = { title: "Notification", body: event.data.text() };
    }
    const title = notice.title || "Notification";
    const options = {
        body: notice.body || "",
        image: notice.image || undefined,
        icon: notice.icon || undefined,
        badge: notice.badge || undefined,
        tag: notice.tag || undefined,
        data: { url: notice.url || "/", extra: notice.data || {}, deliveryId: notice.deliveryId, deviceId: notice.deviceId },
    };
    event.waitUntil(Promise.all([
        self.registration.showNotification(title, options),
        nbPushReceipt(notice, "received"),
    ]));
});

async function nbPushReceipt(notice, event) {
    if (!notice || !notice.deliveryId || !notice.deviceId) return;
    const list = await self.clients.matchAll({ type: "window" });
    for (const client of list) {
        client.postMessage({ type: "nb-push-receipt", deliveryId: notice.deliveryId, deviceId: notice.deviceId, event });
    }
}

self.addEventListener("notificationclick", (event) => {
    event.notification.close();
    let target = new URL("/", self.location.origin);
    try {
        const resolved = new URL(event.notification.data?.url || "/", self.location.origin);
        if (resolved.protocol === "https:" || resolved.origin === self.location.origin) target = resolved;
    } catch (_) {}
    event.waitUntil(
        nbPushReceipt(event.notification.data, "opened").then(() => self.clients.matchAll({ type: "window" })).then((list) => {
            if (target.origin !== self.location.origin) return self.clients.openWindow(target.href);
            for (const client of list) {
                if ("focus" in client) {
                    client.navigate ? client.navigate(target.href) : null;
                    return client.focus();
                }
            }
            if (self.clients.openWindow) {
                return self.clients.openWindow(target.href);
            }
            return undefined;
        }),
    );
});

function nbPushKey(b64) {
    const padding = "=".repeat((4 - (b64.length % 4)) % 4);
    const raw = atob((b64 + padding).replace(/-/g, "+").replace(/_/g, "/"));
    return Uint8Array.from(raw, (c) => c.charCodeAt(0));
}

// The browser rotated the subscription. Re-subscribe with the current VAPID
// key, then hand the new subscription to every open app window so the
// authenticated page can store it; the next app load re-registers anyway.
self.addEventListener("pushsubscriptionchange", (event) => {
    event.waitUntil(
        (async () => {
            try {
                const appId = new URL(self.location.href).searchParams.get("novabaseApp");
                const keyPath = appId ? "/api/novabase/push/apps/" + encodeURIComponent(appId) + "/vapid-key" : "/api/novabase/push/vapid-key";
                const res = await fetch(keyPath);
                const { publicKey } = await res.json();
                const sub = await self.registration.pushManager.subscribe({
                    userVisibleOnly: true,
                    applicationServerKey: nbPushKey(publicKey),
                });
                const windows = await self.clients.matchAll({ type: "window", includeUncontrolled: true });
                for (const client of windows) {
                    client.postMessage({ type: "nb-push-resubscribe", subscription: { ...sub.toJSON(), applicationServerKey: publicKey, ...(appId ? { appId } : {}) } });
                }
            } catch (err) {
                // the next app load re-registers the subscription
            }
        })(),
    );
});
`

func serviceWorkerHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	e.Response.Header().Set("Cache-Control", "no-cache")
	e.Response.Header().Set("Service-Worker-Allowed", "/")
	return e.String(http.StatusOK, serviceWorkerJS)
}
