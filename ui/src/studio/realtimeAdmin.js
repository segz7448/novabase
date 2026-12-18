import "@/studio/realtimeAdmin.css";

const fetchAPI = (path, method = "GET", body) =>
    app.pb.send("/api/novabase/" + path, { method, body, requestKey: null });
const input = (options = {}) => t.input({ className: "studio-input", ...options });
const option = (value, label = value) => t.option({ value }, label);
const select = (...options) => t.select({ className: "studio-input" }, ...options);
const label = (name, field) => t.label({}, t.span({}, name), field);
const button = (name, onclick, type = "button") =>
    t.button({ type, className: "btn " + (type === "submit" ? "btn-primary" : "outline"), onclick }, name);
const errorText = error => error?.response?.message || error?.message || "Action failed.";
const section = (name, info, ...children) =>
    t.section(
        { className: "studio-settings-card nb-rt-panel" },
        t.h2({}, name),
        t.p({ className: "txt-hint" }, info),
        ...children,
    );
const countLabel = (n, singular, plural = singular + "s") => `${n} ${n === 1 ? singular : plural}`;
const badge = (text) => t.span({ className: "nb-rt-badge" }, text);

export function foregroundAdmin() {
    const name = input({ required: true, placeholder: "first-upload-tip" }),
        event = input({ required: true, placeholder: "upload.finished" }),
        conversion = input({ placeholder: "help.completed" });
    const collection = select(option("", "Choose an auth collection"));
    const audience = input({ placeholder: "plan = 'pro'", maxLength: 2000 });
    const title = input({ required: true, maxLength: 100 }),
        body = t.textarea({ className: "studio-input", required: true, maxLength: 500, rows: 3 });
    const link = input({ placeholder: "/help" }), style = select(option("banner", "Banner"), option("card", "Card"));
    const cap = input({ type: "number", required: true, min: 1, max: 20, value: 1 });
    const starts = input({ type: "datetime-local", required: true }),
        ends = input({ type: "datetime-local", required: true });
    const enabled = input({ type: "checkbox", checked: false });
    const status = t.p({ role: "status" }), list = t.div({ className: "nb-rt-list" });
    const inLocal = ms => new Date(ms - new Date(ms).getTimezoneOffset() * 60000).toISOString().slice(0, 16);
    starts.value = inLocal(Date.now());
    ends.value = inLocal(Date.now() + 7 * 24 * 3600 * 1000);
    function loadForm(c) {
        name.value = c.id;
        event.value = c.event;
        conversion.value = c.conversionEvent;
        collection.value = c.collection;
        audience.value = c.audienceRule;
        title.value = c.content.title;
        body.value = c.content.body;
        link.value = c.content.link || "";
        style.value = c.content.style;
        cap.value = c.cap;
        starts.value = inLocal(c.startsMs);
        ends.value = inLocal(c.endsMs);
        enabled.checked = c.enabled;
    }
    async function refresh() {
        const { items } = await fetchAPI("foreground/campaigns");
        list.replaceChildren(
            ...(items.length
                ? items.map(c =>
                    t.article(
                        { className: "nb-rt-row" },
                        t.div(
                            {},
                            t.strong({}, c.content.title),
                            t.p({ className: "txt-hint" }, `${c.id} · ${c.event}`),
                        ),
                        t.div(
                            { className: "nb-rt-metrics" },
                            badge(c.enabled ? "Enabled" : "Draft / paused"),
                            badge(countLabel(c.impressions, "impression")),
                            badge(countLabel(c.clicks, "click")),
                            badge(countLabel(c.conversions, "conversion")),
                        ),
                        button("Edit", () => loadForm(c)),
                    )
                )
                : [t.p({ className: "txt-hint" }, "No foreground campaigns yet.")]),
        );
    }
    const save = button("Save campaign", undefined, "submit");
    return t.div(
        {
            className: "nb-rt-grid",
            onmount: async () => {
                try {
                    const cols = await app.pb.collections.getFullList({ requestKey: null });
                    collection.append(
                        ...cols.filter(c => c.type === "auth" && !c.system).map(c => option(c.id, c.name)),
                    );
                    await refresh();
                } catch (error) {
                    status.textContent = errorText(error);
                }
            },
        },
        section(
            "Foreground campaigns",
            "Show a banner or card inside your app after an event. This does not send push notifications or inbox messages.",
            t.form(
                {
                    className: "nb-rt-form",
                    onsubmit: async ev => {
                        ev.preventDefault();
                        save.disabled = true;
                        try {
                            await fetchAPI("foreground/campaigns/" + encodeURIComponent(name.value.trim()), "PUT", {
                                event: event.value.trim(),
                                conversionEvent: conversion.value.trim(),
                                collection: collection.value,
                                audienceRule: audience.value.trim(),
                                cap: Number(cap.value),
                                startsMs: new Date(starts.value).getTime(),
                                endsMs: new Date(ends.value).getTime(),
                                enabled: enabled.checked,
                                content: {
                                    title: title.value.trim(),
                                    body: body.value.trim(),
                                    link: link.value.trim(),
                                    style: style.value,
                                },
                            });
                            await refresh();
                            status.textContent = "Campaign saved.";
                        } catch (error) {
                            status.textContent = errorText(error);
                        } finally {
                            save.disabled = false;
                        }
                    },
                },
                label("Campaign ID", name),
                label("Trigger event", event),
                label("Conversion event (optional)", conversion),
                label("Audience collection", collection),
                label("Audience rule (blank means all in collection)", audience),
                label("Display style", style),
                label("Title", title),
                label("Message", body),
                label("Link (optional)", link),
                label("Max displays per account", cap),
                label("Starts", starts),
                label("Ends", ends),
                label("Enable campaign", enabled),
                save,
            ),
            status,
        ),
        section(
            "Campaign results",
            "Impressions and clicks come from foreground display receipts. Conversions match the event you set.",
            list,
        ),
    );
}

