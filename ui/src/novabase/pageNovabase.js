// NovaBase dashboard: overview charts, API keys, agent hooks, audit log, queues.

const TABS = [
    { id: "overview", label: "Overview", icon: "ri-pulse-line" },
    { id: "keys", label: "API keys", icon: "ri-key-2-line" },
    { id: "hooks", label: "Agent hooks", icon: "ri-webhook-line" },
    { id: "audit", label: "Audit log", icon: "ri-history-line" },
    { id: "queues", label: "Queues", icon: "ri-stack-line" },
];

function fmtBytes(n) {
    n = Number(n) || 0;
    const u = ["B", "KB", "MB", "GB"];
    let i = 0;
    while (n >= 1024 && i < u.length - 1) {
        n /= 1024;
        i++;
    }
    return (i ? n.toFixed(1) : n) + " " + u[i];
}

function esc(s) {
    return String(s ?? "").replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", "\"": "&quot;" }[c]));
}

function when(s) {
    if (!s) return "";
    const d = new Date(s.replace(" ", "T"));
    return isNaN(d) ? s : d.toLocaleString();
}

// bars: [{label, v, v2}] -> inline svg string. v2 is drawn in the error color on top.
function barsSvg(points, { w = 640, h = 180, color = "var(--novaViolet)", errColor = "var(--novaPink)" } = {}) {
    const pad = { l: 34, r: 8, t: 8, b: 20 };
    const iw = w - pad.l - pad.r, ih = h - pad.t - pad.b;
    const max = Math.max(3, Math.ceil(Math.max(0, ...points.map((p) => p.v)) / 3) * 3);
    const bw = iw / Math.max(1, points.length);
    let out = `<svg viewBox="0 0 ${w} ${h}" class="nb-chart" role="img">`;
    for (let i = 0; i <= 3; i++) {
        const y = pad.t + ih - (ih * i) / 3;
        out += `<line x1="${pad.l}" x2="${w - pad.r}" y1="${y}" y2="${y}" class="nb-grid"/>`;
        out += `<text x="${pad.l - 4}" y="${y + 3}" text-anchor="end" class="nb-axis">${
            Math.round((max * i) / 3)
        }</text>`;
    }
    points.forEach((p, i) => {
        const bh = (ih * p.v) / max, x = pad.l + i * bw + 1;
        out += `<rect x="${x}" y="${pad.t + ih - bh}" width="${
            Math.max(1, bw - 2)
        }" height="${bh}" rx="2" fill="${color}"><title>${esc(p.label)}: ${p.v}</title></rect>`;
        if (p.v2) {
            const eh = (ih * p.v2) / max;
            out += `<rect x="${x}" y="${pad.t + ih - eh}" width="${
                Math.max(1, bw - 2)
            }" height="${eh}" rx="2" fill="${errColor}"><title>${esc(p.label)}: ${p.v2} errors</title></rect>`;
        }
    });
    const step = Math.max(1, Math.ceil(points.length / 8));
    points.forEach((p, i) => {
        if (i % step === 0 && i * bw < iw - 36) {
            out += `<text x="${pad.l + i * bw}" y="${h - 4}" class="nb-axis">${esc(p.short)}</text>`;
        }
    });
    return out + "</svg>";
}

function linesSvg(series, labels, { w = 640, h = 180 } = {}) {
    const pad = { l: 40, r: 8, t: 8, b: 20 };
    const iw = w - pad.l - pad.r, ih = h - pad.t - pad.b;
    const max = Math.max(1, ...series.flatMap((s) => s.values));
    let out = `<svg viewBox="0 0 ${w} ${h}" class="nb-chart" role="img">`;
    for (let i = 0; i <= 3; i++) {
        const y = pad.t + ih - (ih * i) / 3;
        out += `<line x1="${pad.l}" x2="${w - pad.r}" y1="${y}" y2="${y}" class="nb-grid"/>`;
        out += `<text x="${pad.l - 4}" y="${y + 3}" text-anchor="end" class="nb-axis">${
            ((max * i) / 3).toFixed(1)
        }</text>`;
    }
    const n = Math.max(1, series[0]?.values.length - 1);
    series.forEach((s) => {
        const pts = s.values.map((v, i) =>
            `${(pad.l + (iw * i) / n).toFixed(1)},${(pad.t + ih - (ih * v) / max).toFixed(1)}`
        );
        out += `<polyline fill="none" stroke="${s.color}" stroke-width="2.2" stroke-linejoin="round" points="${
            pts.join(" ")
        }"/>`;
    });
    const step = Math.max(1, Math.ceil(labels.length / 8));
    labels.forEach((l, i) => {
        if (i % step === 0 && (iw * i) / n < iw - 36) {
            out += `<text x="${pad.l + (iw * i) / n}" y="${h - 4}" class="nb-axis">${esc(l)}</text>`;
        }
    });
    return out + "</svg>";
}

