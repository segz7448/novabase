// NovaBase Studio: CSV/JSON import screen. Pick a collection, upload a file,
// map columns to fields, dry run, then import with per-row error reporting.

export function dataImport() {
    const api = (path, opts) => app.pb.send(path, Object.assign({ requestKey: null }, opts || {}));
    const state = { collections: [], fields: [], columns: [], mapping: {}, fileText: "", fileName: "" };

    const collection = t.select({ className: "studio-input", ariaLabel: "Collection" });
    const fileInput = t.input({
        className: "studio-input",
        type: "file",
        ariaLabel: "CSV or JSON file",
        accept: ".csv,.json,text/csv,application/json",
    });
    const mappingWrap = t.div({});
    const output = t.div({});
    const dryRun = t.button({ type: "button", className: "btn transparent" }, "Dry run");
    const run = t.button({ type: "button", className: "btn btn-primary" }, "Import");
    const onError = t.select(
        { className: "studio-input", ariaLabel: "On error" },
        t.option({ value: "abort", selected: true }, "Abort the whole import on a bad row"),
        t.option({ value: "skip" }, "Skip bad rows, import the rest"),
    );

    function showResult(r) {
        output.textContent = "";
        output.append(
            t.p(
                { className: "txt-hint" },
                `${
                    r.dryRun
                        ? "Dry run: nothing written. "
                        : ""
                }${r.imported} imported, ${r.failed} failed of ${r.total}.`,
            ),
        );
        if (r.errors && r.errors.length) {
            output.append(
                t.div(
                    { className: "nb-table-wrap" },
                    t.table(
                        { className: "nb-table" },
                        t.thead({}, t.tr({}, t.th({}, "Row"), t.th({}, "Error"))),
                        t.tbody({}, ...r.errors.map((e) => t.tr({}, t.td({}, String(e.row)), t.td({}, e.message)))),
                    ),
                ),
            );
        }
    }

    function sniffColumns(text) {
        const trimmed = text.trim();
        if (trimmed.startsWith("[")) {
            try {
                const arr = JSON.parse(trimmed);
                const cols = new Set();
                for (const obj of arr.slice(0, 50)) {
                    Object.keys(obj || {}).forEach((k) => cols.add(k));
                }
                return [...cols];
            } catch (err) {
                return [];
            }
        }
        const first = trimmed.split("\n")[0] || "";
        // naive header split is enough for the mapping preview; the server parses properly
        return first.split(",").map((s) => s.trim()).filter(Boolean);
    }

    function renderMapping() {
        mappingWrap.textContent = "";
        if (!state.columns.length || !state.fields.length) return;
        mappingWrap.append(t.h3({}, "Column mapping"));
        for (const col of state.columns) {
            const sel = t.select(
                { className: "studio-input", ariaLabel: `Map ${col}` },
                t.option({ value: "" }, "(skip column)"),
                ...state.fields.map((f) => t.option({ value: f, selected: f == col || undefined }, f)),
            );
            sel.onchange = () => {
                state.mapping[col] = sel.value;
            };
            if (state.fields.includes(col)) state.mapping[col] = col;
            mappingWrap.append(
                t.label(
                    {
                        style:
                            "display:grid;grid-template-columns:1fr 1fr;gap:.5rem;align-items:center;margin:.3rem 0;",
                    },
                    t.span({}, col),
                    sel,
                ),
            );
        }
    }

    async function loadCollections() {
        const r = await api("/api/collections?perPage=200");
        state.collections = (r.items || []).filter((c) => c.type == "base" && !c.system);
        collection.textContent = "";
        for (const c of state.collections) {
            collection.append(t.option({ value: c.name }, c.name));
        }
        await loadFields();
    }

    async function loadFields() {
        const c = state.collections.find((x) => x.name == collection.value);
        state.fields = c
            ? (c.fields || []).filter((f) => !["file", "relation"].includes(f.type)).map((f) => f.name)
            : [];
        renderMapping();
    }
    collection.onchange = loadFields;

    fileInput.onchange = async () => {
        const file = fileInput.files && fileInput.files[0];
        if (!file) return;
        state.fileName = file.name;
        state.fileText = await file.text();
        state.columns = sniffColumns(state.fileText);
        state.mapping = {};
        renderMapping();
    };

    async function submit(dry) {
        if (!state.fileText) {
            output.textContent = "";
            output.append(t.p({ className: "txt-hint" }, "Choose a CSV or JSON file first."));
            return;
        }
        const fmt = state.fileName.endsWith(".json") || state.fileText.trim().startsWith("[") ? "json" : "csv";
        const mapping = {};
        for (const [k, v] of Object.entries(state.mapping)) {
            if (v != k) mapping[k] = v; // server auto-maps identical names; "" means skip
        }
        run.disabled = dryRun.disabled = true;
        try {
            const r = await api("/api/novabase/import/" + encodeURIComponent(collection.value), {
                method: "POST",
                body: { format: fmt, data: state.fileText, dryRun: dry, onError: onError.value, mapping },
            });
            showResult(r);
        } catch (err) {
            output.textContent = "";
            output.append(t.p({ className: "txt-hint" }, err?.response?.message || "Import failed."));
        } finally {
            run.disabled = dryRun.disabled = false;
        }
    }
    dryRun.onclick = () => submit(true);
    run.onclick = () => submit(false);

    loadCollections();

    return t.div(
        {},
        t.section(
            { className: "studio-settings-card" },
            t.h3({}, "Import CSV or JSON"),
            t.p(
                { className: "txt-hint" },
                "Upload a CSV with a header row, or a JSON array of objects. Columns matching field names map automatically; remap or skip any column. Dry run validates every row without writing. A failed abort import leaves no partial data: the whole import rolls back.",
            ),
            t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, "Collection"), collection),
            t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, "File"), fileInput),
            t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, "On error"), onError),
            t.div({ style: "display:flex;gap:.5rem;" }, dryRun, run),
        ),
        mappingWrap,
        t.section({ className: "studio-settings-card" }, t.h3({}, "Result"), output),
    );
}
