export function schemaPlan() {
    let busy = false;
    const status = t.p({ role: "status", className: "studio-settings-status" });
    const text = t.textarea({
        className: "studio-input",
        ariaLabel: "Schema plan JSON",
        rows: 10,
        spellcheck: false,
        required: true,
        placeholder: "{\"desired\":[...],\"renames\":[]}",
    });
    const files = t.input({
        type: "file",
        accept: ".json,application/json",
        ariaLabel: "Choose desired schema export",
    });
    const compare = t.button({ type: "submit", className: "btn btn-primary" }, "Compare with current schema");
    const out = t.div({ className: "studio-monitor-list", ariaLive: "polite" });
    files.addEventListener("change", async () => {
        try {
            const file = files.files?.[0];
            if (!file) return;
            if (file.size > 4 * 1024 * 1024) throw new Error("Choose a JSON export up to 4 MiB.");
            const draft = JSON.parse(await file.text());
            text.value = JSON.stringify(Array.isArray(draft) ? { desired: draft, renames: [] } : draft, null, 2);
            status.textContent = "Schema loaded. Review then compare.";
        } catch (e) {
            status.textContent = e.message;
        } finally {
            files.value = "";
        }
    });
    async function submit(e) {
        e.preventDefault();
        if (busy) return;
        busy = true;
        compare.disabled = true;
        out.replaceChildren();
        status.textContent = "Comparing schemas...";
        try {
            const input = JSON.parse(text.value);
            const plan = await app.pb.send("/api/novabase/schema-plan", {
                method: "POST",
                body: Array.isArray(input) ? { desired: input } : input,
                requestKey: null,
            });
            const download = () => {
                const path = URL.createObjectURL(new Blob([plan.migration], { type: "text/javascript" }));
                t.a({ href: path, download: `${Math.floor(Date.now() / 1000)}_reviewed_schema_plan.js` }).click();
                setTimeout(() => URL.revokeObjectURL(path), 3000);
            };
            status.textContent =
                `${plan.changes.length} changes, ${plan.blockers.length} blockers. No changes applied.`;
            out.replaceChildren(
                t.p({ className: "txt-hint" }, `Current schema SHA-256: ${plan.baseline}`),
                ...plan.changes.map(c =>
                    t.article(
                        { className: "studio-obs-card studio-monitor-card" },
                        t.strong({}, `${c.collection}: ${c.kind}`),
                        t.p({}, [c.from, c.to].filter(Boolean).join(" → ")),
                        t.p({ className: "txt-hint" }, c.risk + (c.confirmed ? " · stable ID confirmed" : "")),
                    )
                ),
                ...(plan.blockers.length
                    ? [
                        t.h4({}, "Review before generating a migration"),
                        t.ul({}, ...plan.blockers.map(x => t.li({}, x))),
                    ]
                    : []),
                plan.migration
                    ? t.button(
                        { type: "button", className: "btn outline", onclick: download },
                        "Download migration candidate",
                    )
                    : "",
            );
        } catch (err) {
            status.textContent = err?.response?.message || err.message;
        } finally {
            busy = false;
            compare.disabled = false;
        }
    }
    return t.div(
        { className: "studio-section studio-observability" },
        t.div(
            { className: "studio-obs-body" },
            t.section(
                { className: "panel studio-obs-panel" },
                t.h3({}, "Schema change plan"),
                t.p(
                    { className: "txt-hint" },
                    "Compare a checked-in collection export with the current instance. A plan never changes the live database.",
                ),
                t.form({ onsubmit: submit }, files, text, compare),
                status,
                out,
            ),
        ),
    );
}
