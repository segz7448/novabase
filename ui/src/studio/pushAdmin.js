// NovaBase Studio: Web push screen. VAPID key management, a publisher form
// with idempotent retries, live subscription list with test sends, and the
// delivery log. Everything reads the real /api/novabase/push endpoints.

export function pushAdmin() {
    const api = (path, opts) =>
        app.pb.send("/api/novabase/push" + path, Object.assign({ requestKey: null }, opts || {}));
    const field = (label, ex) => t.input({ className: "studio-input", ariaLabel: label, placeholder: ex });
    const label = (text, el) => t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, text), el);
    const when = (ms) => (ms ? new Date(ms).toLocaleString() : "");

    // ---- VAPID keys ----
    const keyField = t.input({ className: "studio-input", ariaLabel: "VAPID public key", readOnly: true });
    const keyStatus = t.p({ role: "status" });
    const copyKey = t.button(
        { type: "button", className: "btn transparent" },
        "Copy",
    );
    copyKey.onclick = async () => {
        try {
            await navigator.clipboard.writeText(keyField.value);
            keyStatus.textContent = "Public key copied.";
        } catch (err) {
            keyField.select();
            keyStatus.textContent = "Clipboard blocked; the key is selected.";
        }
    };
    const rotate = t.button({ type: "button", className: "btn transparent" }, "Rotate keys");
    rotate.onclick = async () => {
        if (
            !window.confirm(
                "Rotate the VAPID keys? Existing subscriptions keep receiving pushes, but apps should reload so browsers resubscribe with the new key.",
            )
        ) {
            return;
        }
        rotate.disabled = true;
        try {
            const r = await api("/vapid/rotate", { method: "POST", body: {} });
            keyField.value = r.publicKey;
            keyStatus.textContent = "Keys rotated. Update any app that embeds the old public key.";
        } catch (err) {
            keyStatus.textContent = err?.response?.message || "Could not rotate keys.";
        } finally {
            rotate.disabled = false;
        }
    };
    async function loadKey() {
        try {
            const r = await api("/vapid-key");
            keyField.value = r.publicKey;
        } catch (err) {
            keyStatus.textContent = err?.response?.message || "VAPID keys are not available.";
        }
    }

    // ---- send form ----
    const collection = field("Auth collection", "users");
    const recipient = field("Recipient record ID", "Exact auth record ID");
    const title = field("Notification title", "Your order is ready");
    const body = t.textarea({ className: "studio-input", ariaLabel: "Notification body", rows: 3 });
    const url = field("Click URL", "/orders/19 or https://…");
    const ttl = field("TTL seconds", "86400");
    const urgency = t.select(
        { className: "studio-input", ariaLabel: "Urgency" },
        t.option({ value: "", selected: true }, "normal (default)"),
        t.option({ value: "high" }, "high"),
        t.option({ value: "low" }, "low"),
        t.option({ value: "very-low" }, "very-low"),
    );
    const output = t.p({ role: "status" });
    const send = t.button({ type: "submit", className: "btn btn-primary" }, "Queue push");
    let key = "";
    let previous = "";
    async function publish(e) {
        e.preventDefault();
        const input = {
            collection: collection.value.trim(),
            recipient: recipient.value.trim(),
            title: title.value,
            body: body.value,
            url: url.value.trim(),
            urgency: urgency.value,
        };
        if (ttl.value.trim()) {
            input.ttl = Number(ttl.value.trim());
        }
        if (!input.collection || !input.recipient || !input.title.trim()) {
            output.textContent = "Enter an auth collection, exact recipient ID and title.";
            return;
        }
        if (JSON.stringify(input) !== previous || !key) {
            key = Array.from(crypto.getRandomValues(new Uint8Array(16)), (b) => b.toString(16).padStart(2, "0")).join(
                "",
            );
            previous = JSON.stringify(input);
        }
        send.disabled = true;
        output.textContent = "Queueing...";
        try {
            const r = await api("/send", { method: "POST", body: input, headers: { "Idempotency-Key": key } });
            output.textContent =
                `Job ${r.id}: ${r.pending} pending, ${r.accepted} provider accepted, ${r.unknown} unknown, ${r.gone} gone, ${r.failed} failed, ${r.expired} expired.`;
            title.value = "";
            body.value = "";
            previous = "";
            key = "";
            loadDeliveries();
        } catch (err) {
            output.textContent = err?.response?.message
                || "Could not confirm queueing. Retry without changing the fields to avoid a duplicate.";
        } finally {
            send.disabled = false;
        }
    }

    // ---- subscriptions ----
    const subRows = t.tbody({});
    const subWrap = t.div({});
    async function loadSubs() {
        subWrap.textContent = "";
        subRows.textContent = "";
        try {
            const r = await api("/subscriptions");
            if (!r.items.length) {
                subWrap.append(t.p({ className: "txt-hint" }, "No subscriptions yet."));
                return;
            }
            for (const s of r.items) {
                const test = t.button({ type: "button", className: "btn transparent" }, "Test");
                test.onclick = async () => {
                    test.disabled = true;
                    try {
                        const res = await api("/test", { method: "POST", body: { subscription: s.id } });
                        test.textContent = res.status === "accepted" ? "Provider accepted" : res.status;
                    } catch (err) {
                        test.textContent = err?.response?.message || "Error";
                    } finally {
                        setTimeout(loadDeliveries, 400);
                    }
                };
                const del = t.button({ type: "button", className: "btn transparent" }, "Remove");
                del.onclick = async () => {
                    del.disabled = true;
                    try {
                        await api("/subscriptions/" + encodeURIComponent(s.id), { method: "DELETE" });
                        loadSubs();
                    } catch (err) {
                        del.textContent = err?.response?.message || "Error";
                    }
                };
                const short = s.endpoint.length > 46
                    ? s.endpoint.slice(0, 30) + "…" + s.endpoint.slice(-12)
                    : s.endpoint;
                subRows.append(
                    t.tr(
                        {},
                        t.td({}, s.recipient),
                        t.td({ title: s.endpoint }, short),
                        t.td({}, s.agent ? s.agent.slice(0, 40) : ""),
                        t.td({}, when(s.createdMs)),
                        t.td({}, test, " ", del),
                    ),
                );
            }
            subWrap.append(
                t.div(
                    { className: "nb-table-wrap" },
                    t.table(
                        { className: "nb-table" },
                        t.thead(
                            {},
                            t.tr(
                                {},
                                t.th({}, "User"),
                                t.th({}, "Endpoint"),
                                t.th({}, "Device"),
                                t.th({}, "Since"),
                                t.th({}, ""),
                            ),
                        ),
                        subRows,
                    ),
                ),
            );
        } catch (err) {
            subWrap.append(t.p({ className: "txt-hint" }, err?.response?.message || "Could not load subscriptions."));
        }
    }

    // ---- deliveries ----
    const delWrap = t.div({});
    async function loadDeliveries() {
        delWrap.textContent = "";
        try {
            const r = await api("/deliveries?limit=15");
            if (!r.items.length) {
                delWrap.append(t.p({ className: "txt-hint" }, "No deliveries yet."));
                return;
            }
            delWrap.append(
                t.div(
                    { className: "nb-table-wrap" },
                    t.table(
                        { className: "nb-table" },
                        t.thead(
                            {},
                            t.tr(
                                {},
                                t.th({}, "Title"),
                                t.th({}, "User"),
                                t.th({}, "Transport / state"),
                                t.th({}, "App receipt"),
                                t.th({}, "HTTP"),
                                t.th({}, "Tries"),
                                t.th({}, "When"),
                            ),
                        ),
                        t.tbody(
                            {},
                            ...r.items.map((d) =>
                                t.tr(
                                    {},
                                    t.td({}, d.title),
                                    t.td({}, d.recipient),
                                    t.td({}, d.provider + ": " + d.status + (d.error ? ` (${d.error})` : "")),
                                    t.td({}, d.openedMs ? "Opened" : d.appReceivedMs ? "Received" : "Unknown"),
                                    t.td({}, d.httpStatus ? String(d.httpStatus) : ""),
                                    t.td({}, String(d.attempts)),
                                    t.td({}, when(d.completedMs || d.createdMs)),
                                )
                            ),
                        ),
                    ),
                ),
            );
        } catch (err) {
            delWrap.append(t.p({ className: "txt-hint" }, err?.response?.message || "Could not load deliveries."));
        }
    }

    const metricsWrap = t.div({ ariaLive: "polite" });
    async function loadMetrics() {
        metricsWrap.textContent = "";
        try {
            const { items, dispatchPaused, transports, providerAcceptanceLatency } = await api("/metrics");
            const names = { web: "Web Push", fcm: "FCM", apns: "APNs", unifiedpush: "UnifiedPush" };
            const states = Object.entries(transports).map(([id, enabled]) =>
                `${names[id]}: ${enabled ? "configured" : "off"}`
            );
            metricsWrap.append(
                t.p({ className: "txt-hint" }, (dispatchPaused ? "Dispatch paused. " : "") + states.join(" · ")),
            );
            if (!items.length) {
                metricsWrap.append(
                    t.p({ className: "txt-hint" }, "No push attempts or queued deliveries in the past 24 hours."),
                );
                return;
            }
            metricsWrap.append(
                t.ul(
                    {},
                    ...items.map((item) =>
                        t.li(
                            {},
                            `${item.provider} · ${item.status}: ${item.count} deliveries, ${item.attempts} attempts. `
                                + `App reports: ${item.observedReceived} received, ${item.observedOpened} opened.`,
                        )
                    ),
                ),
            );
        } catch (err) {
            metricsWrap.append(
                t.p({ className: "txt-hint" }, err?.response?.message || "Could not load transport metrics."),
            );
        }
    }
    loadMetrics();
    loadKey();
    loadSubs();
    loadDeliveries();
    const refresh = t.button(
        {
            type: "button",
            className: "btn transparent",
            onclick: () => {
                loadSubs();
                loadDeliveries();
                loadMetrics();
            },
        },
        "Refresh",
    );

    return t.div(
        {},
        t.section(
            { className: "studio-settings-card" },
            t.h3({}, "Web push"),
            t.p(
                { className: "txt-hint" },
                "Notifications are queued for registered installations. Browser and PWA support is built in. Native Android, iOS and UnifiedPush require setup. Provider acceptance does not prove the device displayed the alert.",
            ),
            label("VAPID public key (applicationServerKey)", keyField),
            t.div({ style: "display:flex;gap:.5rem;" }, copyKey, rotate),
            keyStatus,
        ),
        t.section(
            { className: "studio-settings-card" },
            t.h3({}, "Send a notification"),
            t.form(
                { onsubmit: publish },
                label("Auth collection", collection),
                label("Recipient record ID", recipient),
                label("Notification title", title),
                label("Notification body", body),
                label("Click URL", url),
                label("TTL seconds", ttl),
                label("Urgency", urgency),
                send,
                output,
            ),
        ),
        t.section(
            { className: "studio-settings-card" },
            t.h3({}, "Subscriptions"),
            subWrap,
            t.h3({}, "Recent deliveries"),
            delWrap,
            t.h3({}, "Transport status in the past 24 hours"),
            t.p({ className: "txt-hint" }, "App receipts are opt-in. Missing receipts mean unknown, not undelivered."),
            metricsWrap,
            refresh,
        ),
    );
}
