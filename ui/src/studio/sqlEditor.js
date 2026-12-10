// NovaBase Studio: SQL editor slice. Supabase-class dark query workbench:
// mono editor, run via button or Cmd/Ctrl+Enter, dark results grid,
// error banner, local query history. Backed by the superuser /api/sql
// endpoint (same as Settings > SQL console).

const HISTORY_STORAGE_KEY = "nbStudioSQLHistory";
const MAX_ROWS = 250;

export function sqlEditor(route) {
    const requestKey = "studio_sql_" + app.utils.randomString();

    const data = store({
        isExecuting: false,
        result: null, // {execTime, affectedRows, columns:[{name,type}], rows:[[...]]}
        errorMsg: "",
        ranQuery: "",
        history: app.utils.getLocalHistory(HISTORY_STORAGE_KEY, []),
        showHistory: false,
    });

    // draft query text lives OUTSIDE the reactive store so typing never
    // gets wiped by rebuilds; the textarea keeps the truth and we read it
    // back on run
    let editorEl;
    let draft = route.query?.q?.[0]
        || "SELECT * FROM " + (route.query?.collection?.[0] || "_collections") + " LIMIT 20;";

    function currentQuery() {
        const live = editorEl?.value;
        return (live !== undefined ? live : draft).trim();
    }

    const WRITE_PREFIXES = [
        "INSERT",
        "CREATE",
        "UPDATE",
        "DELETE",
        "DROP",
        "DETACH",
        "ALTER",
        "REPLACE",
        "PRAGMA",
        "ATTACH",
    ];

    function needsConfirm(q) {
        const uq = " " + q.toUpperCase();
        return WRITE_PREFIXES.find((p) => uq.includes(" " + p));
    }

    function addToHistory(q) {
        let history = data.history || [];
        history = history.filter((h) => h.query != q);
        history.unshift({ query: q, at: Date.now() });
        history = history.slice(0, 30);
        app.utils.saveLocalHistory(HISTORY_STORAGE_KEY, history);
        data.history = history;
    }

    async function run() {
        const query = currentQuery();
        if (!query || data.isExecuting) return;

        data.isExecuting = true;
        data.result = null;
        data.errorMsg = "";
        data.ranQuery = query;

        try {
            const res = await app.pb.sql.run(query, { requestKey });
            data.result = res;
            data.isExecuting = false;
            addToHistory(query);
        } catch (err) {
            if (!err?.isAbort) {
                data.isExecuting = false;
                data.errorMsg = err?.response?.message || err?.message || "Failed to execute query.";
            }
        }
    }

    function runWithConfirm() {
        const q = currentQuery();
        if (!needsConfirm(q)) return run();
        return app.modals.confirm(
            t.div(
                { className: "txt-center" },
                t.h6(
                    null,
                    "This looks like a write query. Depending on the statement it could break your app and may not be reversible.",
                ),
            ),
            () => run(),
            null,
            { yesButton: "Execute", noButton: "Cancel" },
        );
    }

    function loadFromHistory(h) {
        draft = h.query;
        if (editorEl) editorEl.value = h.query;
        data.showHistory = false;
    }

    function resultMeta() {
        const r = data.result;
        if (!r) return "";
        const rows = r.rows?.length || 0;
        const parts = [];
        if (r.columns?.length) parts.push(`${rows} row${rows == 1 ? "" : "s"}`);
        if (r.affectedRows > 0) parts.push(`${r.affectedRows} affected`);
        parts.push(`${r.execTime} ms`);
        return parts.join(" · ");
    }

    function cellText(v) {
        if (v === null || v === undefined) return { text: "NULL", nullish: true };
        if (typeof v == "object") return { text: JSON.stringify(v), nullish: false };
        return { text: String(v), nullish: false };
    }

    function resultsView() {
        const r = data.result;
        if (!r) return t.div({ className: "studio-empty" }, "Run a query to see results.");
        if (!r.columns?.length) {
            return t.div(
                { className: "studio-sql-notice" },
                t.i({ className: "ri-check-line", ariaHidden: true }),
                t.span({}, `Success. ${r.affectedRows || 0} row${r.affectedRows == 1 ? "" : "s"} affected.`),
            );
        }
        const rows = (r.rows || []).slice(0, MAX_ROWS);
        return t.table(
            { className: "studio-grid studio-sql-grid" },
            t.thead(
                {},
                t.tr(
                    {},
                    ...r.columns.map((c) =>
                        t.th(
                            {},
                            t.span({}, c.name),
                            t.span({ className: "studio-type" }, (c.type || "").toLowerCase() || "?"),
                        )
                    ),
                ),
            ),
            t.tbody(
                {},
                ...rows.map((row) =>
                    t.tr(
                        { className: "studio-row" },
                        ...row.map((v) => {
                            const d = cellText(v);
                            return t.td(
                                { className: "studio-cell readonly" + (d.nullish ? " nullish" : "") },
                                t.span({ className: "studio-cell-text" }, d.text),
                            );
                        }),
                    )
                ),
            ),
        );
    }

    return t.div(
        { className: "studio-table studio-sql" },
        // toolbar
        t.div(
            { className: "studio-toolbar" },
            t.span({ className: "studio-toolbar-title" }, "SQL editor"),
            t.button(
                {
                    type: "button",
                    className: "btn btn-sm transparent secondary",
                    title: "Query history",
                    onclick: () => data.showHistory = !data.showHistory,
                },
                t.i({ className: "ri-history-line", ariaHidden: true }),
                t.span({ className: "txt" }, "History"),
            ),
            t.div({ className: "flex-fill" }),
            t.span({ className: "txt-hint studio-sql-meta" }, () => resultMeta()),
            t.button(
                {
                    type: "button",
                    className: () => `btn btn-sm studio-run-btn ${data.isExecuting ? "loading" : ""}`,
                    disabled: () => data.isExecuting,
                    title: "Run query (Cmd/Ctrl+Enter)",
                    onclick: runWithConfirm,
                },
                t.i({ className: "ri-play-fill", ariaHidden: true }),
                t.span({ className: "txt" }, "Run"),
            ),
        ),
        // history panel
        t.div(
            {
                className: "studio-sql-history",
                hidden: () => !data.showHistory,
            },
            () =>
                (data.history?.length || 0) == 0
                    ? t.div({ className: "studio-pop-empty" }, "No queries yet.")
                    : data.history.map((h) =>
                        t.div(
                            {
                                className: "studio-sql-history-item",
                                title: "Click to load",
                                onclick: () => loadFromHistory(h),
                            },
                            t.span({ className: "studio-sql-history-query" }, h.query),
                            t.span({ className: "studio-sql-history-at" }, new Date(h.at).toLocaleString()),
                        )
                    ),
        ),
        // editor
        t.div(
            { className: "studio-sql-editor-wrap" },
            t.textarea({
                className: "studio-sql-editor",
                spellcheck: false,
                placeholder: "SELECT * FROM your_table LIMIT 100;",
                value: draft,
                onmount: (el) => editorEl = el,
                oninput: (e) => draft = e.target.value,
                onkeydown: (e) => {
                    if ((e.metaKey || e.ctrlKey) && e.key == "Enter") {
                        e.preventDefault();
                        runWithConfirm();
                    }
                },
            }),
        ),
        // error banner
        t.div(
            {
                className: "studio-sql-error",
                hidden: () => !data.errorMsg,
            },
            () => t.span({}, data.errorMsg),
        ),
        // results
        t.div(
            { className: "studio-grid-wrap studio-sql-results" },
            () => {
                data.result;
                data.errorMsg;
                data.isExecuting; // reactive deps
                return data.isExecuting
                    ? t.div({ className: "studio-empty" }, t.div({ className: "loader loader-lg" }))
                    : resultsView();
            },
        ),
    );
}
