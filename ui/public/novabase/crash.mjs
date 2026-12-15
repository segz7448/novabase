// Crash and error reporting client. Captures window errors and unhandled
// promise rejections and reports them to NovaBase. Optionally pass an
// authenticated NovaBase/PocketBase client so reports carry the user id.
export function novaBaseCrash(client, { app = "", version = "", auto = true, platform = "" } = {}) {
    const base = "/api/novabase/crash/report";
    let lastKey = "";
    let lastAt = 0;

    const report = (input) => {
        const body = typeof input == "string"
            ? { message: input }
            : {
                message: input?.message || String(input?.reason || input || "unknown error"),
                stack: input?.stack || (input?.reason && input.reason.stack) || "",
            };
        body.kind = body.kind || "error";
        body.app = app;
        body.version = version;
        body.platform = platform || (typeof navigator != "undefined" ? navigator.userAgent : "");
        body.url = typeof location != "undefined" ? location.pathname + location.search : "";
        if (input && input.data && typeof input.data == "object") {
            body.data = input.data;
        }
        // collapse a burst of the same error (loops) into one report per 10s
        const key = body.message + "|" + (body.stack || "").split("\n")[1];
        const now = Date.now();
        if (key == lastKey && now - lastAt < 10000) {
            return Promise.resolve(null);
        }
        lastKey = key;
        lastAt = now;
        return fetch(base, {
            method: "POST",
            headers: {
                "Content-Type": "application/json",
                ...(client && client.authStore && client.authStore.token
                    ? { Authorization: client.authStore.token }
                    : {}),
            },
            body: JSON.stringify(body),
            keepalive: true,
        }).then((r) => r.json()).catch(() => null);
    };

    let onError, onRejection;
    if (auto && typeof window != "undefined") {
        onError = (event) => {
            void report({ message: event.message, stack: event.error && event.error.stack || "", kind: "error" });
        };
        onRejection = (event) => {
            const reason = event.reason;
            void report({
                message: reason && reason.message || String(reason),
                stack: reason && reason.stack || "",
                kind: "unhandledrejection",
            });
        };
        window.addEventListener("error", onError);
        window.addEventListener("unhandledrejection", onRejection);
    }

    return {
        report,
        // manual report with custom key/value context
        capture: (err, data) => report(Object.assign(err && err.message ? { message: err.message, stack: err.stack } : { message: String(err) }, data ? { data } : {})),
        stop: () => {
            if (onError) window.removeEventListener("error", onError);
            if (onRejection) window.removeEventListener("unhandledrejection", onRejection);
        },
    };
}