function card(label, value, sub) {
    return t.div(
        { className: "nb-stat" },
        t.div({ className: "nb-stat-label" }, label),
        t.div({ className: "nb-stat-value" }, value),
        sub ? t.div({ className: "nb-stat-sub" }, sub) : undefined,
    );
}

function panel(title, ...children) {
    return t.section({ className: "nb-panel" }, t.h6({ className: "nb-panel-title" }, title), ...children);
}

function svgBox(html) {
    return t.div({
        className: "nb-chart-box",
        onmount: (el) => {
            el.innerHTML = html;
        },
    });
}

function table(cols, rows, empty = "Nothing here yet.") {
    return t.div(
        { className: "nb-table-wrap" },
        rows.length
            ? t.table(
                { className: "nb-table" },
                t.thead({}, t.tr({}, ...cols.map((c) => t.th({}, c.label)))),
                t.tbody(
                    {},
                    ...rows.map((r) =>
                        t.tr({}, ...cols.map((c) => t.td({}, c.render ? c.render(r) : String(r[c.key] ?? ""))))
                    ),
                ),
            )
            : t.div({ className: "txt-hint p-sm" }, empty),
    );
}

export function pageNovabase(route) {
    app.store.title = "NovaBase";

    const data = store({
        tab: route.query?.tab?.[0] || "overview",
        loading: false,
        hours: 24,
        stats: null,
        keys: [],
        hooks: [],
        deliveries: [],
        audit: [],
        queues: [],
        guard: null,
        newKey: null,
        keyName: "",
        keyRate: 600,
        keyScopes: "",
        keyCollections: "",
    });

    async function load() {
        data.loading = true;
        try {
            if (data.tab === "overview") {
                data.stats = await app.pb.send(`/api/novabase/stats?hours=${data.hours}`, { method: "GET" });
                data.guard = await app.pb.send("/api/novabase/authguard", { method: "GET" }).catch(() => null);
            } else if (data.tab === "keys") {
                data.keys = (await app.pb.send("/api/novabase/keys", { method: "GET" })).items || [];
            } else if (data.tab === "hooks") {
                data.hooks = (await app.pb.collection("_nb_hooks").getList(1, 100, { sort: "-created" })).items;
                data.deliveries =
                    (await app.pb.collection("_nb_hook_deliveries").getList(1, 30, { sort: "-created" })).items;
            } else if (data.tab === "audit") {
                data.audit = (await app.pb.collection("_nb_audit").getList(1, 50, { sort: "-created" })).items;
            } else if (data.tab === "queues") {
                const q = (await app.pb.send("/api/novabase/queues", { method: "GET" })).queues || {};
                data.queues = Object.entries(q).map(([name, c]) => ({ name, ...c }));
            }
        } catch (err) {
            if (!err.isAbort) app.checkApiError(err);
        }
        data.loading = false;
    }

    function setTab(id) {
        data.tab = id;
        data.newKey = null;
        load();
    }

    async function createKey() {
        if (!data.keyName.trim()) return app.toasts.error("Give the key a name.");
        try {
            const res = await app.pb.send("/api/novabase/keys", {
                method: "POST",
                body: {
                    name: data.keyName.trim(),
                    rate_limit: Number(data.keyRate) || 600,
                    window_seconds: 60,
                    scopes: data.keyScopes,
                    collections: data.keyCollections,
                },
            });
            data.newKey = res.key || res.token || JSON.stringify(res);
            data.keyName = "";
            load();
        } catch (err) {
            app.checkApiError(err);
        }
    }

    async function revokeKey(k) {
        if (!confirm(`Revoke key "${k.name}"? Clients using it stop working immediately.`)) return;
        try {
            await app.pb.send(`/api/novabase/keys/${k.id}`, { method: "DELETE" });
            app.toasts.success("Key revoked.");
            load();
        } catch (err) {
            app.checkApiError(err);
        }
    }

    function overview() {
        const s = data.stats;
        if (!s) return t.div({ className: "txt-hint p-base" }, "Loading...");
        const bs = s.buckets || [];
        const short = (b) => new Date(b.time).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
        const reqPts = bs.map((b) => ({
            label: new Date(b.time).toLocaleString(),
            short: short(b),
            v: b.requests,
            v2: b.errors,
        }));
        const labels = bs.map(short);
        const dbTotal = Object.values(s.db || {}).reduce((a, b) => a + b, 0);
        const maxRows = Math.max(1, ...(s.collections || []).map((c) => c.rows));
        const locked = (data.guard?.entries || []).filter((e) => e.locked);
        return t.div(
            { className: "nb-grid-page" },
            t.div(
                { className: "nb-stats" },
                card("Requests", String(s.totals.requests), `last ${s.hours} h`),
                card("Error rate", s.totals.errorRatePct + "%", `${s.totals.errors} server errors`),
                card("Records", String(s.totals.rows), "in your collections"),
                card("Database", fmtBytes(dbTotal), `data ${fmtBytes(s.db.data)}, logs ${fmtBytes(s.db.logs)}`),
            ),
            panel(
                "Requests per hour",
                s.totals.requests > 0
                    ? svgBox(barsSvg(reqPts))
                    : t.p({ className: "nb-chart-empty" }, "No requests in this time range."),
                t.div(
                    { className: "nb-legend" },
                    t.span({ className: "nb-dot a" }),
                    "requests",
                    t.span({ className: "nb-dot b" }),
                    "5xx errors",
                ),
            ),
            panel(
                "Latency (ms)",
                s.totals.requests > 0
                    ? svgBox(linesSvg([
                        { values: bs.map((b) => b.avgMs), color: "var(--novaViolet)" },
                        { values: bs.map((b) => b.p95Ms), color: "var(--novaPink)" },
                    ], labels))
                    : t.p({ className: "nb-chart-empty" }, "Latency appears after the first request."),
                t.div(
                    { className: "nb-legend" },
                    t.span({ className: "nb-dot a" }),
                    "average",
                    t.span({ className: "nb-dot b" }),
                    "p95",
                ),
            ),
            panel(
                "Rows per collection",
                t.div(
                    { className: "nb-rows" },
                    ...(s.collections || []).slice(0, 12).map((c) =>
                        t.div(
                            { className: "nb-row" },
                            t.span({ className: "nb-row-name" }, c.name),
                            t.span(
                                { className: "nb-row-bar" },
                                t.span({ style: `width:${Math.max(2, (c.rows / maxRows) * 100)}%` }),
                            ),
                            t.span({ className: "nb-row-n" }, String(c.rows)),
                        )
                    ),
                ),
            ),
            panel(
                "Login throttling",
                locked.length
                    ? table([{ label: "IP", key: "ip" }, { label: "Retry in (s)", key: "retryAfter" }, {
                        label: "Strikes",
                        key: "strikes",
                    }], locked)
                    : t.div(
                        { className: "txt-hint" },
                        `No IP is locked out. Limit: ${data.guard?.maxFailures ?? "?"} failed logins per ${
                            Math.round((data.guard?.windowSec ?? 0) / 60)
                        } min.`,
                    ),
            ),
        );
    }

    function keys() {
        return t.div(
            { className: "nb-grid-page" },
            panel(
                "Create a key",
                t.div(
                    { className: "nb-form" },
                    t.input({
                        type: "text",
                        placeholder: "Name, e.g. mobile-app",
                        value: () => data.keyName,
                        oninput: (e) => (data.keyName = e.target.value),
                    }),
                    t.input({
                        type: "number",
                        min: "1",
                        title: "Requests per minute",
                        value: () => data.keyRate,
                        oninput: (e) => (data.keyRate = e.target.value),
                    }),
                    t.input({
                        type: "text",
                        placeholder: "Scopes (optional), e.g. mcp:read",
                        value: () => data.keyScopes,
                        oninput: (e) => (data.keyScopes = e.target.value),
                    }),
                    t.input({
                        type: "text",
                        placeholder: "MCP collection allowlist, e.g. posts,comments",
                        value: () => data.keyCollections,
                        oninput: (e) => (data.keyCollections = e.target.value),
                    }),
                    t.button({ type: "button", className: "btn", onclick: createKey }, "Create"),
                ),
                () =>
                    data.newKey
                        ? t.div(
                            { className: "nb-secret" },
                            t.div({}, "Copy this key now. It is shown once."),
                            t.code({}, data.newKey),
                        )
                        : undefined,
            ),
            panel(
                "Keys",
                () =>
                    table(
                        [
                            { label: "Name", key: "name" },
                            { label: "Prefix", key: "prefix" },
                            { label: "Limit / min", render: (k) => String(k.rate_limit) },
                            { label: "Scopes", render: (k) => k.scopes || "none" },
                            { label: "Last used", render: (k) => when(k.last_used) || "never" },
                            {
                                label: "",
                                render: (k) =>
                                    t.button({
                                        type: "button",
                                        className: "btn sm danger transparent",
                                        onclick: () => revokeKey(k),
                                    }, "Revoke"),
                            },
                        ],
                        data.keys,
                        "No keys yet.",
                    ),
            ),
        );
    }

    function hooks() {
        return t.div(
            { className: "nb-grid-page" },
            panel(
                "Hooks",
                () =>
                    table(
                        [
                            { label: "Name", key: "name" },
                            { label: "Kind", key: "kind" },
                            { label: "Collection", key: "collection" },
                            { label: "Events", render: (h) => [].concat(h.events || []).join(", ") },
                            { label: "On", render: (h) => (h.enabled ? "yes" : "no") },
                        ],
                        data.hooks,
                        "No hooks. Add one in the _nb_hooks collection.",
                    ),
                t.a({ href: "#/collections?collection=_nb_hooks", className: "btn sm secondary m-t-sm" }, "Edit hooks"),
            ),
            panel(
                "Recent deliveries",
                () =>
                    table(
                        [
                            { label: "When", render: (d) => when(d.created) },
                            { label: "Hook", key: "hook" },
                            { label: "Event", key: "event" },
                            {
                                label: "Result",
                                render: (d) => (d.success
                                    ? "ok " + d.status
                                    : "failed " + (d.status || "") + " " + (d.error || "")),
                            },
                            { label: "Tries", key: "attempts" },
                        ],
                        data.deliveries,
                        "No deliveries yet.",
                    ),
            ),
        );
    }

    function audit() {
        return panel(
            "Latest changes",
            () =>
                table(
                    [
                        { label: "When", render: (a) => when(a.created) },
                        { label: "Event", key: "event" },
                        { label: "Collection", key: "collection" },
                        { label: "Record", key: "record" },
                        { label: "Actor", render: (a) => a.actor || "system" },
                        { label: "IP", key: "ip" },
                    ],
                    data.audit,
                    "No audit entries yet.",
                ),
        );
    }

    function queues() {
        return panel(
            "Queues",
            () =>
                table(
                    [
                        { label: "Queue", key: "name" },
                        { label: "Pending", key: "pending" },
                        { label: "Running", key: "running" },
                        { label: "Done", key: "done" },
                        { label: "Dead", key: "dead" },
                    ],
                    data.queues,
                    "No queues yet. Add one in the _nb_queues collection.",
                ),
        );
    }

    function launch(href, icon, title, hint) {
        return t.a(
            { className: "dashboard-launch", href },
            t.i({ className: icon, ariaHidden: true }),
            t.span({}, t.strong({}, title), t.small({}, hint)),
            t.i({ className: "ri-arrow-right-up-line", ariaHidden: true }),
        );
    }

    load();

    return t.div(
        { pbEvent: "pageNovabase", className: "page" },
        t.div(
            { className: "page-content full-height nb-dash" },
            t.div(
                { className: "dashboard-banner" },
                t.div(
                    {},
                    t.div({ className: "dashboard-kicker" }, "NOVABASE / WORKSPACE"),
                    t.h1({}, "Operations overview"),
                    t.p({}, "Watch database activity, manage integrations, and get back to the tools you use most."),
                ),
                t.div({ className: "dashboard-banner-signature", ariaHidden: true }, "N"),
            ),
            t.nav(
                { className: "dashboard-launches", ariaLabel: "Quick links" },
                launch("#/studio/table", "ri-table-2", "Table Editor", "Browse and edit records"),
                launch("#/studio/sql", "ri-terminal-box-line", "SQL Editor", "Query the database"),
                launch("#/studio/observability", "ri-pulse-line", "Observability", "Inspect requests and errors"),
            ),
            t.header(
                { className: "page-header dashboard-metrics-header" },
                t.h2({}, "Instance activity"),
                t.div({ className: "flex-fill" }),
                () =>
                    data.tab === "overview"
                        ? t.select(
                            {
                                className: "nb-select",
                                ariaLabel: "Activity time range",
                                onchange: (e) => {
                                    data.hours = Number(e.target.value);
                                    load();
                                },
                            },
                            ...[[6, "6 hours"], [24, "24 hours"], [72, "3 days"], [168, "7 days"]].map(([v, l]) =>
                                t.option({ value: v, selected: data.hours === v }, l)
                            ),
                        )
                        : undefined,
                app.components.refreshButton({ className: "btn sm transparent secondary circle", onclick: load }),
            ),
            t.div(
                { className: "wrapper m-b-base" },
                t.div(
                    { className: "nb-tabs", role: "group", ariaLabel: "Dashboard views" },
                    ...TABS.map((tb) =>
                        t.button(
                            {
                                type: "button",
                                className: () => `nb-tab ${data.tab === tb.id ? "active" : ""}`,
                                ariaPressed: () => String(data.tab === tb.id),
                                onclick: () => setTab(tb.id),
                            },
                            t.i({ className: tb.icon, ariaHidden: true }),
                            tb.label,
                        )
                    ),
                ),
                () => {
                    switch (data.tab) {
                        case "keys":
                            return keys();
                        case "hooks":
                            return hooks();
                        case "audit":
                            return audit();
                        case "queues":
                            return queues();
                        default:
                            return overview();
                    }
                },
            ),
            t.footer({ className: "page-footer" }, app.components.credits()),
        ),
    );
}
