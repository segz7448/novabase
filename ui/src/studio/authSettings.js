// NovaBase Studio: auth settings:
// tabbed Sign In / Providers, Sessions, Rate Limits, Multi-Factor,
// URL Configuration, Attack Protection and SMTP pages with toggle rows
// (label + description left, switch right) and titled cards.
// Configuration scope and backend limits:
//  - sign-in, session and MFA options are per auth collection (a collection
//    picker scopes them); rate limits, URL, protection and SMTP are global
//    /api/settings.
//  - no refresh tokens / session enforcement -> Sessions covers token
//    lifetimes only.
//  - rate limiting is rule-based (label/audience/duration/maxRequests).
//  - no captcha or leaked-password protection -> Attack Protection covers
//    trusted proxies, with the gap noted on the page.
//  - no redirect-URL allow-list -> URL Configuration covers Site URL and
//    app name, with the gap noted.
// All inputs are uncontrolled - values are read from the DOM at save time,
// so reactive store updates never wipe drafts mid-typing.

const TABS = [
    { key: "providers", label: "Sign In / Providers" },
    { key: "sessions", label: "Sessions" },
    { key: "rate-limits", label: "Rate Limits" },
    { key: "mfa", label: "Multi-Factor" },
    { key: "url-configuration", label: "URL Configuration" },
    { key: "protection", label: "Attack Protection" },
    { key: "templates", label: "Email templates" },
    { key: "smtp", label: "SMTP" },
];

const OTHER_TOKEN_KEYS = [
    { key: "verificationToken", label: "Verification token" },
    { key: "passwordResetToken", label: "Password reset token" },
    { key: "emailChangeToken", label: "Email change token" },
    { key: "fileToken", label: "File token" },
];

