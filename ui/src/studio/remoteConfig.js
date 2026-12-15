// NovaBase Studio: Remote config and A/B experiments screen.

export function remoteConfig() {
    const api = (path, opts) => app.pb.send("/api/novabase/rc" + path, Object.assign({ requestKey: null }, opts || {}));

    // ---- configs ----
    const cfgName = t.input({ className: "studio-input", ariaLabel: "Config name", placeholder: "checkout" });
    const cfgValue = t.textarea({
        className: "studio-input",
        ariaLabel: "JSON value",
        rows: 4,
        placeholder: "{\"button\":\"blue\",\"limit\":3}",
    });
    const cfgOut = t.p({ role: "status" });
    const cfgSave = t.button({ type: "button", className: "btn btn-primary" }, "Save config");
    const cfgWrap = t.div({});

    cfgSave.onclick = async () => {
        let value;
        try {
            value = JSON.parse(cfgValue.value);
        } catch (err) {
            cfgOut.textContent = "The value must be valid JSON.";
            return;
        }
        if (!cfgName.value.trim()) return;
        cfgSave.disabled = true;
        try {
            const r = await api("/config/" + encodeURIComponent(cfgName.value.trim()), {
                method: "PUT",
                body: { value },
            });
            cfgOut.textContent = `Saved as version ${r.version}.`;
            cfgName.value = "";
            cfgValue.value = "";
            loadConfigs();
        } catch (err) {
            cfgOut.textContent = err?.response?.message || "Could not save.";
        } finally {
            cfgSave.disabled = false;
        }
    };

    async function loadConfigs() {
        cfgWrap.textContent = "";
        try {
            const r = await api("/configs");
            if (!r.items.length) {
                cfgWrap.append(t.p({ className: "txt-hint" }, "No configs yet."));
                return;
            }
            cfgWrap.append(
                t.div(
                    { className: "nb-table-wrap" },
                    t.table(
                        { className: "nb-table" },
                        t.thead({}, t.tr({}, t.th({}, "Name"), t.th({}, "Version"), t.th({}, "Value"), t.th({}, ""))),
                        t.tbody(
                            {},
                            ...r.items.map((c) => {
                                const rollback = t.button({ type: "button", className: "btn transparent" }, "Rollback");
                                rollback.onclick = async () => {
                                    const v = window.prompt(
                                        `Roll ${c.name} back to which version? (current ${c.version})`,
                                    );
                                    if (!v) return;
                                    try {
                                        await api("/config/" + encodeURIComponent(c.name) + "/rollback", {
                                            method: "POST",
                                            body: { version: Number(v) },
                                        });
                                        loadConfigs();
                                    } catch (err) {
                                        cfgOut.textContent = err?.response?.message || "Rollback failed.";
                                    }
                                };
                                const short = JSON.stringify(c.value);
                                return t.tr(
                                    {},
                                    t.td({}, c.name),
                                    t.td({}, "v" + c.version),
                                    t.td({}, short.length > 60 ? short.slice(0, 60) + "…" : short),
                                    t.td({}, rollback),
                                );
                            }),
                        ),
                    ),
                ),
            );
        } catch (err) {
            cfgWrap.append(t.p({ className: "txt-hint" }, err?.response?.message || "Could not load configs."));
        }
    }

    // ---- experiments ----
    const expName = t.input({
        className: "studio-input",
        ariaLabel: "Experiment name",
        placeholder: "checkout-button",
    });
    const expVariants = t.textarea({
        className: "studio-input",
        ariaLabel: "Variants",
        rows: 5,
        placeholder:
            "[{\"key\":\"control\",\"weight\":50,\"payload\":{\"color\":\"blue\"}},\n {\"key\":\"test\",\"weight\":50,\"payload\":{\"color\":\"red\"}}]",
    });
    const expOut = t.p({ role: "status" });
    const expSave = t.button({ type: "button", className: "btn btn-primary" }, "Save experiment");
    const expWrap = t.div({});

    expSave.onclick = async () => {
        let variants;
        try {
            variants = JSON.parse(expVariants.value);
        } catch (err) {
            expOut.textContent = "Variants must be valid JSON.";
            return;
        }
        if (!expName.value.trim()) return;
        expSave.disabled = true;
        try {
            await api("/experiment/" + encodeURIComponent(expName.value.trim()), { method: "PUT", body: { variants } });
            expOut.textContent = "Saved. Start it from the list below.";
            expName.value = "";
            expVariants.value = "";
            loadExperiments();
        } catch (err) {
            expOut.textContent = err?.response?.message || "Could not save.";
        } finally {
            expSave.disabled = false;
        }
    };

    async function showResults(name, el) {
        el.textContent = "";
        try {
            const r = await api("/experiment/" + encodeURIComponent(name) + "/results");
            el.append(
                t.div(
                    { className: "nb-table-wrap" },
                    t.table(
                        { className: "nb-table" },
                        t.thead({}, t.tr({}, t.th({}, "Variant"), t.th({}, "Assigned"), t.th({}, "Metrics"))),
                        t.tbody(
                            {},
                            ...r.variants.map((v) =>
                                t.tr(
                                    {},
                                    t.td({}, v.variant),
                                    t.td({}, String(v.assigned)),
                                    t.td(
                                        {},
                                        Object.entries(v.metrics).map(([m, n]) =>
                                            `${m}: ${n} (${v.distinctVisitors[m]} visitors)`
                                        ).join("; ")
                                            || "-",
                                    ),
                                )
                            ),
                        ),
                    ),
                ),
            );
        } catch (err) {
            el.append(t.p({ className: "txt-hint" }, err?.response?.message || "Could not load results."));
        }
    }

    async function loadExperiments() {
        expWrap.textContent = "";
        try {
            const r = await api("/experiments");
            if (!r.items.length) {
                expWrap.append(t.p({ className: "txt-hint" }, "No experiments yet."));
                return;
            }
            for (const ex of r.items) {
                const resultsEl = t.div({});
                const setStatus = (status) => async (ev) => {
                    ev.target.disabled = true;
                    try {
                        await api("/experiment/" + encodeURIComponent(ex.name), { method: "PATCH", body: { status } });
                        loadExperiments();
                    } catch (err) {
                        expOut.textContent = err?.response?.message || "Could not update.";
                    }
                };
                const buttons = [];
                if (ex.status != "running") {
                    buttons.push(
                        t.button(
                            { type: "button", className: "btn transparent", onclick: setStatus("running") },
                            ex.status == "paused" ? "Resume" : "Start",
                        ),
                    );
                }
                if (ex.status == "running") {
                    buttons.push(
                        t.button(
                            { type: "button", className: "btn transparent", onclick: setStatus("paused") },
                            "Pause",
                        ),
                    );
                }
                buttons.push(
                    t.button({ type: "button", className: "btn transparent", onclick: setStatus("done") }, "Finish"),
                );
                buttons.push(
                    t.button({
                        type: "button",
                        className: "btn transparent",
                        onclick: () => showResults(ex.name, resultsEl),
                    }, "Results"),
                );
                const vs = ex.variants.map((v) => `${v.key} ${v.weight}%`).join(" vs ");
                expWrap.append(
                    t.div(
                        { className: "studio-settings-card", style: "margin-top:.6rem;" },
                        t.p({}, t.strong({}, ex.name), ` — ${vs} — ${ex.status}`),
                        t.div({ style: "display:flex;gap:.5rem;" }, ...buttons),
                        resultsEl,
                    ),
                );
            }
        } catch (err) {
            expWrap.append(t.p({ className: "txt-hint" }, err?.response?.message || "Could not load experiments."));
        }
    }

    loadConfigs();
    loadExperiments();

    return t.div(
        {},
        t.section(
            { className: "studio-settings-card" },
            t.h3({}, "Remote config"),
            t.p(
                { className: "txt-hint" },
                "Versioned JSON values apps read at GET /api/novabase/rc/config/{name} (no login). Every save bumps the version; rollback restores any earlier version. Module: /_/novabase/remoteconfig.mjs.",
            ),
            t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, "Name"), cfgName),
            t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, "JSON value"), cfgValue),
            cfgSave,
            cfgOut,
            cfgWrap,
        ),
        t.section(
            { className: "studio-settings-card" },
            t.h3({}, "A/B experiments"),
            t.p(
                { className: "txt-hint" },
                "2-4 variants with weights summing to 100. Visitors stick to their assigned variant even if weights change mid-flight. Track metrics from the app; results attribute them per variant.",
            ),
            t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, "Name"), expName),
            t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, "Variants (JSON)"), expVariants),
            expSave,
            expOut,
            expWrap,
        ),
    );
}
