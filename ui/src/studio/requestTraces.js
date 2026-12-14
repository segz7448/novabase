export function requestTraces() {
    const base = "/api/novabase/request-traces";
    const status = t.p({ className: "studio-settings-status", role: "status" });
    const list = t.div({ className: "studio-monitor-list" });
    const spans = t.div({ className: "studio-monitor-list", ariaLive: "polite" });
    const filter = t.select(
        { ariaLabel: "Trace status filter", className: "studio-collection-select", onchange: load },
        t.option({ value: "100" }, "All requests"),
        t.option({ value: "400" }, "4xx and 5xx"),
        t.option({ value: "500" }, "5xx only"),
    );
    const refresh = t.button({ type: "button", className: "btn outline", onclick: load }, "Refresh traces");
    const jump = t.input({
        type: "text",
        className: "studio-input",
        ariaLabel: "Trace ID",
        maxLength: 32,
        placeholder: "Paste a trace ID",
    });
    let version = 0;
    const ms = x => `${(x / 1000).toFixed(2)} ms`;
    async function details(id) {
        const ticket = ++version;
        spans.replaceChildren(t.p({}, "Loading trace..."));
        try {
            const res = await app.pb.send(`${base}/${encodeURIComponent(id)}`, { requestKey: null });
            if (ticket !== version) return;
            const byID = new Map(res.spans.map(s => [s.id, s]));
            const children = new Map();
            for (const s of res.spans) {
                const p = byID.has(s.parentId) ? s.parentId : "";
                if (!children.has(p)) children.set(p, []);
                children.get(p).push(s);
            }
            const root = res.spans.find(s => s.kind === "request")?.startedMs ?? res.spans[0]?.startedMs;
            function node(s, depth = 0) {
                if (depth > 32) return t.li({}, "Additional nested spans omitted.");
                return t.li(
                    {},
                    t.strong({}, s.name),
                    t.span(
                        {},
                        ` · ${s.status || "no response"} · ${ms(s.durationUs)} · +${s.startedMs - root} ms`
                            + (s.attempt ? ` · attempt ${s.attempt}` : ""),
                    ),
                    children.has(s.id) ? t.ul({}, ...children.get(s.id).map(c => node(c, depth + 1))) : "",
                );
            }
            spans.replaceChildren(
                t.article(
                    { className: "studio-obs-card studio-monitor-card" },
                    t.h4({}, "Trace detail"),
                    t.code({}, id),
                    t.ul({}, ...(children.get("") || []).map(s => node(s))),
                    res.truncated ? t.p({}, "This view is limited to 500 spans.") : "",
                ),
            );
        } catch (e) {
            if (ticket === version) {
                spans.replaceChildren(t.p({ role: "alert" }, e?.response?.message || "Could not load trace."));
            }
        }
    }
    async function load() {
        refresh.disabled = true;
        try {
            const data = await app.pb.send(base, { query: { minStatus: filter.value }, requestKey: null });
            status.textContent = !data.enabled
                ? "Off. Set NOVABASE_TRACE_PERCENT to 1–100 and restart NovaBase."
                : `${data.requests.length} recent matching requests. ${data.dropped} spans dropped since restart.`;
            list.replaceChildren(
                ...data.requests.map(r =>
                    t.button({
                        type: "button",
                        className: "btn outline",
                        onclick: () => details(r.traceId),
                    }, `${r.name} · ${r.status} · ${ms(r.durationUs)}`)
                ),
            );
        } catch (e) {
            status.textContent = e?.response?.message || "Could not load request traces.";
        } finally {
            refresh.disabled = false;
        }
    }
    load();
    return t.div(
        { className: "studio-content" },
        t.h3({}, "Request traces"),
        t.p(
            { className: "txt-hint" },
            "Sampled requests, functions and queue or webhook attempts. Request values and payloads are not stored.",
        ),
        t.form(
            {
                onsubmit: e => {
                    e.preventDefault();
                    if (/^[a-f0-9]{32}$/.test(jump.value.trim())) details(jump.value.trim());
                    else status.textContent = "Enter a 32-character trace ID.";
                },
            },
            jump,
            t.button({ type: "submit", className: "btn outline" }, "Find trace"),
        ),
        filter,
        refresh,
        status,
        spans,
        list,
    );
}
