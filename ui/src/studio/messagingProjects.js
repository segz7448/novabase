import { pushAdmin } from "./pushAdmin";

const platformName = { web: "Web", pwa: "PWA", android: "Android", ios: "iOS" };
const fileNames = {
    web: "novabase-config.json",
    pwa: "novabase-config.json",
    android: "novabase-services.json",
    ios: "NovaBaseService-Info.plist",
};
const setupSnippet = {
    web: `import config from './novabase-config.json' with { type: 'json' };
import { initializeNovaBase } from '/_/novabase/project.mjs';
const nova = initializeNovaBase(config);
// Once your app user signs in, bind their normal NovaBase token:
nova.setAuthToken(appUserToken);
// Call inside the user's Enable notifications button handler:
const push = nova.messaging();
await push.subscribe();`,
    android: `// In app assets: novabase-services.json. You still need a user and provider token.
val cfg = org.json.JSONObject(context.assets.open("novabase-services.json").bufferedReader().use { it.readText() })
val project = cfg.getJSONObject("project_info")
val client = cfg.getJSONArray("client").getJSONObject(0)
val endpoint = java.net.URL(project.getString("server_url") + client.getJSONObject("services").getString("device"))
val body = org.json.JSONObject()
    .put("appId", client.getJSONObject("client_info").getString("app_id"))
    .put("provider", "fcm")
    .put("token", providerDeviceToken)
    .put("installationSecret", installationSecret)
// In a worker: POST body as application/json to endpoint with Authorization: appUserToken.`,
    ios: `import Foundation
struct NovaBaseBootstrap: Decodable {
    let PROJECT_ID: String, APP_ID: String, SERVER_URL: String, DEVICE_PATH: String
}
let file = Bundle.main.url(forResource: "NovaBaseService-Info", withExtension: "plist")!
let cfg = try PropertyListDecoder().decode(NovaBaseBootstrap.self, from: Data(contentsOf: file))
let endpoint = URL(string: cfg.SERVER_URL + cfg.DEVICE_PATH)!
var request = URLRequest(url: endpoint)
request.httpMethod = "POST"
request.setValue(appUserToken, forHTTPHeaderField: "Authorization")
request.setValue("application/json", forHTTPHeaderField: "Content-Type")
request.httpBody = try JSONSerialization.data(withJSONObject: [
    "appId": cfg.APP_ID, "provider": "apns", "token": deviceTokenHex,
    "installationSecret": installationSecret
])
let (receipt, response) = try await URLSession.shared.data(for: request)
guard (response as? HTTPURLResponse)?.statusCode == 200 else { throw URLError(.badServerResponse) }`,
};

