// NovaBase Studio: Live queries screen. Subscribe to a filtered list and
// watch create/update/delete events arrive as records change.

export function liveQueries() {
    const state = { collections: [], stop: null };
    const collection = t.select({ className: "studio-input", ariaLabel: "Collection" });
    const filter = t.input({ className: "studio-input", ariaLabel: "Filter", placeholder: "status='pending'" });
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
            const page = await app.pb.collection(col).getList(1, 100, { filter: f || undefined, requestKey: null });
            renderList(page.items);
            const unsubTopic = await app.pb.realtime.subscribe(topicName, (data) => {
                events.unshift({ at: new Date().toLocaleTimeString(), action: data.action, record: data.record });
                renderEvents();
                // keep the list truthful without reimplementing diffing here
                app.pb.collection(col).getList(1, 100, { filter: f || undefined, requestKey: null }).then(renderList)
                    .catch(() => {});
            });
            const unsubConnect = await app.pb.realtime.subscribe("PB_CONNECT", () => {
                status.textContent = "Reconnected; listening.";
            });
            state.stop = async () => {
                await Promise.all([unsubTopic(), unsubConnect()]);
                state.stop = null;
            };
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
        {},
        t.section(
            { className: "studio-settings-card" },
            t.h3({}, "Live queries"),
            t.p(
                { className: "txt-hint" },
                "Subscribe to a filtered list and get pushes as matching records change: create and update upsert the record, a record leaving the filter arrives as a delete. The list rule is evaluated per client on every event. Topic: novabase-live/{collection}?filter=... over the realtime connection. Module: /_/novabase/livequery.mjs.",
            ),
            t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, "Collection"), collection),
            t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, "Filter"), filter),
            t.div({ style: "display:flex;gap:.5rem;" }, start, stop),
            status,
        ),
        t.section({ className: "studio-settings-card" }, t.h3({}, "Matching records"), listWrap),
        t.section({ className: "studio-settings-card" }, t.h3({}, "Events"), eventsWrap),
    );
}
