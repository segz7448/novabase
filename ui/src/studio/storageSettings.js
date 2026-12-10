// NovaBase Studio: storage slice. Supabase-style storage configuration:
// local filesystem vs S3-compatible object storage (works with any
// S3-compatible endpoint, incl. Cloudflare R2) for uploaded files and for
// backups. Reads/writes /api/settings (same model as the classic
// Settings > Files storage page) and tests connections via the backend's
// own /api/settings/test/s3 probe. Inputs are uncontrolled - values are
// read from the DOM at save time.

export function storageSettings() {
    const state = {
        settings: null,
    };

    let container = null;
    let statusEl = null;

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

    function textInput(name, value, opts) {
        return t.input({
            type: (opts && opts.type) || "text",
            name,
            className: "studio-input",
            value: value == null ? "" : String(value),
            placeholder: (opts && opts.placeholder) || "",
            autocomplete: "off",
        });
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

    function card(titleText, desc, ...children) {
        return t.div(
            { className: "studio-settings-card" },
            t.h3({ className: "studio-settings-title" }, titleText),
            desc ? t.p({ className: "studio-settings-desc" }, desc) : null,
            ...children,
        );
    }

    function s3Fields(prefix, cfg) {
        cfg = cfg || {};
        return [
            toggleField(
                "Use S3-compatible storage",
                prefix + "_enabled",
                cfg.enabled,
                "Unchecked: uploaded files stay on the local filesystem.",
            ),
            fieldRow("Bucket", textInput(prefix + "_bucket", cfg.bucket)),
            fieldRow(
                "Region",
                textInput(prefix + "_region", cfg.region, { placeholder: "auto" }),
                "Cloudflare R2 uses \"auto\".",
            ),
            fieldRow(
                "Endpoint",
                textInput(prefix + "_endpoint", cfg.endpoint, {
                    placeholder: "https://<accountid>.r2.cloudflarestorage.com",
                }),
                "Any S3-compatible endpoint works. For Cloudflare R2 use https://<accountid>.r2.cloudflarestorage.com",
            ),
            fieldRow("Access key", textInput(prefix + "_accessKey", cfg.accessKey)),
            fieldRow(
                "Secret key",
                textInput(prefix + "_secret", "", { type: "password" }),
                "The saved secret is never shown. Leave empty to keep it; type to replace.",
            ),
            toggleField(
                "Force path style",
                prefix + "_forcePathStyle",
                cfg.forcePathStyle,
                "Recommended for R2 and most S3-compatible providers (bucket in the URL path).",
            ),
        ];
    }

    async function testFilesystem(filesystem, btn) {
        setStatus("Testing " + filesystem + " connection...");
        btn.classList.add("loading");
        try {
            await app.pb.settings.testS3(filesystem);
            setStatus(filesystem + " connection OK (upload, list and delete probe passed).", "ok");
        } catch (err) {
            const msg = err?.response?.message || err?.message || String(err);
            setStatus(filesystem + " test failed: " + msg, "err");
        }
        btn.classList.remove("loading");
    }

    function renderSettings() {
        if (!container) return;
        const s = state.settings;
        if (!s) {
            container.replaceChildren(t.p({ className: "txt-hint" }, "Loading..."));
            return;
        }

        const testStorageBtn = t.button(
            {
                type: "button",
                className: "btn btn-sm studio-provider-add studio-storage-test",
                onclick: (e) => testFilesystem("storage", e.target),
            },
            "Test connection",
        );
        const testBackupsBtn = t.button(
            {
                type: "button",
                className: "btn btn-sm studio-provider-add studio-storage-test-backups",
                onclick: (e) => testFilesystem("backups", e.target),
            },
            "Test connection",
        );

        container.replaceChildren(
            card(
                "Files storage",
                "Where uploaded collection files are stored.",
                ...s3Fields("storage", s.s3),
                t.div({ className: "studio-provider-addbar" }, testStorageBtn),
            ),
            card(
                "Backups storage",
                "Where backup archives are uploaded.",
                ...s3Fields("backups", s.backups?.s3),
                t.div({ className: "studio-provider-addbar" }, testBackupsBtn),
            ),
            t.div(
                { className: "studio-settings-actions" },
                t.button(
                    {
                        type: "button",
                        className: "btn btn-primary studio-settings-save",
                        onclick: save,
                    },
                    "Save storage settings",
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
        const s3 = (prefix, base) => {
            const cfg = {
                ...(base || {}),
                enabled: checked(prefix + "_enabled"),
                bucket: val(prefix + "_bucket"),
                region: val(prefix + "_region"),
                endpoint: val(prefix + "_endpoint"),
                accessKey: val(prefix + "_accessKey"),
                forcePathStyle: checked(prefix + "_forcePathStyle"),
            };
            // the API never returns the secret; an empty input means
            // "keep the saved secret", so omit it from the patch instead
            // of wiping it with an empty string
            const secret = val(prefix + "_secret");
            if (secret) {
                cfg.secret = secret;
            } else {
                delete cfg.secret;
            }
            return cfg;
        };
        const s = state.settings;
        return {
            s3: s3("storage", s.s3),
            backups: { ...(s.backups || {}), s3: s3("backups", s.backups?.s3) },
        };
    }

    async function save() {
        if (!state.settings) return;
        setStatus("Saving...");
        try {
            // strip unchanged masked secrets ("******") so they are kept as-is
            const payload = app.utils.filterRedactedProps(readForm());
            state.settings = await app.pb.settings.update(payload);
            setStatus("Saved.", "ok");
            renderSettings();
        } catch (err) {
            const msg = err?.response?.message || err?.message || String(err);
            setStatus("Save failed: " + msg, "err");
        }
    }

    async function loadSettings() {
        try {
            state.settings = await app.pb.settings.getAll();
            setStatus("");
            renderSettings();
        } catch (err) {
            setStatus("Load failed: " + (err?.message || err), "err");
        }
    }

    container = t.div({ className: "studio-settings-body" });
    statusEl = t.div({ className: "studio-settings-status" });

    return t.div(
        {
            className: "studio-section studio-storage-settings",
            onmount: () => loadSettings(),
        },
        t.div(
            { className: "studio-toolbar" },
            t.h2({ className: "studio-heading" }, "Storage"),
            statusEl,
        ),
        container,
    );
}