export function authSettings() {
    const state = {
        collections: [],
        current: null, // selected collection model
        providersCatalog: [],
        settings: null, // global app settings
        tab: "providers",
        tpl: "verificationTemplate",
    };

    let container = null; // tab panel
    let tabsEl = null;
    let statusEl = null;
    let selectEl = null;

    function setStatus(msg, kind) {
        if (statusEl) {
            statusEl.textContent = msg || "";
            statusEl.className = "studio-settings-status " + (kind || "");
        }
    }

    // --- shared builders ---------------------------------------------------

    function fieldRow(labelText, input, hint) {
        return t.div(
            { className: "studio-settings-field" },
            t.label({ className: "studio-settings-label" }, labelText),
            input,
            hint ? t.div({ className: "studio-settings-hint" }, hint) : null,
        );
    }

    // Settings row layout: label and
    // description on the left, switch on the right.
    function toggleRow(labelText, name, checked, desc) {
        return t.div(
            { className: "studio-toggle-row" },
            t.div(
                { className: "studio-toggle-text" },
                t.div({ className: "studio-toggle-label" }, labelText),
                desc ? t.div({ className: "studio-toggle-desc" }, desc) : null,
            ),
            t.input({ type: "checkbox", name, className: "studio-switch", checked: !!checked }),
        );
    }

    function textInput(name, value, type) {
        return t.input({
            type: type || "text",
            name,
            className: "studio-input",
            value: value == null ? "" : String(value),
        });
    }

    function numberInput(name, value, min) {
        return t.input({
            type: "number",
            name,
            className: "studio-input",
            value: value == null ? "" : String(value),
            min: min != null ? String(min) : "0",
        });
    }

    function card(titleText, desc, ...children) {
        return t.div(
            { className: "studio-settings-card" },
            t.h3({ className: "studio-settings-title" }, titleText),
            desc ? t.p({ className: "studio-settings-desc" }, desc) : null,
            ...children,
        );
    }

    function saveBtn(label, handler) {
        return t.div(
            { className: "studio-settings-actions" },
            t.button(
                { type: "button", className: "btn btn-primary studio-settings-save", onclick: handler },
                label,
            ),
        );
    }

    function adaptationNote(text) {
        return t.div({ className: "studio-adapt-note" }, text);
    }

    function val(root, name) {
        const el = root.querySelector(`[name="${name}"]`);
        return el ? el.value : "";
    }
    function checked(root, name) {
        const el = root.querySelector(`[name="${name}"]`);
        return el ? el.checked : false;
    }
    function num(root, name) {
        return parseInt(val(root, name), 10) || 0;
    }

    // --- provider rows (collapsible) ----------

    function providerRow(provider, index, catalog) {
        const info = catalog.find((p) => p.name == provider.name) || {};
        const label = provider.displayName || info.displayName || provider.name;
        const body = t.div(
            { className: "studio-provider-body" },
            fieldRow("Client ID", textInput("provider_" + index + "_clientId", provider.clientId)),
            fieldRow(
                "Client secret",
                textInput("provider_" + index + "_clientSecret", provider.clientSecret, "password"),
                "Stored per collection. Leave empty to keep the current secret.",
            ),
            t.div(
                { className: "studio-provider-actions" },
                t.button(
                    {
                        type: "button",
                        className: "btn btn-sm btn-danger studio-provider-remove",
                        onclick: (e) => {
                            e.stopPropagation();
                            e.target.closest(".studio-provider-row").remove();
                        },
                    },
                    "Remove provider",
                ),
            ),
        );
        const head = t.div(
            {
                className: "studio-provider-head",
                onclick: () => row.classList.toggle("expanded"),
            },
            t.span({ className: "studio-provider-chev" }, "\u203A"),
            t.span({ className: "studio-provider-name" }, label),
            t.span({ className: "studio-provider-key" }, provider.name),
        );
        const row = t.div({ className: "studio-provider-row" }, head, body);
        // shablon drops hyphenated data-* props; set them imperatively
        row.setAttribute("data-provider-index", String(index));
        return row;
    }

    // --- tab: Sign In / Providers ------------------------------------------

    function renderProviders() {
        const c = state.current;
        const providers = (c.oauth2 && c.oauth2.providers) || [];

        const addSelect = t.select(
            { className: "studio-input", name: "add_provider_select" },
            t.option({ value: "" }, "Select a provider to add..."),
            ...state.providersCatalog
                .filter((p) => !providers.some((cp) => cp.name == p.name))
                .map((p) => t.option({ value: p.name }, (p.displayName || p.name) + " (" + p.name + ")")),
        );
        const addBtn = t.button(
            {
                type: "button",
                className: "btn btn-sm studio-provider-add",
                onclick: () => {
                    const name = addSelect.value;
                    if (!name) return;
                    const info = state.providersCatalog.find((p) => p.name == name) || {};
                    const list = container.querySelector(".studio-providers-list");
                    const idx = list.querySelectorAll(".studio-provider-row").length;
                    const row = providerRow(
                        {
                            name,
                            displayName: info.displayName || name,
                            clientId: "",
                            clientSecret: "",
                            authURL: info.authURL || "",
                            tokenURL: info.tokenURL || "",
                            userInfoURL: info.userInfoURL || "",
                        },
                        idx,
                        state.providersCatalog,
                    );
                    row.setAttribute("data-new", "1");
                    row.setAttribute("data-provider-name", name);
                    row.classList.add("expanded");
                    list.appendChild(row);
                    addSelect.value = "";
                },
            },
            "Add provider",
        );

        const passkeyStatus = t.p({
            className: "txt-hint",
            ariaLive: "polite",
            onmount: async (element) => {
                try {
                    const cfg = await app.pb.send("/api/novabase/passkeys/settings", {
                        method: "GET",
                        requestKey: null,
                    });
                    element.textContent = cfg.enabled && cfg.collections?.[c.name]
                        ? `Passkey sign-in enabled for ${c.name}. Browser origin: ${cfg.origin}. Existing sign-in methods are unchanged.`
                        : `Passkeys are off for ${c.name}. Set NOVABASE_PASSKEY_ORIGIN and NOVABASE_PASSKEY_COLLECTIONS on the server to opt in.`;
                } catch (e) {
                    element.textContent = e?.response?.message || "Could not read passkey configuration.";
                }
            },
        }, "Checking passkey configuration...");

        container.replaceChildren(
            card(
                "Sign In / Up",
                "Control how users sign up and sign in to your application.",
                toggleRow(
                    "Enable email and password sign-in",
                    "passwordAuth_enabled",
                    c.passwordAuth?.enabled,
                    "Users can sign up and sign in with an email/username and password.",
                ),
                fieldRow(
                    "Identity fields",
                    textInput(
                        "passwordAuth_identityFields",
                        (c.passwordAuth?.identityFields || []).join(","),
                    ),
                    "Fields users can sign in with, comma separated, e.g. email,username",
                ),
                fieldRow(
                    "Minimum password length",
                    numberInput("minPasswordLength", c.minPasswordLength, 8),
                    "Minimum number of characters in user passwords (8-71).",
                ),
                toggleRow(
                    "Require verified email",
                    "requireEmail",
                    c.requireEmail,
                    "Only users with a verified email address can authenticate.",
                ),
                fieldRow(
                    "Only email domains",
                    textInput("onlyEmailDomains", (c.onlyEmailDomains || []).join(",")),
                    "Restrict sign-up to these domains, comma separated. Empty allows any.",
                ),
                fieldRow(
                    "Except email domains",
                    textInput("exceptEmailDomains", (c.exceptEmailDomains || []).join(",")),
                    "Block these domains at sign-up, comma separated.",
                ),
            ),
            card(
                "Passkeys",
                "Discoverable WebAuthn sign-in for app users. Keep the normal password or MFA fallback.",
                passkeyStatus,
            ),
            card(
                "Auth Providers",
                "Authenticate your users through a suite of providers and login methods.",
                toggleRow(
                    "Enable OAuth2 sign-in",
                    "oauth2_enabled",
                    c.oauth2?.enabled,
                    "Allow users to sign in with external OAuth2 providers.",
                ),
                t.div(
                    { className: "studio-providers-list" },
                    ...providers.map((p, i) => {
                        const row = providerRow(p, i, state.providersCatalog);
                        row.setAttribute("data-provider-name", p.name);
                        return row;
                    }),
                ),
                t.div({ className: "studio-provider-addbar" }, addSelect, addBtn),
            ),
            saveBtn("Save sign-in settings", saveCollection),
        );
    }

    // --- tab: Sessions ------------------------------------------------------

    function renderSessions() {
        const c = state.current;
        container.replaceChildren(
            card(
                "User Sessions",
                "Configure settings for access tokens and user sessions.",
                fieldRow(
                    "Access token expiry time (seconds)",
                    numberInput("token_authToken", c.authToken?.duration, 10),
                    "How long access tokens are valid for before they must be re-issued. Recommendation: 3600 seconds.",
                ),
                adaptationNote(
                    "NOVABASE issues stateless auth tokens and has no "
                        + "refresh token rotation, reuse intervals or single-session enforcement, so "
                        + "those rows are intentionally absent.",
                ),
            ),
            card(
                "Other token lifetimes",
                "Expiry for each remaining token type, in seconds.",
                ...OTHER_TOKEN_KEYS.map((tk) =>
                    fieldRow(tk.label + " (seconds)", numberInput("token_" + tk.key, c[tk.key]?.duration, 10))
                ),
            ),
            saveBtn("Save session settings", saveCollection),
        );
    }

    // --- tab: Multi-Factor --------------------------------------------------

    function renderMfa() {
        const c = state.current;
        container.replaceChildren(
            card(
                "Multi-Factor Authentication (MFA)",
                "Requires users to provide additional verification factors to authenticate.",
                toggleRow(
                    "Enable MFA",
                    "mfa_enabled",
                    c.mfa?.enabled,
                    "Require a second factor (e.g. OTP) after primary authentication.",
                ),
                fieldRow(
                    "MFA duration (seconds)",
                    numberInput("mfa_duration", c.mfa?.duration, 0),
                    "How long a completed MFA challenge stays valid.",
                ),
            ),
            card(
                "One-Time Password (OTP)",
                "Passwordless sign-in via an emailed code.",
                toggleRow(
                    "Enable OTP",
                    "otp_enabled",
                    c.otp?.enabled,
                    "Allow users to sign in with a one-time password emailed to them.",
                ),
                fieldRow(
                    "OTP duration (seconds)",
                    numberInput("otp_duration", c.otp?.duration, 0),
                    "How long an issued OTP stays valid.",
                ),
                fieldRow(
                    "OTP code length",
                    numberInput("otp_length", c.otp?.length, 1),
                    "Number of digits in the generated one-time password.",
                ),
            ),
            saveBtn("Save MFA settings", saveCollection),
        );
    }

    // --- tab: Rate Limits (global settings) ---------------------------------

    function rateRuleRow(rule, i) {
        const row = t.div(
            { className: "studio-rl-row" },
            t.input({
                type: "text",
                name: "rl_" + i + "_label",
                className: "studio-input studio-rl-label",
                placeholder: "e.g. /api/ or *:create",
                value: rule.label || "",
            }),
            t.select(
                { className: "studio-input studio-rl-audience", name: "rl_" + i + "_audience" },
                t.option({ value: "", selected: !rule.audience }, "everyone"),
                t.option({ value: "@guest", selected: rule.audience == "@guest" }, "guests"),
                t.option({ value: "@auth", selected: rule.audience == "@auth" }, "authenticated"),
            ),
            t.input({
                type: "number",
                name: "rl_" + i + "_duration",
                className: "studio-input studio-rl-num",
                min: "1",
                placeholder: "secs",
                value: rule.duration != null ? String(rule.duration) : "300",
            }),
            t.input({
                type: "number",
                name: "rl_" + i + "_maxRequests",
                className: "studio-input studio-rl-num",
                min: "1",
                placeholder: "max",
                value: rule.maxRequests != null ? String(rule.maxRequests) : "100",
            }),
            t.button(
                {
                    type: "button",
                    className: "btn btn-sm btn-danger studio-rl-remove",
                    onclick: (e) => e.target.closest(".studio-rl-row").remove(),
                },
                "Remove",
            ),
        );
        return row;
    }

    function renderRateLimits() {
        const s = state.settings;
        const rl = (s && s.rateLimits) || {};
        const rules = rl.rules || [];

        const addRuleBtn = t.button(
            {
                type: "button",
                className: "btn btn-sm studio-rl-add",
                onclick: () => {
                    const list = container.querySelector(".studio-rl-list");
                    const idx = list.querySelectorAll(".studio-rl-row").length;
                    list.appendChild(rateRuleRow({ duration: 300, maxRequests: 100 }, idx));
                },
            },
            "Add rule",
        );

        container.replaceChildren(
            card(
                "Rate Limits",
                "Safeguard against bursts of incoming traffic to prevent abuse and maximize stability.",
                toggleRow(
                    "Enable rate limiting",
                    "rl_enabled",
                    rl.enabled,
                    "Reject requests that exceed the rules below.",
                ),
                adaptationNote(
                    "NOVABASE uses rule-based limits "
                        + "(path or tag, audience, window, max requests) instead of per-category limits.",
                ),
                t.div(
                    { className: "studio-rl-head" },
                    t.span({}, "Label"),
                    t.span({}, "Audience"),
                    t.span({}, "Window (s)"),
                    t.span({}, "Max requests"),
                    t.span({}, ""),
                ),
                t.div(
                    { className: "studio-rl-list" },
                    ...rules.map((r, i) => rateRuleRow(r, i)),
                ),
                t.div({ className: "studio-rl-addbar" }, addRuleBtn),
                fieldRow(
                    "Excluded IPs",
                    t.textarea(
                        { className: "studio-input studio-rl-excluded", name: "rl_excludedIPs", rows: "3" },
                        (rl.excludedIPs || []).join("\n"),
                    ),
                    "One IP or CIDR per line; these clients bypass all rules.",
                ),
            ),
            saveBtn("Save rate limits", saveRateLimits),
        );
    }

    // --- tab: URL Configuration (global settings) ---------------------------

    function renderUrlConfig() {
        const s = state.settings;
        const meta = (s && s.meta) || {};
        container.replaceChildren(
            card(
                "Site URL",
                null,
                fieldRow(
                    "Site URL",
                    textInput("meta_appURL", meta.appURL),
                    "Configure the default URL of your application. This value is used in auth emails and exposed to templates.",
                ),
            ),
            card(
                "Application",
                null,
                fieldRow(
                    "Application name",
                    textInput("meta_appName", meta.appName),
                    "Shown in the dashboard header and in auth emails.",
                ),
                adaptationNote(
                    "NOVABASE does not maintain an allow-list of redirect "
                        + "URLs; OAuth2 redirect URLs are supplied per request by the client SDK.",
                ),
            ),
            saveBtn("Save URL configuration", saveUrlConfig),
        );
    }

    // --- tab: Attack Protection (global settings) ---------------------------

    function renderProtection() {
        const s = state.settings;
        const tp = (s && s.trustedProxy) || {};
        container.replaceChildren(
            card(
                "Attack Protection",
                "Configure security settings to protect your project from attacks.",
                adaptationNote(
                    "NOVABASE has no captcha or leaked-password "
                        + "protection. The supported controls below manage which reverse-proxy headers "
                        + "are trusted when resolving the client IP (used by rate limiting and logs).",
                ),
                fieldRow(
                    "Trusted proxy headers",
                    textInput("tp_headers", (tp.headers || []).join(",")),
                    "Comma separated, e.g. X-Forwarded-For,X-Real-IP. Only these headers are trusted for the client IP.",
                ),
                toggleRow(
                    "Use leftmost IP",
                    "tp_useLeftmostIP",
                    tp.useLeftmostIP,
                    "Use the left-most IP from the trusted headers. Insecure behind proxies that let users prepend values.",
                ),
            ),
            saveBtn("Save protection settings", saveProtection),
        );
    }

    // --- tab: Email templates (per auth collection) --------------------------

    const EMAIL_TEMPLATES = [
        {
            key: "verificationTemplate",
            label: "Confirm sign up",
            desc: "Sent to verify a new user's email.",
            get: (c) => c.verificationTemplate,
            ph: ["{APP_NAME}", "{APP_URL}", "{RECORD:email}", "{TOKEN}"],
        },
        {
            key: "resetPasswordTemplate",
            label: "Reset password",
            desc: "Sent when a user asks to reset their password.",
            get: (c) => c.resetPasswordTemplate,
            ph: ["{APP_NAME}", "{APP_URL}", "{RECORD:email}", "{TOKEN}"],
        },
        {
            key: "confirmEmailChangeTemplate",
            label: "Change email",
            desc: "Sent to confirm a new email address.",
            get: (c) => c.confirmEmailChangeTemplate,
            ph: ["{APP_NAME}", "{APP_URL}", "{RECORD:email}", "{TOKEN}"],
        },
        {
            key: "otp",
            label: "One-time password",
            desc: "Sent with the OTP login code.",
            get: (c) => c.otp?.emailTemplate,
            ph: ["{APP_NAME}", "{APP_URL}", "{RECORD:email}", "{OTP}", "{OTP_ID}"],
        },
        {
            key: "authAlert",
            label: "Login alert",
            desc: "Sent when a login from a new device is detected.",
            get: (c) => c.authAlert?.emailTemplate,
            ph: ["{APP_NAME}", "{APP_URL}", "{RECORD:email}", "{ALERT_INFO}"],
        },
    ];
    const SAMPLE = {
        "{APP_NAME}": "NovaBase",
        "{APP_URL}": "https://example.com",
        "{RECORD:email}": "user@example.com",
        "{TOKEN}": "eyJhbGciOi...sample",
        "{OTP}": "123456",
        "{OTP_ID}": "otp_sample_id",
        "{ALERT_INFO}": "Chrome on Linux, 203.0.113.7",
    };

    function renderPreview(body) {
        let html = body || "";
        for (const k in SAMPLE) html = html.split(k).join(SAMPLE[k]);
        return html;
    }

    function renderTemplates() {
        const c = state.current;
        const def = EMAIL_TEMPLATES.find((x) => x.key == state.tpl) || EMAIL_TEMPLATES[0];
        const cur = def.get(c) || { subject: "", body: "" };

        const list = t.div(
            { className: "studio-tpl-list" },
            ...EMAIL_TEMPLATES.map((x) => {
                const b = t.button(
                    {
                        type: "button",
                        className: "studio-tpl-item" + (x.key == def.key ? " active" : ""),
                        onclick: () => {
                            state.tpl = x.key;
                            renderTab();
                        },
                    },
                    t.div({ className: "studio-tpl-name" }, x.label),
                    t.div({ className: "studio-tpl-desc" }, x.desc),
                );
                b.setAttribute("data-tpl", x.key);
                return b;
            }),
        );

        const bodyEl = t.textarea({
            name: "tpl_body",
            className: "studio-input studio-tpl-body",
            rows: 14,
            spellcheck: false,
        });
        bodyEl.value = cur.body || "";
        const frame = t.iframe({ className: "studio-tpl-preview", title: "Email preview" });
        frame.setAttribute("sandbox", "");
        const updatePreview = () => frame.setAttribute("srcdoc", renderPreview(bodyEl.value));
        bodyEl.addEventListener("input", updatePreview);
        updatePreview();

        const chips = t.div(
            { className: "studio-tpl-chips" },
            ...def.ph.map((ph) =>
                t.button(
                    {
                        type: "button",
                        className: "studio-tpl-chip",
                        title: "Insert placeholder",
                        onclick: () => {
                            const a = bodyEl.selectionStart ?? bodyEl.value.length;
                            const b = bodyEl.selectionEnd ?? a;
                            bodyEl.value = bodyEl.value.slice(0, a) + ph + bodyEl.value.slice(b);
                            bodyEl.focus();
                            bodyEl.selectionStart = bodyEl.selectionEnd = a + ph.length;
                            updatePreview();
                        },
                    },
                    ph,
                )
            ),
        );

        container.replaceChildren(
            t.div(
                { className: "studio-tpl-layout" },
                list,
                t.div(
                    { className: "studio-tpl-editor" },
                    card(
                        def.label,
                        def.desc + " Applies to the selected auth collection.",
                        fieldRow("Subject", textInput("tpl_subject", cur.subject)),
                        fieldRow("Body (HTML)", bodyEl, "Click a placeholder to insert it at the cursor."),
                        chips,
                        t.div({ className: "studio-settings-label studio-tpl-prev-label" }, "Preview (sample values)"),
                        frame,
                    ),
                    saveBtn("Save template", saveTemplate),
                ),
            ),
        );
    }

    async function saveTemplate() {
        const c = state.current;
        if (!c) return;
        const def = EMAIL_TEMPLATES.find((x) => x.key == state.tpl);
        const tplVal = { subject: val(container, "tpl_subject"), body: val(container, "tpl_body") };
        const patch = {};
        if (def.key == "otp") patch.otp = { ...(c.otp || {}), emailTemplate: tplVal };
        else if (def.key == "authAlert") patch.authAlert = { ...(c.authAlert || {}), emailTemplate: tplVal };
        else patch[def.key] = tplVal;
        setStatus("Saving...");
        try {
            await app.pb.collections.update(c.id, patch);
            state.current = await app.pb.collections.getOne(c.id);
            setStatus("Template saved.", "ok");
            renderTab();
        } catch (err) {
            setStatus("Save failed: " + (err?.response?.message || err?.message || err), "err");
        }
    }

    // --- tab: SMTP (global settings) ----------------------------------------

    function renderSmtp() {
        const s = state.settings;
        const smtp = (s && s.smtp) || {};
        const meta = (s && s.meta) || {};
        container.replaceChildren(
            card(
                "SMTP Settings",
                "Emails are sent using your own SMTP server instead of the built-in local one.",
                toggleRow(
                    "Enable custom SMTP",
                    "smtp_enabled",
                    smtp.enabled,
                    "Send all auth and system emails through the SMTP server below.",
                ),
                fieldRow("Host", textInput("smtp_host", smtp.host)),
                fieldRow("Port", numberInput("smtp_port", smtp.port, 1)),
                fieldRow("Username", textInput("smtp_username", smtp.username)),
                fieldRow(
                    "Password",
                    textInput("smtp_password", "", "password"),
                    "Leave empty to keep the current password. It is never returned by the API.",
                ),
                fieldRow(
                    "Auth method",
                    t.select(
                        { className: "studio-input", name: "smtp_authMethod" },
                        t.option({ value: "PLAIN", selected: smtp.authMethod != "LOGIN" }, "PLAIN"),
                        t.option({ value: "LOGIN", selected: smtp.authMethod == "LOGIN" }, "LOGIN"),
                    ),
                ),
                toggleRow(
                    "Enforce TLS",
                    "smtp_tls",
                    smtp.tls,
                    "Require an implicit TLS connection. When off, StartTLS is attempted and the server decides.",
                ),
            ),
            card(
                "Sender identity",
                null,
                fieldRow("Sender name", textInput("meta_senderName", meta.senderName)),
                fieldRow("Sender address", textInput("meta_senderAddress", meta.senderAddress)),
            ),
            saveBtn("Save SMTP settings", saveSmtp),
        );
    }

    // --- save handlers ------------------------------------------------------

    async function saveCollection() {
        const c = state.current;
        if (!c) return;
        setStatus("Saving...");
        try {
            const root = container;
            const patch = {};
            if (state.tab == "providers") {
                patch.passwordAuth = {
                    ...(c.passwordAuth || {}),
                    enabled: checked(root, "passwordAuth_enabled"),
                    identityFields: val(root, "passwordAuth_identityFields")
                        .split(",")
                        .map((s) => s.trim())
                        .filter((s) => s),
                };
                patch.minPasswordLength = num(root, "minPasswordLength");
                patch.requireEmail = checked(root, "requireEmail");
                patch.onlyEmailDomains = val(root, "onlyEmailDomains")
                    .split(",")
                    .map((s) => s.trim())
                    .filter((s) => s);
                patch.exceptEmailDomains = val(root, "exceptEmailDomains")
                    .split(",")
                    .map((s) => s.trim())
                    .filter((s) => s);
                patch.oauth2 = { ...(c.oauth2 || {}), enabled: checked(root, "oauth2_enabled"), providers: [] };
                const rows = root.querySelectorAll(".studio-provider-row");
                const existing = (c.oauth2 && c.oauth2.providers) || [];
                rows.forEach((row) => {
                    const name = row.getAttribute("data-provider-name");
                    const i = row.getAttribute("data-provider-index");
                    const base = row.getAttribute("data-new")
                        ? state.providersCatalog.find((p) => p.name == name) || { name }
                        : existing.find((p) => p.name == name) || { name };
                    patch.oauth2.providers.push({
                        ...base,
                        name,
                        clientId: val(root, "provider_" + i + "_clientId"),
                        clientSecret: val(root, "provider_" + i + "_clientSecret"),
                    });
                });
            } else if (state.tab == "sessions") {
                patch.authToken = { ...(c.authToken || {}), duration: num(root, "token_authToken") };
                for (const tk of OTHER_TOKEN_KEYS) {
                    patch[tk.key] = { ...(c[tk.key] || {}), duration: num(root, "token_" + tk.key) };
                }
            } else if (state.tab == "mfa") {
                patch.mfa = {
                    ...(c.mfa || {}),
                    enabled: checked(root, "mfa_enabled"),
                    duration: num(root, "mfa_duration"),
                };
                patch.otp = {
                    ...(c.otp || {}),
                    enabled: checked(root, "otp_enabled"),
                    duration: num(root, "otp_duration"),
                    length: num(root, "otp_length"),
                };
            }
            await app.pb.collections.update(c.id, patch);
            state.current = await app.pb.collections.getOne(c.id);
            setStatus("Saved.", "ok");
            renderTab();
        } catch (err) {
            const msg = err?.response?.message || err?.message || String(err);
            setStatus("Save failed: " + msg, "err");
        }
    }

    async function saveSettings(payload) {
        setStatus("Saving...");
        try {
            state.settings = await app.pb.settings.update(payload);
            setStatus("Saved.", "ok");
            renderTab();
        } catch (err) {
            const msg = err?.response?.message || err?.message || String(err);
            setStatus("Save failed: " + msg, "err");
        }
    }

    function saveRateLimits() {
        const root = container;
        const rules = [];
        root.querySelectorAll(".studio-rl-row").forEach((row) => {
            const label = row.querySelector(".studio-rl-label").value.trim();
            if (!label) return; // skip unfinished rows instead of failing server validation
            rules.push({
                label,
                audience: row.querySelector(".studio-rl-audience").value,
                duration: parseInt(row.querySelectorAll(".studio-rl-num")[0].value, 10) || 300,
                maxRequests: parseInt(row.querySelectorAll(".studio-rl-num")[1].value, 10) || 100,
            });
        });
        saveSettings({
            rateLimits: {
                enabled: checked(root, "rl_enabled"),
                rules,
                excludedIPs: val(root, "rl_excludedIPs")
                    .split("\n")
                    .map((s) => s.trim())
                    .filter((s) => s),
            },
        });
    }

    function saveUrlConfig() {
        saveSettings({
            meta: {
                appURL: val(container, "meta_appURL").trim(),
                appName: val(container, "meta_appName").trim(),
            },
        });
    }

    function saveProtection() {
        saveSettings({
            trustedProxy: {
                headers: val(container, "tp_headers")
                    .split(",")
                    .map((s) => s.trim())
                    .filter((s) => s),
                useLeftmostIP: checked(container, "tp_useLeftmostIP"),
            },
        });
    }

    function saveSmtp() {
        const smtp = {
            enabled: checked(container, "smtp_enabled"),
            host: val(container, "smtp_host").trim(),
            port: num(container, "smtp_port"),
            username: val(container, "smtp_username").trim(),
            authMethod: val(container, "smtp_authMethod"),
            tls: checked(container, "smtp_tls"),
        };
        // GET /api/settings masks the password to ""; omit it when the input
        // is empty or the PATCH would wipe the stored secret (the classic
        // mail page has this bug).
        const pw = val(container, "smtp_password");
        if (pw) smtp.password = pw;
        saveSettings({
            smtp,
            meta: {
                senderName: val(container, "meta_senderName").trim(),
                senderAddress: val(container, "meta_senderAddress").trim(),
            },
        });
    }

    // --- rendering ----------------------------------------------------------

    function renderTab() {
        if (!container) return;
        if (tabsEl) {
            tabsEl.querySelectorAll(".studio-tab").forEach((el) => {
                el.classList.toggle("active", el.getAttribute("data-tab") == state.tab);
            });
        }
        if (!state.current || !state.settings) {
            container.replaceChildren(t.p({ className: "txt-hint" }, "Loading..."));
            return;
        }
        if (state.tab == "providers") renderProviders();
        else if (state.tab == "sessions") renderSessions();
        else if (state.tab == "rate-limits") renderRateLimits();
        else if (state.tab == "mfa") renderMfa();
        else if (state.tab == "url-configuration") renderUrlConfig();
        else if (state.tab == "protection") renderProtection();
        else if (state.tab == "templates") renderTemplates();
        else if (state.tab == "smtp") renderSmtp();
    }

    async function loadAll() {
        try {
            const list = await app.pb.collections.getList(1, 100, { filter: "type = \"auth\"" });
            // exclude system auth collections (_superusers) - Studio auth
            // settings manages app-user auth, not the admin account
            state.collections = list.items.filter((c) => !c.system);
            state.collections.sort((a, b) =>
                a.name == "users" ? -1 : b.name == "users" ? 1 : a.name.localeCompare(b.name)
            );
            if (selectEl) {
                selectEl.replaceChildren(
                    ...state.collections.map((c) => t.option({ value: c.id }, c.name)),
                );
            }
            state.settings = await app.pb.settings.getAll();
            try {
                state.providersCatalog = await app.pb.collections.getAllOAuth2Providers();
            } catch (err) {
                state.providersCatalog = [];
            }
            await select(state.collections[0]?.id);
        } catch (err) {
            setStatus("Load failed: " + (err?.message || err), "err");
        }
    }

    async function select(id) {
        if (!id) {
            state.current = null;
            renderTab();
            return;
        }
        try {
            state.current = await app.pb.collections.getOne(id);
            setStatus("");
            renderTab();
        } catch (err) {
            setStatus("Load failed: " + (err?.message || err), "err");
        }
    }

    selectEl = t.select({
        className: "studio-input studio-settings-select",
        onchange: (e) => select(e.target.value),
    });

    container = t.div({ className: "studio-settings-body" });
    statusEl = t.div({ className: "studio-settings-status" });
    tabsEl = t.div(
        { className: "studio-tabs" },
        ...TABS.map((tab) =>
            t.button(
                {
                    type: "button",
                    className: "studio-tab" + (tab.key == state.tab ? " active" : ""),
                    onclick: () => {
                        state.tab = tab.key;
                        setStatus("");
                        renderTab();
                    },
                },
                tab.label,
            )
        ),
    );
    tabsEl.querySelectorAll(".studio-tab").forEach((el, i) => {
        el.setAttribute("data-tab", TABS[i].key);
    });

    const page = t.div(
        {
            className: "studio-section studio-auth-settings",
            onmount: () => loadAll(),
        },
        t.div(
            { className: "studio-toolbar" },
            t.h2({ className: "studio-heading" }, "Authentication"),
            t.span({ className: "txt-hint" }, "Collection:"),
            selectEl,
            statusEl,
        ),
        t.p(
            { className: "studio-settings-desc studio-auth-sub" },
            "Sign-in, session and MFA options apply to the selected auth collection; rate limits, URL, protection and SMTP are app-wide.",
        ),
        tabsEl,
        container,
    );

    return page;
}
