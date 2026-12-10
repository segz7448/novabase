// NovaBase Studio: RLS policies slice. PocketBase API rules are the RLS
// equivalent - one panel per collection showing list/view/create/update/
// delete rules with status badges and inline editing.

const RULE_FIELDS = ["listRule", "viewRule", "createRule", "updateRule", "deleteRule"];
const RULE_LABELS = {
    listRule: "LIST",
    viewRule: "VIEW",
    createRule: "INSERT",
    updateRule: "UPDATE",
    deleteRule: "DELETE",
};

export function policiesEditor(route) {
    const data = store({
        collections: [],
        loading: false,
        editing: null, // collection id
        saving: false,
        errorMsg: "",
    });

    // draft rule edits live outside the reactive store
    let draftRules = {};

    function ruleState(v) {
        if (v === null || v === undefined) return { cls: "locked", label: "locked" };
        if (v === "") return { cls: "public", label: "public" };
        return { cls: "custom", label: "custom" };
    }

    async function load() {
        data.loading = true;
        try {
            const res = await app.pb.collections.getList(1, 100, { requestKey: "studio-policies" });
            data.collections = res.items.filter((c) => !c.system);
            data.loading = false;
        } catch (err) {
            if (!err?.isAbort) {
                data.loading = false;
                data.errorMsg = err?.response?.message || err?.message || "Failed to load collections.";
            }
        }
    }

    function startEdit(c) {
        draftRules = {};
        for (const f of RULE_FIELDS) draftRules[f] = c[f] === null || c[f] === undefined ? null : c[f];
        data.editing = c.id;
        data.errorMsg = "";
    }

    async function save(c) {
        if (data.saving) return;
        data.saving = true;
        data.errorMsg = "";
        try {
            const body = {};
            for (const f of RULE_FIELDS) body[f] = draftRules[f];
            await app.pb.collections.update(c.id, body);
            data.saving = false;
            data.editing = null;
            app.toasts.success(`Policies updated for ${c.name}.`);
            load();
        } catch (err) {
            if (!err?.isAbort) {
                data.saving = false;
                data.errorMsg = err?.response?.message || err?.message || "Failed to save policies.";
            }
        }
    }

    function ruleInput(c, f) {
        const st = ruleState(c[f]);
        return t.div(
            { className: "studio-pol-rule" },
            t.div(
                { className: "studio-pol-rule-head" },
                t.span({ className: "studio-pol-rule-name" }, RULE_LABELS[f]),
                t.span({ className: `studio-pol-badge ${st.cls}` }, st.label),
            ),
            t.input({
                className: "studio-cell-input studio-pol-input",
                placeholder: c[f] === null
                    ? "locked (superuser only) - type a rule to unlock"
                    : "empty = public, e.g. owner = @request.auth.id",
                value: c[f] === null || c[f] === undefined ? "" : c[f],
                oninput: (e) => draftRules[f] = e.target.value === "" ? "" : e.target.value,
            }),
        );
    }

    function collectionCard(c) {
        const open = () => data.editing == c.id;
        return t.div(
            { className: "studio-pol-card" },
            t.div(
                { className: "studio-pol-card-head" },
                t.i({ className: c.type == "auth" ? "ri-user-3-line" : "ri-database-2-line", ariaHidden: true }),
                t.span({ className: "studio-pol-name" }, c.name),
                t.span({ className: "studio-type" }, c.type),
                ...RULE_FIELDS.map((f) => {
                    const st = ruleState(c[f]);
                    return t.span({
                        className: `studio-pol-badge sm ${st.cls}`,
                        title: `${RULE_LABELS[f]}: ${st.label}`,
                    }, RULE_LABELS[f][0]);
                }),
                t.div({ className: "flex-fill" }),
                t.a(
                    {
                        href: "#/collections?collection=" + c.name,
                        className: "btn btn-xs transparent secondary studio-xlink",
                        title: "Open this collection in the Collections dashboard",
                    },
                    t.i({ className: "ri-database-2-line", ariaHidden: true }),
                ),
                t.button(
                    {
                        type: "button",
                        className: "btn btn-xs outline studio-pol-edit-btn",
                        onclick: () => open() ? (data.editing = null) : startEdit(c),
                    },
                    () => open() ? "Close" : "Edit rules",
                ),
            ),
            t.div(
                { className: "studio-pol-body", hidden: () => data.editing != c.id },
                ...RULE_FIELDS.map((f) => ruleInput(c, f)),
                t.div(
                    { className: "studio-pol-foot" },
                    t.button(
                        {
                            type: "button",
                            className: () => `btn btn-sm studio-run-btn ${data.saving ? "loading" : ""}`,
                            disabled: () => data.saving,
                            onclick: () => save(c),
                        },
                        t.span({ className: "txt" }, "Save policies"),
                    ),
                    t.button(
                        {
                            type: "button",
                            className: "btn btn-sm transparent secondary",
                            onclick: () => data.editing = null,
                        },
                        "Cancel",
                    ),
                ),
            ),
        );
    }

    load();

    return t.div(
        { className: "studio-table studio-pol" },
        t.div(
            { className: "studio-toolbar" },
            t.span({ className: "studio-toolbar-title" }, "RLS Policies"),
            t.span(
                { className: "txt-hint" },
                "PocketBase API rules - empty = public, locked = superuser only, otherwise a filter expression",
            ),
        ),
        t.div(
            { className: "studio-sql-error", hidden: () => !data.errorMsg },
            () => t.span({}, data.errorMsg),
        ),
        t.div(
            { className: "studio-grid-wrap studio-pol-list" },
            () => {
                data.collections;
                data.loading;
                data.editing; // reactive deps
                if (data.loading && !data.collections.length) {
                    return t.div({ className: "studio-empty" }, t.div({ className: "loader loader-lg" }));
                }
                return t.div({}, ...data.collections.map(collectionCard));
            },
        ),
    );
}
