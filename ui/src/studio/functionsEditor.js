// NovaBase Studio: edge functions slice. Manage JS hook files (pb_hooks)
// - NovaBase's edge functions - and watch the egress registry: which
// external hosts those functions call, how often, and when last.

export function functionsEditor(route) {
    const data = store({
        files: [],
        active: "",
        content: "",
        savedContent: "",
        loading: false,
        saving: false,
        showCreate: false,
        egress: [],
        egressRecent: [],
        tab: "code", // code | egress
        errorMsg: "",
    });

    let editorEl;
    let draft = "";
    let newNameDraft = "";

    async function api(method, path, body) {
        return await app.pb.send(path, { method, body, requestKey: null });
    }

    async function loadFiles(keepActive) {
        data.loading = true;
        data.errorMsg = "";
        try {
            const files = await api("GET", "/api/studio/hooks");
            data.files = files || [];
            if (!keepActive || !data.files.find((f) => f.name == data.active)) {
                data.active = data.files[0]?.name || "";
            }
            if (data.active) await loadFile(data.active);
            data.loading = false;
        } catch (err) {
            if (!err?.isAbort) {
                data.loading = false;
                data.errorMsg = err?.response?.message || err?.message || "Failed to load hook files.";
            }
        }
    }

    async function loadFile(name) {
        try {
            const res = await api("GET", "/api/studio/hooks/" + encodeURIComponent(name));
            data.active = name;
            data.content = res.content;
            data.savedContent = res.content;
            draft = res.content;
            if (editorEl) editorEl.value = res.content;
        } catch (err) {
            if (!err?.isAbort) app.checkApiError(err);
        }
    }

    async function save() {
        if (data.saving || !data.active) return;
        data.saving = true;
        data.errorMsg = "";
        try {
            const live = editorEl?.value !== undefined ? editorEl.value : draft;
            await api("PUT", "/api/studio/hooks/" + encodeURIComponent(data.active), { content: live });
            data.saving = false;
            data.content = live;
            data.savedContent = live;
            app.toasts.success(`Saved ${data.active}. Restart the server or save with --dev watch to (re)load hooks.`);
            loadFiles(true);
        } catch (err) {
            if (!err?.isAbort) {
                data.saving = false;
                data.errorMsg = err?.response?.message || err?.message || "Failed to save.";
            }
        }
    }

    async function createFile() {
        const name = newNameDraft.trim();
        if (!name) return;
        try {
            await api("POST", "/api/studio/hooks", { name });
            newNameDraft = "";
            data.showCreate = false;
            app.toasts.success(`Created ${name}.`);
            await loadFiles(false);
            data.active = name;
            await loadFile(name);
        } catch (err) {
            if (!err?.isAbort) {
                data.errorMsg = err?.response?.message || err?.message || "Failed to create file.";
            }
        }
    }

    async function removeFile(name) {
        try {
            await api("DELETE", "/api/studio/hooks/" + encodeURIComponent(name));
            app.toasts.success(`Deleted ${name}.`);
            loadFiles(false);
        } catch (err) {
            if (!err?.isAbort) app.checkApiError(err);
        }
    }

    async function loadEgress() {
        try {
            const res = await api("GET", "/api/studio/egress");
            data.egress = res.hosts || [];
            data.egressRecent = (res.recent || []).slice().reverse();
        } catch (err) {
            if (!err?.isAbort) app.checkApiError(err);
        }
    }

    function isDirty() {
        const live = editorEl?.value !== undefined ? editorEl.value : draft;
        return live != data.savedContent;
    }

    function fileRow(f) {
        return t.div(
            {
                className: () => `studio-fn-file ${data.active == f.name ? "active" : ""}`,
                onclick: () => loadFile(f.name),
            },
            t.i({ className: "ri-file-code-line", ariaHidden: true }),
            t.span({ className: "studio-fn-name" }, f.name),
            t.span({ className: "studio-fn-size" }, f.size < 1024 ? f.size + " B" : (f.size / 1024).toFixed(1) + " KB"),
            t.button({
                type: "button",
                className: "btn btn-xs transparent secondary studio-danger-btn",
                title: "Delete file",
                onclick: (e) => {
                    e.stopPropagation();
                    removeFile(f.name);
                },
            }, t.i({ className: "ri-delete-bin-line" })),
        );
    }

    function egressView() {
        if (!data.egress.length) {
            return t.div(
                { className: "studio-empty" },
                "No outbound calls recorded yet. When a hook calls $http.send(), the destination appears here.",
            );
        }
        return t.table(
            { className: "studio-grid studio-egress-grid" },
            t.thead(
                {},
                t.tr(
                    {},
                    t.th({}, t.span({}, "host")),
                    t.th({}, t.span({}, "method")),
                    t.th({}, t.span({}, "calls")),
                    t.th({}, t.span({}, "last status")),
                    t.th({}, t.span({}, "avg ms")),
                    t.th({}, t.span({}, "last seen")),
                ),
            ),
            t.tbody(
                {},
                ...data.egress.map((h) =>
                    t.tr(
                        { className: "studio-row" },
                        t.td(
                            { className: "studio-cell readonly" },
                            t.span({ className: "studio-cell-text mono" }, h.host),
                        ),
                        t.td(
                            { className: "studio-cell readonly" },
                            t.span({ className: "studio-cell-text" }, h.method),
                        ),
                        t.td(
                            { className: "studio-cell readonly" },
                            t.span({ className: "studio-cell-text" }, String(h.count)),
                        ),
                        t.td(
                            { className: "studio-cell readonly" },
                            h.lastError
                                ? t.span({ className: "studio-log-status err", title: h.lastError }, "error")
                                : t.span(
                                    { className: `studio-log-status ${h.lastStatus >= 400 ? "warn" : "ok"}` },
                                    h.lastStatus,
                                ),
                        ),
                        t.td(
                            { className: "studio-cell readonly" },
                            t.span({ className: "studio-cell-text" }, h.avgMs.toFixed(1)),
                        ),
                        t.td(
                            { className: "studio-cell readonly studio-col-meta" },
                            t.span({ className: "studio-cell-text" }, h.lastSeen),
                        ),
                    )
                ),
            ),
        );
    }

    loadFiles();
    loadEgress();

    return t.div(
        { className: "studio-table studio-fn" },
        t.div(
            { className: "studio-toolbar" },
            t.span({ className: "studio-toolbar-title" }, "Edge functions"),
            t.span({ className: "txt-hint" }, "JS hook files (pb_hooks) - NovaBase edge functions"),
            t.div({ className: "flex-fill" }),
            t.button(
                {
                    type: "button",
                    className: () => `btn btn-sm ${data.tab == "egress" ? "studio-run-btn" : "transparent secondary"}`,
                    onclick: () => {
                        data.tab = data.tab == "egress" ? "code" : "egress";
                        if (data.tab == "egress") loadEgress();
                    },
                    title: "Outbound calls made by your functions",
                },
                t.i({ className: "ri-upload-cloud-line", ariaHidden: true }),
                t.span({ className: "txt" }, "Egress"),
            ),
            t.button(
                {
                    type: "button",
                    className: "btn btn-sm studio-run-btn",
                    onclick: () => data.showCreate = !data.showCreate,
                },
                t.i({ className: "ri-add-line", ariaHidden: true }),
                t.span({ className: "txt" }, "New function"),
            ),
        ),
        t.div(
            { className: "studio-auth-create", hidden: () => !data.showCreate },
            t.input({
                className: "studio-cell-input studio-auth-input",
                placeholder: "my-function.pb.js",
                oninput: (e) => newNameDraft = e.target.value,
                onkeydown: (e) => {
                    if (e.key == "Enter") createFile();
                },
            }),
            t.button(
                { type: "button", className: "btn btn-sm studio-run-btn", onclick: createFile },
                t.span({ className: "txt" }, "Create"),
            ),
        ),
        t.div(
            { className: "studio-sql-error", hidden: () => !data.errorMsg },
            () => t.span({}, data.errorMsg),
        ),
        // code tab
        t.div(
            { className: "studio-fn-body", hidden: () => data.tab != "code" },
            t.div(
                { className: "studio-fn-files" },
                () => {
                    data.files; // reactive dep
                    return data.files.length
                        ? t.div({}, ...data.files.map(fileRow))
                        : t.div({ className: "studio-pop-empty" }, "No hook files yet. Create one.");
                },
            ),
            t.div(
                { className: "studio-fn-editor-pane" },
                t.div(
                    { className: "studio-fn-editor-head" },
                    t.span({ className: "studio-fn-active-name" }, () => data.active || "no file selected"),
                    t.span({ className: "studio-fn-dirty", hidden: () => !isDirty() }, "modified"),
                    t.div({ className: "flex-fill" }),
                    t.button(
                        {
                            type: "button",
                            className: () => `btn btn-xs studio-run-btn ${data.saving ? "loading" : ""}`,
                            disabled: () => data.saving || !data.active,
                            onclick: save,
                        },
                        t.span({ className: "txt" }, "Save"),
                    ),
                ),
                t.textarea({
                    className: "studio-sql-editor studio-fn-editor",
                    spellcheck: false,
                    placeholder: "Select or create a hook file...",
                    onmount: (el) => {
                        editorEl = el;
                        if (data.content) el.value = data.content;
                    },
                    oninput: (e) => draft = e.target.value,
                    onkeydown: (e) => {
                        if ((e.metaKey || e.ctrlKey) && e.key == "s") {
                            e.preventDefault();
                            save();
                        }
                    },
                }),
            ),
        ),
        // egress tab
        t.div(
            { className: "studio-grid-wrap studio-egress-wrap", hidden: () => data.tab != "egress" },
            () => {
                data.egress;
                data.tab; // reactive deps
                return egressView();
            },
        ),
    );
}
