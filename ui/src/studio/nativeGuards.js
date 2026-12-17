const api = (path, method = "GET", body) => app.pb.send(`/api/novabase/${path}`, { method, body, requestKey: null });
const button = (label, fn, primary = false) =>
    t.button({ type: "button", className: primary ? "btn studio-run-btn" : "btn outline", onclick: fn }, label);
const field = (label, el) => t.label({}, label, el);
const option = (value, label) => t.option({ value }, label);
const modeSelect = () =>
    t.select({}, option("off", "Off"), option("report", "Report only"), option("enforce", "Enforce"));
const labelState = (state) =>
    ({
        pending: "Awaiting logs",
        delivered: "Up to date",
        file_error: "Local write failed",
        endpoint_unreachable: "Endpoint unreachable",
        endpoint_not_allowed: "Endpoint no longer allowed",
    })[state] || state;
const when = (secs) => secs ? new Date(secs * 1000).toLocaleString() : "Never";
const empty = (msg) => t.p({ className: "txt-hint" }, msg);
const row = (...cells) => t.tr({}, ...cells.map((cell) => t.td({}, cell)));
function table(columns, rows, msg) {
    return rows.length
        ? t.div(
            { className: "studio-grid-wrap" },
            t.table(
                { className: "studio-grid" },
                t.thead({}, t.tr({}, ...columns.map((c) => t.th({}, c)))),
                t.tbody({}, ...rows),
            ),
        )
        : empty(msg);
}

function panel() {
    const feedback = t.div({ role: "status", ariaLive: "polite", className: "txt-hint" });
    let pending = false;
    const run = async (fn) => {
        if (pending) return;
        pending = true;
        feedback.textContent = "Working…";
        try {
            feedback.textContent = (await fn()) || "";
            feedback.className = "txt-hint";
        } catch (error) {
            feedback.textContent = error?.response?.message || error?.message || "Action failed.";
            feedback.className = "studio-sql-error";
        } finally {
            pending = false;
        }
    };
    return { feedback, run };
}

function streamsPanel() {
    const { feedback, run } = panel();
    const name = t.input({ type: "text", placeholder: "http-errors", pattern: "[a-z][a-z0-9-]{0,47}", required: true });
    const dest = t.select({}, option("file", "Local NDJSON files"), option("https", "Self-hosted HTTPS endpoint"));
    const endpoint = t.input({ type: "url", placeholder: "https://logs.example.com/ingest" });
    const endpointField = field("HTTPS endpoint", endpoint);
    const level = t.select(
        {},
        option("-4", "Debug and higher"),
        option("0", "Info and higher"),
        option("4", "Warnings and errors"),
        option("8", "Errors only"),
    );
    const kind = t.select(
        {},
        option("", "All logs"),
        option("request", "HTTP requests"),
        option("application", "Application events"),
    );
    const status = t.input({ type: "number", min: 100, max: 599, placeholder: "500" });
    const statusField = field("Minimum HTTP status (optional)", status);
    const enabled = t.input({ type: "checkbox", checked: true });
    const list = t.div({});
    const banner = t.div({});
    let active;
    function updateFields() {
        endpointField.hidden = dest.value !== "https";
        endpoint.required = dest.value === "https";
        statusField.hidden = kind.value !== "request";
    }
    function edit(entry) {
        active = entry?.name;
        const c = entry?.config || {};
        name.value = active || "";
        name.readOnly = !!active;
        dest.value = c.destination || "file";
        endpoint.value = c.endpoint || "";
        level.value = String(c.minLevel ?? 0);
        if (!level.value && c.minLevel !== undefined) {
            level.append(option(String(c.minLevel), `Level ${c.minLevel} and higher`));
            level.value = String(c.minLevel);
        }
        kind.value = c.kind || "";
        status.value = c.minStatus || "";
        enabled.checked = c.enabled ?? true;
        updateFields();
    }
    dest.addEventListener("change", updateFields);
    kind.addEventListener("change", updateFields);
    async function load() {
        const data = await api("log-streams");
        banner.replaceChildren(
            ...(!data.logRetentionEnabled
                ? [empty("Log retention is off in Settings. No new rows will enter the stream.")]
                : []),
        );
        const rows = data.streams.map((s) =>
            row(
                s.name,
                s.config.destination === "https" ? "HTTPS" : `log_streams/${s.name}`,
                s.config.enabled ? labelState(s.state) : "Paused",
                when(s.lastSuccessUnix),
                `${s.consecutiveFailures} failures · ${s.expiredEvents} expired`,
                t.div(
                    { className: "studio-toolbar" },
                    button("Edit", () => edit(s)),
                    button("Run now", () =>
                        run(async () => {
                            const result = await api(`log-streams/${encodeURIComponent(s.name)}/run`, "POST");
                            await load();
                            return `Stream ${s.name}: ${labelState(result.state)}.`;
                        })),
                ),
            )
        );
        list.replaceChildren(
            table(
                ["Name", "Destination", "State", "Last progress", "Delivery health", "Actions"],
                rows,
                "No streams yet.",
            ),
        );
    }
    const form = t.form(
        {
            className: "studio-monitor-form",
            onsubmit: (event) => {
                event.preventDefault();
                run(async () => {
                    const stream = name.value.trim();
                    await api(`log-streams/${encodeURIComponent(stream)}`, "PUT", {
                        enabled: enabled.checked,
                        destination: dest.value,
                        endpoint: dest.value === "https" ? endpoint.value.trim() : "",
                        minLevel: Number(level.value),
                        kind: kind.value,
                        minStatus: kind.value === "request" ? Number(status.value || 0) : 0,
                    });
                    edit();
                    await load();
                    return `Saved ${stream}.`;
                });
            },
        },
        field("Stream name", name),
        field("Destination", dest),
        endpointField,
        field("Minimum level", level),
        field("Log kind", kind),
        statusField,
        t.label({ className: "studio-monitor-toggle" }, enabled, " Enabled"),
        t.div(
            { className: "studio-toolbar" },
            t.button({ type: "submit", className: "btn studio-run-btn" }, "Save stream"),
            button("New stream", () => edit()),
            button("Remove stream", () =>
                run(async () => {
                    if (!active) return "Choose an existing stream first.";
                    if (
                        !window.confirm(`Remove stream ${active}? Exported files stay on the server.`)
                    ) return "No changes.";
                    await api(`log-streams/${encodeURIComponent(active)}`, "DELETE");
                    edit();
                    await load();
                    return "Stream removed.";
                })),
        ),
    );
    return t.div(
        {
            onmount: () => {
                edit();
                run(load);
            },
        },
        t.div({ className: "studio-toolbar" }, t.h2({}, "Log Streams"), button("Refresh", () => run(load))),
        empty(
            "Export redacted logs every minute. The stream keeps time, severity and safe HTTP metadata. It never includes messages, URLs, addresses, headers or request bodies.",
        ),
        banner,
        list,
        t.h3({}, "Stream settings"),
        form,
        feedback,
    );
}

