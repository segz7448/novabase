import { logMonitors } from "@/studio/logMonitors";

// NovaBase Studio: Observability overview. Stat cards + request chart +
// service health grid computed from the real logs API (/api/logs/stats
// hourly buckets and the latest request logs).

const RANGES = [
    { key: "1h", label: "Last hour", ms: 3600e3 },
    { key: "24h", label: "Last 24 hours", ms: 24 * 3600e3 },
    { key: "7d", label: "Last 7 days", ms: 7 * 24 * 3600e3 },
];

const SERVICES = [
    { key: "data", label: "Data API", test: (u) => /\/api\/collections\/(?!.*auth-)/.test(u) },
    {
        key: "auth",
        label: "Auth",
        test: (u) => /\/api\/collections\/[^/]+\/(auth-|request-|confirm-|impersonate)/.test(u),
    },
    { key: "storage", label: "Storage", test: (u) => /\/api\/files\//.test(u) },
    { key: "realtime", label: "Realtime", test: (u) => /\/api\/realtime/.test(u) },
    { key: "backups", label: "Backups", test: (u) => /\/api\/backups/.test(u) },
    { key: "settings", label: "Admin", test: (u) => /\/api\/(settings|collections$|logs|crons)/.test(u) },
];

function dateStr(ms) {
    return new Date(ms).toISOString().replace("T", " ").slice(0, 19);
}

function pct(n, d) {
    return d ? ((n / d) * 100).toFixed(1) + "%" : "0%";
}

function chartSvg(series, color) {
    const W = 760, H = 140, P = 6;
    const max = Math.max(1, ...series.map((s) => s.total));
    const n = series.length;
    if (!n) return "";
    const x = (i) => P + (n == 1 ? 0 : (i * (W - 2 * P)) / (n - 1));
    const y = (v) => H - P - (v / max) * (H - 2 * P);
    const pts = series.map((s, i) => `${x(i).toFixed(1)},${y(s.total).toFixed(1)}`);
    const area = `M${x(0)},${H - P} L${pts.join(" L")} L${x(n - 1)},${H - P} Z`;
    return `<svg viewBox="0 0 ${W} ${H}" width="100%" height="${H}" preserveAspectRatio="none" role="img" aria-label="Requests over time">
<defs><linearGradient id="obsg" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="${color}" stop-opacity=".45"/><stop offset="1" stop-color="${color}" stop-opacity="0"/></linearGradient></defs>
<path d="${area}" fill="url(#obsg)"/><polyline points="${
        pts.join(" ")
    }" fill="none" stroke="${color}" stroke-width="1.6"/></svg>`;
}

export function observability() {
    const state = { range: "24h", logs: [], stats: [], loaded: false, error: "" };
    let container = null;
    let statusEl = null;
    let request = 0;

    function setStatus(msg, kind) {
        if (statusEl) {
            statusEl.textContent = msg || "";
            statusEl.className = "studio-settings-status " + (kind || "");
        }
    }

    async function load() {
        const r = RANGES.find((x) => x.key == state.range) || RANGES[1];
        const id = ++request;
        const now = Date.now();
        const since = dateStr(now - r.ms);
        setStatus("Loading...");
        try {
            const [stats, list] = await Promise.all([
                app.pb.logs.getStats({ filter: `created >= "${since}"`, requestKey: null }),
                app.pb.logs.getList(1, 500, { filter: `created >= "${since}"`, sort: "-@rowid", requestKey: null }),
            ]);
            if (id !== request) return;
            const hour = 3600000;
            const last = Math.floor(now / hour) * hour;
            const totals = new Map(
                (stats || []).map(({ date, total }) => [Date.parse(String(date).replace(" ", "T")), total]),
            );
            state.stats = Array.from({ length: r.ms / hour + 1 }, (_, i) => {
                const time = last - r.ms + i * hour;
                return { date: new Date(time).toISOString(), total: totals.get(time) || 0 };
            });
            state.logs = list.items || [];
            state.total = list.totalItems ?? state.logs.length;
            state.loaded = true;
            setStatus("");
        } catch (err) {
            if (id !== request) return;
            state.loaded = false;
            state.error = "Unable to load this range.";
            setStatus("Load failed: " + (err?.response?.message || err?.message || err), "err");
        }
        render();
    }

    function compute() {
        const logs = state.logs;
        let e4 = 0, e5 = 0, sum = 0, cnt = 0;
        const times = [];
        const svc = {};
        for (const s of SERVICES) svc[s.key] = { total: 0, err: 0 };
        for (const l of logs) {
            const d = l.data || {};
            const st = Number(d.status) || 0;
            if (st >= 500) e5++;
            else if (st >= 400) e4++;
            if (d.execTime !== undefined) {
                sum += Number(d.execTime) || 0;
                cnt++;
                times.push(Number(d.execTime) || 0);
            }
            const url = String(d.url || "");
            const s = SERVICES.find((x) => x.test(url));
            if (s) {
                svc[s.key].total++;
                if (st >= 400) svc[s.key].err++;
            }
        }
        times.sort((a, b) => a - b);
        const p95 = times.length ? times[Math.min(times.length - 1, Math.floor(times.length * 0.95))] : 0;
        const reqTotal = state.stats.reduce((a, s) => a + (s.total || 0), 0);
        return { e4, e5, avg: cnt ? sum / cnt : 0, p95, svc, reqTotal, sample: logs.length };
    }

    function statCard(name, value, sub, cls) {
        const c = t.div(
            { className: "studio-obs-card " + (cls || "") },
            t.div({ className: "studio-obs-label" }, name),
            t.div({ className: "studio-obs-value" }, value),
            t.div({ className: "studio-obs-sub" }, sub || ""),
        );
        c.setAttribute("data-stat", name);
        return c;
    }

    function render() {
        if (!container) return;
        if (!state.loaded) {
            container.replaceChildren(t.p({ className: "txt-hint" }, state.error || "Loading..."));
            return;
        }
        const m = compute();
        const errTotal = m.e4 + m.e5;
        const chart = t.div({ className: "studio-obs-chart" });
        chart.innerHTML = m.reqTotal
            ? chartSvg(state.stats, "var(--studioAccent)")
            : "<div class=\"studio-empty\">No requests in this range</div>";
        const maxReq = Math.max(0, ...state.stats.map((x) => x.total || 0));
        const fmt = (d) => String(d).replace("T", " ").replace(/\.\d+Z?$/, "").slice(5, 16);
        const st = state.stats;
        const xl = m.reqTotal
            ? [
                ...new Set([
                    fmt(st[0].date),
                    fmt(st[Math.floor((st.length - 1) / 2)].date),
                    fmt(st[st.length - 1].date),
                ]),
            ]
            : [];
        const chartWrap = t.div(
            { className: "studio-obs-chart-wrap" },
            t.div({ className: "studio-obs-yaxis" }, t.span({}, String(maxReq) + " req/h"), t.span({}, "0")),
            t.div(
                { className: "studio-obs-plot" },
                chart,
                t.div({ className: "studio-obs-xaxis" }, ...xl.map((x) => t.span({}, x + " UTC"))),
            ),
        );

        const grid = t.div(
            { className: "studio-obs-svc-grid" },
            ...SERVICES.map((s) => {
                const v = m.svc[s.key];
                const el = t.div(
                    { className: "studio-obs-svc" },
                    t.div({ className: "studio-obs-svc-name" }, s.label),
                    t.div({ className: "studio-obs-svc-count" }, String(v.total) + " requests"),
                    v.total
                        ? t.div(
                            { className: "studio-obs-svc-err " + (v.err ? "bad" : "good") },
                            pct(v.err, v.total) + " errors",
                        )
                        : t.div({ className: "studio-obs-svc-err idle" }, "No traffic in sample, health not verified"),
                );
                el.setAttribute("data-service", s.key);
                return el;
            }),
        );

        container.replaceChildren(
            t.div(
                { className: "studio-obs-cards" },
                statCard("Requests", String(m.reqTotal), "all logged in range"),
                statCard(
                    "Errors",
                    String(errTotal),
                    `${m.e4} client (4xx), ${m.e5} server (5xx), latest ${m.sample}`,
                    errTotal ? "warn" : "",
                ),
                statCard("Error rate", pct(errTotal, m.sample), `of latest ${m.sample} requests`),
                statCard("Avg latency", m.avg.toFixed(1) + " ms", "mean exec time"),
                statCard("p95 latency", m.p95.toFixed(1) + " ms", "95th percentile"),
            ),
            t.div(
                { className: "studio-settings-card studio-obs-panel" },
                t.h3({ className: "studio-settings-title" }, "Requests over time"),
                t.p({ className: "studio-settings-desc" }, "Hourly request counts from the logs stats endpoint."),
                m.reqTotal ? chartWrap : chart,
            ),
            t.div(
                { className: "studio-settings-card studio-obs-panel" },
                t.h3({ className: "studio-settings-title" }, "Service health"),
                t.p(
                    { className: "studio-settings-desc" },
                    `Grouped by API area from the latest ${m.sample} logged requests in range (latency and error figures use this sample).`,
                ),
                grid,
            ),
        );
    }

    const select = t.select({
        className: "studio-input studio-settings-select studio-obs-range",
        onchange: (e) => {
            state.range = e.target.value;
            load();
        },
    });
    for (const r of RANGES) {
        const o = t.option({ value: r.key }, r.label);
        if (r.key == state.range) o.selected = true;
        select.appendChild(o);
    }

    container = t.div({ className: "studio-obs-body" });
    statusEl = t.div({ className: "studio-settings-status" });

    return t.div(
        { className: "studio-section studio-observability", onmount: () => load() },
        t.div(
            { className: "studio-toolbar" },
            t.h2({ className: "studio-heading" }, "Observability"),
            select,
            t.button(
                {
                    type: "button",
                    className: "btn transparent studio-obs-refresh",
                    title: "Refresh",
                    onclick: () => load(),
                },
                t.i({ className: "ri-refresh-line", ariaHidden: true }),
            ),
            statusEl,
        ),
        container,
        logMonitors(),
    );
}
