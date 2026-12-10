// NovaBase Studio: auth settings slice. Supabase-style auth configuration
// per auth collection: password auth, OAuth2 providers, MFA, OTP and token
// durations. Reads/writes the collection model via the standard
// /api/collections endpoints (same data the classic collection auth options
// tab edits). All inputs are uncontrolled - values are read from the DOM at
// save time, so reactive store updates never wipe drafts mid-typing.

const TOKEN_KEYS = [
    { key: "authToken", label: "Auth token" },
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
    };

    let container = null; // settings body (re-rendered per collection)
    let statusEl = null;
    let selectEl = null;

    function setStatus(msg, kind) {
        if (statusEl) {
            statusEl.textContent = msg || "";
            statusEl.className = "studio-settings-status " + (kind || "");
        }
    }

    function fieldRow(labelText, input, hint) {
        return t.div(
            { className: "studio-settings-field" },
            t.label({ className: "studio-settings-label" }, labelText),
            input,
            hint ? t.div({ className: "studio-settings-hint" }, hint) : null,
        );
    }

    function toggleField(labelText, name, checked, hint) {
        return t.div(
            { className: "studio-settings-field studio-settings-toggle" },
            t.label(
                { className: "studio-settings-label" },
                t.input({ type: "checkbox", name, checked: !!checked }),
                t.span({}, " " + labelText),
            ),
            hint ? t.div({ className: "studio-settings-hint" }, hint) : null,
        );
    }

    function numberInput(name, value, min) {
        return t.input({
            type: "number",
            name,
            className: "studio-input",
            value: String(value == null ? "" : value),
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

    function providerRow(provider, index, catalog) {
        const info = catalog.find((p) => p.name == provider.name) || {};
        const label = provider.displayName || info.displayName || provider.name;
        const row = t.div(
            { className: "studio-provider-row" },
            t.div(
                { className: "studio-provider-head" },
                t.span({ className: "studio-provider-name" }, label),
                t.span({ className: "studio-provider-key" }, provider.name),
                t.button(
                    {
                        type: "button",
                        className: "btn btn-sm btn-danger studio-provider-remove",
                        onclick: (e) => e.target.closest(".studio-provider-row").remove(),
                    },
                    "Remove",
                ),
            ),
            fieldRow(
                "Client ID",
                t.input({
                    type: "text",
                    name: "provider_" + index + "_clientId",
                    className: "studio-input",
                    value: provider.clientId || "",
                }),
            ),
            fieldRow(
                "Client secret",
                t.input({
                    type: "password",
                    name: "provider_" + index + "_clientSecret",
                    className: "studio-input",
                    value: provider.clientSecret || "",
                    autocomplete: "new-password",
                }),
            ),
        );
        // shablon drops hyphenated data-* props; set it imperatively
        row.setAttribute("data-provider-index", String(index));
        return row;
    }

    function renderSettings() {
        const c = state.current;
        if (!container) return;
        if (!c) {
            container.replaceChildren(t.p({ className: "txt-hint" }, "Loading..."));
            return;
        }

        const providers = (c.oauth2 && c.oauth2.providers) || [];

        // add-provider dropdown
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
                    list.appendChild(row);
                    addSelect.value = "";
                },
            },
            "Add provider",
        );

        container.replaceChildren(
            card(
                "Password auth",
                "Email/password sign-in and identity fields.",
                toggleField("Enable password auth", "passwordAuth_enabled", c.passwordAuth?.enabled),
                fieldRow(
                    "Identity fields (comma separated)",
                    t.input({
                        type: "text",
                        name: "passwordAuth_identityFields",
                        className: "studio-input",
                        value: (c.passwordAuth?.identityFields || []).join(","),
                    }),
                    "Fields users can sign in with, e.g. email,username",
                ),
            ),
            card(
                "OAuth2 providers",
                "Social sign-in providers. Secrets are stored per collection.",
                toggleField("Enable OAuth2 sign-in", "oauth2_enabled", c.oauth2?.enabled),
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
            card(
                "Multi-factor authentication (MFA)",
                "Require a second factor after password auth.",
                toggleField("Enable MFA", "mfa_enabled", c.mfa?.enabled),
                fieldRow("MFA duration (seconds)", numberInput("mfa_duration", c.mfa?.duration, 0)),
            ),
            card(
                "One-time password (OTP)",
                "Passwordless sign-in via emailed code.",
                toggleField("Enable OTP", "otp_enabled", c.otp?.enabled),
                fieldRow("OTP duration (seconds)", numberInput("otp_duration", c.otp?.duration, 0)),
                fieldRow("OTP code length", numberInput("otp_length", c.otp?.length, 1)),
            ),
            card(
                "Token durations",
                "Expiry for each token type, in seconds.",
                ...TOKEN_KEYS.map((tk) =>
                    fieldRow(tk.label + " (seconds)", numberInput("token_" + tk.key, c[tk.key]?.duration, 0))
                ),
            ),
            t.div(
                { className: "studio-settings-actions" },
                t.button(
                    {
                        type: "button",
                        className: "btn btn-primary studio-settings-save",
                        onclick: save,
                    },
                    "Save auth settings",
                ),
            ),
        );
    }

    function readForm() {
        const val = (name) => {
            const el = container.querySelector(`[name="${name}"]`);
            return el ? el.value : "";
        };
        const checked = (name) => {
            const el = container.querySelector(`[name="${name}"]`);
            return el ? el.checked : false;
        };
        const num = (name) => parseInt(val(name), 10) || 0;

        const c = state.current;
        // spread existing configs so unedited fields (token secrets, email
        // templates, oauth2 mappedFields) survive the PATCH
        const patch = {
            passwordAuth: {
                ...(c.passwordAuth || {}),
                enabled: checked("passwordAuth_enabled"),
                identityFields: val("passwordAuth_identityFields")
                    .split(",")
                    .map((s) => s.trim())
                    .filter((s) => s),
            },
            oauth2: {
                ...(c.oauth2 || {}),
                enabled: checked("oauth2_enabled"),
                providers: [],
            },
            mfa: { ...(c.mfa || {}), enabled: checked("mfa_enabled"), duration: num("mfa_duration") },
            otp: {
                ...(c.otp || {}),
                enabled: checked("otp_enabled"),
                duration: num("otp_duration"),
                length: num("otp_length"),
            },
        };
        for (const tk of TOKEN_KEYS) {
            patch[tk.key] = { ...(c[tk.key] || {}), duration: num("token_" + tk.key) };
        }

        // providers: keep existing configs (preserving URLs/extra), update
        // credentials from the rows still present in the DOM
        const rows = container.querySelectorAll(".studio-provider-row");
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
                clientId: val(`provider_${i}_clientId`),
                clientSecret: val(`provider_${i}_clientSecret`),
            });
        });

        return patch;
    }

    async function save() {
        const c = state.current;
        if (!c) return;
        setStatus("Saving...");
        try {
            const patch = readForm();
            await app.pb.collections.update(c.id, patch);
            // refresh the local model so the saved state is the truth
            state.current = await app.pb.collections.getOne(c.id);
            setStatus("Saved.", "ok");
            renderSettings();
        } catch (err) {
            setStatus("Save failed: " + (err?.message || err), "err");
        }
    }

    async function loadCollections() {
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
            await select(state.collections[0]?.id);
            try {
                state.providersCatalog = await app.pb.collections.getAllOAuth2Providers();
            } catch (err) {
                state.providersCatalog = [];
            }
            renderSettings();
        } catch (err) {
            setStatus("Load failed: " + (err?.message || err), "err");
        }
    }

    async function select(id) {
        if (!id) {
            state.current = null;
            renderSettings();
            return;
        }
        try {
            state.current = await app.pb.collections.getOne(id);
            setStatus("");
            renderSettings();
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

    const page = t.div(
        {
            className: "studio-section studio-auth-settings",
            onmount: () => loadCollections(),
        },
        t.div(
            { className: "studio-toolbar" },
            t.h2({ className: "studio-heading" }, "Auth settings"),
            t.span({ className: "txt-hint" }, "Collection:"),
            selectEl,
            statusEl,
        ),
        container,
    );

    return page;
}