function contractPanel() {
    const { feedback, run } = panel();
    const mode = modeSelect();
    const document = t.textarea({
        rows: 16,
        spellcheck: false,
        className: "studio-native-json",
        ariaLabel: "OpenAPI JSON",
    });
    const counters = t.div({ className: "studio-toolbar" });
    const matches = t.ul({ className: "studio-native-coverage" });
    function set(data) {
        mode.value = data.mode;
        document.value = data.document ? JSON.stringify(data.document, null, 2) : "";
        counters.replaceChildren(...[
            ["Guarded operations", data.guardedOperations],
            ["Checked", data.checked],
            ["Violations", data.violations],
            ["Blocked", data.blocked],
        ].map(([label, value]) => t.span({ className: "studio-monitor-state" }, `${label}: ${value ?? 0}`)));
    }
    async function load() {
        set(await api("api-contract"));
    }
    const config = () => ({ mode: mode.value, document: document.value.trim() ? JSON.parse(document.value) : null });
    return t.div(
        { onmount: () => run(load) },
        t.div({ className: "studio-toolbar" }, t.h2({}, "API Contract Guard"), button("Reload saved", () => run(load))),
        counters,
        empty(
            "Pin an OpenAPI JSON contract to check live JSON request bodies. Report mode counts a mismatch without blocking it. Enforcement rejects a mismatch before application code runs.",
        ),
        t.div(
            { className: "studio-toolbar" },
            field("Mode", mode),
            button("Load collection draft", () =>
                run(async () => {
                    document.value = JSON.stringify(await api("api-contract/generated"), null, 2);
                    return "Collection contract loaded in the editor. It has not been saved.";
                })),
        ),
        field("OpenAPI JSON", document),
        t.div(
            { className: "studio-toolbar" },
            button("Preview coverage", () =>
                run(async () => {
                    const result = await api("api-contract/preview", "POST", config());
                    matches.replaceChildren(...result.operations.map((operation) => t.li({}, operation)));
                    return `${result.guardedOperations} operations will check JSON bodies.`;
                })),
            button("Save contract", () =>
                run(async () => {
                    if (
                        mode.value === "enforce"
                        && !window.confirm("Enforce this contract? Non-matching requests will fail.")
                    ) return "No changes.";
                    set(await api("api-contract", "PUT", config()));
                    matches.replaceChildren();
                    return "API contract saved.";
                }), true),
        ),
        feedback,
        matches,
    );
}

