// NovaBase Studio: Crash reports screen. Grouped crash list with counts and
// resolution state, plus a per-group detail view with stack traces.

export function crashReports() {
    const api = (path, opts) =>
        app.pb.send("/api/novabase/crash" + path, Object.assign({ requestKey: null }, opts || {}));
    const when = (ms) => (ms ? new Date(ms).toLocaleString() : "");
    const wrap = t.div({});
    const detail = t.div({});

    function showDetail() {
        detail.textContent = "";
    }

    async function openGroup(id) {
        detail.textContent = "";
        let data;
        try {
            data = await api("/groups/" + encodeURIComponent(id));
        } catch (err) {
            detail.append(t.p({ className: "txt-hint" }, err?.response?.message || "Could not load the group."));
            return;
        }
        const g = data.group;
        const back = t.button({
            type: "button",
            className: "btn transparent",
            onclick: () => {
                showDetail();
                load();
            },
        }, "Back to groups");
        detail.append(
            t.section(
                { className: "studio-settings-card" },
                back,
                t.h3({}, g.message),
                t.p(
                    { className: "txt-hint" },
                    `${g.count} occurrence(s) since ${when(g.firstSeenMs)}. Kind: ${g.kind}. App: ${
                        g.app || "-"
                    }. Status: ${g.status}.`,
                ),
                ...data.events.map((ev) =>
                    t.div(
                        { className: "studio-settings-card", style: "margin-top:.6rem;" },
                        t.p(
                            { className: "txt-hint" },
                            `${when(ev.createdMs)} · ${ev.url || "-"} · ${
                                ev.platform ? ev.platform.slice(0, 60) : "-"
                            } · version ${ev.version || "-"} · reporter ${ev.reporter || "guest"}`,
                        ),
                        t.pre(
                            { style: "white-space:pre-wrap;word-break:break-word;font-size:.8rem;" },
                            ev.stack || "(no stack)",
                        ),
                    )
                ),
            ),
        );
    }

    async function load() {
        wrap.textContent = "";
        let r;
        try {
            r = await api("/groups?limit=50");
        } catch (err) {
            wrap.append(t.p({ className: "txt-hint" }, err?.response?.message || "Could not load crash groups."));
            return;
        }
        if (!r.items.length) {
            wrap.append(t.p({ className: "txt-hint" }, "No crash reports yet."));
            return;
        }
        wrap.append(
            t.div(
                { className: "nb-table-wrap" },
                t.table(
                    { className: "nb-table" },
                    t.thead(
                        {},
                        t.tr(
                            {},
                            t.th({}, "Error"),
                            t.th({}, "Kind"),
                            t.th({}, "App"),
                            t.th({}, "Count"),
                            t.th({}, "Last seen"),
                            t.th({}, "Status"),
                            t.th({}, ""),
                        ),
                    ),
                    t.tbody(
                        {},
                        ...r.items.map((g) => {
                            const toggle = t.button(
                                { type: "button", className: "btn transparent" },
                                g.status == "open" ? "Resolve" : "Reopen",
                            );
                            toggle.onclick = async () => {
                                toggle.disabled = true;
                                try {
                                    await api("/groups/" + encodeURIComponent(g.id), {
                                        method: "PATCH",
                                        body: { status: g.status == "open" ? "resolved" : "open" },
                                    });
                                } finally {
                                    load();
                                }
                            };
                            const del = t.button({ type: "button", className: "btn transparent" }, "Delete");
                            del.onclick = async () => {
                                if (!window.confirm("Delete this group and all its events?")) return;
                                del.disabled = true;
                                try {
                                    await api("/groups/" + encodeURIComponent(g.id), { method: "DELETE" });
                                } finally {
                                    load();
                                }
                            };
                            const open = t.button(
                                { type: "button", className: "btn transparent", onclick: () => openGroup(g.id) },
                                "View",
                            );
                            const short = g.message.length > 70 ? g.message.slice(0, 70) + "…" : g.message;
                            return t.tr(
                                {},
                                t.td({ title: g.message }, short),
                                t.td({}, g.kind),
                                t.td({}, g.app || "-"),
                                t.td({}, String(g.count)),
                                t.td({}, when(g.lastSeenMs)),
                                t.td({}, g.status),
                                t.td({}, open, " ", toggle, " ", del),
                            );
                        }),
                    ),
                ),
            ),
        );
    }

    load();
    return t.div(
        {},
        t.section(
            { className: "studio-settings-card" },
            t.h3({}, "Crash and error reports"),
            t.p(
                { className: "txt-hint" },
                "Apps report errors to POST /api/novabase/crash/report (no login needed, rate limited per IP). The browser module at /_/novabase/crash.mjs captures window errors and unhandled rejections automatically. Reports group by error and stack; a resolved group reopens if the error comes back.",
            ),
        ),
        wrap,
        detail,
    );
}
