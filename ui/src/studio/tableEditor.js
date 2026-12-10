// Spreadsheet-style table editor for NovaBase Studio.
// Inline cell editing, row insert, row delete, column sort, raw filter
// and pagination on top of the regular records API.

const PER_PAGE = 50;

const EDITABLE = ["text", "email", "url", "number", "bool", "select", "date", "json", "editor"];

function esc(s) {
    return String(s ?? "").replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", "\"": "&quot;" }[c]));
}

function cellDisplay(f, v) {
    if (v === null || v === undefined || v === "") return { text: "NULL", nullish: true };
    if (f.type == "bool") return { text: v ? "true" : "false" };
    if (f.type == "json") return { text: typeof v == "string" ? v : JSON.stringify(v) };
    if (f.type == "relation") return { text: Array.isArray(v) ? v.join(", ") : String(v) };
    if (f.type == "file") {
        const n = Array.isArray(v) ? v.length : (v ? 1 : 0);
        return { text: n ? `${n} file${n > 1 ? "s" : ""}` : "NULL", nullish: !n };
    }
    return { text: String(v) };
}

export function tableEditor(route) {
    const collections = (app.store.collections || [])
        .filter((c) => (c.type == "base" || c.type == "auth") && !c.system)
        .sort((a, b) => a.name.localeCompare(b.name));

    const data = store({
        collection: null,
        records: [],
        page: 1,
        totalPages: 1,
        totalItems: 0,
        sort: "-@rowid",
        filter: route.query?.filter?.[0] || "",
        loading: false,
        selected: {},
        draft: null, // {} while inserting a new row
        editing: null, // "recordId:field"
    });

    function pickInitial() {
        const fromQuery = route.query?.collection?.[0];
        return collections.find((c) => c.name == fromQuery) || collections[0] || null;
    }

    function fields() {
        return (data.collection?.fields || []).filter((f) => f.type != "autodate" && !f.system && f.name != "id");
    }

    async function load() {
        if (!data.collection) return;
        data.loading = true;
        try {
            const res = await app.pb.collection(data.collection.name).getList(data.page, PER_PAGE, {
                sort: data.sort,
                filter: data.filter || undefined,
                requestKey: "studio-table",
            });
            data.records = res.items;
            data.totalPages = res.totalPages;
            data.totalItems = res.totalItems;
            data.selected = {};
        } catch (err) {
            if (!err.isAbort) app.checkApiError(err);
        }
        data.loading = false;
    }

    function setCollection(name) {
        const c = collections.find((x) => x.name == name);
        if (!c) return;
        data.collection = c;
        data.page = 1;
        data.sort = "-@rowid";
        data.filter = "";
        filterInput = "";
        data.draft = null;
        window.location.hash = `#/studio/table?collection=${encodeURIComponent(c.name)}`;
        load();
    }

    function toggleSort(f) {
        const name = f.name;
        data.sort = data.sort == "-" + name ? "+" + name : (data.sort == "+" + name ? "-" + name : "-" + name);
        load();
    }

    async function commitCell(rec, f, raw, inputEl) {
        const key = rec.id + ":" + f.name;
        if (data.editing != key) return; // stale blur after Enter commit
        let value = raw;
        try {
            if (f.type == "number") {
                if (raw.trim() === "") return cancelEdit();
                value = Number(raw);
                if (Number.isNaN(value)) throw new Error("not a number");
            } else if (f.type == "json") {
                value = raw.trim() === "" ? null : JSON.parse(raw);
            }
        } catch (err) {
            app.toasts.error(`Invalid ${f.type} value: ${err.message}`);
            inputEl?.focus();
            return;
        }
        try {
            const updated = await app.pb.collection(data.collection.name).update(rec.id, { [f.name]: value });
            Object.assign(rec, updated);
            data.editing = null;
            app.toasts.success(`${f.name} saved`);
        } catch (err) {
            app.checkApiError(err);
        }
    }

    async function commitBool(rec, f, checked) {
        try {
            const updated = await app.pb.collection(data.collection.name).update(rec.id, { [f.name]: checked });
            Object.assign(rec, updated);
        } catch (err) {
            app.checkApiError(err);
        }
    }

    function cancelEdit() {
        data.editing = null;
    }

    function cellEditor(rec, f) {
        const current = rec[f.name];
        if (f.type == "select" && !f.maxSelect) {
            return t.select(
                {
                    className: "studio-cell-input",
                    onchange: (e) => commitCell(rec, f, e.target.value),
                    onkeydown: (e) => e.key == "Escape" && cancelEdit(),
                    onmount: (el) => el.focus(),
                },
                t.option({ value: "", selected: !current }, "(none)"),
                ...(f.values || []).map((v) => t.option({ value: v, selected: v == current, textContent: v })),
            );
        }
        return t.input({
            className: "studio-cell-input",
            type: f.type == "number" ? "number" : "text",
            step: f.type == "number" ? "any" : undefined,
            value: f.type == "json" && current !== null && typeof current != "string"
                ? JSON.stringify(current)
                : (current ?? ""),
            onkeydown: (e) => {
                if (e.key == "Enter") commitCell(rec, f, e.target.value, e.target);
                if (e.key == "Escape") cancelEdit();
            },
            onblur: (e) => commitCell(rec, f, e.target.value, e.target),
            onmount: (el) => {
                el.focus();
                el.select();
            },
        });
    }

    function cell(rec, f) {
        const key = rec.id + ":" + f.name;
        const editable = EDITABLE.includes(f.type) && f.type != "bool";
        const disp = cellDisplay(f, rec[f.name]);

        if (f.type == "bool") {
            return t.td(
                { className: "studio-cell studio-cell-bool" },
                t.input({
                    type: "checkbox",
                    checked: !!rec[f.name],
                    onchange: (e) => commitBool(rec, f, e.target.checked),
                }),
            );
        }

        return t.td(
            {
                className: `studio-cell ${editable ? "editable" : "readonly"} ${disp.nullish ? "nullish" : ""}`,
                title: editable ? `${f.name} (${f.type}) - click to edit` : `${f.name} (${f.type})`,
                onclick: () => {
                    if (editable && data.editing != key) data.editing = key;
                },
            },
            () => data.editing == key ? cellEditor(rec, f) : t.span({ className: "studio-cell-text" }, disp.text),
        );
    }

    function draftCell(f) {
        const common = {
            className: "studio-cell-input",
            onkeydown: (e) => {
                if (e.key == "Escape") data.draft = null;
            },
        };
        if (f.type == "bool") {
            return t.td(
                { className: "studio-cell studio-cell-bool" },
                t.input({ type: "checkbox", onchange: (e) => data.draft[f.name] = e.target.checked }),
            );
        }
        if (f.type == "select" && !f.maxSelect) {
            return t.td(
                { className: "studio-cell" },
                t.select(
                    { ...common, onchange: (e) => data.draft[f.name] = e.target.value },
                    t.option({ value: "", textContent: "(none)" }),
                    ...(f.values || []).map((v) => t.option({ value: v, textContent: v })),
                ),
            );
        }
        return t.td(
            { className: "studio-cell" },
            t.input({
                ...common,
                type: f.type == "number" ? "number" : "text",
                step: f.type == "number" ? "any" : undefined,
                placeholder: f.type,
                oninput: (e) => data.draft[f.name] = e.target.value,
            }),
        );
    }

    async function saveDraft() {
        const payload = {};
        for (const f of fields()) {
            let v = data.draft[f.name];
            if (v === undefined || v === "") continue;
            if (f.type == "number") {
                v = Number(v);
                if (Number.isNaN(v)) return app.toasts.error(`${f.name}: not a number`);
            }
            if (f.type == "json") {
                try {
                    v = JSON.parse(v);
                } catch (err) {
                    return app.toasts.error(`${f.name}: invalid JSON`);
                }
            }
            payload[f.name] = v;
        }
        try {
            await app.pb.collection(data.collection.name).create(payload);
            data.draft = null;
            app.toasts.success("Row inserted");
            load();
        } catch (err) {
            app.checkApiError(err);
        }
    }

    async function deleteSelected() {
        const ids = Object.keys(data.selected).filter((k) => data.selected[k]);
        if (!ids.length) return;
        if (
            !window.confirm(
                `Delete ${ids.length} row${
                    ids.length > 1 ? "s" : ""
                } from "${data.collection.name}"? This cannot be undone.`,
            )
        ) {
            return;
        }
        let failed = 0;
        for (const id of ids) {
            try {
                await app.pb.collection(data.collection.name).delete(id);
            } catch (err) {
                failed++;
                if (!err.isAbort) app.checkApiError(err, failed == 1);
            }
        }
        if (!failed) app.toasts.success(`Deleted ${ids.length} row${ids.length > 1 ? "s" : ""}`);
        load();
    }

    let filterInput = route.query?.filter?.[0] || ""; // plain var: reactive state would rebuild the input mid-typing

    function applyFilter() {
        const dom = document.querySelector(".studio-filter-input");
        if (dom) filterInput = dom.value; // read the live DOM value, handler semantics aside
        data.filter = (filterInput || "").trim();
        data.page = 1;
        load();
    }

    data.collection = pickInitial();
    load();

    if (!collections.length) {
        return t.div(
            { className: "studio-empty" },
            t.h5({}, "No editable collections yet"),
            t.p(
                { className: "txt-hint" },
                "Create a collection first, then come back to edit its rows like a spreadsheet.",
            ),
        );
    }

    return t.div(
        { className: "studio-table-editor" },
        // toolbar
        t.div(
            { className: "studio-toolbar" },
            t.select(
                {
                    className: "studio-collection-picker",
                    onchange: (e) => setCollection(e.target.value),
                },
                ...collections.map((c) =>
                    t.option({ value: c.name, selected: data.collection?.name == c.name }, `${c.name} (${c.type})`)
                ),
            ),
            t.input({
                className: "studio-filter-input",
                placeholder: "Filter, e.g. title ~ \"abc\" && n > 5",
                value: filterInput,
                oninput: (e) => filterInput = (e && e.target) ? e.target.value : e,
                onkeydown: (e) => e.key == "Enter" && applyFilter(),
            }),
            t.button(
                { type: "button", className: "btn btn-sm outline", onclick: applyFilter },
                t.i({ className: "ri-filter-3-line", ariaHidden: true }),
                t.span({ className: "txt" }, "Apply"),
            ),
            t.button(
                {
                    type: "button",
                    className: "btn btn-sm transparent secondary",
                    hidden: () => !data.filter,
                    onclick: (e) => {
                        data.filter = "";
                        filterInput = "";
                        const inp = e.target.closest(".studio-toolbar")?.querySelector(".studio-filter-input");
                        if (inp) inp.value = "";
                        data.page = 1;
                        load();
                    },
                },
                t.i({ className: "ri-close-line", ariaHidden: true }),
                t.span({ className: "txt" }, "Clear"),
            ),
            t.div({ className: "flex-fill" }),
            t.button(
                {
                    type: "button",
                    className: "btn btn-sm btn-danger outline",
                    hidden: () => !Object.values(data.selected).filter(Boolean).length,
                    onclick: deleteSelected,
                },
                t.i({ className: "ri-delete-bin-line", ariaHidden: true }),
                t.span(
                    { className: "txt" },
                    () => `Delete ${Object.values(data.selected).filter(Boolean).length}`,
                ),
            ),
            t.button(
                {
                    type: "button",
                    className: "btn btn-sm",
                    onclick: () => data.draft = {},
                    disabled: () => !!data.draft,
                },
                t.i({ className: "ri-add-line", ariaHidden: true }),
                t.span({ className: "txt" }, "Insert row"),
            ),
            app.components.refreshButton({
                onclick: () => load(),
                className: "btn transparent circle secondary rotate-btn",
            }),
        ),
        // grid
        t.div(
            { className: "studio-grid-wrap" },
            () => {
                if (data.loading && !data.records.length) {
                    return t.div({ className: "studio-empty" }, t.div({ className: "loader loader-lg" }));
                }
                const cols = fields();
                return t.table(
                    { className: "studio-grid" },
                    t.thead(
                        {},
                        t.tr(
                            {},
                            t.th({ className: "studio-col-check" }, ""),
                            t.th(
                                { className: "studio-col-id" },
                                t.span({}, "id"),
                                t.span({ className: "studio-type" }, "pk"),
                            ),
                            ...cols.map((f) =>
                                t.th(
                                    { className: "studio-col-sortable", onclick: () => toggleSort(f) },
                                    t.span({}, f.name),
                                    t.span({ className: "studio-type" }, f.type),
                                    data.sort == "-" + f.name
                                        ? t.i({ className: "ri-arrow-down-line studio-sort" })
                                        : data.sort == "+" + f.name
                                        ? t.i({ className: "ri-arrow-up-line studio-sort" })
                                        : undefined,
                                )
                            ),
                            t.th({ className: "studio-col-meta" }, t.span({}, "created")),
                            t.th({ className: "studio-col-meta" }, t.span({}, "updated")),
                        ),
                    ),
                    t.tbody(
                        {},
                        ...(() => {
                            // force the grid wrap to rebuild on any of these
                            data.editing;
                            data.draft;
                            data.selected;
                            data.sort;
                            const rows = [];
                            if (data.draft) {
                                rows.push(t.tr(
                                    { className: "studio-draft-row" },
                                    t.td(
                                        { className: "studio-col-check" },
                                        t.button({
                                            type: "button",
                                            className: "btn btn-xs transparent secondary",
                                            title: "Save row",
                                            onclick: saveDraft,
                                        }, t.i({ className: "ri-check-line" })),
                                        t.button({
                                            type: "button",
                                            className: "btn btn-xs transparent secondary",
                                            title: "Cancel",
                                            onclick: () => data.draft = null,
                                        }, t.i({ className: "ri-close-line" })),
                                    ),
                                    t.td(
                                        { className: "studio-cell readonly nullish" },
                                        t.span({ className: "studio-cell-text" }, "new"),
                                    ),
                                    ...cols.map((f) => draftCell(f)),
                                    t.td({ className: "studio-cell readonly nullish" }, "-"),
                                    t.td({ className: "studio-cell readonly nullish" }, "-"),
                                ));
                            }
                            for (const rec of data.records) {
                                rows.push(t.tr(
                                    { className: () => data.selected[rec.id] ? "studio-row selected" : "studio-row" },
                                    t.td(
                                        { className: "studio-col-check" },
                                        t.input({
                                            type: "checkbox",
                                            checked: () => !!data.selected[rec.id],
                                            onchange: (e) =>
                                                data.selected = { ...data.selected, [rec.id]: e.target.checked },
                                        }),
                                    ),
                                    t.td({
                                        className: "studio-cell readonly studio-col-id",
                                        title: "Click to copy",
                                        onclick: () => {
                                            navigator.clipboard?.writeText(rec.id);
                                            app.toasts.success("id copied");
                                        },
                                    }, t.span({ className: "studio-cell-text mono" }, rec.id)),
                                    ...cols.map((f) => cell(rec, f)),
                                    t.td(
                                        { className: "studio-cell readonly studio-col-meta" },
                                        t.span({ className: "studio-cell-text" }, rec.created || "-"),
                                    ),
                                    t.td(
                                        { className: "studio-cell readonly studio-col-meta" },
                                        t.span({ className: "studio-cell-text" }, rec.updated || "-"),
                                    ),
                                ));
                            }
                            if (!rows.length) {
                                rows.push(
                                    t.tr(
                                        {},
                                        t.td(
                                            { colSpan: cols.length + 4, className: "studio-empty-cell" },
                                            "No rows. Click Insert row to add one.",
                                        ),
                                    ),
                                );
                            }
                            return rows;
                        })(),
                    ),
                );
            },
        ),
        // footer / pagination
        t.div(
            { className: "studio-footer" },
            t.span({ className: "txt-hint" }, () => `${data.totalItems} row${data.totalItems == 1 ? "" : "s"}`),
            t.div({ className: "flex-fill" }),
            t.button(
                {
                    type: "button",
                    className: "btn btn-sm transparent secondary",
                    disabled: () => data.page <= 1,
                    onclick: () => {
                        data.page--;
                        load();
                    },
                },
                t.i({ className: "ri-arrow-left-s-line" }),
                t.span({ className: "txt" }, "Prev"),
            ),
            t.span({ className: "studio-page-label" }, () => `Page ${data.page} / ${Math.max(1, data.totalPages)}`),
            t.button(
                {
                    type: "button",
                    className: "btn btn-sm transparent secondary",
                    disabled: () => data.page >= data.totalPages,
                    onclick: () => {
                        data.page++;
                        load();
                    },
                },
                t.span({ className: "txt" }, "Next"),
                t.i({ className: "ri-arrow-right-s-line" }),
            ),
        ),
    );
}
