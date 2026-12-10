// NovaBase Studio: realtime viewer slice. Subscribe to a collection over
// the realtime (SSE) API and watch live create/update/delete events roll
// in, Supabase Realtime-inspector style.

const MAX_EVENTS = 200;

export function realtimeViewer(route) {
    const data = store({
        collection: route.query?.collection?.[0] || "",
        subscribed: false,
        connecting: false,
        events: [],
        totalCount: 0,
        errorMsg: "",
    });

    let unsubscribeFn = null;

    function collections() {
        return (app.store.collections || []).filter((c) => !c.system);
    }

    async function subscribe() {
        if (data.subscribed || data.connecting || !data.collection) return;
        data.connecting = true;
        data.errorMsg = "";
        try {
            unsubscribeFn = await app.pb.collection(data.collection).subscribe("*", (e) => {
                data.totalCount++;
                data.events = [
                    {
                        action: e.action,
                        record: e.record,
                        at: new Date(),
                        seq: data.totalCount,
                    },
                    ...data.events,
                ].slice(0, MAX_EVENTS);
            });
            data.subscribed = true;
            data.connecting = false;
        } catch (err) {
            if (!err?.isAbort) {
                data.connecting = false;
                data.errorMsg = err?.response?.message || err?.message || "Failed to subscribe.";
            }
        }
    }

    async function unsubscribe() {
        try {
            if (unsubscribeFn) await unsubscribeFn();
        } catch (err) { /* already closed */ }
        unsubscribeFn = null;
        data.subscribed = false;
    }

    function onCollectionChange(name) {
        unsubscribe();
        data.collection = name;
        data.events = [];
        data.totalCount = 0;
    }

    const ACTION_STYLE = {
        create: { color: "var(--studioAccent)", label: "INSERT" },
        update: { color: "#e5b567", label: "UPDATE" },
        delete: { color: "var(--studioDanger)", label: "DELETE" },
    };

    function eventRow(ev) {
        const st = ACTION_STYLE[ev.action]
            || { color: "var(--studioTextMuted)", label: ev.action?.toUpperCase() || "?" };
        return t.div(
            { className: "studio-rt-event" },
            t.div(
                { className: "studio-rt-event-head" },
                t.span({ className: "studio-rt-badge", style: `color:${st.color};border-color:${st.color}` }, st.label),
                t.span({ className: "studio-rt-id" }, ev.record?.id || "-"),
                t.span({ className: "studio-rt-at" }, ev.at.toLocaleTimeString()),
            ),
            t.pre({ className: "studio-rt-json" }, JSON.stringify(ev.record, null, 2)),
        );
    }

    return t.div(
        {
            className: "studio-table studio-rt",
            onunmount: () => unsubscribe(),
        },
        // toolbar
        t.div(
            { className: "studio-toolbar" },
            t.span({ className: "studio-toolbar-title" }, "Realtime"),
            t.select(
                {
                    className: "studio-collection-select",
                    onchange: (e) => onCollectionChange(e.target.value),
                },
                t.option({ value: "", selected: () => !data.collection }, "Select a collection..."),
                ...collections().map((c) =>
                    t.option({ value: c.name, selected: () => data.collection == c.name }, c.name)
                ),
            ),
            t.button(
                {
                    type: "button",
                    className: () =>
                        `btn btn-sm ${data.subscribed ? "outline" : "studio-run-btn"} ${
                            data.connecting ? "loading" : ""
                        }`,
                    disabled: () => !data.collection || data.connecting,
                    onclick: () => data.subscribed ? unsubscribe() : subscribe(),
                },
                t.i({ className: () => data.subscribed ? "ri-stop-fill" : "ri-play-fill", ariaHidden: true }),
                t.span({ className: "txt" }, () => data.subscribed ? "Stop" : "Listen"),
            ),
            t.button(
                {
                    type: "button",
                    className: "btn btn-sm transparent secondary",
                    title: "Clear the event feed",
                    onclick: () => {
                        data.events = [];
                        data.totalCount = 0;
                    },
                },
                t.i({ className: "ri-delete-bin-line", ariaHidden: true }),
                t.span({ className: "txt" }, "Clear"),
            ),
            t.div({ className: "flex-fill" }),
            t.span(
                { className: "studio-rt-status" },
                () =>
                    data.subscribed
                        ? t.span(
                            { className: "studio-rt-live" },
                            t.i({ className: "ri-circle-fill", ariaHidden: true }),
                            " live",
                        )
                        : "idle",
            ),
            t.span(
                { className: "txt-hint studio-sql-meta" },
                () => `${data.totalCount} event${data.totalCount == 1 ? "" : "s"}`,
            ),
        ),
        // error banner
        t.div(
            { className: "studio-sql-error", hidden: () => !data.errorMsg },
            () => t.span({}, data.errorMsg),
        ),
        // feed
        t.div(
            { className: "studio-grid-wrap studio-rt-feed" },
            () => {
                data.events; // reactive dep
                if (!data.events.length) {
                    return t.div(
                        { className: "studio-empty" },
                        data.subscribed
                            ? `Listening on "${data.collection}" - create, update or delete a record to see it here.`
                            : "Pick a collection and press Listen.",
                    );
                }
                return t.div({}, ...data.events.map(eventRow));
            },
        ),
    );
}
