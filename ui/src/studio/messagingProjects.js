import { pushAdmin } from "./pushAdmin";

const platformName = { web: "Web", pwa: "PWA", android: "Android", ios: "iOS" };
const fileNames = {
    web: "novabase-config.json",
    pwa: "novabase-config.json",
    android: "novabase-services.json",
    ios: "NovaBaseService-Info.plist",
};
const setupSnippet = {
    web: `// Paste novaBaseConfig from step 1. Import initializeNovaBase using step 2.
const nova = initializeNovaBase(novaBaseConfig);
// Reuse the initialized client for auth, records, file URLs and realtime setup.
// Once your app user signs in, bind their normal NovaBase token:
nova.setAuthToken(appUserToken);
// Optional: call inside the user's Enable notifications button handler:
await nova.messaging().subscribe();`,
    android: `// In app assets: novabase-services.json. You still need a user and provider token.
val cfg = org.json.JSONObject(context.assets.open("novabase-services.json").bufferedReader().use { it.readText() })
val project = cfg.getJSONObject("project_info")
val client = cfg.getJSONArray("client").getJSONObject(0)
val publicKey = client.getJSONArray("api_key").getJSONObject(0).getString("current_key")
val endpoint = java.net.URL(project.getString("server_url") + client.getJSONObject("services").getString("device"))
val body = org.json.JSONObject()
    .put("appId", client.getJSONObject("client_info").getString("app_id"))
    .put("provider", "fcm")
    .put("token", providerDeviceToken)
    .put("installationSecret", installationSecret)
// In a worker, POST the JSON to endpoint. Include headers:
// Authorization: appUserToken
// X-NovaBase-Client-Key: publicKey
// Content-Type: application/json`,
    ios: `import Foundation
struct NovaBaseBootstrap: Decodable {
    let PROJECT_ID: String, NOVABASE_APP_ID: String, SERVER_URL: String, DEVICE_PATH: String
    let PUBLIC_CLIENT_KEY: String
}
let file = Bundle.main.url(forResource: "NovaBaseService-Info", withExtension: "plist")!
let cfg = try PropertyListDecoder().decode(NovaBaseBootstrap.self, from: Data(contentsOf: file))
let endpoint = URL(string: cfg.SERVER_URL + cfg.DEVICE_PATH)!
var request = URLRequest(url: endpoint)
request.httpMethod = "POST"
request.setValue(appUserToken, forHTTPHeaderField: "Authorization")
request.setValue(cfg.PUBLIC_CLIENT_KEY, forHTTPHeaderField: "X-NovaBase-Client-Key")
request.setValue("application/json", forHTTPHeaderField: "Content-Type")
request.httpBody = try JSONSerialization.data(withJSONObject: [
    "appId": cfg.NOVABASE_APP_ID, "provider": "apns", "environment": apnsEnvironment, "token": deviceTokenHex,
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
                general: generalSettings,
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
                const [id, label] of [
                    ["overview", "Project overview"],
                    ["general", "General settings"],
                    ["settings", "Messaging settings"],
                    ["credentials", "Service accounts"],
                    ["messaging", "Messaging"],
                ]
            ) {
                const tab = button(label, () => view(id));
                tab.dataset.view = id;
                nav.append(tab);
            }
            screen.replaceChildren(
                button("All projects", projectList),
                hero("PROJECT", project.name, `Project ID: ${project.id} · Project number: ${project.projectNumber}`),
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
    function generalSettings(root, project, apps) {
        const list = apps.length
            ? t.ul(
                {},
                ...apps.map(m =>
                    t.li(
                        { className: "nb-msg-project-app" },
                        t.div(
                            {},
                            t.strong({}, m.name),
                            text(
                                `${platformName[m.platform]} · ${m.identifier || m.id}${
                                    m.storeId ? " · App Store ID " + m.storeId : ""
                                }`,
                            ),
                        ),
                        button(
                            m.platform === "web" || m.platform === "pwa"
                                ? "View and copy Web config"
                                : "Re-download configuration",
                            () => showApp(root, project, m, () => generalSettings(root, project, apps)),
                        ),
                    )
                ),
            )
            : text("No apps registered. Use Project overview to add one.");
        root.replaceChildren(
            card(
                "Project information",
                label("Project ID", readonly("Project ID", project.id)),
                label("Project number", readonly("Project number", project.projectNumber)),
                label("Public client key", readonly("Public client key", project.publicClientKey)),
            ),
            card(
                "Your registered apps",
                text("Open an app to retrieve its public configuration and SDK setup again."),
                list,
            ),
        );
    }
    function readonly(name, value) {
        const el = field(name, value);
        el.readOnly = true;
        return el;
    }
    function registerApp(root, project, apps, platform) {
        const name = field("App nickname", "", "Order updates");
        const idLabel = platform === "android" ? "Android package name" : "Apple bundle ID";
        const id = field(idLabel, "", "com.example.orders");
        const store = field("App Store ID", "", "Optional, e.g. 1234567890");
        const result = status();
        const pwa = t.input({ type: "checkbox" });
        const submit = button("Register app", async () => {
            submit.disabled = true;
            try {
                const m = await api(path(project.id) + "/apps", {
                    method: "POST",
                    body: {
                        name: name.value.trim(),
                        ...(platform !== "web" ? { id: id.value.trim() } : {}),
                        ...(platform === "ios" ? { storeId: store.value.trim() } : {}),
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
                    platform === "web"
                        ? "Give the Web app a nickname. NovaBase creates its public app ID."
                        : "Use the exact identifier from your native app project.",
                ),
                ...(platform !== "web" ? [label(idLabel, id)] : []),
                label(platform === "web" ? "App nickname" : "App nickname (optional)", name),
                ...(platform === "ios" ? [label("App Store ID (optional)", store)] : []),
                ...(platform === "web" ? [t.label({ className: "nb-msg-option" }, pwa, "Installable PWA")] : []),
                submit,
                result,
            ),
        );
        (platform === "web" ? name : id).focus();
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
            : "Copy this config object into your app. It initializes NovaBase auth, storage, realtime and optional messaging. Web Push uses a same-origin service worker and the project’s current public key.";
        const configURL = "/api/novabase/push" + path(project.id) + "/apps/" + slug(m.id) + "/config";
        const configText = t.pre({ className: "nb-msg-snippet" }, "Loading config…");
        const sdkHost = t.pre({ className: "nb-msg-snippet" }, "Loading SDK instructions…");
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
            configText.textContent = native ? publicFile : "const novaBaseConfig = " + publicFile.trim() + ";";
            if (!native) {
                const origin = JSON.parse(publicFile).serverUrl;
                sdkHost.textContent =
                    `npm install ${origin}/_/novabase/novabase-client.tgz\nimport { initializeNovaBase } from '@novabase/client';\n\n// Or import from your NovaBase CDN/module URL:\nimport { initializeNovaBase } from '${origin}/_/novabase/project.mjs';`;
            }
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
                    ...(native ? [download] : []),
                    button(native ? "Copy configuration" : "Copy Web config object", async () => {
                        try {
                            const raw = publicFile || await retrieve();
                            await copy(
                                native ? raw : "const novaBaseConfig = " + raw.trim() + ";",
                                "Public configuration copied.",
                            );
                        } catch (err) {
                            current.textContent = error(err);
                        }
                    }),
                ),
                t.details({}, t.summary({}, "View public configuration"), configText),
                current,
            ),
            card(
                "2. Add the SDK",
                native
                    ? text(
                        "Add the file to the native app bundle. The snippet below uses the platform's SDK and standard HTTPS networking; no third-party client is bundled by NovaBase.",
                    )
                    : t.div(
                        {},
                        text(
                            "Choose the self-hosted npm package or the browser module. Both come from your NovaBase server; no public package registry is needed.",
                        ),
                        sdkHost,
                    ),
            ),
            card(
                "3. Initialize NovaBase",
                t.pre({ className: "nb-msg-snippet" }, snippet),
                button("Copy initialization snippet", () => copy(snippet, "Initialization snippet copied.")),
            ),
        ];
        root.replaceChildren(...blocks);
        retrieve().catch(err => {
            configText.textContent = error(err);
        });
        if (native) download.focus();
    }
    function messagingSettings(root, project, apps) {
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
            "Configure a development or production slot for each registered iOS app below. Existing environment-configured host accounts remain supported.",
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
                for (const [name, node] of states) node.textContent = transports[name] ? "Configured" : "Off";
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
                label("Sender ID (project number)", readonly("Sender ID (project number)", project.projectNumber)),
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
                    button("Generate new Web Push key pair", async () => {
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
            apnsSetup(project, apps, refresh),
            card(
                "Project activity · past 24 hours",
                text("App reports are opt-in. Missing observations mean unknown."),
                activity,
            ),
        );
        void refresh();
    }
    function apnsSetup(project, apps, refreshTransportStatus) {
        const ios = apps.filter(app => app.platform === "ios");
        const pane = t.div({ className: "nb-msg" });
        if (!ios.length) {
            return card(
                "Apple APNs configuration",
                text("Register an iOS app to configure its Apple Push Authentication Key or Certificate."),
            );
        }
        const picker = t.select(
            { className: "studio-input", ariaLabel: "iOS app for APNs" },
            ...ios.map(app => t.option({ value: app.id }, `${app.name} · ${app.identifier}`)),
        );
        const result = status();
        const controls = t.div({ className: "nb-msg-grid" });
        const address = (id) => path(project.id) + "/apps/" + slug(id) + "/apns";
        async function show() {
            const id = picker.value;
            controls.replaceChildren();
            try {
                const { items, storageReady } = await api(address(id));
                if (id !== picker.value) return;
                for (const env of ["sandbox", "production"]) {
                    const entries = [];
                    for (const kind of ["key", "certificate"]) {
                        const saved = items.find(i => i.environment === env && i.kind === kind);
                        const credentialLabel = kind === "key" ? "APNs Authentication Key" : "APNs Certificate";
                        const file = t.input({
                            type: "file",
                            ariaLabel: credentialLabel + " file",
                            accept: kind === "key" ? ".p8,.pem" : ".p12,.pfx,.pem",
                        });
                        const team = field("Team ID"), keyID = field("Key ID");
                        const password = t.input({
                            type: "password",
                            ariaLabel: "Certificate password",
                            autocomplete: "off",
                            className: "studio-input",
                        });
                        const save = button("Save " + credentialLabel, async () => {
                            const selected = file.files[0];
                            if (!selected || selected.size > 65536) {
                                result.textContent = "Choose the appropriate credential file (64 KB maximum).";
                                return;
                            }
                            if (
                                saved
                                && !confirm(
                                    "Replace this server-only APNs credential? New sends will use the replacement.",
                                )
                            ) return;
                            save.disabled = true;
                            try {
                                const buffer = new Uint8Array(await selected.arrayBuffer());
                                let raw = "";
                                for (const byte of buffer) raw += String.fromCharCode(byte);
                                await api(address(id) + "/" + env + "/" + kind, {
                                    method: "PUT",
                                    body: {
                                        data: btoa(raw),
                                        teamId: team.value.trim(),
                                        keyId: keyID.value.trim(),
                                        password: password.value,
                                    },
                                });
                                file.value = "";
                                password.value = "";
                                result.textContent =
                                    "Credential saved on the server. Private content is never returned.";
                                await show();
                                await refreshTransportStatus();
                            } catch (err) {
                                result.textContent = error(err);
                            } finally {
                                save.disabled = !storageReady;
                            }
                        }, true);
                        save.disabled = !storageReady;
                        entries.push(
                            t.div(
                                { className: "nb-msg-slot" },
                                t.h4({}, credentialLabel),
                                text(
                                    saved
                                        ? ("Installed" + (saved.keyId ? " · Key ID " + saved.keyId : ""))
                                        : "Not configured",
                                ),
                                label("Credential file", file),
                                ...(kind === "key"
                                    ? [label("Key ID", keyID), label("Team ID", team)]
                                    : [label("Certificate password (if needed)", password)]),
                                t.div(
                                    { className: "nb-msg-actions" },
                                    save,
                                    ...(saved
                                        ? [button("Remove credential", async () => {
                                            if (
                                                !confirm("Remove this APNs credential from the selected environment?")
                                            ) return;
                                            try {
                                                await api(address(id) + "/" + env + "/" + kind, { method: "DELETE" });
                                                result.textContent = "Credential removed.";
                                                await show();
                                                await refreshTransportStatus();
                                            } catch (err) {
                                                result.textContent = error(err);
                                            }
                                        })]
                                        : []),
                                ),
                            ),
                        );
                    }
                    controls.append(card(env === "sandbox" ? "Development (sandbox)" : "Production", ...entries));
                }
                if (!storageReady) {
                    result.textContent =
                        "Set the 32-byte push storage encryption key on the host to enable these uploads.";
                }
            } catch (err) {
                result.textContent = error(err);
            }
        }
        picker.onchange = () => {
            result.textContent = "";
            void show();
        };
        pane.append(label("iOS app", picker), result, controls);
        void show();
        return card(
            "Apple APNs configuration",
            text(
                "Manage separate credentials per iOS app and environment. A signing key takes priority over a certificate when both are installed. Private material is encrypted on your NovaBase host.",
            ),
            pane,
        );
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
        const warning = t.dialog({ className: "nb-msg-dialog", ariaLabel: "Generate a server-only private key" });
        const issue = button("Generate new private key", () => {
            if (!name.value.trim()) {
                result.textContent = "Enter a credential name first.";
                return;
            }
            warning.showModal();
        }, true);
        const generate = button("Confirm and generate", async () => {
            warning.close();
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
                            button("Download private key file", () => {
                                const file = { type: "novabase_messaging_service_account", projectId: project.id, key };
                                const link = URL.createObjectURL(
                                    new Blob([JSON.stringify(file, null, 2) + "\n"], { type: "application/json" }),
                                );
                                const anchor = t.a({ href: link, download: "novabase-service-account.json" });
                                issued.append(anchor);
                                anchor.click();
                                anchor.remove();
                                setTimeout(() => URL.revokeObjectURL(link), 1000);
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
        warning.append(
            t.h3({}, "Generate a server-only private key"),
            text(
                "This key is confidential and cannot be recovered once you close this screen. Store it in your backend secret manager. Do not embed it in client apps or commit it to source control.",
            ),
            t.div({ className: "nb-msg-actions" }, button("Cancel", () => warning.close()), generate),
        );
        root.append(
            card(
                "NovaBase service accounts",
                text(
                    "Use this optional project-scoped key on your backend to queue a notification. Apps never use this key.",
                ),
                label("Credential name", name),
                issue,
                warning,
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
