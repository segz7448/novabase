// NovaBase Studio: Sessions screen. Superusers see every tracked session
// and can revoke any of them; the table marks the current session.

export function sessionsAdmin() {
    const filter = t.input({
        className: "studio-input",
        ariaLabel: "Filter by record id",
        placeholder: "record id (optional)",
    });
    const refresh = t.button({ type: "button", className: "btn btn-primary" }, "Refresh");
    const status = t.p({ role: "status" });
    const listWrap = t.div({});

    async function load() {
        refresh.disabled = true;
        status.textContent = "";
        try {
            const qs = filter.value.trim() ? "?record=" + encodeURIComponent(filter.value.trim()) : "";
            const data = await app.pb.send("/api/sessions/admin" + qs, { requestKey: null });
            render(data.items || []);
        } catch (err) {
            status.textContent = err?.response?.message || err?.message || "Could not load sessions.";
        } finally {
            refresh.disabled = false;
        }
    }

    function render(items) {
        listWrap.textContent = "";
        if (!items.length) {
            listWrap.append(t.p({ className: "txt-hint" }, "No sessions recorded yet."));
            return;
        }
        listWrap.append(
            t.div(
                { className: "nb-table-wrap" },
                t.table(
                    { className: "nb-table" },
                    t.thead(
                        {},
                        t.tr(
                            {},
                            t.th({}, "Record"),
                            t.th({}, "Collection"),
                            t.th({}, "IP"),
                            t.th({}, "Agent"),
                            t.th({}, "Created"),
                            t.th({}, "Expires"),
                            t.th({}, "State"),
                            t.th({}, ""),
                        ),
                    ),
                    t.tbody(
                        {},
                        ...items.map((s) => {
                            const revokeBtn = t.button(
                                { type: "button", className: "btn btn-sm transparent", disabled: s.revoked },
                                s.revoked ? "Revoked" : "Revoke",
                            );
                            revokeBtn.onclick = async () => {
                                revokeBtn.disabled = true;
                                try {
                                    await app.pb.send("/api/sessions/admin/" + s.id, {
                                        method: "DELETE",
                                        requestKey: null,
                                    });
                                    load();
                                } catch (err) {
                                    status.textContent = err?.response?.message || err?.message || "Revoke failed.";
                                }
                            };
                            return t.tr(
                                {},
                                t.td({}, s.record),
                                t.td({}, s.collection),
                                t.td({}, s.ip || "-"),
                                t.td({}, (s.agent || "-").slice(0, 40)),
                                t.td({}, String(s.created || "").slice(0, 19)),
                                t.td({}, String(s.expires || "").slice(0, 19)),
                                t.td({}, s.revoked ? "revoked" : "active"),
                                t.td({}, revokeBtn),
                            );
                        }),
                    ),
                ),
            ),
        );
    }

    refresh.onclick = load;
    load();

    return t.div(
        {},
        t.section(
            { className: "studio-settings-card" },
            t.h3({}, "Sessions"),
            t.p(
                { className: "txt-hint" },
                "Every login is recorded server-side and its token carries the session id; token refreshes keep the same session. Revoking a session rejects all of its tokens on the next request. Endpoints: GET/DELETE /api/sessions (own), GET/DELETE /api/sessions/admin (superuser). Module: /_/novabase/sessions.mjs.",
            ),
            t.div(
                { style: "display:flex;gap:.5rem;align-items:end;margin:.45rem 0;" },
                t.label({ style: "display:grid;gap:.25rem;flex:1;" }, t.span({}, "Filter by record id"), filter),
                refresh,
            ),
            status,
        ),
        t.section({ className: "studio-settings-card" }, t.h3({}, "Tracked sessions"), listWrap),
    );
}
