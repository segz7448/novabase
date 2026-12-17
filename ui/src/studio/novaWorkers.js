import "@/css/nova-workers.css";

const admin = "/api/novabase/workers";
const api = (path = "", method = "GET", body) => app.pb.send(admin + path, { method, body, requestKey: null });
const enc = encodeURIComponent;
const date = (ms) => new Date(ms).toLocaleString();
const defaultConfig = {
    access: "disabled",
    authCollection: "",
    rooms: "disabled",
    routes: [{ method: "GET", path: "/" }],
    bindings: [],
};
const sample = `exports.fetch = (request, env) => ({
    status: 200,
    body: { path: request.path, message: "Hello from NovaWorkers" },
});

exports.room = (input, env, state) => {
    const next = { count: (state?.count ?? 0) + 1 };
    return { state: next, result: next };
};`;
const button = (text, onclick, primary = false) =>
    t.button({ type: "button", className: primary ? "btn btn-primary" : "btn transparent", onclick }, text);
const panel = (...children) => t.section({ className: "panel studio-obs-panel" }, ...children);
const hint = (text) => t.p({ className: "txt-hint" }, text);
const actions = (...children) => t.div({ className: "studio-monitor-actions" }, ...children);
const input = (props) => t.input({ className: "studio-input", ...props });
const area = (text, rows) => {
    const node = t.textarea({ className: "studio-input", rows, spellcheck: false });
    node.value = text;
    return node;
};
const field = (label, control) => {
    control.setAttribute("aria-label", label);
    return t.label({ className: "form-field" }, t.span({}, label), control);
};
const select = (options, value) => {
    const control = t.select(
        { className: "studio-input" },
        ...options.map(([v, label]) => t.option({ value: v }, label)),
    );
    control.value = String(value);
    return control;
};
const parsedArray = (element, label) => {
    let value;
    try {
        value = JSON.parse(element.value);
    } catch {
        throw new Error(`${label} must be a JSON array.`);
    }
    if (!Array.isArray(value)) throw new Error(`${label} must be a JSON array.`);
    return value;
};

