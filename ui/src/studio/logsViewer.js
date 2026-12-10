// NovaBase Studio: logs slice. Dark request/audit log viewer inside the
// Studio shell, backed by the same /api/logs endpoints as the top-level
// Logs page (which stays untouched). Row click opens the standard log
// preview modal.

export function logsViewer(route) {
    const data = store({
        logs: [],
        loading: false,
        autoRefresh: false,
        filter: "",
        level: "",
        errorMsg: "",
    });

    let refreshTimer = null;
    let filterDraft = "";

    function levelInfo(log) {
        const l = app.utils.logLevels?.[log.level] || { label: String(log.level), class: "" };
        return l;
    }

    function statusClass(status) {
        const s = parseInt(status) || 0;
        if (s >= 500) return "err";
        if (s >= 400) return "warn";
        if (s >= 300) return "redirect";
        return "ok";
    }

    async function load() {
        data.loading = true;
        data.errorMsg = "";
        try {
            const parts = [];
            if (filterDraft.trim()) {
                parts.push(app.utils.normalizeSearchFilter(filterDraft.trim(), ["level", "message", "data"]));
            }
            if (data.level !== "") {
                parts.push(`level = ${data.level}`);
            }
            const res = await app.pb.logs.getList(1, 100, {
                sort: "-@rowid",
                requestKey: "studio-logs",
                filter: parts.filter(Boolean).map((f) => "(" + f + ")").join("&&") || undefined,
            });
            data.logs = res.items;
            data.loading = false;
        } catch (err) {
            if (!err?.isAbort) {
                data.loading = false;
                data.errorMsg = err?.response?.message || err?.message || "Failed to load logs.";
            }
        }
    }

    function setAutoRefresh(on) {
        data.autoRefresh = on;
        clearInterval(refreshTimer);
        refreshTimer = null;
        if (on) {
            refreshTimer = setInterval(load, 5000);
        }
    }

    function logRow(log) {
        const l = levelInfo(log);
        const d = log.data || {};
        return t.tr(
            {
                className: "studio-row studio-log-row",
                title: "Click for details",
                onclick: () => app.modals.openLogPreview(log),
            },
            t.td(
                { className: "studio-cell readonly" },
                t.span({ className: `studio-log-level lvl-${l.class || "debug"}` }, l.label),
            ),
            t.td(
                { className: "studio-cell readonly studio-log-msg" },
                t.span({ className: "studio-cell-text" }, log.message || "-"),
            ),
            t.td(
                { className: "studio-cell readonly studio-col-meta" },
                t.span({ className: "studio-cell-text" }, d.method || "-"),
            ),
            t.td(
                { className: "studio-cell readonly" },
                d.status
                    ? t.span({ className: `studio-log-status ${statusClass(d.status)}` }, d.status)
                    : t.span({ className: "studio-cell-text" }, "-"),
            ),
            t.td(
                { className: "studio-cell readonly studio-col-meta" },
                t.span({ className: "studio-cell-text" }, d.execTime !== undefined ? d.execTime + "ms" : "-"),
            ),
            t.td(
                { className: "studio-cell readonly studio-col-meta" },
                t.span({ className: "studio-cell-text" }, log.created || "-"),
            ),
        );
    }

    load();

    return t.div(
        {
            className: "studio-table studio-logs",
            onunmount: () => clearInterval(refreshTimer),
        },
        t.div(
            { className: "studio-toolbar" },
            t.span({ className: "studio-toolbar-title" }, "Logs"),
            t.input({
                className: "studio-cell-input studio-log-filter",
                placeholder: "Filter, e.g. status >= 400 or GET",
                oninput: (e) => filterDraft = e.target.value,
                onkeydown: (e) => {
                    if (e.key == "Enter") load();
                },
            }),
            t.select(
                {
                    className: "studio-collection-select",
                    onchange: (e) => {
                        data.level = e.target.value;
                        load();
                    },
                },
                t.option({ value: "", selected: () => data.level === "" }, "All levels"),
                ...Object.entries(app.utils.logLevels || {}).map(([v, l]) =>
                    t.option({ value: v, selected: () => data.level === v }, l.label)
                ),
            ),
            t.button(
                { type: "button", className: "btn btn-sm outline", onclick: load, title: "Refresh" },
                t.i({ className: "ri-refresh-line", ariaHidden: true }),
            ),
            t.button(
                {
                    type: "button",
                    className: () => `btn btn-sm ${data.autoRefresh ? "studio-run-btn" : "transparent secondary"}`,
                    title: "Auto-refresh every 5s",
                    onclick: () => setAutoRefresh(!data.autoRefresh),
                },
                t.i({ className: "ri-loop-right-line", ariaHidden: true }),
                t.span({ className: "txt" }, () => data.autoRefresh ? "Auto" : "Auto"),
            ),
        ),
        t.div(
            { className: "studio-sql-error", hidden: () => !data.errorMsg },
            () => t.span({}, data.errorMsg),
        ),
        t.div(
            { className: "studio-grid-wrap" },
            () => {
                data.logs;
                data.loading; // reactive deps
                if (data.loading && !data.logs.length) {
                    return t.div({ className: "studio-empty" }, t.div({ className: "loader loader-lg" }));
                }
                return t.table(
                    { className: "studio-grid studio-logs-grid" },
                    t.thead(
                        {},
                        t.tr(
                            {},
                            t.th({}, t.span({}, "level")),
                            t.th({}, t.span({}, "message")),
                            t.th({}, t.span({}, "method")),
                            t.th({}, t.span({}, "status")),
                            t.th({}, t.span({}, "exec")),
                            t.th({}, t.span({}, "created")),
                        ),
                    ),
                    t.tbody(
                        {},
                        ...(data.logs.length
                            ? data.logs.map(logRow)
                            : [t.tr({}, t.td({ colSpan: 6, className: "studio-empty-cell" }, "No logs."))]),
                    ),
                );
            },
        ),
    );
}
