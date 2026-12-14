const api = (path = "", method = "GET", body) =>
    app.pb.send(`/api/novabase/workflows${path}`, { method, body, requestKey: null });
const button = (label, onclick, className = "btn transparent") =>
    t.button({ type: "button", className, onclick }, label);
const date = (ms) => new Date(ms).toLocaleString();
const labelFor = {
    ready: "Ready",
    running: "Running function",
    sleeping: "Waiting on timer",
    approval: "Needs approval",
    queue: "Waiting on queue",
    completed: "Completed",
    failed: "Failed",
    cancelled: "Cancelled",
    rejected: "Rejected",
};

export function workflows() {
    let active = false, busy = false, selected = "";
    const statuses = t.p({ role: "status", className: "studio-settings-status" });
    const runs = t.div({ className: "studio-monitor-list" });
    const detail = t.div({ className: "studio-monitor-list" });
    const input = t.textarea({
        className: "studio-input",
        ariaLabel: "Workflow definition JSON",
        rows: 8,
        spellcheck: false,
    });
    input.value = JSON.stringify({ name: "review-task", steps: [{ name: "review", kind: "approval" }] }, null, 2);
    const begin = t.button({ type: "submit", className: "btn btn-primary" }, "Start workflow");
    const refresh = button("Refresh", () => execute(reload));
    const activeRun = (run) => !["completed", "failed", "cancelled", "rejected"].includes(run.state);

    function message(text = "", error = false) {
        statuses.textContent = text;
        statuses.classList.toggle("err", error);
    }
    async function execute(fn) {
        if (busy || !active) return;
        busy = true;
        begin.disabled = refresh.disabled = true;
        message();
        try {
            await fn();
        } catch (error) {
            if (active) message(error?.response?.message || error?.message || "Workflow action failed.", true);
        } finally {
            busy = false;
            begin.disabled = refresh.disabled = false;
        }
    }
    async function reload() {
        const { runs: items } = await api();
        if (!active) return;
        runs.replaceChildren(
            ...(items.length
                ? items.map((r) =>
                    t.article(
                        { className: "studio-obs-card studio-monitor-card" },
                        button(`${r.name} · ${labelFor[r.state] || r.state}`, () =>
                            execute(async () => {
                                selected = r.id;
                                await read();
                                detail.scrollIntoView({ block: "nearest" });
                            })),
                        t.p(
                            { className: "txt-hint" },
                            `${r.cursor}/${r.stepCount} steps finished · ${date(r.updatedAt)}`,
                        ),
                    )
                )
                : [t.p({ className: "txt-hint" }, "No workflows yet.")]),
        );
        if (selected) await read();
    }
    async function read() {
        const { run, definition, history } = await api(`/${encodeURIComponent(selected)}`);
        if (!active) return;
        const action = (decision, cancel = false) =>
            execute(async () => {
                if (
                    !window.confirm(`${cancel ? "Cancel" : decision === "approve" ? "Approve" : "Reject"} ${run.name}?`)
                ) return;
                await api(`/${encodeURIComponent(run.id)}/${cancel ? "cancel" : "decision"}`, "POST", {
                    version: run.version,
                    decision,
                });
                await reload();
                message("Workflow updated.");
            });
        detail.replaceChildren(
            t.article(
                { className: "studio-obs-card studio-monitor-card" },
                t.h3({}, run.name),
                t.p({}, `${labelFor[run.state] || run.state} · ${run.cursor}/${run.stepCount} steps finished`),
                t.ol(
                    {},
                    ...definition.steps.map((s, i) =>
                        t.li(
                            {},
                            `${s.name} (${s.kind})${s.target ? ` → ${s.target}` : ""}${
                                i === run.cursor ? " · current" : ""
                            }`,
                        )
                    ),
                ),
                t.div(
                    { className: "studio-monitor-actions" },
                    run.state === "approval"
                        ? button("Approve current step", () => action("approve"), "btn btn-primary")
                        : "",
                    run.state === "approval"
                        ? button("Reject workflow", () => action("reject"))
                        : "",
                    activeRun(run) ? button("Cancel workflow", () => action("", true)) : "",
                ),
                t.h4({}, "Checkpoint history"),
                t.ol(
                    {},
                    ...history.map((event) =>
                        t.li(
                            {},
                            `${event.kind} · ${date(event.at)}${event.actor ? ` · Admin ${event.actor}` : ""}${
                                event.detail ? ` · ${event.detail}` : ""
                            }`,
                        )
                    ),
                ),
            ),
        );
    }
    return t.div(
        {
            className: "studio-section studio-observability",
            onmount: () => {
                active = true;
                execute(reload);
            },
            onunmount: () => {
                active = false;
            },
        },
        t.div(
            { className: "studio-obs-body" },
            t.section(
                { className: "panel studio-obs-panel" },
                t.h3({}, "Workflow runs"),
                t.p(
                    { className: "txt-hint" },
                    "A workflow saves its progress in SQLite and can resume after the server restarts.",
                ),
                refresh,
                statuses,
                runs,
                detail,
                t.h3({}, "Start a workflow"),
                t.p(
                    { className: "txt-hint" },
                    "Review each function or queue target before running it. Avoid putting secrets in the input.",
                ),
                t.form(
                    {
                        onsubmit: (e) => {
                            e.preventDefault();
                            execute(async () => {
                                const definition = JSON.parse(input.value);
                                if (!window.confirm(`Start ${definition.name || "this workflow"}?`)) return;
                                const result = await api("", "POST", definition);
                                selected = result.id;
                                await reload();
                                message("Workflow started.");
                            });
                        },
                    },
                    input,
                    begin,
                ),
            ),
        ),
    );
}