export function localTriggersAdmin() {
    const id = input({ required: true, placeholder: "order-paid" }),
        collection = select(option("", "Choose a collection"));
    const event = select(option("create"), option("update"), option("delete"));
    const field = input({ placeholder: "status" }),
        equals = input({ placeholder: "paid" }),
        became = input({ type: "checkbox" });
    const mode = select(option("function", "NovaFunction"), option("workflow", "Workflow"));
    const target = input({ placeholder: "fulfill_order" }),
        workflow = t.textarea({
            className: "studio-input",
            placeholder: "{\"name\":\"fulfillment\",\"steps\":[...]}",
            rows: 4,
            hidden: true,
        });
    const attempts = input({ type: "number", min: 1, max: 10, value: 5, required: true }),
        enabled = input({ type: "checkbox", checked: false });
    const status = t.p({ role: "status" }),
        rows = t.div({ className: "nb-rt-list" }),
        history = t.div({ className: "nb-rt-list" });
    const fnField = label("Target function", target), wfField = label("Workflow definition", workflow);
    mode.onchange = () => {
        fnField.hidden = mode.value !== "function";
        wfField.hidden = !fnField.hidden;
        workflow.hidden = false;
        target.required = !fnField.hidden;
        workflow.required = !wfField.hidden;
    };
    mode.onchange();
    function edit(r) {
        id.value = r.id;
        collection.value = r.collection;
        event.value = r.event;
        field.value = r.field;
        equals.value = r.equals;
        became.checked = r.became;
        mode.value = r.function ? "function" : "workflow";
        target.value = r.function;
        workflow.value = r.workflow ? JSON.stringify(r.workflow, null, 2) : "";
        mode.onchange();
        attempts.value = r.maxAttempts;
        enabled.checked = r.enabled;
    }
    async function refresh() {
        const [b, h] = await Promise.all([fetchAPI("record-triggers"), fetchAPI("record-triggers/history")]);
        rows.replaceChildren(
            ...(b.items.length
                ? b.items.map(r =>
                    t.article(
                        { className: "nb-rt-row" },
                        t.strong({}, r.id),
                        badge(r.enabled ? "Enabled" : "Paused"),
                        badge(r.event),
                        button("Edit", () => edit(r)),
                    )
                )
                : [t.p({ className: "txt-hint" }, "No bindings yet.")]),
        );
        history.replaceChildren(
            ...(h.items.length
                ? h.items.map(r =>
                    t.article(
                        { className: "nb-rt-row" },
                        t.strong({}, r.bindingId),
                        badge(r.outcome),
                        t.code({}, r.eventId),
                        t.span({}, `Attempt ${r.attempt}`),
                        t.span({}, new Date(r.atMs).toLocaleTimeString()),
                    )
                )
                : [t.p({ className: "txt-hint" }, "No trigger attempts yet.")]),
        );
    }
    const save = button("Save binding", undefined, "submit");
    return t.div(
        {
            className: "nb-rt-grid",
            onmount: async () => {
                try {
                    collection.append(
                        ...(await app.pb.collections.getFullList({ requestKey: null })).filter(c =>
                            c.type === "base" && !c.system
                        ).map(c => option(c.id, c.name)),
                    );
                    await refresh();
                } catch (error) {
                    status.textContent = errorText(error);
                }
            },
        },
        section(
            "Local record triggers",
            "Run a local function or workflow after an app record change commits. No webhook relay is needed.",
            t.form(
                {
                    className: "nb-rt-form",
                    onsubmit: async ev => {
                        ev.preventDefault();
                        save.disabled = true;
                        try {
                            await fetchAPI("record-triggers/" + encodeURIComponent(id.value.trim()), "PUT", {
                                collection: collection.value,
                                event: event.value,
                                field: field.value.trim(),
                                equals: equals.value,
                                became: became.checked,
                                enabled: enabled.checked,
                                maxAttempts: Number(attempts.value),
                                ...(mode.value === "function"
                                    ? { function: target.value.trim() }
                                    : { workflow: JSON.parse(workflow.value) }),
                            });
                            await refresh();
                            status.textContent = "Binding saved.";
                        } catch (error) {
                            status.textContent = errorText(error);
                        } finally {
                            save.disabled = false;
                        }
                    },
                },
                label("Binding ID", id),
                label("Collection", collection),
                label("Record event", event),
                label("Condition field (optional)", field),
                label("Equals", equals),
                label("Only when the field becomes this value", became),
                label("Target type", mode),
                fnField,
                wfField,
                label("Max attempts", attempts),
                label("Enable binding", enabled),
                save,
            ),
            status,
        ),
        section(
            "Bindings",
            "Editing or pausing a binding stops older queued events for the previous configuration.",
            rows,
        ),
        section(
            "Attempt history",
            "The event ID stays the same across retries. External side effects must still be idempotent.",
            button("Refresh", () =>
                refresh().catch(e => {
                    status.textContent = errorText(e);
                })),
            history,
        ),
    );
}

