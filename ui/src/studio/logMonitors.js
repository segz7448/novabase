const collection = "_nb_log_monitors";
const rateMetric = "http_5xx_rate_pct";
const countMetric = "http_5xx_count";
const crashCount = "client_crash_count", crashRegressions = "client_crash_regressions";
const crashMetric = (metric) => [crashCount, crashRegressions].includes(metric);
const label = (metric) =>
    ({
        [countMetric]: "5xx count",
        [rateMetric]: "5xx rate",
        [crashCount]: "Client crash reports",
        [crashRegressions]: "Reopened crash groups",
    })[metric];

export function logMonitors() {
    const api = () => app.pb.collection(collection);
    let active = false, busy = false, editId = "";
    const list = t.div({ className: "studio-monitor-list" });
    const notifications = t.div({ className: "studio-monitor-list" });
    const status = t.p({ className: "studio-settings-status", role: "status" });
    const name = t.input({ className: "studio-input", required: true, maxlength: 80, placeholder: "Checkout errors" });
    const metric = t.select(
        { className: "studio-input" },
        t.option({ value: countMetric }, "HTTP 5xx count"),
        t.option({ value: rateMetric }, "HTTP 5xx rate (%)"),
        t.option({ value: crashCount }, "Client crash reports"),
        t.option({ value: crashRegressions }, "Reopened client errors"),
    );
    const number = (min, max, step, initial) =>
        t.input({ className: "studio-input", type: "number", min, max, step, value: initial, required: true });
    const threshold = number(1, 1000000, 1, 5);
    const windowInput = number(1, 60, 1, 5);
    const minRequests = number(0, 1000000, 1, 1);
    const clientApp = t.input({ className: "studio-input", maxlength: 80, placeholder: "storefront" });
    const clientVersion = t.input({ className: "studio-input", maxlength: 40, placeholder: "1.2.0" });
    const enabled = t.input({ type: "checkbox", checked: true });
    const queue = t.input({ className: "studio-input", maxlength: 64, placeholder: "monitor-notify.ops (optional)" });
    const heading = t.h3({}, "New monitor");
    const save = t.button({ type: "submit", className: "btn btn-primary" }, "Create monitor");
    const cancel = t.button(
        { type: "button", className: "btn transparent", hidden: true, onclick: () => edit() },
        "Cancel edit",
    );
    const evaluate = t.button({
        type: "button",
        className: "btn transparent",
        onclick: () =>
            perform(async () => {
                await app.pb.send("/api/novabase/log-monitors/evaluate", { method: "POST", requestKey: null });
                await load();
                setStatus("Monitors evaluated.");
            }),
    }, "Evaluate now");
    function setStatus(message, error = false) {
        status.textContent = message;
        status.classList.toggle("err", error);
    }
    function updateMetric() {
        const rate = metric.value === rateMetric;
        threshold.min = rate ? 0.01 : 1;
        threshold.max = rate ? 100 : 1000000;
        threshold.step = rate ? "any" : 1;
        const crash = crashMetric(metric.value);
        minRequests.disabled = crash;
        clientApp.disabled = clientVersion.disabled = !crash;
        clientApp.required = clientVersion.required = crash;
    }
    metric.addEventListener("change", updateMetric);
    function edit(r) {
        editId = r?.id || "";
        heading.textContent = editId ? "Edit monitor" : "New monitor";
        save.textContent = editId ? "Save monitor" : "Create monitor";
        cancel.hidden = !editId;
        name.value = r?.name ?? "";
        metric.value = r?.metric ?? countMetric;
        threshold.value = r?.threshold ?? 5;
        windowInput.value = r?.window_minutes ?? 5;
        minRequests.value = r?.min_requests ?? 1;
        clientApp.value = r?.client_app ?? "";
        clientVersion.value = r?.client_version ?? "";
        enabled.checked = r?.enabled ?? true;
        queue.value = r?.notification_queue ?? "";
        updateMetric();
        if (editId) name.focus();
    }
    async function perform(run) {
        if (busy || !active) return;
        busy = true;
        save.disabled = evaluate.disabled = true;
        setStatus("");
        try {
            await run();
        } catch (error) {
            if (active) {
                setStatus(
                    error?.response?.data?.notification_queue?.message || error?.response?.data?.threshold?.message
                        || error?.response?.message || error?.message
                        || "Action failed.",
                    true,
                );
            }
        } finally {
            busy = false;
            save.disabled = evaluate.disabled = false;
        }
    }
    function displayDate(value) {
        if (!value) return "Never";
        const time = new Date(value.replace(" ", "T"));
        return Number.isNaN(+time) ? "Unknown" : time.toLocaleString();
    }
    function entry(r) {
        const rate = r.metric === rateMetric;
        const state = !r.enabled
            ? "Paused"
            : ({ firing: "Firing", healthy: "Healthy", no_data: "No data" })[r.state] || "Not evaluated";
        const value = r.last_evaluated
            ? `${Number(r.last_value).toLocaleString(undefined, { maximumFractionDigits: 2 })}${rate ? "%" : ""}${
                crashMetric(r.metric) ? " reports" : ` · ${r.last_requests} requests`
            }`
            : "No result yet";
        return t.article(
            { className: "studio-obs-card studio-monitor-card" },
            t.div(
                { className: "studio-monitor-card-header" },
                t.strong({}, r.name),
                t.span({
                    className: r.enabled && r.state === "firing"
                        ? "studio-monitor-state firing"
                        : "studio-monitor-state",
                }, state),
            ),
            t.p(
                {},
                `${label(r.metric)} ≥ ${r.threshold}${rate ? "%" : ""} over ${r.window_minutes} min · ${
                    crashMetric(r.metric) ? `${r.client_app} ${r.client_version}` : `minimum ${r.min_requests} requests`
                }`,
            ),
            t.p({}, `Latest: ${value}`),
            t.p(
                {},
                r.notification_queue ? `Notification queue: ${r.notification_queue}` : "Notifications: No destination",
            ),
            t.p(
                {},
                `Evaluated: ${displayDate(r.last_evaluated)} · Fired: ${displayDate(r.last_fired)} · Recovered: ${
                    displayDate(r.last_recovered)
                }`,
            ),
            t.button({
                type: "button",
                className: "btn transparent",
                onclick: () => {
                    if (!busy) edit(r);
                },
            }, "Edit"),
        );
    }
    async function load() {
        const [rows, history] = await Promise.all([
            api().getFullList({ sort: "+name", requestKey: null }),
            app.pb.send("/api/novabase/log-monitors/notifications", { method: "GET", requestKey: null }),
        ]);
        if (!active) return;
        list.replaceChildren(
            ...(rows.length ? rows.map(entry) : [t.p({ className: "txt-hint" }, "No log monitors yet.")]),
        );
        const statuses = {
            not_configured: "No destination",
            queue_unavailable: "Queue unavailable",
            pending: "Queued / retrying",
            running: "Delivering",
            done: "Delivered to handler",
            dead: "Delivery failed",
            unavailable: "Job removed",
        };
        notifications.replaceChildren(
            ...(history.notifications.length
                ? history.notifications.map((n) =>
                    t.article(
                        { className: "studio-obs-card studio-monitor-card" },
                        t.div(
                            { className: "studio-monitor-card-header" },
                            t.strong({}, `${n.monitorName}: ${n.transition === "firing" ? "Firing" : "Recovered"}`),
                            t.span({ className: "studio-monitor-state" }, statuses[n.status] || n.status),
                        ),
                        t.p(
                            {},
                            `${displayDate(n.created)}${
                                n.queue
                                    ? ` · ${n.queue} · ${n.attempts} ${n.attempts === 1 ? "attempt" : "attempts"}`
                                    : ""
                            }`,
                        ),
                    )
                )
                : [t.p({ className: "txt-hint" }, "No firing or recovery transitions recorded yet.")]),
        );
    }
    const form = t.form(
        {
            className: "studio-monitor-form",
            onsubmit: (event) => {
                event.preventDefault();
                const id = editId;
                const config = {
                    name: name.value.trim(),
                    metric: metric.value,
                    threshold: Number(threshold.value),
                    window_minutes: Number(windowInput.value),
                    min_requests: crashMetric(metric.value) ? 0 : Number(minRequests.value),
                    client_app: crashMetric(metric.value) ? clientApp.value.trim() : "",
                    client_version: crashMetric(metric.value) ? clientVersion.value.trim() : "",
                    enabled: enabled.checked,
                    notification_queue: queue.value.trim(),
                };
                perform(async () => {
                    if (id) await api().update(id, config);
                    else await api().create(config);
                    edit();
                    await load();
                    setStatus(id ? "Monitor updated." : "Monitor created.");
                });
            },
        },
        t.label({}, "Name", name),
        t.label({}, "Metric", metric),
        t.label({}, "Threshold", threshold),
        t.label({}, "Window (minutes)", windowInput),
        t.label({}, "Minimum requests", minRequests),
        t.label({}, "Client app", clientApp),
        t.label({}, "Client release", clientVersion),
        t.label({ className: "studio-monitor-toggle" }, enabled, " Enabled"),
        t.label({ className: "studio-monitor-queue" }, "Notification queue (optional)", queue),
        t.div({ className: "studio-monitor-actions" }, save, cancel),
    );
    return t.section(
        {
            className: "studio-obs-panel panel studio-monitors",
            onmount: () => {
                active = true;
                updateMetric();
                perform(load);
            },
            onunmount: () => {
                active = false;
            },
        },
        t.div({ className: "studio-monitor-card-header" }, t.h2({}, "Log monitors"), evaluate),
        t.p(
            { className: "txt-hint" },
            "Check HTTP errors and release crash reports every minute. Firing and recovery are recorded. Nothing is sent unless you select a dedicated notification queue.",
        ),
        status,
        list,
        heading,
        form,
        t.section(
            { className: "studio-monitor-notifications" },
            t.div(
                { className: "studio-monitor-card-header" },
                t.h3({}, "Notification history"),
                t.button({
                    type: "button",
                    className: "btn transparent",
                    onclick: () => perform(load),
                }, "Refresh history"),
            ),
            t.p(
                { className: "txt-hint" },
                "Latest 50 transitions from the past 7 days. Delivery status reflects the configured queue handler.",
            ),
            notifications,
        ),
    );
}
