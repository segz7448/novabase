export function realSpeed() {
    const api = (path, opts = {}) => app.pb.send("/api/novabase/real-speed" + path, { requestKey: null, ...opts });
    const streams = t.select(
        { className: "studio-input", ariaLabel: "Speed stream" },
        t.option({ value: "" }, "All streams"),
    );
    const range = t.select(
        { className: "studio-input", ariaLabel: "Days" },
        t.option({ value: "7" }, "7 days"),
        t.option({ value: "14" }, "14 days"),
        t.option({ value: "30" }, "30 days"),
    );
    const name = t.input({
        className: "studio-input",
        type: "text",
        placeholder: "checkout",
        required: true,
        pattern: "[a-z][a-z0-9\\-]{0,39}",
    });
    const details = t.div({});
    const trend = t.div({});
    const list = t.div({});
    const snippet = t.pre({ style: "white-space:pre-wrap;overflow-wrap:anywhere;" });
    const msg = t.p({ className: "txt-hint", role: "status" });
    const add = t.button({ type: "submit", className: "btn btn-primary" }, "Add paused stream");
    const form = t.form(
        {},
        t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, "New stream name"), name),
        add,
    );
    const labels = {
        ttfb: "TTFB (server response)",
        lcp: "LCP (largest paint)",
        inp: "INP (interaction latency, estimated)",
        cls: "CLS (layout shift)",
    };
    let version = 0;

    function value(m) {
        if (m.p75 === null) return "No samples";
        return m.metric === "cls" ? (m.p75 / 1000).toFixed(3) : `${m.p75} ms`;
    }
    function table(headers, rows) {
        return t.div(
            { className: "nb-table-wrap" },
            t.table(
                { className: "nb-table" },
                t.thead({}, t.tr({}, ...headers.map((v) => t.th({}, v)))),
                t.tbody({}, ...rows.map((row) => t.tr({}, ...row.map((v) => t.td({}, v))))),
            ),
        );
    }
    function snippetFor(stream) {
        const slug = JSON.stringify(stream || "checkout");
        snippet.textContent =
            `<script type="module">\n  import { observeRealSpeed } from '/_/novabase/real-speed.mjs';\n  observeRealSpeed({ stream: ${slug}, sampleRate: 0.1 });\n</script>`;
    }
    async function load() {
        const request = ++version;
        snippetFor(streams.value);
        const data = await api("/summary?days=" + range.value + "&stream=" + encodeURIComponent(streams.value));
        if (version !== request) return;
        details.textContent = "";
        details.append(table(
            ["Metric", "p75 (bucket upper bound)", "Good", "Samples"],
            data.metrics.map((m) => [
                labels[m.metric],
                value(m),
                m.goodPct === null ? "No samples" : m.goodPct.toFixed(1) + "%",
                String(m.samples),
            ]),
        ));
        trend.textContent = "";
        trend.append(
            table(
                ["UTC day", "TTFB p75", "LCP p75", "INP p75", "CLS p75"],
                [...data.trend].reverse().map((day) => [day.day, ...day.metrics.map(value)]),
            ),
        );
    }
    async function wrap(fn, button) {
        if (button) button.disabled = true;
        msg.textContent = "";
        try {
            await fn();
        } catch (e) {
            msg.textContent = e?.response?.message || "Could not read or update real-user speed.";
        } finally {
            if (button) button.disabled = false;
        }
    }
    async function loadStreams() {
        const old = streams.value;
        const data = await api("/streams");
        streams.replaceChildren(
            t.option({ value: "" }, "All streams"),
            ...data.items.map((s) => t.option({ value: s.name }, s.name)),
        );
        streams.value = data.items.some((s) => s.name === old) ? old : "";
        list.textContent = "";
        if (!data.items.length) {
            list.append(t.p({ className: "txt-hint" }, "No streams. Nothing is collected by default."));
        } else {list.append(table(
                ["Stream", "Status", "Actions"],
                data.items.map((s) => {
                    const toggle = t.button(
                        { type: "button", className: "btn transparent" },
                        s.enabled ? "Pause" : "Enable",
                    );
                    toggle.onclick = () =>
                        wrap(async () => {
                            await api("/streams", { method: "PUT", body: { name: s.name, enabled: !s.enabled } });
                            await loadStreams();
                            await load();
                        }, toggle);
                    const remove = t.button({ type: "button", className: "btn transparent" }, "Delete");
                    remove.onclick = () =>
                        wrap(async () => {
                            if (!window.confirm(`Delete ${s.name} and all its speed data?`)) return;
                            await api("/streams/" + encodeURIComponent(s.name), { method: "DELETE" });
                            await loadStreams();
                            await load();
                        }, remove);
                    return [s.name, s.enabled ? "Enabled" : "Paused", t.div({}, toggle, remove)];
                }),
            ));}
    }
    form.onsubmit = (e) => {
        e.preventDefault();
        wrap(async () => {
            const slug = name.value.trim();
            if ([...streams.options].some((o) => o.value === slug)) {
                msg.textContent = "That stream already exists.";
                return;
            }
            await api("/streams", { method: "PUT", body: { name: slug, enabled: false } });
            name.value = "";
            await loadStreams();
            streams.value = slug;
            await load();
        }, add);
    };
    range.onchange = streams.onchange = () => wrap(load);
    wrap(async () => {
        await loadStreams();
        await load();
    });

    return t.div(
        {},
        t.section(
            { className: "studio-settings-card" },
            t.h3({}, "Real-user speed"),
            t.p(
                { className: "txt-hint" },
                "Browser measurements grouped by stream. NovaBase keeps 30 UTC days of aggregate counts, with no visitor IDs, page URLs, or raw events. Browser support varies by metric.",
            ),
            t.div({ style: "display:flex;gap:.5rem;flex-wrap:wrap;margin:.5rem 0;" }, streams, range),
            msg,
            details,
        ),
        t.section(
            { className: "studio-settings-card" },
            t.h3({}, "Instrument a site"),
            t.p(
                { className: "txt-hint" },
                "Add and enable a stream, then load the module on pages served from the same origin as NovaBase. This sample collects on about 10% of page loads.",
            ),
            form,
            list,
            snippet,
        ),
        t.section({ className: "studio-settings-card" }, t.h3({}, "Daily trend"), trend),
    );
}