export function novaWorkers() {
    let active = false, busy = false, selected = "", detailEpoch = 0;
    const status = t.p({ className: "studio-settings-status", role: "status" });
    const inventory = t.div({ className: "studio-monitor-list" });
    const detail = t.div({ className: "studio-monitor-list" });
    const mode = hint("");
    const form = t.fieldset({ className: "studio-nb-workers-form" });
    function say(text, bad = false) {
        status.textContent = text;
        status.classList.toggle("err", bad);
    }
    async function run(fn) {
        if (busy || !active) return;
        busy = true;
        form.disabled = true;
        say("");
        try {
            await fn();
        } catch (err) {
            if (active) say(err?.response?.message || err?.message || "Worker action failed.", true);
        } finally {
            busy = false;
            form.disabled = false;
        }
    }
    async function reload() {
        const { workers, executionEnabled } = await api();
        if (!active) return;
        mode.textContent = executionEnabled
            ? "Execution enabled on this server. New workers start disabled."
            : "Execution is off. Set NOVABASE_WORKERS=1 and restart this server to serve requests. You can still prepare workers and releases.";
        inventory.replaceChildren(
            ...(workers.length
                ? workers.map((w) =>
                    t.article(
                        { className: "studio-obs-card studio-monitor-card" },
                        button(w.name, () =>
                            run(async () => {
                                selected = w.name;
                                await loadSelected();
                                detail.scrollIntoView({ block: "nearest" });
                            })),
                        hint(
                            `${w.config.access} · ${w.primary ? `stable v${w.primary}` : "no live release"}${
                                w.canary ? ` · ${w.percent}% canary v${w.canary}` : ""
                            }`,
                        ),
                    )
                )
                : [hint("No workers yet.")]),
        );
        if (selected) await loadSelected();
        else detail.replaceChildren(configuration());
    }
    function configuration(worker) {
        const config = worker?.config || defaultConfig;
        const name = input({
            value: worker?.name || "",
            placeholder: "checkout",
            readOnly: !!worker,
            maxLength: 48,
            autocomplete: "off",
        });
        const access = select([["disabled", "Disabled"], ["authenticated", "Authenticated collection"], [
            "public",
            "Public (no login)",
        ]], config.access);
        const collection = input({
            value: config.authCollection || "",
            placeholder: "Auth collection ID",
            autocomplete: "off",
        });
        const rooms = select([["disabled", "Disabled"], ["private", "Private per signed-in user"], [
            "shared",
            "Shared within the auth collection",
        ]], config.rooms);
        function updateAuth() {
            const enabled = access.value === "authenticated";
            collection.disabled = rooms.disabled = !enabled;
            if (!enabled) rooms.value = "disabled";
        }
        access.addEventListener("change", updateAuth);
        updateAuth();
        const routes = area(JSON.stringify(config.routes, null, 2), 5);
        const bindings = area(JSON.stringify(config.bindings, null, 2), 4);
        const save = button(worker ? "Save worker settings" : "Create worker", () =>
            run(async () => {
                if (!/^[a-z][a-z0-9-]{0,47}$/.test(name.value)) {
                    throw new Error("Use a lowercase worker name starting with a letter.");
                }
                const next = {
                    access: access.value,
                    authCollection: collection.disabled ? "" : collection.value.trim(),
                    rooms: rooms.value,
                    routes: parsedArray(routes, "Routes"),
                    bindings: parsedArray(bindings, "Bindings"),
                };
                if (
                    next.access === "public" && config.access !== "public"
                    && !window.confirm(`Make ${name.value} callable without a login?`)
                ) return;
                if (
                    next.rooms === "shared" && config.rooms !== "shared"
                    && !window.confirm(
                        "Enable shared rooms? Your room handler must check who can read or change shared state.",
                    )
                ) return;
                const target = `/${enc(name.value)}`;
                await api(target, "PUT", { revision: worker?.revision ?? 0, config: next });
                selected = name.value;
                await reload();
                say(worker ? "Worker settings saved." : "Worker created. Publish a release to continue.");
            }), true);
        return panel(
            t.h3({}, worker ? "Worker settings" : "New worker"),
            hint("Create an app namespace with its own routes, permissions and resources."),
            field("Worker name", name),
            field("Request access", access),
            field("Auth collection ID", collection),
            field("Stateful rooms", rooms),
            field("Routes (JSON)", routes),
            hint(
                "Use method and path pairs, e.g. {\"method\":\"GET\",\"path\":\"/checkout\"}. Worker paths are mounted below the worker URL.",
            ),
            field("Bindings (JSON)", bindings),
            hint(
                "Grant only named capabilities. Example: {\"name\":\"DB\",\"kind\":\"sqlite\"}. Queue bindings also require a pull queue record ID as queueId.",
            ),
            actions(save),
        );
    }
    function releaseControls(worker, releases, deployments, metrics) {
        const base = `/${enc(worker.name)}`;
        const source = area(sample, 13);
        const label = input({ placeholder: "e.g. New checkout", maxLength: 100 });
        const options = releases.map((r) => [r.version, `v${r.version}${r.label ? ` · ${r.label}` : ""}`]);
        const view = select([[0, "Choose a saved release"], ...options], 0);
        const publish = button("Publish immutable release", () =>
            run(async () => {
                const { version } = await api(base + "/releases", "POST", { source: source.value, label: label.value });
                await reload();
                say(`Published v${version}. Live traffic is unchanged.`);
            }), true);
        const open = button("Load source in editor", () =>
            run(async () => {
                if (Number(view.value) === 0) throw new Error("Select a release first.");
                if (
                    source.value !== sample
                    && !window.confirm("Replace the text in this editor with the release source?")
                ) return;
                const r = await api(base + `/releases/${Number(view.value)}`);
                if (!active) return;
                source.value = r.source;
                label.value = r.label;
                say(`Loaded v${r.version}. Publishing creates a new release.`);
            }));
        const stable = select([[0, "Choose a stable release"], ...options], worker.primary);
        const canary = select([[0, "None"], ...options], worker.canary);
        const percent = input({ type: "number", min: 0, max: 99, step: 1, value: worker.percent });
        const install = button("Apply rollout", () =>
            run(async () => {
                const target = Number(stable.value), test = Number(canary.value), share = Number(percent.value);
                if (
                    !target || target === test || (test > 0 && (!Number.isInteger(share) || share < 1 || share > 99))
                    || (!test && share)
                ) {
                    throw new Error(
                        "Choose a stable release. A different canary release takes 1 to 99 percent; use 0 for no canary.",
                    );
                }
                if (
                    !window.confirm(
                        test
                            ? `Route ${100 - share}% to v${target} and ${share}% to v${test}?`
                            : `Route all traffic to v${target}?`,
                    )
                ) return;
                await api(base + "/deploy", "POST", {
                    revision: worker.revision,
                    primary: target,
                    canary: test,
                    percent: share,
                });
                await reload();
                say("Rollout applied.");
            }), true);
        const traffic = metrics.filter((m) => m.version === worker.primary || m.version === worker.canary).map((m) =>
            hint(
                `v${m.version}: ${m.invocations} run${
                    m.invocations === 1 ? "" : "s"
                } · ${m.failures} failed · ${m.timeouts} timed out`,
            )
        );
        const historyRows = deployments.map((d) =>
            t.article(
                { className: "studio-obs-card studio-monitor-card" },
                t.strong(
                    {},
                    `Revision ${d.revision} · stable v${d.primary}${
                        d.canary ? ` · ${d.percent}% canary v${d.canary}` : ""
                    }`,
                ),
                hint(`${
                    d.action.startsWith("rollback:")
                        ? "Rollback to revision " + d.action.split(":")[1]
                        : "Deployment"
                } · ${date(d.createdAt)}`),
                button(`Roll back to v${d.primary}`, () =>
                    run(async () => {
                        if (
                            !window.confirm(
                                `Restore v${d.primary} for all new traffic? This does not undo stored data.`,
                            )
                        ) return;
                        await api(base + "/rollback", "POST", {
                            revision: worker.revision,
                            deploymentRevision: d.revision,
                        });
                        await reload();
                        say(`Restored v${d.primary} for all new traffic.`);
                    })),
            )
        );
        return [
            panel(
                t.h3({}, "Releases"),
                hint("Publish code once, then choose when it receives traffic. Saved releases cannot be edited."),
                field("Release label", label),
                field("JavaScript source", source),
                actions(publish),
                ...(releases.length ? [field("Saved release", view), actions(open)] : []),
            ),
            panel(
                t.h3({}, "Worker rollouts"),
                hint(
                    worker.primary
                        ? `Live: stable v${worker.primary}${
                            worker.canary
                                ? `, with ${worker.percent}% sent to canary v${worker.canary}`
                                : " for all traffic"
                        }.`
                        : "No release receives traffic yet.",
                ),
                hint("Cohorts are sticky for users and rooms. Rollback switches the code, not room state or data."),
                ...(releases.length
                    ? [
                        field("Stable release", stable),
                        field("Canary release", canary),
                        field("Canary traffic (%)", percent),
                        actions(install),
                    ]
                    : [hint("Publish a release to start a rollout.")]),
                ...(traffic.length
                    ? [
                        t.h4({}, "Run counts since server start"),
                        ...traffic,
                        actions(button("Refresh run counts", () => run(reload))),
                    ]
                    : []),
                ...(historyRows.length ? [t.h4({}, "Deployment history"), ...historyRows] : []),
            ),
        ];
    }
    function roomControls(worker) {
        const base = `/${enc(worker.name)}/rooms`;
        const results = t.div({ className: "studio-monitor-list" });
        const state = t.div({ className: "studio-monitor-list" });
        const refresh = async () => {
            const { rooms } = await api(base);
            if (!active) return;
            state.replaceChildren();
            results.replaceChildren(
                ...(rooms.length
                    ? rooms.map((room) =>
                        t.article(
                            { className: "studio-obs-card studio-monitor-card" },
                            t.strong({}, `${room.room} · revision ${room.revision}`),
                            hint(`${room.scope} · ${date(room.updatedAt)}`),
                            button("Inspect state", () =>
                                run(async () => {
                                    const path = `${base}/${enc(room.room)}?scope=${enc(room.scope)}`;
                                    const current = await api(path);
                                    if (!active) return;
                                    const viewer = area(JSON.stringify(current.state, null, 2), 6);
                                    viewer.readOnly = true;
                                    state.replaceChildren(
                                        field(`${room.room} state · revision ${current.room.revision}`, viewer),
                                        actions(
                                            button("Close state", () => state.replaceChildren()),
                                            button("Delete room state", () =>
                                                run(async () => {
                                                    if (
                                                        !window.confirm(
                                                            `Delete ${room.room} revision ${current.room.revision} and its replay history?`,
                                                        )
                                                    ) return;
                                                    await api(path + `&revision=${current.room.revision}`, "DELETE");
                                                    await refresh();
                                                    say("Room state deleted.");
                                                })),
                                        ),
                                    );
                                })),
                        )
                    )
                    : [hint("No rooms have committed state.")]),
            );
        };
        return panel(
            t.h3({}, "Stateful rooms"),
            hint(
                `Mode: ${worker.config.rooms}. Commands commit in SQLite one at a time and retain recent replay results.`,
            ),
            actions(button("Load rooms", () => run(refresh))),
            results,
            state,
        );
    }
    async function loadSelected() {
        const epoch = ++detailEpoch;
        const { worker, releases, deployments, metrics = [] } = await api(`/${enc(selected)}`);
        if (!active || epoch !== detailEpoch) return;
        detail.replaceChildren(
            panel(
                t.h3({}, worker.name),
                hint(`Worker URL: /api/novabase/worker-run/${worker.name}`),
                hint(`Room commands: /api/novabase/worker-rooms/${worker.name}/{room}/commands`),
            ),
            configuration(worker),
            ...releaseControls(worker, releases, deployments, metrics),
            roomControls(worker),
        );
    }
    form.append(
        t.div(
            { className: "studio-obs-body" },
            panel(
                t.h3({}, "Worker apps"),
                mode,
                actions(
                    button("Refresh", () => run(reload)),
                    button("New worker", () => {
                        selected = "";
                        detailEpoch++;
                        detail.replaceChildren(configuration());
                    }),
                ),
                status,
                inventory,
            ),
            detail,
        ),
    );
    return t.div({
        className: "studio-section studio-observability",
        onmount: () => {
            active = true;
            run(reload);
        },
        onunmount: () => {
            active = false;
        },
    }, form);
}
