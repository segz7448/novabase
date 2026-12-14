export function aggregatePreview(collection) {
    const endpoint = "/api/novabase/aggregates/" + encodeURIComponent(collection.name);
    const metrics = t.input({
        className: "studio-input",
        ariaLabel: "Aggregate fields",
        placeholder: "amount,quantity (optional)",
    });
    const filter = t.input({
        className: "studio-input",
        ariaLabel: "Aggregate filter",
        placeholder: "status = 'open' (optional)",
    });
    const result = t.div({ ariaLive: "polite" });
    const run = t.button({ type: "submit", className: "btn btn-primary" }, "Run aggregate preview");
    const form = t.form(
        {
            onsubmit: async e => {
                e.preventDefault();
                run.disabled = true;
                result.replaceChildren(t.p({}, "Running..."));
                try {
                    const query = {};
                    if (metrics.value.trim()) query.metrics = metrics.value.trim();
                    if (filter.value.trim()) query.filter = filter.value.trim();
                    const response = await app.pb.send(endpoint, { method: "GET", query, requestKey: null });
                    result.replaceChildren(
                        t.strong({}, `${response.count} matching records`),
                        ...Object.entries(response.fields).map(([field, v]) =>
                            t.article(
                                { className: "studio-obs-card studio-monitor-card" },
                                t.strong({}, field),
                                t.p(
                                    {},
                                    `Sum ${v.sum} · Average ${v.avg ?? "n/a"} · Min ${v.min ?? "n/a"} · Max ${
                                        v.max ?? "n/a"
                                    }`,
                                ),
                            )
                        ),
                    );
                } catch (e) {
                    result.replaceChildren(t.p({ role: "alert" }, e?.response?.message || "Could not run aggregate."));
                } finally {
                    run.disabled = false;
                }
            },
        },
        t.label({}, "Numeric fields", metrics),
        t.label({}, "Filter", filter),
        run,
    );
    return t.section(
        { className: "studio-settings-card" },
        t.h3({}, "Collection aggregates"),
        t.p(
            { className: "txt-hint" },
            "Preview runs as your Studio superuser. App callers only aggregate records their list rule permits. Numeric metrics require the server's allowlist.",
        ),
        t.code({}, `GET ${endpoint}`),
        form,
        result,
    );
}
