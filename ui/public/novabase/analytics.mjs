// Product analytics client. Anonymous by default: a random visitor id in
// localStorage, no cookies. Pass an authenticated NovaBase/PocketBase client
// to attach the signed-in user to events.
export function novaBaseAnalytics(client, { autoPageview = true } = {}) {
    const base = "/api/novabase/analytics/event";
    const key = "nb-analytics-id";
    const visitor = () => {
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
    const track = (event, props) => fetch(base, {
        method: "POST",
        headers: {
            "Content-Type": "application/json",
            ...(client && client.authStore && client.authStore.token ? { Authorization: client.authStore.token } : {}),
        },
        body: JSON.stringify({
            event,
            distinctId: visitor(),
            url: typeof location != "undefined" ? location.pathname + location.search : "",
            ...(props && typeof props == "object" ? { props } : {}),
        }),
        keepalive: true,
    }).then((r) => r.json()).catch(() => null);

    if (autoPageview && typeof window != "undefined") {
        void track("page.view");
        // SPA navigations
        const push = history.pushState;
        history.pushState = function () {
            const out = push.apply(this, arguments);
            void track("page.view");
            return out;
        };
        window.addEventListener("popstate", () => void track("page.view"));
    }

    return {
        track,
        visitor,
        // funnel helper: track once per named step per visitor
        step: (name, props) => {
            const flag = key + ":step:" + name;
            try {
                if (localStorage.getItem(flag)) return Promise.resolve(null);
                localStorage.setItem(flag, "1");
            } catch (err) { /* still track */ }
            return track(name, props);
        },
    };
}
