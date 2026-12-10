const path = "/api/novabase/flags";
const send = (url, method = "GET", body) => app.pb.send(path + url, { method, body, requestKey: null });
const button = (text, fn, className = "btn transparent") => t.button({ type: "button", className, onclick: fn }, text);
const state = (enabled) => enabled ? "On" : "Off";
const summary = (item) =>
    `Default ${state(item.defaultEnabled)} · ${item.rolloutPercent}% ${state(item.rolloutEnabled)}`;

export function featureFlags() {
    let active = false, busy = false, editing = null;
    const list = t.div({ className: "studio-monitor-list" });
    const versions = t.div({ className: "studio-monitor-list" });
    const message = t.p({ className: "studio-settings-status", role: "status" });
    const editTitle = t.h3({}, "New feature flag");
    const key = t.input({
        className: "studio-input",
        required: true,
        pattern: "[a-z][a-z0-9_.\\-]{0,63}",
        placeholder: "new_checkout",
    });
    const percent = t.input({
        className: "studio-input",
        type: "number",
        min: 0,
        max: 100,
        step: 1,
        required: true,
        value: 0,
    });
    const selector = (initial) =>
        t.select(
            { className: "studio-input", value: initial },
            t.option({ value: "off" }, "Off"),
            t.option({ value: "on" }, "On"),
        );
    const defaultInput = selector("off");
    const rolloutInput = selector("on");
    rolloutInput.value = "on";
    const save = t.button({ type: "submit", className: "btn btn-primary" }, "Create flag");
    const cancel = button("New flag", () => {
        if (!busy) edit(null);
    });
    cancel.hidden = true;
    const refresh = button("Refresh", () =>
        run(async () => {
            await load();
            if (editing) await loadHistory(editing);
        }));

    function setStatus(text, error = false) {
        message.textContent = text;
        message.classList.toggle("err", error);
    }
    async function run(fn) {
        if (busy || !active) return;
        busy = true;
        save.disabled = refresh.disabled = true;
        setStatus("");
        try {
            await fn();
        } catch (err) {
            if (active) setStatus(err?.response?.message || err?.message || "Action failed.", true);
        } finally {
            busy = false;
            save.disabled = refresh.disabled = false;
        }
    }
    function edit(current) {
        editing = current;
        key.value = current?.key || "";
        key.readOnly = !!current;
        editTitle.textContent = current ? `Edit ${current.key}` : "New feature flag";
        defaultInput.value = current?.defaultEnabled ? "on" : "off";
        rolloutInput.value = current?.rolloutEnabled === false ? "off" : "on";
        percent.value = current?.rolloutPercent ?? 0;
        save.textContent = current ? "Publish version" : "Create flag";
        cancel.hidden = !current;
        versions.replaceChildren();
    }
    async function load() {
        const result = await send("");
        if (!active) return;
        const rows = result.flags.map((r) =>
            t.article(
                { className: "studio-obs-card studio-monitor-card" },
                t.div(
                    { className: "studio-monitor-card-header" },
                    t.strong({}, r.key),
                    t.span({ className: "studio-monitor-state" }, `Version ${r.version}`),
                ),
                t.p({}, summary(r)),
                button("Edit and view versions", () =>
                    run(async () => {
                        edit(r);
                        await loadHistory(r);
                        editTitle.scrollIntoView({ block: "nearest" });
                    })),
            )
        );
        list.replaceChildren(...(rows.length ? rows : [t.p({ className: "txt-hint" }, "No feature flags yet.")]));
        if (editing) {
            const latest = result.flags.find((r) => r.key === editing.key);
            if (latest && latest.version !== editing.version) edit(latest);
        }
    }
    async function loadHistory(current) {
        const result = await send(`/${encodeURIComponent(current.key)}/history`);
        if (!active || editing?.key !== current.key) return;
        const rows = result.versions.map((r) => {
            const date = new Date(r.created.replace(" ", "T"));
            const info = `${summary(r)} · ${date.toLocaleString()} · Admin ${r.actor}`;
            const restore = () =>
                run(async () => {
                    if (
                        !window.confirm(`Restore ${current.key} to version ${r.version}? This publishes a new version.`)
                    ) return;
                    const updated = await send(`/${encodeURIComponent(current.key)}/rollback`, "POST", {
                        version: r.version,
                        expectedVersion: current.version,
                    });
                    if (!active) return;
                    edit(updated);
                    await load();
                    await loadHistory(updated);
                    setStatus(`Restored version ${r.version} as version ${updated.version}.`);
                });
            return t.article(
                { className: "studio-obs-card studio-monitor-card" },
                t.strong({}, `Version ${r.version}${r.version === current.version ? " (current)" : ""}`),
                t.p({}, info),
                r.restoredFrom ? t.p({}, `Restored from version ${r.restoredFrom}`) : "",
                r.version < current.version ? button(`Restore version ${r.version}`, restore) : "",
            );
        });
        versions.replaceChildren(t.h3({}, "Version history"), ...rows);
    }
    const form = t.form(
        {
            className: "studio-monitor-form",
            onsubmit: (event) => {
                event.preventDefault();
                run(async () => {
                    const updated = await send(`/${encodeURIComponent(key.value.trim())}`, "PUT", {
                        expectedVersion: editing?.version ?? 0,
                        defaultEnabled: defaultInput.value === "on",
                        rolloutEnabled: rolloutInput.value === "on",
                        rolloutPercent: Number(percent.value),
                    });
                    if (!active) return;
                    edit(updated);
                    await load();
                    await loadHistory(updated);
                    setStatus(`Active version: ${updated.version}.`);
                });
            },
        },
        t.label({}, "Flag key", key),
        t.label({}, "Default value", defaultInput),
        t.label({}, "Rollout value", rolloutInput),
        t.label({}, "Rollout (%)", percent),
        t.div({ className: "studio-monitor-actions" }, save, cancel),
    );

    return t.div(
        {
            className: "studio-section studio-observability",
            onmount: () => {
                active = true;
                run(load);
            },
            onunmount: () => {
                active = false;
            },
        },
        t.div(
            { className: "studio-obs-body" },
            t.section(
                { className: "panel studio-obs-panel studio-flags-panel" },
                t.div({ className: "studio-monitor-card-header" }, t.h2({}, "Feature flags"), refresh),
                t.p(
                    { className: "txt-hint" },
                    "Give a stable percentage of signed-in accounts a different value. Feature flags are not access rules.",
                ),
                message,
                list,
                editTitle,
                form,
                versions,
            ),
        ),
    );
}