export function liveTelemetryAdmin() {
    const status = t.p({ role: "status" }),
        aggregate = t.div({ className: "nb-rt-metrics" }),
        feed = t.div({ className: "nb-rt-list" }),
        token = input({ type: "password", readOnly: true, ariaLabel: "Debug token", hidden: true });
    const copy = button("Copy test token", async () => {
        if (!session) return;
        try {
            await navigator.clipboard.writeText(session.token);
            status.textContent = "Test token copied.";
        } catch (error) {
            status.textContent = errorText(error);
        }
    });
    copy.hidden = true;
    let mounted = false, timer, session, unsubscribe, connect, refreshFeed, streaming = false, seq = 0;
    const seen = new Map();
    const render = () =>
        feed.replaceChildren(
            ...[...seen.values()].sort((a, b) => b.seq - a.seq).slice(0, 50).map(v =>
                t.article(
                    { className: "nb-rt-row" },
                    t.strong({}, v.event),
                    badge("Test device"),
                    t.span({}, new Date(v.atMs).toLocaleTimeString()),
                )
            ),
        );
    const keep = (v) => {
        seen.set(v.seq, v);
        if (seen.size > 100) seen.delete(Math.min(...seen.keys()));
    };
    const load = async () => {
        const result = await fetchAPI("telemetry/activity");
        if (!mounted) return;
        aggregate.replaceChildren(
            badge(`${result.analytics.events} analytics events`),
            badge(`${result.analytics.visitors} visitors`),
            badge(`${result.versionedCrashes.reports} versioned crash reports`),
            badge(`${result.versionedCrashes.reopened} reopened`),
        );
    };
    async function stop(revoke = true) {
        const current = session;
        session = undefined;
        refreshFeed = undefined;
        seq++;
        streaming = false;
        token.value = "";
        token.hidden = true;
        copy.hidden = true;
        const stops = [unsubscribe?.(), connect?.()];
        unsubscribe = connect = undefined;
        await Promise.allSettled(stops);
        if (revoke && current) await fetchAPI("telemetry/sessions/" + current.id, "DELETE");
        if (mounted) status.textContent = "Debug session stopped.";
    }
    const open = button("Create debug session", async () => {
        if (streaming) return;
        streaming = true;
        const run = ++seq;
        try {
            const row = await fetchAPI("telemetry/sessions", "POST", {});
            if (!mounted || seq !== run) {
                await fetchAPI("telemetry/sessions/" + row.id, "DELETE");
                return;
            }
            session = row;
            token.value = row.token;
            token.hidden = false;
            copy.hidden = false;
            seen.clear();
            render();
            const catchup = async () => {
                if (!mounted || seq !== run) return;
                const history = await fetchAPI(`telemetry/sessions/${row.id}/events`);
                if (!mounted || seq !== run) return;
                history.items.forEach(keep);
                render();
            };
            refreshFeed = catchup;
            const sub = await app.pb.realtime.subscribe("novabase-debug/" + row.id, v => {
                if (mounted && seq === run) {
                    keep(v);
                    render();
                }
            });
            if (!mounted || seq !== run) {
                await sub();
                return;
            }
            unsubscribe = sub;
            const reconnect = await app.pb.realtime.subscribe("PB_CONNECT", () => void catchup().catch(() => {}));
            if (!mounted || seq !== run) {
                await reconnect();
                return;
            }
            connect = reconnect;
            await catchup();
            status.textContent = `Listening until ${
                new Date(row.expiresMs).toLocaleTimeString()
            }. Use the token only on your test device.`;
        } catch (error) {
            if (mounted && seq === run) {
                await stop().catch(() => {});
                status.textContent = errorText(error);
            }
        }
    });
    return t.div(
        {
            className: "nb-rt-grid",
            onmount: () => {
                mounted = true;
                const tick = () => {
                    if (session && Date.now() >= session.expiresMs) void stop(false);
                    else if (refreshFeed) void refreshFeed().catch(() => {});
                    void load().catch(e => {
                        if (mounted) status.textContent = errorText(e);
                    });
                };
                tick();
                timer = setInterval(tick, 8000);
            },
            onunmount: () => {
                mounted = false;
                clearInterval(timer);
                void stop().catch(() => {});
            },
        },
        section(
            "Activity now",
            "Five-minute activity from analytics and versioned crash reports. Counts are not crash rates.",
            aggregate,
        ),
        section(
            "Test-device stream",
            "Create a short-lived token for a test app. The stream receives only the event name and server time.",
            t.div(
                { className: "nb-rt-metrics" },
                open,
                copy,
                button("Stop session", () =>
                    stop().catch(e => {
                        status.textContent = errorText(e);
                    })),
            ),
            token,
            status,
            feed,
        ),
        section(
            "Release crash alerts",
            "Set crash-count and regression thresholds by client app and release in Observability. Alerts use the same history and queue delivery as other monitors.",
            t.a({ href: "#/studio/observability" }, "Open log monitors"),
        ),
    );
}
