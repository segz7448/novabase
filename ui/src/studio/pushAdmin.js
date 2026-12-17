import "./messaging.css";

const names = {
    web: "Web",
    pwa: "Web / PWA",
    android: "Android",
    ios: "iOS",
    fcm: "FCM HTTP v1",
    apns: "APNs",
    unifiedpush: "UnifiedPush",
};
const stamp = (ms) => ms ? new Date(ms).toLocaleString() : "";
const errText = (err, fallback) => err?.response?.message || err?.message || fallback;
const seed = () =>
    Array.from(crypto.getRandomValues(new Uint8Array(16)), n => n.toString(16).padStart(2, "0")).join("");

export function pushAdmin() {
    const api = (path, opts = {}) => app.pb.send("/api/novabase/push" + path, { requestKey: null, ...opts });
    const btn = (text, fn, kind = "btn transparent") =>
        t.button({ className: kind, type: "button", onclick: fn }, text);
    const input = (name, placeholder = "", type = "text") =>
        t.input({ className: "studio-input", ariaLabel: name, placeholder, type });
    const select = (name, values) =>
        t.select(
            { className: "studio-input", ariaLabel: name },
            ...values.map(([value, label]) => t.option({ value }, label)),
        );
    const label = (name, node, note = "") =>
        t.label({ className: "nb-msg-field" }, t.span({}, name), node, note && t.small({}, note));
    const hint = (text) => t.p({ className: "txt-hint" }, text);
    const block = (name, ...children) =>
        t.section({ className: "studio-settings-card nb-msg-card" }, t.h3({}, name), ...children);
    const status = () => t.p({ role: "status", className: "nb-msg-status" });
    const content = t.div({ className: "nb-msg-content" });
    const nav = t.div({ className: "nb-msg-tabs", ariaLabel: "Messaging sections" });

    function view(id) {
        content.replaceChildren();
        for (const el of nav.children) el.setAttribute("aria-pressed", String(el.dataset.view === id));
        const render = { campaigns, composer, installations, connect, transports }[id];
        render(content);
    }
    for (
        const [id, label] of [["campaigns", "Campaigns"], ["composer", "Compose"], ["installations", "Installations"], [
            "connect",
            "Connect an app",
        ], ["transports", "Transport setup"]]
    ) {
        const button = btn(label, () => view(id));
        button.dataset.view = id;
        nav.append(button);
    }
    const header = t.div(
        { className: "nb-msg-header" },
        t.div(
            {},
            t.span({ className: "nb-msg-kicker" }, "PUSH NOTIFICATIONS"),
            t.h2({}, "Messaging campaigns"),
            t.p({}, "Send to browsers, Android and iOS. Track what each transport accepted and what apps reported."),
        ),
        btn("New campaign", () => view("composer"), "btn btn-primary"),
    );
    view("campaigns");
    return t.div({ className: "nb-msg" }, header, nav, content);

    function campaigns(root) {
        const rows = t.div({}), details = t.div({});
        const notice = status();
        async function load() {
            notice.textContent = "Loading campaigns…";
            try {
                const { items } = await api("/campaigns");
                notice.textContent = "";
                if (!items.length) {
                    rows.replaceChildren(
                        t.div(
                            { className: "nb-msg-empty" },
                            t.h4({}, "No campaigns yet"),
                            hint("Create a campaign for a browser, an Android app, or an iOS app."),
                            btn("Compose a campaign", () => view("composer")),
                        ),
                    );
                    return;
                }
                rows.replaceChildren(
                    table(
                        ["Campaign", "Status", "Scheduled for", "Installations", ""],
                        items.map(c => [
                            c.name,
                            badge(c.status),
                            stamp(c.scheduleMs),
                            String(c.devices),
                            btn("View results", () => show(c.id)),
                        ]),
                    ),
                );
            } catch (err) {
                notice.textContent = errText(err, "Could not load campaigns.");
            }
        }
        async function show(id) {
            details.replaceChildren(hint("Loading delivery results…"));
            try {
                const { campaign: c, deliveries } = await api("/campaigns/" + encodeURIComponent(id));
                const count = (state) => deliveries.filter(d => d.status === state).length;
                const observed = (key) => deliveries.filter(d => d[key]).length;
                const stat = (name, value) =>
                    t.div({ className: "nb-msg-stat" }, t.small({}, name), t.strong({}, String(value)));
                const res = t.div(
                    { className: "nb-msg-stats" },
                    stat("Active", count("pending") + count("sending") + count("retry")),
                    stat("Provider accepted", count("accepted")),
                    stat("Unknown outcome", count("unknown")),
                    stat("Failed / gone / expired", count("failed") + count("gone") + count("expired")),
                    stat("App received", observed("appReceivedMs")),
                    stat("App opened", observed("openedMs")),
                );
                const controls = t.div({ className: "nb-msg-actions" }, btn("Refresh results", () => show(id)));
                if (c.status === "scheduled") {
                    controls.append(btn("Cancel scheduled send", async () => {
                        if (!confirm("Cancel this scheduled campaign?")) return;
                        try {
                            await api("/campaigns/" + id + "/cancel", { method: "POST" });
                            await load();
                            await show(id);
                        } catch (err) {
                            notice.textContent = errText(err, "Campaign could not be canceled.");
                        }
                    }));
                }
                details.replaceChildren(
                    block(
                        c.name,
                        hint(
                            c.error
                                || `Campaign ${c.status}. ${c.devices} ${
                                    c.devices === 1 ? "installation" : "installations"
                                } in the audience.`,
                        ),
                        res,
                        hint(
                            "App receipts are opt-in. No receipt does not mean undelivered. Provider acceptance is not a display confirmation.",
                        ),
                        deliveries.length
                            ? table(
                                ["Installation", "Transport", "Delivery state", "Attempts", "App receipt"],
                                deliveries.map(
                                    d => [
                                        d.subscription,
                                        names[d.provider] || d.provider,
                                        badge(d.status),
                                        String(d.attempts),
                                        d.openedMs
                                            ? "Opened " + stamp(d.openedMs)
                                            : d.appReceivedMs
                                            ? "Received " + stamp(d.appReceivedMs)
                                            : "Unknown",
                                    ],
                                ),
                            )
                            : hint("No delivery attempts recorded."),
                        controls,
                    ),
                );
            } catch (err) {
                details.replaceChildren(hint(errText(err, "Results unavailable.")));
            }
        }
        root.append(
            block(
                "Campaign history",
                hint("See upcoming campaigns and provider or app results from earlier sends."),
                btn("Refresh", load),
                notice,
                rows,
            ),
            details,
        );
        void load();
    }

    function composer(root) {
        const title = input("Notification title", "Your order is ready");
        const body = t.textarea({
            className: "studio-input",
            rows: 3,
            ariaLabel: "Notification body",
            placeholder: "Pick it up at the front desk.",
        });
        const image = input("Image URL", "https://…", "url");
        const click = input("Click URL", "/orders/42 or https://…");
        const name = input("Campaign name", "Order ready reminder");
        const data = t.textarea({
            className: "studio-input",
            rows: 3,
            ariaLabel: "Custom data JSON",
            placeholder: "{\"orderId\":\"42\"}",
        });
        const collection = input("Auth collection", "users");
        collection.value = "users";
        const target = select("Target type", [["user", "One user"], ["device", "One installation"], [
            "topic",
            "Opt-in topic",
        ], ["segment", "Auth record segment"]]);
        const value = input("Target value", "Exact user record ID");
        target.onchange = () => {
            value.value = "";
            value.placeholder = {
                user: "Exact user record ID",
                device: "Exact installation ID",
                topic: "Opt-in topic name",
                segment: "Record filter, e.g. verified = true",
            }[target.value];
        };
        const project = select("Messaging app", [["", "All messaging apps"]]);
        void api("/apps").then(({ items }) =>
            items.forEach(m => project.append(t.option({ value: m.id }, `${m.name} · ${names[m.platform]}`)))
        ).catch(() => {});
        const platforms = ["web", "android", "ios"].map((p, i) => {
            const node = t.input({ type: "checkbox", value: p, checked: i === 0 });
            return { node, label: t.label({ className: "nb-msg-option" }, node, names[p]) };
        });
        const schedule = select("Send timing", [["now", "Send now"], ["later", "Schedule for later"]]);
        const date = input("Local scheduled time", "", "datetime-local");
        date.disabled = true;
        schedule.onchange = () => {
            date.disabled = schedule.value !== "later";
        };
        const ttl = input("TTL seconds", "86400", "number");
        ttl.min = "0";
        ttl.max = "2419200";
        const priority = select("Priority", [["normal", "Normal"], ["high", "High"], ["low", "Low"], [
            "very-low",
            "Very low",
        ]]);
        const collapse = input("Collapse key", "Optional, e.g. order-status");
        const icon = input("Web icon", "/icons/notification.png");
        const webBadge = input("Web badge icon", "/icons/badge.png");
        const androidChannel = input("Android channel ID", "orders");
        const androidAction = input("Android click action", "OPEN_ORDER");
        const iosSound = input("iOS sound", "default");
        const iosCategory = input("iOS category", "ORDER_READY");
        const output = status();
        const review = t.div({ className: "nb-msg-review" });
        const previewTitle = t.strong({}, "Notification title");
        const previewBody = t.p({}, "Write a message to preview it here.");
        const previewCard = block(
            "Message preview",
            hint("Illustration only. Phones and browsers render notifications differently."),
            t.div(
                { className: "nb-msg-preview" },
                t.small({}, "NOVABASE APP"),
                previewTitle,
                previewBody,
            ),
            review,
            output,
        );
        function livePreview() {
            previewTitle.textContent = title.value.trim() || "Notification title";
            previewBody.textContent = body.value.trim() || "Write a message to preview it here.";
        }
        function read() {
            let parsed;
            try {
                parsed = JSON.parse(data.value || "{}");
            } catch {
                throw Error("Custom data must be valid JSON.");
            }
            if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
                throw Error("Custom data must be a JSON object.");
            }
            const time = schedule.value === "later" ? new Date(date.value).getTime() : 0;
            if (schedule.value === "later" && (!Number.isFinite(time) || time <= Date.now())) {
                throw Error("Choose a future local time.");
            }
            const selected = platforms.filter(p => p.node.checked).map(p => p.node.value);
            if (
                !selected.length || !name.value.trim() || !title.value.trim() || !collection.value.trim()
                || !value.value.trim()
            ) throw Error("Enter a campaign name, title, collection, target and platform.");
            return {
                name: name.value.trim(),
                target: target.value,
                value: value.value.trim(),
                collection: collection.value.trim(),
                appId: project.value,
                platforms: selected,
                scheduleMs: time,
                message: {
                    title: title.value.trim(),
                    body: body.value,
                    url: click.value.trim(),
                    image: image.value.trim(),
                    data: parsed,
                    ...(ttl.value.trim() ? { ttl: Number(ttl.value) } : {}),
                    urgency: priority.value,
                    topic: collapse.value.trim(),
                    icon: icon.value.trim(),
                    badge: webBadge.value.trim(),
                    androidChannel: androidChannel.value.trim(),
                    androidAction: androidAction.value.trim(),
                    iosSound: iosSound.value.trim(),
                    iosCategory: iosCategory.value.trim(),
                },
            };
        }
        let key = "", snapshotKey = "";
        const preview = btn("Review campaign", async () => {
            review.replaceChildren();
            output.textContent = "";
            try {
                const payload = read();
                const snapshot = JSON.stringify(payload);
                if (snapshot !== snapshotKey) {
                    key = seed();
                    snapshotKey = snapshot;
                }
                if (payload.message.image) {
                    const url = new URL(payload.message.image);
                    if (url.protocol !== "https:" || url.username || url.password) {
                        throw Error("Use a public HTTPS image URL.");
                    }
                }
                const audience = await api("/campaigns/preview", { method: "POST", body: payload });
                const summary = t.p(
                    {},
                    `${audience.devices} ${
                        audience.devices === 1 ? "installation" : "installations"
                    } for ${audience.users} ${audience.users === 1 ? "user" : "users"}. ${
                        payload.scheduleMs
                            ? "Scheduled for " + stamp(payload.scheduleMs)
                            : "Queue as soon as you confirm"
                    }.`,
                );
                const breakdown = Object.entries(audience.platforms).map(([p, n]) => `${names[p]}: ${n}`).join(" · ");
                review.append(
                    t.h4({}, "Review before queueing"),
                    summary,
                    hint(breakdown || "No eligible installations."),
                );
                if (payload.message.image) {
                    review.append(hint("Image URL verified for format. Images are not loaded in admin preview."));
                }
                if (!audience.devices) return;
                const commit = btn(payload.scheduleMs ? "Confirm schedule" : "Confirm and queue", async () => {
                    commit.disabled = true;
                    try {
                        if (JSON.stringify(read()) !== snapshot) {
                            throw Error("The form changed. Review the campaign again.");
                        }
                        const saved = await api("/campaigns", {
                            method: "POST",
                            body: { ...payload, audienceKey: audience.audienceKey },
                            headers: { "Idempotency-Key": key },
                        });
                        output.textContent = `Campaign saved: ${saved.id}. Check Campaigns for live results.`;
                        review.replaceChildren();
                    } catch (err) {
                        output.textContent = errText(
                            err,
                            "Could not confirm queueing. Try the same confirmation again.",
                        );
                        commit.disabled = false;
                    }
                }, "btn btn-primary");
                review.append(commit);
            } catch (err) {
                output.textContent = errText(err, "Could not preview the campaign.");
            }
        }, "btn btn-primary");
        const advanced = t.details(
            { className: "nb-msg-advanced" },
            t.summary({}, "Per-platform options and custom data"),
            label("Custom data JSON", data),
            label("Collapse key", collapse),
            label("Web icon", icon),
            label("Web badge icon", webBadge),
            label("Android channel ID", androidChannel),
            label("Android click action", androidAction),
            label("iOS sound", iosSound),
            label(
                "iOS notification category",
                iosCategory,
                "For images on iOS, your app also needs a Notification Service Extension.",
            ),
        );
        const fields = t.div(
            { className: "nb-msg-compose" },
            t.div(
                {},
                block(
                    "1. Message",
                    label("Campaign name", name),
                    label("Notification title", title),
                    label("Notification body", body),
                    label("Image URL", image),
                    label("Click URL", click),
                ),
                block(
                    "2. Audience",
                    label("Auth collection", collection),
                    label("Messaging app", project),
                    label("Target type", target),
                    label("Target value", value),
                    t.fieldset(
                        { className: "nb-msg-platforms" },
                        t.legend({}, "Platforms"),
                        ...platforms.map(p => p.label),
                    ),
                    hint(
                        "Topics only reach installations that joined. A segment uses an auth collection record filter.",
                    ),
                ),
                block(
                    "3. Timing and delivery",
                    label("Send timing", schedule),
                    label("Local scheduled time", date, Intl.DateTimeFormat().resolvedOptions().timeZone),
                    label("TTL seconds", ttl, "Blank: one day. 0: immediate-only, with no retry."),
                    label("Priority", priority),
                    advanced,
                    preview,
                ),
            ),
            previewCard,
        );
        fields.addEventListener("input", () => {
            livePreview();
            review.replaceChildren();
        });
        root.append(fields);
    }

    function installations(root) {
        const box = t.div({});
        const filter = select("Transport filter", [
            ["", "All transports"],
            ...["web", "fcm", "apns", "unifiedpush"].map(p => [p, names[p]]),
        ]);
        const owner = input("Recipient record ID", "Filter by exact user ID");
        const notice = status();
        async function load(cursor = "") {
            notice.textContent = "Loading installations…";
            try {
                const { items, nextCursor } = await api("/installations", {
                    query: { provider: filter.value, recipient: owner.value.trim(), cursor },
                });
                notice.textContent = "";
                const rows = items.map(
                    d => [
                        d.id,
                        d.appId || "Not linked",
                        names[d.provider] || d.provider,
                        d.recipient,
                        stamp(d.createdMs),
                        btn("Remove", async () => {
                            if (!confirm("Remove this installation? It will stop receiving queued pushes.")) return;
                            try {
                                await api("/installations/" + d.id, { method: "DELETE" });
                                await load();
                            } catch (err) {
                                notice.textContent = errText(err, "Could not remove that installation.");
                            }
                        }),
                    ],
                );
                box.replaceChildren(
                    rows.length
                        ? table(["Installation ID", "Messaging app", "Transport", "User", "Registered", ""], rows)
                        : hint("No matching installations."),
                );
                if (nextCursor) box.append(btn("Next page", () => load(nextCursor)));
                if (cursor) box.append(btn("First page", () => load()));
            } catch (err) {
                notice.textContent = errText(err, "Could not load installations.");
            }
        }
        root.append(
            block(
                "Device and installation registry",
                hint("Tokens, callback URLs and private keys are not shown."),
                t.div(
                    { className: "nb-msg-actions" },
                    filter,
                    owner,
                    btn("Filter", () => load()),
                ),
                notice,
                box,
            ),
        );
        void load();
    }

    function connect(root) {
        const id = input("App identifier", "com.example.app");
        const name = input("App name", "Order updates");
        const collection = input("Auth collection", "users");
        collection.value = "users";
        const platform = select("Client platform", [["web", "Web"], ["pwa", "PWA"], ["android", "Android"], [
            "ios",
            "iOS",
        ]]);
        const notice = status(), output = t.div({}), saved = t.div({});
        const fileName = (m) => `novabase-messaging-${m.platform}.json`;
        function snippet(m) {
            const web = ["web", "pwa"].includes(m.platform);
            if (web) {
                return `import cfg from './${
                    fileName(m)
                }' with { type: 'json' };\n// pb is your signed-in NovaBase client for cfg.serverUrl.\nconst { novaBasePush } = await import(cfg.serverUrl + '/_/novabase/push.mjs');\nconst push = novaBasePush(pb, { appId: cfg.appId });\n// Call after the user taps Enable notifications:\nawait push.subscribe();`;
            }
            if (m.platform === "android") {
                return `// Kotlin: use a worker thread. cfg is the asset from ${fileName(m)}.
// userToken, deviceToken and installationSecret come from your app.
val cfg = org.json.JSONObject(configAssetText)
val url = java.net.URL(cfg.getString("serverUrl") + cfg.getJSONObject("paths").getString("device"))
val request = url.openConnection() as java.net.HttpURLConnection
try {
    request.requestMethod = "POST"
    request.doOutput = true
    request.setRequestProperty("Authorization", userToken)
    request.setRequestProperty("Content-Type", "application/json")
    val registration = org.json.JSONObject()
        .put("appId", cfg.getString("appId"))
        .put("provider", "fcm")
        .put("token", deviceToken)
        .put("installationSecret", installationSecret)
    request.outputStream.use { it.write(registration.toString().toByteArray(Charsets.UTF_8)) }
    check(request.responseCode == 200) { "NovaBase registration failed" }
    val installation = org.json.JSONObject(request.inputStream.bufferedReader().use { it.readText() })
    // Save installation.getString("id") to remove it or join a topic later.
} finally { request.disconnect() }`;
            }
            return `// Swift: read ${fileName(m)} into configData. Run in an async context.
import Foundation
let cfg = try JSONSerialization.jsonObject(with: configData) as! [String: Any]
let paths = cfg["paths"] as! [String: String]
let endpoint = URL(string: (cfg["serverUrl"] as! String) + paths["device"]!)!
var request = URLRequest(url: endpoint)
request.httpMethod = "POST"
request.setValue(userToken, forHTTPHeaderField: "Authorization")
request.setValue("application/json", forHTTPHeaderField: "Content-Type")
request.httpBody = try JSONSerialization.data(withJSONObject: [
    "appId": cfg["appId"] as! String, "provider": "apns",
    "token": deviceTokenHex, "installationSecret": installationSecret
])
let (data, response) = try await URLSession.shared.data(for: request)
guard (response as? HTTPURLResponse)?.statusCode == 200 else {
    throw URLError(.badServerResponse)
}
let installation = try JSONSerialization.jsonObject(with: data) as! [String: Any]
// Keep installation["id"] for opt-out, receipts, or topics.`;
        }
        async function show(m) {
            const text = snippet(m);
            const steps = m.platform === "android"
                ? [
                    "Add the downloaded NovaBase file to your app assets.",
                    "For native Android FCM, configure your Android app's own provider project and get a device token. For Google-free Android, use a UnifiedPush connector and the subscription route with your distributor endpoint, encryption keys and VAPID public key.",
                    "On sign-in, register with NovaBase; refresh after a provider token changes. Store the installation secret privately on the device.",
                ]
                : m.platform === "ios"
                ? [
                    "Add the file to your app bundle.",
                    "Enable the Push Notifications entitlement and request permission. Convert the APNs device token bytes to hex.",
                    "On sign-in, register with NovaBase; refresh after an APNs token change. Store the installation secret privately on the device.",
                ]
                : [
                    "Copy the public file into your web project and serve it on the app origin.",
                    "Authenticate the app user against NovaBase. For iOS PWA notifications, the supported PWA must be installed on the Home Screen.",
                    "Show an Enable notifications button and call subscribe in that user gesture.",
                ];
            const download = btn("Download NovaBase config", async () => {
                try {
                    const manifest = await api("/client-config", { query: { platform: m.platform, appId: m.id } });
                    const url = URL.createObjectURL(
                        new Blob([JSON.stringify(manifest, null, 2) + "\n"], { type: "application/json" }),
                    );
                    const anchor = t.a({ href: url, download: fileName(m) });
                    output.append(anchor);
                    anchor.click();
                    anchor.remove();
                    setTimeout(() => URL.revokeObjectURL(url), 1000);
                    notice.textContent = "Public config downloaded. It contains no provider secrets.";
                } catch (err) {
                    notice.textContent = errText(err, "Could not download the app configuration.");
                }
            }, "btn btn-primary");
            output.replaceChildren(
                block(
                    `${m.name} · ${names[m.platform]}`,
                    hint(`App ID: ${m.id}. The config file contains public connection data only.`),
                    t.ol(
                        {},
                        ...steps.map(s => t.li({}, s)),
                    ),
                    t.pre({ className: "nb-msg-snippet" }, text),
                    t.div(
                        { className: "nb-msg-actions" },
                        download,
                        btn("Copy setup snippet", async () => {
                            try {
                                await navigator.clipboard.writeText(text);
                                notice.textContent = "Setup snippet copied.";
                            } catch {
                                notice.textContent = "Clipboard unavailable. Select and copy the setup text.";
                            }
                        }),
                    ),
                ),
            );
        }
        async function load() {
            try {
                const { items } = await api("/apps");
                saved.replaceChildren(
                    items.length
                        ? table(
                            ["App", "ID", "Platform", ""],
                            items.map(m => [
                                m.name,
                                m.id,
                                names[m.platform],
                                btn("Open setup", () => show(m)),
                            ]),
                        )
                        : hint("No messaging apps connected yet."),
                );
            } catch (err) {
                notice.textContent = errText(err, "Could not load apps.");
            }
        }
        const create = btn("Create messaging app", async () => {
            create.disabled = true;
            try {
                const m = await api("/apps", {
                    method: "POST",
                    body: {
                        id: id.value.trim(),
                        name: name.value.trim(),
                        platform: platform.value,
                        collection: collection.value.trim(),
                    },
                });
                await show(m);
                await load();
            } catch (err) {
                notice.textContent = errText(err, "Could not create the messaging app.");
            } finally {
                create.disabled = false;
            }
        }, "btn btn-primary");
        root.append(
            block(
                "Connect an app",
                hint(
                    "Create a public client manifest for each app and platform. Server credentials stay on your NovaBase host.",
                ),
                label("App name", name),
                label("App identifier", id),
                label("Client platform", platform),
                label("Auth collection", collection),
                create,
                notice,
            ),
            output,
            block("Connected apps", saved),
        );
        void load();
    }

    function transports(root) {
        const summary = status();
        const key = input("Public VAPID key");
        key.readOnly = true;
        const notes = [
            [
                "fcm",
                "Android push",
                "Optional Android server adapter. Set NB_PUSH_FCM_SERVICE_ACCOUNT_FILE to your host's credential file. Configure NB_PUSH_NATIVE_COLLECTION and NB_PUSH_STORAGE_KEY. The client still uses its own signed-in NovaBase account and provider token.",
            ],
            [
                "apns",
                "iOS push",
                "Optional native iOS adapter. Set NB_PUSH_APNS_KEY_FILE, NB_PUSH_APNS_TEAM, NB_PUSH_APNS_KEY_ID, NB_PUSH_APNS_TOPIC and NB_PUSH_APNS_ENV (sandbox or production). Also configure the native collection and storage encryption key.",
            ],
            [
                "unifiedpush",
                "Google-free Android",
                "Optional distributor route. Set NB_PUSH_UNIFIED_ORIGINS to reviewed HTTPS distributor origins. The app obtains an endpoint and encryption keys from a compatible distributor.",
            ],
        ];
        const states = new Map();
        const health = t.div({});
        async function load() {
            try {
                const { transports, dispatchPaused, items, providerAcceptanceLatency } = await api("/metrics");
                health.replaceChildren(
                    items.length
                        ? table(
                            ["Transport", "State", "Deliveries", "Attempts", "App received", "App opened"],
                            items.map(
                                item => [
                                    names[item.provider] || item.provider,
                                    item.status,
                                    String(item.count),
                                    String(item.attempts),
                                    String(item.observedReceived),
                                    String(item.observedOpened),
                                ],
                            ),
                        )
                        : hint("No recent push attempts or queued deliveries."),
                );
                for (const p of providerAcceptanceLatency) {
                    health.append(
                        hint(
                            `${
                                names[p.provider] || p.provider
                            } queue to acceptance: p50 ${p.p50Ms} ms, p95 ${p.p95Ms} ms, p99 ${p.p99Ms} ms.`,
                        ),
                    );
                }
                for (const [id, node] of states) node.textContent = transports[id] ? "Configured" : "Off";
                summary.textContent = dispatchPaused
                    ? "Push dispatch is paused."
                    : "Provider configuration is read from the NovaBase host.";
                key.value = (await api("/vapid-key")).publicKey;
            } catch (err) {
                summary.textContent = errText(err, "Transport settings unavailable.");
            }
        }
        const browser = block(
            "Web and PWA",
            hint("Built-in Web Push uses VAPID. This key can be included in a client's public NovaBase config."),
            label("VAPID public key", key),
            btn("Rotate VAPID key", async () => {
                if (
                    !confirm(
                        "Rotate the public VAPID key for new registrations? Already-bound registrations keep their original key.",
                    )
                ) return;
                try {
                    key.value = (await api("/vapid/rotate", { method: "POST", body: {} })).publicKey;
                    summary.textContent = "VAPID public key rotated.";
                } catch (err) {
                    summary.textContent = errText(err, "Could not rotate the key.");
                }
            }),
        );
        const grid = t.div({ className: "nb-msg-grid" }, browser);
        for (const [id, heading, copy] of notes) {
            const mark = t.span({ className: "nb-msg-badge" }, "Checking…");
            states.set(id, mark);
            grid.append(block(heading, mark, hint(copy)));
        }
        root.append(
            block(
                "Transport configuration",
                hint(
                    "NovaBase owns campaign delivery. Optional native transports are off until their own host credentials are configured. Never paste provider credentials into Studio or a client config file.",
                ),
                summary,
                btn("Refresh status", load),
            ),
            grid,
            block(
                "Transport activity · past 24 hours",
                hint("Phone callbacks are opt-in. Missing observations mean unknown."),
                health,
            ),
        );
        void load();
    }

    function badge(text) {
        return t.span({ className: "nb-msg-badge" }, text);
    }
    function table(headers, rows) {
        return t.div(
            { className: "nb-table-wrap" },
            t.table(
                { className: "nb-table" },
                t.thead({}, t.tr({}, ...headers.map(name => t.th({}, name)))),
                t.tbody({}, ...rows.map(row => t.tr({}, ...row.map(cell => t.td({}, cell))))),
            ),
        );
    }
}
