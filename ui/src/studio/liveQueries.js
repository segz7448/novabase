const liveQueryModule = "./novabase/livequery.mjs";
// NovaBase Studio: Live queries screen. Subscribe to a filtered list and
// watch create/update/delete events arrive as records change.

export function liveQueries() {
    const state = { collections: [], stop: null };
    const collection = t.select({ className: "studio-input", ariaLabel: "Collection" });
    const filter = t.input({ className: "studio-input", ariaLabel: "Filter", placeholder: "status='pending'" });
    const sort = t.input({ className: "studio-input", ariaLabel: "Sort", value: "id" });
    const limit = t.input({
        className: "studio-input",
        ariaLabel: "Limit",
        type: "number",
        min: 1,
        max: 200,
        value: 20,
    });
    let mounted = true;
    const start = t.button({ type: "button", className: "btn btn-primary" }, "Start listening");
    const stop = t.button({ type: "button", className: "btn transparent" }, "Stop");
    const status = t.p({ role: "status" });
    const listWrap = t.div({});
    const eventsWrap = t.div({});
    let events = [];

    function renderEvents() {
        eventsWrap.textContent = "";
        if (!events.length) {
            eventsWrap.append(
                t.p({ className: "txt-hint" }, "No events yet. Change a record that matches the filter."),
            );
            return;
        }
        eventsWrap.append(
            t.div(
                { className: "nb-table-wrap" },
                t.table(
                    { className: "nb-table" },
                    t.thead({}, t.tr({}, t.th({}, "Time"), t.th({}, "Action"), t.th({}, "Record"))),
                    t.tbody(
                        {},
                        ...events.slice(0, 30).map((ev) =>
                            t.tr(
                                {},
                                t.td({}, ev.at),
                                t.td({}, ev.action),
                                t.td({}, JSON.stringify(ev.record).slice(0, 90)),
                            )
                        ),
                    ),
                ),
            ),
        );
    }

    function renderList(items) {
        listWrap.textContent = "";
        listWrap.append(t.p({ className: "txt-hint" }, `${items.length} record(s) currently match.`));
        for (const r of items.slice(0, 10)) {
            listWrap.append(
                t.pre(
                    { style: "white-space:pre-wrap;word-break:break-all;font-size:.78rem;" },
                    JSON.stringify(r).slice(0, 200),
                ),
            );
        }
    }

    start.onclick = async () => {
        if (state.stop) await state.stop();
        const col = collection.value;
        const f = filter.value.trim();
        const topicName = "novabase-live/" + col + (f ? "?filter=" + encodeURIComponent(f) : "");
        start.disabled = true;
        try {
            const { novaBaseLiveQuery } = await import(/* @vite-ignore */ new URL(liveQueryModule, location.href).href);
            const close = await novaBaseLiveQuery(app.pb).subscribeList(col, f, (items, deltas) => {
                if (!mounted) return;
                renderList(items);
                for (const delta of deltas) {
                    events.unshift({ at: new Date().toLocaleTimeString(), action: delta.type, record: delta });
                }
                events = events.slice(0, 50);
                renderEvents();
            }, {
                sort: sort.value,
                limit: Number(limit.value),
                onError: error => {
                    status.textContent = error.message;
                },
            });
            if (!mounted) await close();
            else {state.stop = async () => {
                    await close();
                    state.stop = null;
                };}
            status.textContent = `Listening on ${topicName}`;
        } catch (err) {
            status.textContent = err?.response?.message || err?.message || "Could not subscribe.";
        } finally {
            start.disabled = false;
        }
    };
    stop.onclick = async () => {
        if (state.stop) await state.stop();
        status.textContent = "Stopped.";
    };

    (async () => {
        try {
            const r = await app.pb.send("/api/collections?perPage=200", { requestKey: null });
            state.collections = (r.items || []).filter((c) => c.type == "base" && !c.system);
            for (const c of state.collections) {
                collection.append(t.option({ value: c.name }, c.name));
            }
        } catch (err) { /* the select stays empty */ }
    })();

    renderEvents();
    return t.div(
        {
            onunmount: () => {
                mounted = false;
                void state.stop?.();
            },
        },
        t.section(
            { className: "studio-settings-card" },
            t.h3({}, "Live queries"),
            t.p(
                { className: "txt-hint" },
                "Live events refresh the sorted, rule-checked first page. Rows can be added, changed, moved, or removed as the list changes.",
            ),
            t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, "Collection"), collection),
            t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, "Filter"), filter),
            t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, "Sort fields"), sort),
            t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, "Limit"), limit),
            t.div({ style: "display:flex;gap:.5rem;" }, start, stop),
            status,
        ),
        t.section({ className: "studio-settings-card" }, t.h3({}, "Matching records"), listWrap),
        t.section({ className: "studio-settings-card" }, t.h3({}, "Events"), eventsWrap),
    );
}
