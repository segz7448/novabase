const endpoint = "/api/novabase/policy-tests/run";
export function policyTests() {
    let active = false, busy = false;
    const status = t.p({ className: "studio-settings-status", role: "status" });
    const result = t.div({ className: "studio-monitor-list", ariaLive: "polite" });
    const text = t.textarea({
        className: "studio-input",
        ariaLabel: "Policy test matrix JSON",
        rows: 12,
        spellcheck: false,
        required: true,
    });
    const example = {
        subjects: [],
        fixtures: [],
        cases: [{
            name: "Guest sees no records",
            as: "guest",
            collection: "replace_me",
            method: "GET",
            status: 200,
            ids: [],
        }],
    };
    text.value = JSON.stringify(example, null, 2);
    const run = t.button({ type: "submit", className: "btn btn-primary" }, "Run policy matrix");
    const load = t.input({ type: "file", accept: "application/json,.json", ariaLabel: "Open saved policy matrix" });
    load.addEventListener("change", async () => {
        try {
            const f = load.files?.[0];
            if (!f) return;
            if (f.size > 512 * 1024) throw Error("Matrix exceeds 512 KiB.");
            text.value = JSON.stringify(JSON.parse(await f.text()), null, 2);
            result.replaceChildren();
            status.textContent = "Matrix loaded. Review then run.";
            status.classList.remove("err");
        } catch (err) {
            status.textContent = err.message;
            status.classList.add("err");
        } finally {
            load.value = "";
        }
    });
    const download = t.button({
        type: "button",
        className: "btn transparent",
        onclick: () => {
            try {
                const data = JSON.stringify(JSON.parse(text.value), null, 2) + "\n";
                const url = URL.createObjectURL(new Blob([data], { type: "application/json" }));
                const link = t.a({ href: url, download: "novabase-policy-matrix.json" });
                link.click();
                setTimeout(() => URL.revokeObjectURL(url), 3000);
            } catch (err) {
                status.textContent = err.message;
                status.classList.add("err");
            }
        },
    }, "Save matrix JSON");
    async function execute(e) {
        e.preventDefault();
        if (!active || busy) return;
        busy = true;
        run.disabled = true;
        text.readOnly = true;
        load.disabled = true;
        status.classList.remove("err");
        status.textContent = "Running against isolated synthetic data...";
        result.replaceChildren();
        try {
            const matrix = JSON.parse(text.value);
            const data = await app.pb.send(endpoint, { method: "POST", body: matrix, requestKey: null });
            if (!active) return;
            status.textContent = `${data.passed} passed, ${data.failed} failed`;
            status.classList.toggle("err", data.failed > 0);
            result.replaceChildren(
                ...data.results.map(r =>
                    t.article(
                        { className: "studio-obs-card studio-monitor-card" },
                        t.strong({}, `${r.passed ? "PASS" : "FAIL"} · ${r.name}`),
                        t.p({ className: "txt-hint" }, `Expected HTTP ${r.expected}; got ${r.actual}.`),
                        ...(r.notes || []).map(note => t.p({}, note)),
                    )
                ),
            );
        } catch (err) {
            if (active) {
                status.textContent = err?.response?.message || err.message;
                status.classList.add("err");
            }
        } finally {
            busy = false;
            run.disabled = false;
            text.readOnly = false;
            load.disabled = false;
        }
    }
    return t.div(
        {
            className: "studio-section studio-observability",
            onmount: () => {
                active = true;
            },
            onunmount: () => {
                active = false;
            },
        },
        t.div(
            { className: "studio-obs-body" },
            t.section(
                { className: "panel studio-obs-panel" },
                t.h3({}, "Policy test matrix"),
                t.p(
                    { className: "txt-hint" },
                    "Run saved access expectations against NovaBase's real CRUD routes. Only schema is copied; all accounts and records used here are synthetic.",
                ),
                t.form(
                    { onsubmit: execute },
                    text,
                    t.div({ className: "studio-monitor-actions" }, run, download),
                    load,
                ),
                status,
                result,
            ),
        ),
    );
}
