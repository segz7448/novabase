// NovaBase Studio: Record history and drafts screen.

export function revisions() {
    const api = (path, opts) => app.pb.send(path, Object.assign({ requestKey: null }, opts || {}));
    const state = { collections: [] };

    const collection = t.select({ className: "studio-input", ariaLabel: "Collection" });
    const record = t.input({ className: "studio-input", ariaLabel: "Record ID", placeholder: "Exact record ID" });
    const output = t.p({ role: "status" });
    const rulesWrap = t.div({});
    const draftsWrap = t.div({});
    const historyWrap = t.div({});
    const draftData = t.textarea({
        className: "studio-input",
        ariaLabel: "Draft data",
        rows: 4,
        placeholder: "{\"title\":\"…\",\"body\":\"…\"}",
    });
    const draftRecord = t.input({
        className: "studio-input",
        ariaLabel: "Target record (optional)",
        placeholder: "Leave empty for a new record",
    });
    const saveDraft = t.button({ type: "button", className: "btn btn-primary" }, "Save draft");

    async function loadCollections() {
        const r = await api("/api/collections?perPage=200");
        state.collections = (r.items || []).filter((c) => c.type == "base" && !c.system);
        collection.textContent = "";
        for (const c of state.collections) {
            collection.append(t.option({ value: c.name }, c.name));
        }
        loadRules();
        loadDrafts();
    }
    collection.onchange = () => {
        loadDrafts();
        historyWrap.textContent = "";
    };

    async function loadRules() {
        rulesWrap.textContent = "";
        try {
            const r = await api("/api/novabase/revisions/rules");
            const tracked = r.items.map((x) => x.collection);
            const on = tracked.includes(collection.value);
            const toggle = t.button(
                { type: "button", className: "btn transparent" },
                on ? "Stop tracking" : "Track history",
            );
            toggle.onclick = async () => {
                toggle.disabled = true;
                try {
                    if (on) {
                        await api("/api/novabase/revisions/rules", {
                            method: "DELETE",
                            body: { collection: collection.value },
                        });
                    } else {
                        await api("/api/novabase/revisions/rules", {
                            method: "PUT",
                            body: { collection: collection.value },
                        });
                    }
                    loadRules();
                } catch (err) {
                    output.textContent = err?.response?.message || "Could not update.";
                }
            };
            rulesWrap.append(
                t.p(
                    { className: "txt-hint" },
                    on
                        ? `${collection.value} is tracked: every create, update and delete keeps a snapshot (last 50 per record).`
                        : `${collection.value} is not tracked. `,
                ),
                toggle,
            );
        } catch (err) {
            rulesWrap.append(t.p({ className: "txt-hint" }, err?.response?.message || "Could not load rules."));
        }
    }

    async function loadDrafts() {
        draftsWrap.textContent = "";
        try {
            const r = await api("/api/novabase/revisions/drafts/" + encodeURIComponent(collection.value));
            if (!r.items.length) {
                draftsWrap.append(t.p({ className: "txt-hint" }, "No drafts."));
                return;
            }
            for (const d of r.items) {
                const publish = t.button({ type: "button", className: "btn btn-primary" }, "Publish");
                publish.onclick = async () => {
                    publish.disabled = true;
                    try {
                        const res = await api(
                            `/api/novabase/revisions/drafts/${encodeURIComponent(collection.value)}/${d.id}/publish`,
                            { method: "POST", body: {} },
                        );
                        output.textContent = `Published as record ${res.published}.`;
                        loadDrafts();
                    } catch (err) {
                        output.textContent = err?.response?.message || "Publish failed.";
                        publish.disabled = false;
                    }
                };
                const del = t.button({ type: "button", className: "btn transparent" }, "Delete");
                del.onclick = async () => {
                    del.disabled = true;
                    await api(`/api/novabase/revisions/drafts/${encodeURIComponent(collection.value)}/${d.id}`, {
                        method: "DELETE",
                    });
                    loadDrafts();
                };
                const short = JSON.stringify(d.data);
                draftsWrap.append(
                    t.div(
                        { className: "studio-settings-card", style: "margin-top:.6rem;" },
                        t.p(
                            {},
                            t.strong({}, d.record ? `Update of ${d.record}` : "New record"),
                            ` — updated ${new Date(d.updatedMs).toLocaleString()}`,
                        ),
                        t.pre(
                            { style: "white-space:pre-wrap;word-break:break-all;font-size:.8rem;" },
                            short.length > 300 ? short.slice(0, 300) + "…" : short,
                        ),
                        t.div({ style: "display:flex;gap:.5rem;" }, publish, del),
                    ),
                );
            }
        } catch (err) {
            draftsWrap.append(t.p({ className: "txt-hint" }, err?.response?.message || "Could not load drafts."));
        }
    }

    saveDraft.onclick = async () => {
        let data;
        try {
            data = JSON.parse(draftData.value);
        } catch (err) {
            output.textContent = "Draft data must be a JSON object.";
            return;
        }
        saveDraft.disabled = true;
        try {
            await api("/api/novabase/revisions/drafts/" + encodeURIComponent(collection.value) + "/new", {
                method: "PUT",
                body: { record: draftRecord.value.trim(), data },
            });
            output.textContent = "Draft saved. The live collection is untouched.";
            draftData.value = "";
            draftRecord.value = "";
            loadDrafts();
        } catch (err) {
            output.textContent = err?.response?.message || "Could not save the draft.";
        } finally {
            saveDraft.disabled = false;
        }
    };

    const showHistory = t.button({ type: "button", className: "btn transparent" }, "Show history");
    showHistory.onclick = async () => {
        historyWrap.textContent = "";
        if (!record.value.trim()) return;
        try {
            const r = await api(
                `/api/novabase/revisions/history/${encodeURIComponent(collection.value)}/${
                    encodeURIComponent(record.value.trim())
                }?limit=20`,
            );
            if (!r.items.length) {
                historyWrap.append(
                    t.p({ className: "txt-hint" }, "No snapshots for this record. Is the collection tracked?"),
                );
                return;
            }
            for (const rev of r.items) {
                const restore = t.button({ type: "button", className: "btn transparent" }, "Restore");
                restore.onclick = async () => {
                    if (
                        !window.confirm(`Restore ${collection.value}/${record.value.trim()} to version ${rev.version}?`)
                    ) return;
                    restore.disabled = true;
                    try {
                        await api(
                            `/api/novabase/revisions/restore/${encodeURIComponent(collection.value)}/${
                                encodeURIComponent(record.value.trim())
                            }/${rev.version}`,
                            { method: "POST", body: {} },
                        );
                        output.textContent = `Restored to version ${rev.version}.`;
                    } catch (err) {
                        output.textContent = err?.response?.message || "Restore failed.";
                    }
                };
                const short = JSON.stringify(rev.data);
                historyWrap.append(
                    t.div(
                        { className: "studio-settings-card", style: "margin-top:.6rem;" },
                        t.p(
                            {},
                            t.strong({}, `v${rev.version} — ${rev.op}`),
                            ` — ${new Date(rev.createdMs).toLocaleString()} — `,
                            restore,
                        ),
                        t.pre(
                            { style: "white-space:pre-wrap;word-break:break-all;font-size:.8rem;" },
                            short.length > 300 ? short.slice(0, 300) + "…" : short,
                        ),
                    ),
                );
            }
        } catch (err) {
            historyWrap.append(t.p({ className: "txt-hint" }, err?.response?.message || "Could not load history."));
        }
    };

    loadCollections();

    return t.div(
        {},
        t.section(
            { className: "studio-settings-card" },
            t.h3({}, "Record history and drafts"),
            t.p(
                { className: "txt-hint" },
                "Tracked collections snapshot every create, update and delete; restore any version, even of a deleted record. Drafts live outside the live collection until published, so edits stay hidden.",
            ),
            t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, "Collection"), collection),
            rulesWrap,
        ),
        t.section(
            { className: "studio-settings-card" },
            t.h3({}, "New draft"),
            t.label(
                { style: "display:grid;gap:.25rem;margin:.45rem 0;" },
                t.span({}, "Target record (empty = new record)"),
                draftRecord,
            ),
            t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, "Data (JSON)"), draftData),
            saveDraft,
            output,
            t.h3({}, "Drafts"),
            draftsWrap,
        ),
        t.section(
            { className: "studio-settings-card" },
            t.h3({}, "History"),
            t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, "Record ID"), record),
            showHistory,
            historyWrap,
        ),
    );
}
