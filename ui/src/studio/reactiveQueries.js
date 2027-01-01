// NovaBase Studio: saved SQL queries whose rows are pushed when they change.
export function reactiveQueries() {
    const name = t.input({ className: "studio-input", ariaLabel: "Name", placeholder: "open_orders" });
    const sql = t.textarea({
        className: "studio-input",
        ariaLabel: "SQL",
        rows: 4,
        placeholder: "SELECT count(*) AS orders FROM orders WHERE owner = :auth_id",
    });
    const access = t.select(
        { className: "studio-input", ariaLabel: "Who can subscribe" },
        t.option({ value: "superuser" }, "Superusers only"),
        t.option({ value: "signedIn" }, "Any signed in account"),
    );
    const save = t.button({ type: "button", className: "btn btn-primary" }, "Save query");
    const status = t.p({ role: "status" });
    const list = t.div({ className: "studio-monitor-list" });
    const live = t.pre({ style: "white-space: pre-wrap; overflow-wrap: anywhere" }, "Pick Watch on a saved query.");
    const field = (label, input) => t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, label, input);
    let mounted = true;
    let stop = null;
    const fail = (e, fallback) => (status.textContent = e?.response?.data?.sql?.message
        || e?.response?.message || e?.message || fallback);

    async function unwatch() {
        const close = stop;
        stop = null;
        await close?.();
    }

    async function watch(query) {
        try {
            await unwatch();
            live.textContent = "Waiting for rows...";
            const close = await app.pb.realtime.subscribe("novabase-query/" + query, data => {
                live.textContent = data.error || JSON.stringify(data.rows.slice(0, 50), null, 2);
            });
            if (!mounted) await close();
            else stop = close;
            status.textContent = `Watching novabase-query/${query}`;
        } catch (e) {
            fail(e, "Could not subscribe.");
        }
    }

    async function load() {
        try {
            const records = await app.pb.collection("_nb_queries").getFullList({ sort: "name", requestKey: null });
            list.replaceChildren(
                ...records.map(r =>
                    t.article(
                        { className: "studio-obs-card studio-monitor-card" },
                        t.strong({}, r.name),
                        t.p({}, r.access == "signedIn" ? "Any signed in account" : "Superusers only"),
                        t.pre({ style: "white-space: pre-wrap; overflow-wrap: anywhere" }, r.sql),
                        t.div(
                            { style: "display:flex;gap:.5rem;" },
                            t.button(
                                { type: "button", className: "btn outline", onclick: () => watch(r.name) },
                                "Watch",
                            ),
                            t.button(
                                {
                                    type: "button",
                                    className: "btn transparent",
                                    onclick: () =>
                                        app.modals.confirm(`Delete the query ${r.name}?`, async () => {
                                            await app.pb.collection("_nb_queries").delete(r.id);
                                            await load();
                                        }),
                                },
                                "Delete",
                            ),
                        ),
                    )
                ),
            );
            if (!records.length) list.replaceChildren(t.p({ className: "txt-hint" }, "No saved queries yet."));
        } catch (e) {
            fail(e, "Could not list the queries.");
        }
    }

    save.onclick = async () => {
        save.disabled = true;
        try {
            await app.pb.collection("_nb_queries").create({
                name: name.value.trim(),
                sql: sql.value,
                access: access.value,
            });
            status.textContent = "Saved.";
            await load();
        } catch (e) {
            fail(e, "Could not save the query.");
        } finally {
            save.disabled = false;
        }
    };

    load();
    return t.div(
        {
            className: "studio-content",
            onunmount: () => {
                mounted = false;
                void unwatch();
            },
        },
        t.section(
            { className: "studio-settings-card" },
            t.h3({}, "Reactive queries"),
            t.p(
                { className: "txt-hint" },
                "Collection API rules do not apply to these queries. For signed in accounts, limit the rows in the SQL, for example with :auth_id.",
            ),
            field("Name", name),
            field("SQL", sql),
            field("Who can subscribe", access),
            save,
            status,
        ),
        t.section({ className: "studio-settings-card" }, t.h3({}, "Saved queries"), list),
        t.section({ className: "studio-settings-card" }, t.h3({}, "Live rows"), live),
    );
}
