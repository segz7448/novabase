// Studio log explorer. List and histogram use the same server-side filter.
const HOUR = 3600000;
const RANGES = { 1: "Last hour", 24: "Last 24 hours", 168: "Last 7 days" };
const METHODS = ["GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "HEAD"];
const STATUSES = ["2xx", "3xx", "4xx", "5xx"];
const LIMIT = 100;

export function logsViewer() {
    const initial = { query: "", level: "", method: "", status: "", hours: "24" };
    const data = store({ logs: [], bins: [], total: null, loading: false, autoRefresh: false, errorMsg: "" });
    let filters = { ...initial }, refreshTimer, active = false, request = 0, inFlight = false;
    const key = `novabase.studio.logs.views.${app.pb.authStore.record?.id || "anonymous"}`;
    const valid = (view) => ({
        query: typeof view.query === "string" ? view.query.slice(0, 1000) : "",
        level: Object.hasOwn(app.utils.logLevels, view.level) ? String(view.level) : "",
        method: METHODS.includes(view.method) ? view.method : "",
        status: STATUSES.includes(view.status) ? view.status : "",
        hours: Object.hasOwn(RANGES, view.hours) ? String(view.hours) : "24",
    });
    let saved = [];
    try {
        const stored = JSON.parse(localStorage.getItem(key) || "[]");
        if (Array.isArray(stored)) {
            saved = stored.filter((x) => x && typeof x.name === "string" && x.name.length <= 60).slice(0, 30).map((
                x,
            ) => ({ ...valid(x), name: x.name }));
        }
    } catch { /* Local storage may be blocked. Surface it on save. */ }
    function levelInfo(log) {
        return app.utils.logLevels?.[log.level] || { label: String(log.level), class: "" };
    }
    function statusClass(status) {
        const s = parseInt(status) || 0;
        if (s >= 500) return "err";
        if (s >= 400) return "warn";
        if (s >= 300) return "redirect";
        return "ok";
    }
    const asFilterDate = (ms) => new Date(ms).toISOString().replace("T", " ");
    function filterExpr(now) {
        const parts = [
            app.pb.filter("created >= {:since}", { since: asFilterDate(now - Number(filters.hours) * HOUR) }),
        ];
        if (filters.query.trim()) {
            parts.push(app.utils.normalizeSearchFilter(filters.query.trim(), ["level", "message", "data"]));
        }
        if (filters.level) parts.push(`level = ${filters.level}`);
        if (filters.method) parts.push(app.pb.filter("data.method = {:method}", filters));
        if (filters.status) {
            const lower = Number(filters.status[0]) * 100;
            parts.push(`data.status >= ${lower} && data.status < ${lower + 100}`);
        }
        return parts.filter(Boolean).map((p) => `(${p})`).join(" && ");
    }
    function hourlyBins(rows, now, hours) {
        const last = Math.floor(now / HOUR) * HOUR;
        const totals = new Map(
            rows.map(({ date, total }) => [Date.parse(String(date).replace(" ", "T")), Number(total) || 0]),
        );
        return Array.from({ length: hours + 1 }, (_, i) => {
            const time = last - (hours - i) * HOUR;
            return { time, total: totals.get(time) || 0 };
        });
    }
    async function load() {
        if (!active) return;
        const id = ++request, now = Date.now(), hours = Number(filters.hours);
        const filter = filterExpr(now);
        inFlight = true;
        data.loading = true;
        data.errorMsg = "";
        try {
            const [list, stats] = await Promise.all([
                app.pb.logs.getList(1, LIMIT, { sort: "-@rowid", requestKey: "studio-logs-list", filter }),
                app.pb.logs.getStats({ requestKey: "studio-logs-stats", filter }),
            ]);
            if (!active || id !== request) return;
            data.logs = list.items || [];
            data.total = list.totalItems;
            data.bins = hourlyBins(stats || [], now, hours);
        } catch (err) {
            if (active && id === request && !err?.isAbort) {
                data.errorMsg = err?.response?.message || err?.message || "Failed to load logs.";
                data.logs = [];
                data.bins = [];
                data.total = null;
            }
        } finally {
            if (active && id === request) {
                inFlight = false;
                data.loading = false;
            }
        }
    }
    function setAutoRefresh(on) {
        data.autoRefresh = on;
        clearInterval(refreshTimer);
        if (on) {
            load();
            refreshTimer = setInterval(() => {
                if (!inFlight && !document.hidden) load();
            }, 5000);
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

    function histogram() {
        const bins = data.bins;
        if (!bins.length) {
            return t.div(
                { className: "studio-log-chart-empty" },
                data.loading ? "Loading counts..." : "No histogram available.",
            );
        }
        const fmt = (ms) => new Date(ms).toISOString().slice(5, 16).replace("T", " ");
        const peak = Math.max(1, ...bins.map((b) => b.total));
        const first = bins[0], last = bins[bins.length - 1];
        const bars = t.div(
            {
                className: "studio-log-bars",
                role: "img",
                ariaLabel: `${bins.reduce((n, b) => n + b.total, 0)} matching logs, from ${fmt(first.time)} to ${
                    fmt(last.time)
                } UTC, peak ${
                    peak === 1 && bins.every((b) => !b.total)
                        ? 0
                        : peak
                } per hour`,
            },
            ...bins.map((bin) => {
                const bar = t.div({ className: "studio-log-bar", title: `${fmt(bin.time)} UTC: ${bin.total} logs` });
                bar.style.height = `${bin.total ? Math.max(3, bin.total / peak * 100) : 0}%`;
                bar.setAttribute("data-count", String(bin.total));
                return bar;
            }),
        );
        return t.div(
            { className: "studio-log-chart" },
            t.div({ className: "studio-log-chart-axis" }, t.span({}, `${peak}`), t.span({}, "0")),
            t.div(
                { className: "studio-log-chart-plot" },
                bars,
                t.div(
                    { className: "studio-log-chart-labels" },
                    t.span({}, `${fmt(first.time)} UTC`),
                    t.span({}, `${fmt(last.time)} UTC`),
                ),
            ),
        );
    }
    const input = t.input({
        className: "studio-cell-input studio-log-filter",
        placeholder: "Search text or data.status >= 400",
        ariaLabel: "Log search",
        maxLength: 1000,
        onkeydown: (e) => {
            if (e.key === "Enter") apply();
        },
    });
    const select = (label, options) =>
        t.select(
            { className: "studio-collection-select", ariaLabel: label, onchange: () => apply() },
            ...options.map(([value, label]) => t.option({ value: String(value) }, label)),
        );
    const levels = select("Severity", [
        ["", "All levels"],
        ...Object.entries(app.utils.logLevels).map(([v, l]) => [v, l.label]),
    ]);
    const methods = select("HTTP method", [["", "All methods"], ...METHODS.map((v) => [v, v])]);
    const statuses = select("HTTP status", [["", "All statuses"], ...STATUSES.map((v) => [v, v])]);
    const ranges = select("Time range", Object.entries(RANGES));
    const viewStatus = t.span({ className: "studio-log-view-status", role: "status" });
    const viewName = t.input({
        className: "studio-cell-input studio-log-view-name",
        placeholder: "Name this view",
        ariaLabel: "Saved view name",
        maxLength: 60,
    });
    const views = t.select({
        className: "studio-collection-select",
        ariaLabel: "Saved views",
        onchange: () => {
            const index = views.value;
            if (index === "") return;
            const view = saved[Number(index)];
            if (view) {
                viewName.value = view.name;
                display(valid(view));
                apply(String(index));
            }
        },
    });
    function updateViews(selected = "") {
        const options = [["", "Saved views"], ...saved.map((x, i) => [String(i), x.name])];
        views.replaceChildren(...options.map(([value, name]) => new Option(name, value)));
        views.value = selected;
    }
    function display(view) {
        input.value = view.query;
        levels.value = view.level;
        methods.value = view.method;
        statuses.value = view.status;
        ranges.value = view.hours;
    }
    function apply(selected = "") {
        filters = valid({
            query: input.value,
            level: levels.value,
            method: methods.value,
            status: statuses.value,
            hours: ranges.value,
        });
        views.value = selected;
        viewStatus.textContent = "";
        load();
    }
    function persist(next, msg, selected = "") {
        try {
            localStorage.setItem(key, JSON.stringify(next));
            saved = next;
            updateViews(selected);
            viewStatus.textContent = msg;
        } catch {
            viewStatus.textContent = "This browser did not let Studio save views.";
        }
    }
    function saveView() {
        const name = viewName.value.trim();
        if (!name) {
            viewStatus.textContent = "Enter a view name.";
            viewName.focus();
            return;
        }
        if (saved.some((x) => x.name === name)) {
            viewStatus.textContent = "That name already exists. Choose another name.";
            return;
        }
        if (saved.length >= 30) {
            viewStatus.textContent = "Delete a view before saving another (30 maximum).";
            return;
        }
        apply();
        persist([...saved, { ...filters, name }], "View saved in this browser.", String(saved.length));
    }
    function deleteView() {
        if (views.value === "") {
            viewStatus.textContent = "Choose a saved view to delete.";
            return;
        }
        const index = Number(views.value);
        persist(saved.filter((_, i) => i !== index), "View deleted.");
        viewName.value = "";
    }
    display(initial);
    updateViews();
    return t.div(
        {
            className: "studio-table studio-logs",
            onmount: () => {
                active = true;
                load();
            },
            onunmount: () => {
                active = false;
                clearInterval(refreshTimer);
                app.pb.cancelRequest("studio-logs-list");
                app.pb.cancelRequest("studio-logs-stats");
            },
        },
        t.div(
            { className: "studio-toolbar studio-log-controls" },
            t.span({ className: "studio-toolbar-title" }, "Logs"),
            input,
            t.button({ type: "button", className: "btn btn-sm outline", onclick: () => apply() }, "Apply"),
            levels,
            methods,
            statuses,
            ranges,
            t.button({
                type: "button",
                className: "btn btn-sm outline",
                onclick: () => load(),
                title: "Refresh",
                ariaLabel: "Refresh logs",
            }, t.i({ className: "ri-refresh-line", ariaHidden: true })),
            t.button(
                {
                    type: "button",
                    className: () =>
                        `btn btn-sm studio-log-live ${data.autoRefresh ? "studio-run-btn" : "transparent secondary"}`,
                    title: "Refreshes every five seconds while this tab is visible",
                    onclick: () => setAutoRefresh(!data.autoRefresh),
                },
                t.i({ className: "ri-pulse-line", ariaHidden: true }),
                () => data.autoRefresh ? "Pause live tail" : "Start live tail",
            ),
        ),
        t.div(
            { className: "studio-toolbar studio-log-views" },
            views,
            viewName,
            t.button({
                type: "button",
                className: "btn btn-sm outline",
                onclick: saveView,
                title: "Saved in this browser. Don't save search filters containing secrets.",
            }, "Save view"),
            t.button({ type: "button", className: "btn btn-sm secondary", onclick: deleteView }, "Delete view"),
            viewStatus,
        ),
        t.div(
            { className: "studio-sql-error", hidden: () => !data.errorMsg },
            () => t.span({}, data.errorMsg),
        ),
        t.div(
            { className: "studio-log-summary" },
            t.div(
                { className: "studio-log-summary-title" },
                t.strong({}, "Matching logs per hour"),
                t.span(
                    { className: "txt-hint studio-log-count" },
                    () => data.total == null ? "" : `Showing ${data.logs.length} of ${data.total} matching logs`,
                ),
            ),
            () => histogram(),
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
