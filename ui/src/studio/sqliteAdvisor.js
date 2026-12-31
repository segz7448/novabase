export function sqliteAdvisor() {
    const status = t.p({ role: "status", className: "studio-settings-status" });
    const results = t.div({ className: "studio-monitor-list", ariaLive: "polite" });
    const refresh = t.button({ type: "button", className: "btn outline", onclick: load }, "Refresh report");
    const labels = {
        scan: "Full scan on probe",
        sort: "Temporary sort on probe",
        indexed: "Index used on probe",
        unavailable: "Plan unavailable",
    };
    async function load() {
        refresh.disabled = true;
        status.textContent = "Reading recent samples...";
        try {
            const report = await app.pb.send("/api/novabase/sqlite-advisor", { method: "GET", requestKey: null });
            status.textContent = !report.enabled
                ? "Off. Set NOVABASE_SQLITE_ADVISOR=1 and restart the server to start sampling."
                : `${report.findings.length} filter patterns with at least ${report.minimum} completed reads.`
                    + (report.dropped ? ` ${report.dropped} reads skipped because the group limit was reached.` : "");
            results.replaceChildren(
                ...report.findings.map(f =>
                    t.article(
                        { className: "studio-obs-card studio-monitor-card" },
                        t.strong(
                            {},
                            `${f.collection}.${f.field}${
                                f.sortField ? ` sorted by ${f.sortField} ${f.direction}` : ""
                            }`,
                        ),
                        t.p(
                            {},
                            `${labels[f.status] || "Plan unavailable"} · ${f.count} reads · p95 ${
                                (f.p95Micros / 1000).toFixed(2)
                            } ms (${f.sample} recent reads)`,
                        ),
                        f.suggestion
                            ? t.div(
                                {},
                                t.p(
                                    { className: "txt-hint" },
                                    "Candidate index. Review with a representative workload before applying.",
                                ),
                                t.pre({}, f.suggestion),
                            )
                            : "",
                    )
                ),
            );
        } catch (e) {
            results.replaceChildren();
            status.textContent = e?.response?.message || "Could not read the SQLite advisor report.";
        } finally {
            refresh.disabled = false;
        }
    }
    load();
    return t.div(
        { className: "studio-content" },
        t.h3({}, "SQLite performance advisor"),
        t.p(
            { className: "txt-hint" },
            "Samples completed SQLite reads. Plans are checked on a representative filter and sort probe, not the full original query. Nothing is applied automatically.",
        ),
        refresh,
        status,
        results,
    );
}
