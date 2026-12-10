// NovaBase Studio: auth users slice. Supabase Authentication > Users
// style: list users of an auth collection, create, verify/unverify,
// delete. Lightweight - full account detail stays in Collections.

export function authUsers(route) {
    const data = store({
        collection: route.query?.collection?.[0] || "",
        records: [],
        loading: false,
        showCreate: false,
        creating: false,
        errorMsg: "",
    });

    // draft create form lives in plain vars (never in the reactive store)
    let draftEmail = "";
    let draftPassword = "";
    let draftName = "";

    function authCollections() {
        return (app.store.collections || []).filter((c) => c.type == "auth");
    }

    if (!data.collection) {
        const first = authCollections()[0];
        if (first) data.collection = first.name;
    }

    async function load() {
        if (!data.collection) return;
        data.loading = true;
        try {
            const res = await app.pb.collection(data.collection).getList(1, 200, {
                sort: "-@rowid",
                requestKey: "studio-auth-list",
            });
            data.records = res.items;
            data.loading = false;
        } catch (err) {
            if (!err?.isAbort) {
                data.loading = false;
                data.errorMsg = err?.response?.message || err?.message || "Failed to load users.";
            }
        }
    }

    async function createUser() {
        if (data.creating) return;
        const email = draftEmail.trim();
        const password = draftPassword;
        if (!email || !password) {
            data.errorMsg = "Email and password are required.";
            return;
        }
        data.creating = true;
        data.errorMsg = "";
        try {
            await app.pb.collection(data.collection).create({
                email,
                password,
                passwordConfirm: password,
                name: draftName.trim() || undefined,
            });
            draftEmail = draftPassword = draftName = "";
            data.creating = false;
            data.showCreate = false;
            app.toasts.success("User created.");
            load();
        } catch (err) {
            if (!err?.isAbort) {
                data.creating = false;
                data.errorMsg = err?.response?.message || err?.message || "Failed to create user.";
            }
        }
    }

    async function toggleVerified(rec) {
        try {
            await app.pb.collection(data.collection).update(rec.id, { verified: !rec.verified });
            app.toasts.success(rec.verified ? "Marked unverified." : "Marked verified.");
            load();
        } catch (err) {
            if (!err?.isAbort) app.checkApiError(err);
        }
    }

    async function deleteUser(rec) {
        try {
            await app.pb.collection(data.collection).delete(rec.id);
            app.toasts.success("User deleted.");
            load();
        } catch (err) {
            if (!err?.isAbort) app.checkApiError(err);
        }
    }

    function userRow(rec) {
        return t.tr(
            { className: "studio-row" },
            t.td(
                {
                    className: "studio-cell readonly studio-col-id",
                    title: "Click to copy",
                    onclick: () => {
                        navigator.clipboard?.writeText(rec.id);
                        app.toasts.success("id copied");
                    },
                },
                t.span({ className: "studio-cell-text mono" }, rec.id),
            ),
            t.td({ className: "studio-cell readonly" }, t.span({ className: "studio-cell-text" }, rec.email || "-")),
            t.td(
                { className: "studio-cell readonly" + (rec.name ? "" : " nullish") },
                t.span({ className: "studio-cell-text" }, rec.name || "NULL"),
            ),
            t.td(
                { className: "studio-cell readonly" },
                t.span(
                    { className: "studio-auth-badge " + (rec.verified ? "verified" : "unverified") },
                    rec.verified ? "verified" : "unverified",
                ),
            ),
            t.td(
                { className: "studio-cell readonly studio-col-meta" },
                t.span({ className: "studio-cell-text" }, rec.created || "-"),
            ),
            t.td(
                { className: "studio-cell readonly studio-auth-actions" },
                t.button(
                    {
                        type: "button",
                        className: "btn btn-xs transparent secondary",
                        title: rec.verified ? "Mark unverified" : "Mark verified",
                        onclick: () => toggleVerified(rec),
                    },
                    t.i({ className: rec.verified ? "ri-close-circle-line" : "ri-checkbox-circle-line" }),
                ),
                t.button(
                    {
                        type: "button",
                        className: "btn btn-xs transparent secondary studio-danger-btn",
                        title: "Delete user",
                        onclick: () => deleteUser(rec),
                    },
                    t.i({ className: "ri-delete-bin-line" }),
                ),
            ),
        );
    }

    load();

    return t.div(
        { className: "studio-table studio-auth" },
        t.div(
            { className: "studio-toolbar" },
            t.span({ className: "studio-toolbar-title" }, "Authentication"),
            t.select(
                {
                    className: "studio-collection-select",
                    onchange: (e) => {
                        data.collection = e.target.value;
                        load();
                    },
                },
                ...authCollections().map((c) =>
                    t.option({ value: c.name, selected: () => data.collection == c.name }, c.name)
                ),
            ),
            t.a(
                {
                    href: () => "#/collections?collection=" + data.collection,
                    className: "btn btn-sm transparent secondary studio-xlink",
                    title: "Open this auth collection in the Collections dashboard",
                },
                t.i({ className: "ri-database-2-line", ariaHidden: true }),
                t.span({ className: "txt" }, "Collection"),
            ),
            t.div({ className: "flex-fill" }),
            t.button(
                {
                    type: "button",
                    className: "btn btn-sm studio-run-btn",
                    onclick: () => data.showCreate = !data.showCreate,
                },
                t.i({ className: "ri-add-line", ariaHidden: true }),
                t.span({ className: "txt" }, "Create user"),
            ),
        ),
        // inline create form
        t.div(
            { className: "studio-auth-create", hidden: () => !data.showCreate },
            t.input({
                className: "studio-cell-input studio-auth-input",
                type: "email",
                placeholder: "Email",
                oninput: (e) => draftEmail = e.target.value,
            }),
            t.input({
                className: "studio-cell-input studio-auth-input",
                type: "text",
                placeholder: "Name (optional)",
                oninput: (e) => draftName = e.target.value,
            }),
            t.input({
                className: "studio-cell-input studio-auth-input",
                type: "password",
                placeholder: "Password",
                oninput: (e) => draftPassword = e.target.value,
                onkeydown: (e) => {
                    if (e.key == "Enter") createUser();
                },
            }),
            t.button(
                {
                    type: "button",
                    className: () => `btn btn-sm studio-run-btn ${data.creating ? "loading" : ""}`,
                    disabled: () => data.creating,
                    onclick: createUser,
                },
                t.span({ className: "txt" }, "Create"),
            ),
        ),
        t.div(
            { className: "studio-sql-error", hidden: () => !data.errorMsg },
            () => t.span({}, data.errorMsg),
        ),
        t.div(
            { className: "studio-grid-wrap" },
            () => {
                data.records;
                data.loading; // reactive deps
                if (data.loading && !data.records.length) {
                    return t.div({ className: "studio-empty" }, t.div({ className: "loader loader-lg" }));
                }
                return t.table(
                    { className: "studio-grid studio-auth-grid" },
                    t.thead(
                        {},
                        t.tr(
                            {},
                            t.th({}, t.span({}, "id"), t.span({ className: "studio-type" }, "pk")),
                            t.th({}, t.span({}, "email"), t.span({ className: "studio-type" }, "email")),
                            t.th({}, t.span({}, "name"), t.span({ className: "studio-type" }, "text")),
                            t.th({}, t.span({}, "verified"), t.span({ className: "studio-type" }, "bool")),
                            t.th({}, t.span({}, "created"), t.span({ className: "studio-type" }, "autodate")),
                            t.th({}, t.span({}, "actions")),
                        ),
                    ),
                    t.tbody(
                        {},
                        ...(data.records.length
                            ? data.records.map(userRow)
                            : [t.tr({}, t.td({ colSpan: 6, className: "studio-empty-cell" }, "No users yet."))]),
                    ),
                );
            },
        ),
    );
}