function scriptsPanel() {
    const { feedback, run } = panel();
    const name = t.input({
        type: "text",
        value: "public",
        placeholder: "public",
        pattern: "[a-z][a-z0-9-]{0,47}",
        ariaLabel: "App slug",
        list: "script-guard-apps",
    });
    const options = t.datalist({ id: "script-guard-apps" });
    const mode = modeSelect();
    const approvals = t.textarea({
        rows: 8,
        spellcheck: false,
        className: "studio-native-json",
        ariaLabel: "Approved scripts JSON",
    });
    const inventory = t.div({});
    let loaded = "";
    const path = () => {
        const id = name.value.trim();
        if (!/^[a-z][a-z0-9-]{0,47}$/.test(id)) {
            throw Error("Enter a lowercase app slug (letters, numbers and hyphens).");
        }
        return `script-guard/${encodeURIComponent(id)}`;
    };
    function set(data) {
        loaded = data.app;
        mode.value = data.policy.mode;
        approvals.value = JSON.stringify(data.policy.approved, null, 2);
        inventory.replaceChildren(
            ...(data.pages.length
                ? data.pages.map((page) => {
                    const details = page.details;
                    return t.section(
                        { className: "studio-obs-panel panel" },
                        t.h3({}, page.page),
                        empty(
                            `${details.scriptCount || 0} script tags · ${
                                details.inlineHandlers || 0
                            } inline handlers · Last changed ${when(page.seenUnix)}`,
                        ),
                        ...(details.scanError
                            ? [empty(
                                `Scan could not finish (${details.scanError}). In enforce mode the page cannot run scripts.`,
                            )]
                            : []),
                        table(
                            ["Kind", "Source or hash", "Count", "Policy", "Actions"],
                            (details.scripts || []).map((script) =>
                                row(
                                    script.kind,
                                    script.source || script.digest || "Unknown source",
                                    String(script.count),
                                    script.approved ? "Approved" : "Unexpected",
                                    !script.approved
                                        && (script.kind === "inline"
                                            || (script.source && script.digest?.startsWith("sha")))
                                        ? button("Add approval", () =>
                                            run(async () => {
                                                const items = JSON.parse(approvals.value);
                                                if (!Array.isArray(items)) {
                                                    throw Error("Approvals must be a JSON array.");
                                                }
                                                const item = { integrity: script.digest };
                                                if (script.source) item.source = script.source;
                                                if (
                                                    items.some((existing) =>
                                                        existing.source === item.source
                                                        && existing.integrity === item.integrity
                                                    )
                                                ) return "Already in the editor.";
                                                approvals.value = JSON.stringify([...items, item], null, 2);
                                                return "Added to the editor. Review the script before saving.";
                                            }))
                                        : "",
                                )
                            ),
                            "No scripts observed.",
                        ),
                    );
                })
                : [empty("No page observations yet. Save a report policy and visit a hosted page, then refresh.")]),
        );
    }
    async function load() {
        const [data, list] = await Promise.all([api(path()), api("script-guard")]);
        options.replaceChildren(...list.apps.map((id) => t.option({ value: id })));
        set(data);
    }
    return t.div(
        { onmount: () => run(load) },
        t.div({ className: "studio-toolbar" }, t.h2({}, "Script Guard"), button("Load app / refresh", () => run(load))),
        empty(
            "Inventory scripts on hosted pages. Report mode leaves the page unchanged. Enforcement permits only approved inline hashes and external scripts pinned with Subresource Integrity.",
        ),
        t.div({ className: "studio-toolbar" }, field("App slug", name), options, field("Mode", mode)),
        empty(
            "Use public for the built-in static site, or the stable slug of a Frontend Deploy. External entries need an exact source and a trusted integrity digest.",
        ),
        field("Approved scripts (JSON array)", approvals),
        t.div(
            { className: "studio-toolbar" },
            button("Save script policy", () =>
                run(async () => {
                    if (name.value.trim() !== loaded) return "Load the selected app before editing its policy.";
                    if (
                        mode.value === "enforce"
                        && !window.confirm("Enforce the script policy? Unapproved scripts will stop running.")
                    ) return "No changes.";
                    const approved = JSON.parse(approvals.value);
                    if (!Array.isArray(approved)) throw Error("Approvals must be a JSON array.");
                    set(await api(path(), "PUT", { mode: mode.value, approved }));
                    return "Script policy saved.";
                }), true),
            button("Clear policy and inventory", () =>
                run(async () => {
                    if (name.value.trim() !== loaded) return "Load the selected app first.";
                    if (
                        !window.confirm(`Clear Script Guard settings and page history for ${loaded}?`)
                    ) return "No changes.";
                    await api(path(), "DELETE");
                    await load();
                    return "Script policy and inventory cleared.";
                })),
        ),
        feedback,
        t.h3({}, "Latest page inventory"),
        inventory,
    );
}

export function nativeGuards() {
    const content = t.div({});
    const tabs = [["Log Streams", streamsPanel], ["API Contract Guard", contractPanel], ["Script Guard", scriptsPanel]];
    let buttons = [];
    function open(index) {
        for (const [i, tab] of buttons.entries()) tab.setAttribute("aria-pressed", i === index ? "true" : "false");
        content.replaceChildren(tabs[index][1]());
    }
    buttons = tabs.map(([title], index) => button(title, () => open(index)));
    return t.section(
        { className: "studio-section studio-native-guards", onmount: () => open(0) },
        t.div({ className: "studio-toolbar", role: "group", ariaLabel: "Streams and guards pages" }, ...buttons),
        content,
    );
}
