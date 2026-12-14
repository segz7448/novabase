// NovaBase Studio: backups tabs, banners and table, backed by the
// backups API: GET/POST /api/backups, /upload, /{key}/restore, DELETE
// /{key}, file-token download, and settings.backups (cron schedule +
// S3 offloading). Inputs are uncontrolled - values are read from the DOM
// at action time.

const CRON_PRESETS = [
    { cron: "0 0 * * *", label: "Every day at 00:00" },
    { cron: "0 0 * * 0", label: "Every Sunday at 00:00" },
    { cron: "0 0 * * 1,3", label: "Every Mon and Wed at 00:00" },
    { cron: "0 0 1 * *", label: "First day of the month at 00:00" },
    { cron: "0 */6 * * *", label: "Every 6 hours" },
];

const TABS = [
    { key: "list", label: "Backups" },
    { key: "scheduled", label: "Scheduled" },
    { key: "s3", label: "S3 offloading" },
    { key: "pitr", label: "Point-in-time recovery" },
];

function formatBytes(n) {
    n = Number(n) || 0;
    if (n < 1024) return n + " B";
    if (n < 1024 * 1024) return (n / 1024).toFixed(1) + " KB";
    if (n < 1024 * 1024 * 1024) return (n / 1024 / 1024).toFixed(1) + " MB";
    return (n / 1024 / 1024 / 1024).toFixed(2) + " GB";
}