export function messagingProjects() {
    const api = (path, opts = {}) => app.pb.send("/api/novabase/push" + path, { requestKey: null, ...opts });
    const button = (text, fn, primary = false) =>
        t.button({ type: "button", className: primary ? "btn btn-primary" : "btn transparent", onclick: fn }, text);
    const text = (s) => t.p({ className: "txt-hint" }, s);
    const field = (name, value = "", placeholder = "") => {
        const node = t.input({ className: "studio-input", ariaLabel: name, value, placeholder });
        return node;
    };
    const label = (name, node) => t.label({ className: "nb-msg-field" }, t.span({}, name), node);
    const card = (name, ...children) =>
        t.section({ className: "studio-settings-card nb-msg-card" }, t.h3({}, name), ...children);
    const status = () => t.p({ role: "status", className: "nb-msg-status" });
    const error = (err) => err?.response?.message || err?.message || "Request failed; check the NovaBase server.";
    const screen = t.div({ className: "nb-msg" });
    const path = (id) => "/projects/" + encodeURIComponent(id);
    const slug = (id) => encodeURIComponent(id);
    const projectList = async () => {
        const statusLine = status();
        const cards = t.div({ className: "nb-msg-grid" });
        screen.replaceChildren(
            hero(
                "NOVABASE PROJECTS",
                "Your projects",
                "Create one project, then register the web and mobile apps that use it.",
                button("Create project", createProject, true),
            ),
            statusLine,
            cards,
        );
        try {
            const { items } = await api("/projects");
            if (!items.length) {
                cards.append(
                    card(
                        "No projects yet",
                        text(
                            "Start with a project. You can add Web, Android and iOS apps to it without sending anything.",
                        ),
                        button("Start your first project", createProject),
                    ),
                );
            }
            for (const item of items) {
                cards.append(
                    card(
                        item.name,
                        text(`${item.id} · ${item.appCount || 0} registered apps`),
                        button("Open project", () => openProject(item.id)),
                    ),
                );
            }
        } catch (err) {
            statusLine.textContent = error(err);
        }
    };
    function hero(kicker, heading, sub, action) {
        return t.div(
            { className: "nb-msg-header" },
            t.div({}, t.span({ className: "nb-msg-kicker" }, kicker), t.h2({}, heading), t.p({}, sub)),
            action,
        );
    }
    function createProject() {
        const name = field("Project name", "", "Example: Orders");
        const id = field("Project ID", "", "orders");
        const collection = field("Project auth collection", "users");
        const result = status();
        const submit = button("Create NovaBase project", async () => {
            submit.disabled = true;
            try {
                const project = await api("/projects", {
                    method: "POST",
                    body: { id: id.value.trim(), name: name.value.trim(), collection: collection.value.trim() },
                });
                await openProject(project.id);
            } catch (err) {
                result.textContent = error(err);
                submit.disabled = false;
            }
        }, true);
        screen.replaceChildren(
            button("Back to projects", projectList),
            hero("NEW NOVABASE PROJECT", "Create a project", "Give your apps a shared NovaBase home."),
            card(
                "Project details",
                text("Choose the sign-in collection used by this project's client apps."),
                label("Project name", name),
                label("Project ID", id),
                label("Auth collection", collection),
                submit,
                result,
            ),
        );
        name.focus();
    }
    async function openProject(id, initialTab = "overview", selectedApp = "") {
        screen.replaceChildren(text("Loading project…"));
        try {
            const { project, apps } = await api(path(id));
            const area = t.div({ className: "nb-msg-content" });
            const nav = t.div({ className: "nb-msg-tabs", ariaLabel: "Project sections" });
            const sections = {
                overview: overview,
                settings: messagingSettings,
                credentials,
                messaging: () => area.replaceChildren(pushAdmin(project)),
            };
            function view(name) {
                area.replaceChildren();
                for (const tab of nav.children) tab.setAttribute("aria-pressed", String(tab.dataset.view === name));
                sections[name](area, project, apps);
            }
            for (
                const [id, label] of [["overview", "Project overview"], ["settings", "Messaging settings"], [
                    "credentials",
                    "Server credentials",
                ], ["messaging", "Messaging"]]
            ) {
                const tab = button(label, () => view(id));
                tab.dataset.view = id;
                nav.append(tab);
            }
            screen.replaceChildren(
                button("All projects", projectList),
                hero("PROJECT", project.name, `Project ID: ${project.id}`),
                nav,
                area,
            );
            view(initialTab);
            if (selectedApp && initialTab === "overview") {
                const match = apps.find(a => a.id === selectedApp);
                if (match) showApp(area, project, match, () => view("overview"));
            }
        } catch (err) {
            screen.replaceChildren(button("All projects", projectList), text(error(err)));
        }
    }
    function overview(root, project, apps) {
        const choices = t.div({ className: "nb-msg-grid" });
        for (
            const [platform, detail] of [["web", "Web sites and installed web apps"], [
                "android",
                "Android apps and compatible distributors",
            ], ["ios", "Native iPhone and iPad apps"]]
        ) {
            choices.append(
                card(
                    platformName[platform],
                    text(detail),
                    button(
                        "Register " + platformName[platform] + " app",
                        () => registerApp(root, project, apps, platform),
                    ),
                ),
            );
        }
        const connected = apps.length
            ? t.ul(
                {},
                ...apps.map(m =>
                    t.li(
                        { className: "nb-msg-project-app" },
                        t.div({}, t.strong({}, m.name), text(`${platformName[m.platform]} · ${m.identifier || m.id}`)),
                        button("Open app setup", () => showApp(root, project, m, () => overview(root, project, apps))),
                    )
                ),
            )
            : text("No apps registered in this project yet.");
        root.replaceChildren(
            card(
                "Add an app",
                text(
                    "Choose a platform to register an app and get its configuration file. You don't have to compose or send a notification.",
                ),
                choices,
            ),
            card("Registered apps", connected),
        );
    }
    function registerApp(root, project, apps, platform) {
        const name = field("App name", "", "Order updates");
        const id = field("App ID", "", "com.example.orders");
        const result = status();
        const pwa = t.input({ type: "checkbox" });
        const submit = button("Register app", async () => {
            submit.disabled = true;
            try {
                const m = await api(path(project.id) + "/apps", {
                    method: "POST",
                    body: {
                        id: id.value.trim(),
                        name: name.value.trim(),
                        platform: platform === "web" && pwa.checked ? "pwa" : platform,
                    },
                });
                await openProject(project.id, "overview", m.id);
            } catch (err) {
                result.textContent = error(err);
                submit.disabled = false;
            }
        }, true);
        root.replaceChildren(
            button("Back to project overview", () => overview(root, project, apps)),
            card(
                "Register " + platformName[platform] + " app",
                text(
                    platform === "android"
                        ? "Use your Android application package name for the app ID."
                        : platform === "ios"
                        ? "Use the exact iOS bundle ID for the app ID."
                        : "Choose a stable identifier for this web app.",
                ),
                label("App name", name),
                label("App ID", id),
                ...(platform === "web" ? [t.label({ className: "nb-msg-option" }, pwa, "Installable PWA")] : []),
                submit,
                result,
            ),
        );
        name.focus();
    }
    function showApp(root, project, m, back) {
        const current = status();
        const file = fileNames[m.platform];
        const snippet = setupSnippet[m.platform === "pwa" ? "web" : m.platform];
        const native = m.platform === "ios" || m.platform === "android";
        const details = native
            ? (m.platform === "android"
                ? "Add the JSON file to your app assets. If you use the optional FCM adapter, your Android app also needs its own provider registration. For UnifiedPush, register via your distributor and NovaBase subscription path."
                : "Add the plist to your app target and enable Push Notifications. Register with the app user's token after the OS gives you an APNs device token.")
            : "Save the JSON to your project and serve your app on the NovaBase origin. Initialize the client before prompting for notification permission; the service worker retrieves the project's current public key.";
        const configURL = "/api/novabase/push" + path(project.id) + "/apps/" + slug(m.id) + "/config";
        const configText = t.pre({ className: "nb-msg-snippet" }, "Loading config…");
        let publicFile;
        const retrieve = async () => {
            const response = await fetch(configURL, {
                headers: { Authorization: app.pb.authStore.token },
                cache: "no-store",
                redirect: "error",
            });
            if (!response.ok) {
                throw new Error("Could not download the config. Check the NovaBase App URL and your admin login.");
            }
            const raw = await response.text();
            publicFile = m.platform === "ios" ? raw : JSON.stringify(JSON.parse(raw), null, 2) + "\n";
            configText.textContent = publicFile;
            return publicFile;
        };
        async function copy(value, notice) {
            try {
                await navigator.clipboard.writeText(value);
                current.textContent = notice;
            } catch {
                current.textContent = "Clipboard unavailable. Select and copy the text instead.";
            }
        }
        const download = button("Download " + file, async () => {
            try {
                const raw = publicFile || await retrieve();
                const link = URL.createObjectURL(
                    new Blob([raw], { type: m.platform === "ios" ? "application/x-plist" : "application/json" }),
                );
                const anchor = t.a({ href: link, download: file });
                root.append(anchor);
                anchor.click();
                anchor.remove();
                setTimeout(() => URL.revokeObjectURL(link), 1000);
                current.textContent = "Public client config downloaded. No sending credentials are included.";
            } catch (err) {
                current.textContent = error(err);
            }
        }, true);
        const blocks = [
            button("Back to project overview", back),
            card(
                m.name + " · " + platformName[m.platform],
                text("App ID: " + m.id + (m.identifier ? " · Identifier: " + m.identifier : "")),
                t.h4({}, "1. Get your client configuration"),
                text(details),
                t.div(
                    { className: "nb-msg-actions" },
                    download,
                    button("Copy configuration", async () => {
                        try {
                            await copy(publicFile || await retrieve(), "Public configuration copied.");
                        } catch (err) {
                            current.textContent = error(err);
                        }
                    }),
                ),
                t.details({}, t.summary({}, "View public configuration"), configText),
                current,
            ),
            card(
                "2. Initialize NovaBase",
                t.pre({ className: "nb-msg-snippet" }, snippet),
                button("Copy initialization snippet", () => copy(snippet, "Initialization snippet copied.")),
            ),
        ];
        root.replaceChildren(...blocks);
        retrieve().catch(err => {
            configText.textContent = error(err);
        });
        download.focus();
    }
    function messagingSettings(root, project) {
        const notification = status();
        const rawKey = field("Project VAPID public key", project.vapidPublicKey);
        rawKey.readOnly = true;
        const blocks = t.div({ className: "nb-msg-grid" });
        const ps = [[
            "fcm",
            "Android transport",
            "Set NB_PUSH_FCM_SERVICE_ACCOUNT_FILE on the host and scope the native adapter to the project's auth collection.",
        ], [
            "apns",
            "iOS transport",
            "Install the APNs .p8 file on the host. Set NB_PUSH_APNS_KEY_FILE, NB_PUSH_APNS_TEAM, NB_PUSH_APNS_KEY_ID, NB_PUSH_APNS_TOPIC and NB_PUSH_APNS_ENV.",
        ], [
            "unifiedpush",
            "UnifiedPush",
            "Set NB_PUSH_UNIFIED_ORIGINS to approved distributor origins. For Android without the optional FCM adapter, use an app with a compatible distributor.",
        ]];
        const states = new Map();
        const activity = t.div({});
        for (const [name, title, help] of ps) {
            const state = t.span({ className: "nb-msg-badge" }, "Checking…");
            states.set(name, state);
            blocks.append(card(title, state, text(help)));
        }
        const refresh = async () => {
            try {
                const { transports, dispatchPaused, items, providerAcceptanceLatency } = await api("/metrics", {
                    query: { project: project.id },
                });
                activity.replaceChildren(
                    items.length
                        ? t.ul(
                            {},
                            ...items.map(item =>
                                t.li(
                                    {},
                                    `${item.provider} · ${item.status}: ${item.count} deliveries, ${item.attempts} attempts. ${item.observedReceived} received, ${item.observedOpened} opened.`,
                                )
                            ),
                        )
                        : text("No recorded activity in the past 24 hours."),
                );
                for (const p of providerAcceptanceLatency) {
                    activity.append(
                        text(
                            `${p.provider} queue to acceptance: p50 ${p.p50Ms} ms, p95 ${p.p95Ms} ms, p99 ${p.p99Ms} ms.`,
                        ),
                    );
                }
                for (const [name, node] of states) node.textContent = transports[name] ? "Configured on host" : "Off";
                notification.textContent = dispatchPaused
                    ? "Dispatch is paused."
                    : "Native settings belong to the server; provider private keys never enter the client config.";
            } catch (err) {
                notification.textContent = error(err);
            }
        };
        root.append(
            card(
                "Web Push public key",
                text(
                    "This project's public key is used by its browser service worker. Signing keys remain on the server.",
                ),
                label("Project VAPID public key", rawKey),
                t.div(
                    { className: "nb-msg-actions" },
                    button("Copy public key", async () => {
                        try {
                            await navigator.clipboard.writeText(rawKey.value);
                            notification.textContent = "Public key copied.";
                        } catch {
                            notification.textContent = "Select and copy the public key.";
                        }
                    }),
                    button("Rotate project key", async () => {
                        if (
                            !confirm(
                                "Rotate this project's key? Existing subscriptions keep their original signing key.",
                            )
                        ) return;
                        try {
                            rawKey.value =
                                (await api(path(project.id) + "/vapid/rotate", { method: "POST" })).publicKey;
                            notification.textContent = "Project public key rotated.";
                        } catch (err) {
                            notification.textContent = error(err);
                        }
                    }),
                ),
                notification,
            ),
            card(
                "Optional mobile transports",
                text(
                    "Provider configuration is managed on the NovaBase host. Native provider credentials and NovaBase sending credentials are separate.",
                ),
                button("Refresh host status", refresh),
            ),
            blocks,
            card(
                "Project activity · past 24 hours",
                text("App reports are opt-in. Missing observations mean unknown."),
                activity,
            ),
        );
        void refresh();
    }
    function credentials(root, project) {
        const name = field("Credential name", "", "Order backend");
        const result = status(), issued = t.div({}), items = t.div({});
        const endpoint = path(project.id) + "/credentials";
        async function refresh() {
            try {
                const { items: saved } = await api(endpoint);
                items.replaceChildren(
                    saved.length
                        ? t.ul(
                            {},
                            ...saved.map(c =>
                                t.li(
                                    { className: "nb-msg-project-app" },
                                    t.div(
                                        {},
                                        t.strong({}, c.name),
                                        text(
                                            c.revokedMs
                                                ? "Revoked"
                                                : "Active · " + (c.lastUsedMs
                                                    ? "last used " + new Date(c.lastUsedMs).toLocaleString()
                                                    : "never used"),
                                        ),
                                    ),
                                    ...(!c.revokedMs
                                        ? [button("Revoke credential", async () => {
                                            if (
                                                !confirm(
                                                    "Revoke this server key? The backend using it will no longer be able to send.",
                                                )
                                            ) return;
                                            try {
                                                await api(endpoint + "/" + slug(c.id), { method: "DELETE" });
                                                issued.replaceChildren();
                                                await refresh();
                                            } catch (err) {
                                                result.textContent = error(err);
                                            }
                                        })]
                                        : []),
                                )
                            ),
                        )
                        : text("No server sending credentials yet."),
                );
            } catch (err) {
                result.textContent = error(err);
            }
        }
        const issue = button("Create server credential", async () => {
            issue.disabled = true;
            try {
                const { key } = await api(endpoint, { method: "POST", body: { name: name.value.trim() } });
                const sealed = t.input({
                    className: "studio-input",
                    ariaLabel: "New server credential",
                    type: "password",
                    readOnly: true,
                    value: key,
                    autocomplete: "off",
                });
                issued.replaceChildren(
                    card(
                        "Copy your new key now",
                        text(
                            "Shown only here. Store it in your backend secret manager. Never commit it or add it to your Android, iOS or Web app.",
                        ),
                        sealed,
                        t.div(
                            { className: "nb-msg-actions" },
                            button("Copy server credential", async () => {
                                try {
                                    await navigator.clipboard.writeText(key);
                                    result.textContent = "Key copied. Store it privately on your server.";
                                } catch {
                                    result.textContent = "Clipboard blocked. Use Show and copy it before closing.";
                                }
                            }),
                            button("Show / hide", () => {
                                sealed.type = sealed.type === "password" ? "text" : "password";
                            }),
                            button("Done", () => issued.replaceChildren()),
                        ),
                    ),
                );
                await refresh();
            } catch (err) {
                result.textContent = error(err);
            } finally {
                issue.disabled = false;
            }
        }, true);
        root.append(
            card(
                "Server-only sending credentials",
                text(
                    "Use this optional project-scoped key on your backend to queue a notification. Apps never use this key.",
                ),
                label("Credential name", name),
                issue,
                result,
                issued,
                t.pre(
                    { className: "nb-msg-snippet" },
                    `POST /api/novabase/push/projects/${project.id}/send\nX-NovaBase-Messaging-Key: <backend secret>\nIdempotency-Key: <unique request key>\nContent-Type: application/json\n\n{\n  "appId": "YOUR_APP_ID",\n  "recipient": "APP_USER_RECORD_ID",\n  "message": { "title": "Order ready" }\n}`,
                ),
            ),
            card("Issued credentials", items),
        );
        void refresh();
    }
    void projectList();
    return screen;
}
