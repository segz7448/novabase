// NovaBase Studio: Product analytics screen. Daily visitors chart, top
// events and pages, an ordered funnel builder, and weekly retention.

export function analytics() {
    const api = (path, opts) =>
        app.pb.send("/api/novabase/analytics" + path, Object.assign({ requestKey: null }, opts || {}));

    // ---- overview ----
    const range = t.select(
        { className: "studio-input", ariaLabel: "Range", style: "max-width:10rem;" },
        t.option({ value: "7" }, "7 days"),
        t.option({ value: "14", selected: true }, "14 days"),
        t.option({ value: "30" }, "30 days"),
    );
    const chart = t.div({ style: "display:flex;align-items:flex-end;gap:4px;height:120px;margin:.6rem 0;" });
    const summary = t.p({ className: "txt-hint" });
    const eventsWrap = t.div({});
    const pagesWrap = t.div({});

    function bars(el, rows, value, label) {
        el.textContent = "";
        if (!rows.length) {
            el.append(t.p({ className: "txt-hint" }, "No data yet."));
            return;
        }
        const max = Math.max(...rows.map(value), 1);
        for (const r of rows) {
            const h = Math.max(4, Math.round((value(r) / max) * 100));
            el.append(
                t.div({
                    title: `${label(r)}: ${value(r)}`,
                    style:
                        `flex:1;height:${h}%;background:var(--primary,#7c5cff);border-radius:3px 3px 0 0;min-width:6px;`,
                }),
            );
        }
    }

    function table(el, cols, rows, empty) {
        el.textContent = "";
        if (!rows.length) {
            el.append(t.p({ className: "txt-hint" }, empty));
            return;
        }
        el.append(
            t.div(
                { className: "nb-table-wrap" },
                t.table(
                    { className: "nb-table" },
                    t.thead({}, t.tr({}, ...cols.map((c) => t.th({}, c)))),
                    t.tbody({}, ...rows.map((r) => t.tr({}, ...r.map((cell) => t.td({}, String(cell)))))),
                ),
            ),
        );
    }

    async function loadOverview() {
        try {
            const r = await api("/overview?days=" + range.value);
            summary.textContent = `${r.visitors} unique visitor(s) in the last ${range.value} days.`;
            bars(chart, r.days, (d) => d.visitors, (d) => d.day);
            table(eventsWrap, ["Event", "Count"], r.topEvents.map((x) => [x.name, x.events]), "No events yet.");
            table(
                pagesWrap,
                ["Page", "Views", "Visitors"],
                r.topPages.map((x) => [x.name, x.events, x.visitors]),
                "No page data yet.",
            );
        } catch (err) {
            summary.textContent = err?.response?.message || "Could not load analytics.";
        }
    }
    range.onchange = loadOverview;

    // ---- funnel ----
    const stepsInput = t.input({
        className: "studio-input",
        ariaLabel: "Funnel steps",
        placeholder: "page.view, signup.start, signup.finish",
    });
    const funnelOut = t.div({});
    const runFunnel = t.button({ type: "button", className: "btn btn-primary" }, "Run funnel");
    runFunnel.onclick = async () => {
        const steps = stepsInput.value.split(",").map((s) => s.trim()).filter(Boolean);
        if (steps.length < 2) {
            funnelOut.textContent = "";
            funnelOut.append(t.p({ className: "txt-hint" }, "Enter at least two comma-separated event names."));
            return;
        }
        try {
            const r = await api("/funnel", { method: "POST", body: { steps, days: Number(range.value) } });
            table(
                funnelOut,
                ["Step", "Visitors", "From start", "From previous"],
                r.steps.map((
                    s,
                ) => [s.event, s.visitors, s.fromFirstPct.toFixed(1) + "%", s.fromPrevPct.toFixed(1) + "%"]),
                "No matching visitors.",
            );
        } catch (err) {
            funnelOut.textContent = "";
            funnelOut.append(t.p({ className: "txt-hint" }, err?.response?.message || "Could not compute the funnel."));
        }
    };

    // ---- retention ----
    const retentionWrap = t.div({});
    async function loadRetention() {
        try {
            const r = await api("/retention?weeks=8");
            if (!r.cohorts.length) {
                retentionWrap.append(t.p({ className: "txt-hint" }, "No cohorts yet."));
                return;
            }
            const maxCols = Math.max(...r.cohorts.map((c) => c.returning.length));
            table(
                retentionWrap,
                [
                    "Cohort week",
                    "New",
                    ...Array.from({ length: maxCols }, (_, i) => (i == 0 ? "Same week" : `+${i} week`)),
                ],
                r.cohorts.map((c) => [c.week, c.new, ...c.returning]),
                "No cohorts yet.",
            );
        } catch (err) {
            retentionWrap.append(t.p({ className: "txt-hint" }, err?.response?.message || "Could not load retention."));
        }
    }

    loadOverview();
    loadRetention();

    return t.div(
        {},
        t.section(
            { className: "studio-settings-card" },
            t.h3({}, "Product analytics"),
            t.p(
                { className: "txt-hint" },
                "Privacy-friendly analytics: anonymous visitor ids, no cookies, no IP storage. Apps send events to POST /api/novabase/analytics/event, or use the module at /_/novabase/analytics.mjs for automatic page views. Raw events are kept 90 days.",
            ),
            t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, "Range"), range),
            summary,
            chart,
        ),
        t.section(
            { className: "studio-settings-card" },
            t.h3({}, "Top events"),
            eventsWrap,
            t.h3({}, "Top pages"),
            pagesWrap,
        ),
        t.section(
            { className: "studio-settings-card" },
            t.h3({}, "Funnel"),
            t.p(
                { className: "txt-hint" },
                "Comma-separated event names in order. A step counts a visitor only after their previous step.",
            ),
            t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, "Steps"), stepsInput),
            runFunnel,
            funnelOut,
        ),
        t.section(
            { className: "studio-settings-card" },
            t.h3({}, "Weekly retention"),
            retentionWrap,
        ),
    );
}