export function backupsPage() {
    const state = {
        tab: "list",
        backups: [],
        canBackup: true,
        settings: null,
        busy: false,
    };

    let container = null;
    let tabsEl = null;
    let statusEl = null;
    let fileInput = null;

    function setStatus(msg, kind) {
        if (statusEl) {
            statusEl.textContent = msg || "";
            statusEl.className = "studio-settings-status " + (kind || "");
        }
    }

    // ---------- shared field builders (same look as storage settings) -----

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

    function switchRow(labelText, desc, name, checked) {
        return t.div(
            { className: "studio-toggle-row" },
            t.div(
                {},
                t.div({ className: "studio-toggle-label" }, labelText),
                desc ? t.div({ className: "studio-toggle-desc" }, desc) : null,
            ),
            t.input({ type: "checkbox", name, className: "studio-switch", checked: !!checked }),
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

    // ---------- data ------------------------------------------------------

    async function loadBackups() {
        try {
            const list = await app.pb.backups.getFullList();
            list.sort((a, b) => (a.modified < b.modified ? 1 : a.modified > b.modified ? -1 : 0));
            state.backups = list;
            setStatus("");
        } catch (err) {
            if (!err?.isAbort) {
                setStatus("Load failed: " + (err?.response?.message || err?.message || err), "err");
            }
        }
        if (state.tab == "list") renderTab();
    }

    async function loadSettings() {
        try {
            state.settings = await app.pb.settings.getAll();
        } catch (err) {
            setStatus("Settings load failed: " + (err?.message || err), "err");
        }
    }

    async function loadHealth() {
        try {
            const health = await app.pb.health.check({ requestKey: null });
            state.canBackup = !!(health?.data?.canBackup ?? true);
        } catch (err) {
            state.canBackup = true;
        }
    }

    async function createBackup(btn) {
        if (state.busy) return;
        const nameEl = container.querySelector("[name=\"backup_name\"]");
        const name = (nameEl ? nameEl.value : "").trim();
        if (name && !/^[a-z0-9_-]+\.zip$/.test(name)) {
            setStatus("Invalid name: lowercase letters, numbers, - and _ only, ending in .zip", "err");
            return;
        }
        state.busy = true;
        btn.classList.add("loading");
        setStatus("Creating backup " + (name || "(auto name)") + " - this can take a while...");
        try {
            await app.pb.backups.create(name || undefined, { requestKey: null });
            app.toasts.success("Backup created.");
            setStatus("Backup created.", "ok");
            if (nameEl) nameEl.value = "";
            await loadBackups();
        } catch (err) {
            setStatus("Create failed: " + (err?.response?.message || err?.message || err), "err");
        }
        btn.classList.remove("loading");
        state.busy = false;
    }

    async function uploadBackup(file) {
        if (!file || state.busy) return;
        state.busy = true;
        setStatus("Uploading " + file.name + "...");
        try {
            const fd = new FormData();
            fd.append("file", file);
            await app.pb.backups.upload(fd, { requestKey: null });
            app.toasts.success("Uploaded " + file.name + ".");
            setStatus("Uploaded " + file.name + ".", "ok");
            await loadBackups();
        } catch (err) {
            setStatus("Upload failed: " + (err?.response?.message || err?.message || err), "err");
        }
        state.busy = false;
    }

    async function downloadBackup(key) {
        try {
            const token = await app.pb.files.getToken({ requestKey: null });
            app.utils.download(app.pb.backups.getDownloadURL(token, key));
        } catch (err) {
            setStatus("Download failed: " + (err?.response?.message || err?.message || err), "err");
        }
    }

    function confirmRestore(key) {
        app.modals.confirm(
            t.div(
                { className: "txt-center" },
                t.h6(null, `Restore ${key}?`),
                t.p(
                    { className: "txt-hint" },
                    "The current database will be replaced with the backup and the server will restart. This cannot be undone.",
                ),
            ),
            async () => {
                setStatus("Restoring " + key + " - the server restarts after this...");
                try {
                    await app.pb.backups.restore(key, { requestKey: null });
                    setStatus("Restore started. The server is restarting - reload in a few seconds.", "ok");
                } catch (err) {
                    setStatus("Restore failed: " + (err?.response?.message || err?.message || err), "err");
                }
            },
            null,
            { yesButton: "Restore", noButton: "Cancel" },
        );
    }

    function confirmDelete(key) {
        app.modals.confirm(`Do you really want to delete ${key}?`, async () => {
            try {
                await app.pb.backups.delete(key);
                app.toasts.success("Deleted " + key + ".");
                await loadBackups();
            } catch (err) {
                setStatus("Delete failed: " + (err?.response?.message || err?.message || err), "err");
            }
        });
    }

    // ---------- tab: backups list -----------------------------------------

    function backupRow(b) {
        return t.div(
            { className: "studio-row studio-backup-row" },
            t.div(
                { className: "studio-cell readonly studio-backup-key" },
                t.span({ className: "studio-cell-text" }, b.key),
            ),
            t.div(
                { className: "studio-cell readonly studio-col-meta" },
                t.span({ className: "studio-cell-text" }, formatBytes(b.size)),
            ),
            t.div(
                { className: "studio-cell readonly studio-col-meta" },
                t.span({ className: "studio-cell-text" }, b.modified || "-"),
            ),
            t.div(
                { className: "studio-cell readonly studio-backup-actions" },
                t.button(
                    {
                        type: "button",
                        className: "btn btn-sm transparent",
                        title: "Download",
                        onclick: () => downloadBackup(b.key),
                    },
                    t.i({ className: "ri-download-line", ariaHidden: true }),
                ),
                t.button(
                    {
                        type: "button",
                        className: "btn btn-sm transparent studio-backup-restore",
                        title: "Restore",
                        onclick: () => confirmRestore(b.key),
                    },
                    t.i({ className: "ri-history-line", ariaHidden: true }),
                ),
                t.button(
                    {
                        type: "button",
                        className: "btn btn-sm transparent studio-backup-delete",
                        title: "Delete",
                        onclick: () => confirmDelete(b.key),
                    },
                    t.i({ className: "ri-delete-bin-line", ariaHidden: true }),
                ),
            ),
        );
    }

    function renderList() {
        const rows = state.backups.map(backupRow);

        const createBtn = t.button(
            {
                type: "button",
                className: "btn studio-primary studio-backup-create",
                onclick: (e) => createBackup(e.target),
            },
            "Create backup",
        );

        const uploadBtn = t.button(
            {
                type: "button",
                className: "btn studio-backup-upload",
                onclick: () => fileInput && fileInput.click(),
            },
            t.i({ className: "ri-upload-2-line", ariaHidden: true }),
            " Upload",
        );

        return t.div(
            {},
            !state.canBackup
                ? t.div(
                    { className: "studio-banner studio-banner-warn" },
                    t.i({ className: "ri-error-warning-line", ariaHidden: true }),
                    " Backups storage is not ready. If you use S3 offloading, check the S3 offloading tab; otherwise the server needs a writable backups dir.",
                )
                : null,
            t.div(
                { className: "studio-toolbar studio-backups-bar" },
                textInput("backup_name", "", { placeholder: "name.zip (optional)" }),
                createBtn,
                uploadBtn,
                t.button(
                    {
                        type: "button",
                        className: "btn transparent studio-backup-refresh",
                        title: "Refresh",
                        onclick: () => loadBackups(),
                    },
                    t.i({ className: "ri-refresh-line", ariaHidden: true }),
                ),
            ),
            t.div(
                { className: "studio-table studio-backups" },
                t.div(
                    { className: "studio-row studio-backup-row studio-backup-head" },
                    t.div({ className: "studio-cell readonly" }, t.span({ className: "studio-cell-text" }, "NAME")),
                    t.div(
                        { className: "studio-cell readonly studio-col-meta" },
                        t.span({ className: "studio-cell-text" }, "SIZE"),
                    ),
                    t.div(
                        { className: "studio-cell readonly studio-col-meta" },
                        t.span({ className: "studio-cell-text" }, "MODIFIED"),
                    ),
                    t.div(
                        { className: "studio-cell readonly studio-backup-actions" },
                        t.span({ className: "studio-cell-text" }, "ACTIONS"),
                    ),
                ),
                rows.length
                    ? rows
                    : t.div(
                        { className: "studio-empty" },
                        t.p({}, "No backups yet"),
                        t.p(
                            { className: "txt-hint" },
                            "Create one now, upload an existing .zip, or set up a schedule in the Scheduled tab.",
                        ),
                    ),
            ),
        );
    }

    // ---------- tab: scheduled --------------------------------------------

    function renderScheduled() {
        const bk = state.settings?.backups || {};

        const presetSelect = t.select(
            {
                className: "studio-input studio-settings-select",
                name: "cron_preset",
                onchange: (e) => {
                    const cronEl = container.querySelector("[name=\"bk_cron\"]");
                    const enEl = container.querySelector("[name=\"bk_cron_enabled\"]");
                    if (cronEl && e.target.value) cronEl.value = e.target.value;
                    if (enEl && e.target.value) enEl.checked = true;
                },
            },
            t.option({ value: "" }, "Presets..."),
            ...CRON_PRESETS.map((p) => t.option({ value: p.cron }, p.label)),
        );

        return card(
            "Scheduled backups",
            "Automatically create backups on a cron schedule. Scheduled backups are named pb_backup_<app>_<datetime>.zip and follow the same storage target (local or S3).",
            switchRow(
                "Enable auto backups",
                "When disabled the cron expression is cleared and no automatic backups run.",
                "bk_cron_enabled",
                !!bk.cron,
            ),
            fieldRow(
                "Cron expression",
                textInput("bk_cron", bk.cron || "", { placeholder: "0 0 * * *" }),
                "Standard cron format, e.g. 0 0 * * * runs daily at midnight.",
            ),
            fieldRow("Insert a preset", presetSelect),
            fieldRow(
                "Max scheduled backups to keep",
                textInput("bk_cron_max_keep", bk.cronMaxKeep ?? 3, { type: "number" }),
                "Older scheduled backups above this count are deleted automatically.",
            ),
            t.div(
                { className: "studio-settings-actions" },
                t.button(
                    {
                        type: "button",
                        className: "btn btn-primary studio-backups-save-schedule",
                        onclick: saveSchedule,
                    },
                    "Save schedule",
                ),
            ),
        );
    }

    async function saveSchedule() {
        if (!state.settings) return;
        const el = (name) => container.querySelector(`[name="${name}"]`);
        const enabled = el("bk_cron_enabled")?.checked;
        const cron = enabled ? (el("bk_cron")?.value || "").trim() : "";
        if (enabled && !cron) {
            setStatus("Enter a cron expression or disable auto backups.", "err");
            return;
        }
        const maxKeep = parseInt(el("bk_cron_max_keep")?.value || "3", 10);
        setStatus("Saving...");
        try {
            const payload = app.utils.filterRedactedProps({
                backups: {
                    ...(state.settings.backups || {}),
                    cron,
                    cronMaxKeep: isNaN(maxKeep) ? 3 : maxKeep,
                },
            });
            state.settings = await app.pb.settings.update(payload);
            setStatus("Saved.", "ok");
            app.toasts.success("Backup schedule saved.");
            renderTab();
        } catch (err) {
            setStatus("Save failed: " + (err?.response?.message || err?.message || err), "err");
        }
    }

    // ---------- tab: s3 offloading ----------------------------------------

    function s3Fields(cfg) {
        cfg = cfg || {};
        return [
            switchRow(
                "Enable S3 offloading",
                "Unchecked: backups stay in the local pb_data/backups directory.",
                "bk_s3_enabled",
                cfg.enabled,
            ),
            fieldRow("Bucket", textInput("bk_s3_bucket", cfg.bucket)),
            fieldRow(
                "Region",
                textInput("bk_s3_region", cfg.region, { placeholder: "auto" }),
                "Cloudflare R2 uses \"auto\".",
            ),
            fieldRow(
                "Endpoint",
                textInput("bk_s3_endpoint", cfg.endpoint, {
                    placeholder: "https://<accountid>.r2.cloudflarestorage.com",
                }),
                "Any S3-compatible endpoint works, incl. Cloudflare R2.",
            ),
            fieldRow("Access key", textInput("bk_s3_accessKey", cfg.accessKey)),
            fieldRow(
                "Secret key",
                textInput("bk_s3_secret", "", { type: "password" }),
                "The saved secret is never shown. Leave empty to keep it; type to replace.",
            ),
            switchRow(
                "Force path style",
                "Recommended for R2 and most S3-compatible providers (bucket in the URL path).",
                "bk_s3_forcePathStyle",
                cfg.forcePathStyle,
            ),
        ];
    }

    function renderS3() {
        const cfg = state.settings?.backups?.s3 || {};
        return card(
            "S3 offloading",
            "Store backups in an S3-compatible bucket instead of the local disk. New and scheduled backups upload there; the list above reads from the same place.",
            ...s3Fields(cfg),
            t.div(
                { className: "studio-provider-addbar" },
                t.button(
                    {
                        type: "button",
                        className: "btn btn-sm studio-provider-add studio-backups-test-s3",
                        onclick: (e) => testS3(e.target),
                    },
                    "Test connection",
                ),
            ),
            t.div(
                { className: "studio-settings-actions" },
                t.button(
                    {
                        type: "button",
                        className: "btn btn-primary studio-backups-save-s3",
                        onclick: saveS3,
                    },
                    "Save S3 settings",
                ),
            ),
        );
    }

    async function testS3(btn) {
        setStatus("Testing backups S3 connection...");
        btn.classList.add("loading");
        try {
            await app.pb.settings.testS3("backups");
            setStatus("Backups S3 connection OK (upload, list and delete probe passed).", "ok");
        } catch (err) {
            setStatus("S3 test failed: " + (err?.response?.message || err?.message || err), "err");
        }
        btn.classList.remove("loading");
    }

    async function saveS3() {
        if (!state.settings) return;
        const el = (name) => container.querySelector(`[name="${name}"]`);
        const val = (name) => el(name)?.value ?? "";
        const secret = val("bk_s3_secret");
        const s3 = {
            ...(state.settings.backups?.s3 || {}),
            enabled: !!el("bk_s3_enabled")?.checked,
            bucket: val("bk_s3_bucket"),
            region: val("bk_s3_region"),
            endpoint: val("bk_s3_endpoint"),
            accessKey: val("bk_s3_accessKey"),
            forcePathStyle: !!el("bk_s3_forcePathStyle")?.checked,
        };
        // empty secret input means "keep the saved secret" - omit it from
        // the patch so it is not wiped
        if (secret) {
            s3.secret = secret;
        } else {
            delete s3.secret;
        }
        setStatus("Saving...");
        try {
            const payload = app.utils.filterRedactedProps({
                backups: { ...(state.settings.backups || {}), s3 },
            });
            state.settings = await app.pb.settings.update(payload);
            setStatus("Saved.", "ok");
            app.toasts.success("Backups S3 settings saved.");
            loadHealth().then(() => state.tab == "list" && renderTab());
        } catch (err) {
            setStatus("Save failed: " + (err?.response?.message || err?.message || err), "err");
        }
    }

    function renderPITR() {
        const endpoint = "/api/novabase/pitr";
        const summary = t.div({ ariaLive: "polite" }, "Checking local archive...");
        const time = t.input({
            className: "studio-input",
            ariaLabel: "Recovery time",
            placeholder: "2026-12-14T21:00:00Z",
            required: true,
        });
        const result = t.p({ className: "studio-settings-status", role: "status" });
        const submit = t.button({ type: "submit", className: "btn btn-primary" }, "Check recovery plan");
        const send = (p = "", method = "GET", body) => app.pb.send(endpoint + p, { method, body, requestKey: null });
        const error = (e) => e?.response?.message || e?.message || "Recovery request failed.";
        const date = (v) => v && !v.startsWith("0001") ? new Date(v).toISOString() : "Not recorded yet";
        async function load() {
            try {
                const value = await send();
                summary.replaceChildren(
                    t.p({}, value.status),
                    value.enabled
                        ? t.dl(
                            {},
                            t.dt({}, "Earliest archived checkpoint"),
                            t.dd({}, date(value.earliest)),
                            t.dt({}, "Latest archived checkpoint"),
                            t.dd({}, date(value.latest)),
                            t.dt({}, "Last successful sync"),
                            t.dd({}, date(value.archivedThrough)),
                        )
                        : t.p(
                            {},
                            "Set NOVABASE_PITR_DIR to a private local directory outside the data directory, then restart.",
                        ),
                    value.archivePressure ? t.p({}, "Archive storage is above 4 GiB. Review disk capacity.") : "",
                );
                if (value.enabled && value.latest && !value.latest.startsWith("0001") && !time.value) {
                    time.value = value.latest;
                }
                submit.disabled = !value.enabled;
            } catch (e) {
                summary.textContent = error(e);
                submit.disabled = true;
            }
        }
        submit.disabled = true;
        return card(
            "Point-in-time recovery",
            "Check archived primary SQLite changes. This screen never replaces or downloads the live database.",
            summary,
            t.button({ type: "button", className: "btn transparent", onclick: load }, "Refresh archive"),
            t.form(
                {
                    onsubmit: async (ev) => {
                        ev.preventDefault();
                        if (submit.disabled) return;
                        submit.disabled = true;
                        try {
                            const p = await send("/check", "POST", { at: time.value.trim() });
                            result.textContent = `${p.message} ${p.segments} ${
                                p.segments === 1 ? "segment" : "segments"
                            }. Checkpoint: ${date(p.checkpoint)}.`;
                        } catch (e) {
                            result.textContent = error(e);
                        } finally {
                            submit.disabled = false;
                        }
                    },
                },
                time,
                submit,
            ),
            result,
            t.pre({ className: "studio-nova-out" }, "novabase pitr restore /private/recovered.sqlite --at <timestamp>"),
            t.div({ onmount: load }),
        );
    }

    // ---------- shell ------------------------------------------------------

    function renderTab() {
        if (!container) return;
        if (tabsEl) {
            tabsEl.querySelectorAll(".studio-tab").forEach((el) => {
                el.classList.toggle("active", el.getAttribute("data-tab") == state.tab);
            });
        }
        if (state.tab == "scheduled") {
            container.replaceChildren(renderScheduled());
        } else if (state.tab == "s3") {
            container.replaceChildren(renderS3());
        } else if (state.tab == "pitr") {
            container.replaceChildren(renderPITR());
        } else {
            container.replaceChildren(renderList());
        }
    }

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

    fileInput = t.input({
        type: "file",
        accept: ".zip,application/zip",
        style: "display:none",
        onchange: (e) => {
            const f = e.target.files && e.target.files[0];
            uploadBackup(f);
            e.target.value = "";
        },
    });

    container = t.div({ className: "studio-settings-body studio-backups-body" });
    statusEl = t.div({ className: "studio-settings-status" });

    return t.div(
        {
            className: "studio-section studio-backups-page",
            onmount: () => {
                loadBackups();
                loadSettings().then(() => {
                    if (state.tab != "list") renderTab();
                });
                loadHealth();
            },
        },
        t.div(
            { className: "studio-toolbar" },
            t.h2({ className: "studio-heading" }, "Backups"),
            statusEl,
        ),
        t.p(
            { className: "studio-settings-desc studio-auth-sub" },
            "Full database snapshots as downloadable .zip archives. Create, upload, restore and schedule them here.",
        ),
        tabsEl,
        container,
        fileInput,
    );
}
