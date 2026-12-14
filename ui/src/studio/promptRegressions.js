export function promptRegressions() {
    const input = ({ label, type = "text", placeholder = "" }) =>
        t.input({
            type,
            ariaLabel: label,
            placeholder,
            className: "studio-input",
            min: type === "number" ? 1 : undefined,
        });
    const prompt = input({ label: "Prompt name", placeholder: "order_summary" });
    const revision = input({ label: "Suite revision", type: "number" });
    const candidate = input({ label: "Candidate version", type: "number" });
    const baseline = input({ label: "Baseline version", type: "number" });
    const raw = t.textarea({
        className: "studio-input",
        rows: 6,
        style: "min-height:5.2em;resize:vertical;",
        ariaLabel: "Suite JSON",
        placeholder:
            "{\"cases\":[{\"name\":\"sample\",\"vars\":{\"who\":\"world\"},\"renderContains\":[\"Hello world\"]}]}",
    });
    const results = t.div({ className: "studio-monitor-list", ariaLive: "polite" });
    const status = t.p({ role: "status" });
    let busy = false;
    function label(name, node) {
        return t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, name), node);
    }
    async function act(fn) {
        if (busy) return;
        busy = true;
        status.textContent = "Working...";
        try {
            const name = prompt.value.trim();
            if (!/^[A-Za-z0-9_.-]{1,80}$/.test(name)) throw new Error("Enter a valid prompt name.");
            await fn(`/api/novabase/prompt-regressions/${encodeURIComponent(name)}`);
        } catch (e) {
            status.textContent = e?.response?.message || e.message || "Could not complete that action.";
        } finally {
            busy = false;
        }
    }
    const save = t.button({
        type: "button",
        className: "btn outline",
        onclick: () =>
            act(async base => {
                const r = await app.pb.send(`${base}/suites`, {
                    method: "POST",
                    body: JSON.parse(raw.value),
                    requestKey: null,
                });
                revision.value = String(r.revision);
                status.textContent = `Saved suite revision ${r.revision}.`;
            }),
    }, "Save new suite revision");
    const load = t.button({
        type: "button",
        className: "btn outline",
        onclick: () =>
            act(async base => {
                const r = await app.pb.send(`${base}/suites/${Number(revision.value)}`, { requestKey: null });
                raw.value = JSON.stringify(r.suite, null, 2);
                status.textContent = `Loaded suite revision ${r.revision}.`;
            }),
    }, "Load saved revision");
    function renderResult(r) {
        const version = (title, v) =>
            t.div(
                {},
                t.h5({}, `${title} v${v.version}: ${v.passed ? "Passed" : "Failed"}`),
                t.ul(
                    {},
                    ...v.cases.map(c => t.li({}, `${c.name}: ${c.passed ? "Pass" : c.failure.replaceAll("_", " ")}`)),
                ),
            );
        return t.article(
            { className: "studio-obs-card studio-monitor-card" },
            t.p({}, `Suite revision ${r.suiteRevision} · ${r.passed ? "Candidate passed" : "Candidate failed"}`),
            version("Candidate", r.candidate),
            r.baseline ? version("Baseline", r.baseline) : "",
        );
    }
    const run = t.button({
        type: "button",
        className: "btn btn-primary",
        onclick: () =>
            act(async base => {
                const r = await app.pb.send(`${base}/run`, {
                    method: "POST",
                    body: {
                        suiteRevision: Number(revision.value),
                        candidate: Number(candidate.value),
                        baseline: Number(baseline.value),
                    },
                    requestKey: null,
                });
                status.textContent = r.passed ? "Candidate passed all cases." : "Candidate failed one or more cases.";
                results.replaceChildren(renderResult(r));
            }),
    }, "Run prompt tests");
    const history = t.button({
        type: "button",
        className: "btn outline",
        onclick: () =>
            act(async base => {
                const r = await app.pb.send(`${base}/runs`, { requestKey: null });
                status.textContent = `${r.runs.length} recent runs.`;
                results.replaceChildren(...r.runs.map(x => renderResult(x.report)));
            }),
    }, "Recent runs");
    return t.section(
        { className: "studio-settings-card" },
        t.h3({}, "Prompt regression tests"),
        t.p(
            { className: "txt-hint" },
            "Compare pinned prompt versions with saved render checks and recorded JSON responses. No model runs and no version is promoted.",
        ),
        label("Prompt name", prompt),
        label("Suite JSON", raw),
        save,
        load,
        label("Suite revision", revision),
        label("Candidate version", candidate),
        label("Baseline version (optional)", baseline),
        run,
        history,
        status,
        results,
    );
}
