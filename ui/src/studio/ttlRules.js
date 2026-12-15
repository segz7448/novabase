// NovaBase Studio: Record auto-expiry screen. TTL rules that delete rows
// once a date field is in the past, swept every minute.

export function ttlRules() {
    const api = (path, opts) => app.pb.send(path, Object.assign({ requestKey: null }, opts || {}));
    const state = { collections: [] };

    const collection = t.select({ className: "studio-input", ariaLabel: "Collection" });
    const field = t.select({ className: "studio-input", ariaLabel: "Date field" });
    const add = t.button({ type: "button", className: "btn btn-primary" }, "Add rule");
    const output = t.p({ role: "status" });
    const rulesWrap = t.div({});
    const sweep = t.button({ type: "button", className: "btn transparent" }, "Sweep now");

    async function loadCollections() {
        const r = await api("/api/collections?perPage=200");
        state.collections = (r.items || []).filter((c) => c.type == "base" && !c.system);
        collection.textContent = "";
        for (const c of state.collections) {
            collection.append(t.option({ value: c.name }, c.name));
        }
        loadFields();
    }
    function loadFields() {
        const c = state.collections.find((x) => x.name == collection.value);
        field.textContent = "";
        for (const f of (c?.fields || []).filter((f) => f.type == "date")) {
            field.append(t.option({ value: f.name }, f.name));
        }
    }
    collection.onchange = loadFields;

    add.onclick = async () => {
        if (!collection.value || !field.value) {
            output.textContent = "Pick a collection with a date field.";
            return;
        }
        add.disabled = true;
        try {
            const r = await api("/api/novabase/ttl/rules", {
                method: "PUT",
                body: { collection: collection.value, field: field.value },
            });
            const swept = Object.entries(r.swept || {}).map(([k, v]) => `${k}: ${v} deleted`).join("; ");
            output.textContent = swept ? `Rule saved. Immediate sweep: ${swept}.` : "Rule saved.";
            load();
        } catch (err) {
            output.textContent = err?.response?.message || "Could not save the rule.";
        } finally {
            add.disabled = false;
        }
    };

    sweep.onclick = async () => {
        sweep.disabled = true;
        try {
            const r = await api("/api/novabase/ttl/sweep", { method: "POST", body: {} });
            const swept = Object.entries(r.swept || {}).map(([k, v]) => `${k}: ${v} deleted`).join("; ");
            output.textContent = swept || "Nothing expired.";
        } finally {
            sweep.disabled = false;
        }
    };

    async function load() {
        rulesWrap.textContent = "";
        try {
            const r = await api("/api/novabase/ttl/rules");
            if (!r.items.length) {
                rulesWrap.append(t.p({ className: "txt-hint" }, "No rules yet."));
                return;
            }
            rulesWrap.append(
                t.div(
                    { className: "nb-table-wrap" },
                    t.table(
                        { className: "nb-table" },
                        t.thead(
                            {},
                            t.tr({}, t.th({}, "Collection"), t.th({}, "Date field"), t.th({}, "Since"), t.th({}, "")),
                        ),
                        t.tbody(
                            {},
                            ...r.items.map((rule) => {
                                const del = t.button({ type: "button", className: "btn transparent" }, "Remove");
                                del.onclick = async () => {
                                    del.disabled = true;
                                    try {
                                        await api("/api/novabase/ttl/rules", {
                                            method: "DELETE",
                                            body: { collection: rule.collection, field: rule.field },
                                        });
                                        load();
                                    } catch (err) {
                                        del.textContent = err?.response?.message || "Error";
                                    }
                                };
                                return t.tr(
                                    {},
                                    t.td({}, rule.collection),
                                    t.td({}, rule.field),
                                    t.td({}, new Date(rule.createdMs).toLocaleString()),
                                    t.td({}, del),
                                );
                            }),
                        ),
                    ),
                ),
            );
        } catch (err) {
            rulesWrap.append(t.p({ className: "txt-hint" }, err?.response?.message || "Could not load rules."));
        }
    }

    loadCollections();
    load();

    return t.div(
        {},
        t.section(
            { className: "studio-settings-card" },
            t.h3({}, "Record auto-expiry"),
            t.p(
                { className: "txt-hint" },
                "Rows delete themselves once the chosen date field is in the past: sessions, one-time codes, temporary data. The sweep runs every minute; rows with an empty date are kept. Adding a rule sweeps right away.",
            ),
            t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, "Collection"), collection),
            t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, "Date field"), field),
            t.div({ style: "display:flex;gap:.5rem;" }, add, sweep),
            output,
        ),
        t.section({ className: "studio-settings-card" }, t.h3({}, "Rules"), rulesWrap),
    );
}
