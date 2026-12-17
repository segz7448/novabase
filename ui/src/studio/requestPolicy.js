const base = "/api/request-policy";

export function requestPolicy() {
    const status = t.p({ role: "status" }, "Checking live policy…");
    const configuration = t.div({ className: "studio-monitor-list" });
    const discoveryStatus = t.p({ role: "status" }, "Checking the published contract…");
    const observations = t.ul({});
    const preview = t.div({ ariaLive: "polite" });
    const previewStatus = t.p({ role: "status" });
    const input = t.textarea({
        className: "studio-input",
        ariaLabel: "Sample request JSON",
        style: "height:9rem;max-width:42rem;resize:vertical;font-family:monospace;",
        rows: 9,
        spellcheck: false,
        required: true,
    });
    input.value = JSON.stringify({ host: window.location.hostname, path: "/api/health", method: "GET" }, null, 2);
    const simulate = t.button({ type: "submit", className: "btn btn-primary" }, "Simulate request");

    async function loadPolicy() {
        try {
            const data = await app.pb.send(base + "/status", { requestKey: null });
            status.textContent = data.firewall.length
                ? `${data.firewall.length} active firewall ${data.firewall.length === 1 ? "rule" : "rules"}`
                : "No active app firewall rules";
            const rules = data.firewall.map(r =>
                t.li(
                    { style: "overflow-wrap:anywhere;" },
                    `${r.id} · ${r.action} · ${r.hits} ${r.hits === 1 ? "hit" : "hits"} since restart`,
                )
            );
            const gates = data.serviceRoutes.map(g =>
                t.li(
                    { style: "overflow-wrap:anywhere;" },
                    `${g.id} · ${g.methods?.join(", ") || "All methods"} · ${
                        g.paths.join(", ")
                    } · audience ${g.audience} · ${g.issuers.join(", ")}`,
                )
            );
            configuration.replaceChildren(
                ...(rules.length ? [t.ul({}, ...rules)] : []),
                t.h4({}, "Service-token routes"),
                ...(gates.length
                    ? [t.ul({}, ...gates)]
                    : [t.p({ className: "txt-hint" }, "No bearer-token gates configured.")]),
                t.p(
                    { className: "txt-hint" },
                    data.adapters.length
                        ? `Other simulator stages: ${data.adapters.join(", ")}.`
                        : "No optional simulator stages attached.",
                ),
            );
        } catch (err) {
            status.textContent = err?.response?.message || "Could not read live request policy.";
        }
    }

    async function loadDiscovery() {
        try {
            const data = await app.pb.send(base + "/discovery", { requestKey: null });
            if (!data.enabled) {
                discoveryStatus.textContent =
                    "Discovery is disabled. Set NOVABASE_DISCOVERY_OPENAPI to a published OpenAPI 3 JSON file and restart.";
                return;
            }
            discoveryStatus.textContent =
                `${data.missing.length} undocumented operations observed since restart; ${data.contractOperations} operations in the contract.${
                    data.saturated ? ` Capacity reached (${data.capacity}); new entries are being skipped.` : ""
                }`;
            observations.replaceChildren(
                ...data.missing.map(r =>
                    t.li(
                        { style: "overflow-wrap:anywhere;" },
                        t.code({}, `${r.method} ${r.path}`),
                        ` · ${r.count} ${r.count === 1 ? "request" : "requests"} · last seen ${
                            new Date(r.lastSeen).toLocaleString()
                        }`,
                    )
                ),
            );
        } catch (err) {
            discoveryStatus.textContent = err?.response?.message || "Could not load discovery results.";
        }
    }

    async function run(event) {
        event.preventDefault();
        if (simulate.disabled) return;
        simulate.disabled = true;
        preview.replaceChildren();
        previewStatus.textContent = "Simulating without sending the sample request…";
        try {
            const sample = JSON.parse(input.value);
            const data = await app.pb.send(base + "/simulate", { method: "POST", body: sample, requestKey: null });
            const decision = data.firewall.ruleId ? ` by ${data.firewall.ruleId}` : " by default";
            previewStatus.textContent = `${
                data.policy === "draft" ? "Draft" : "Active"
            } firewall: ${data.firewall.verdict}${decision}.`;
            preview.replaceChildren(
                ...(data.firewall.hits.length
                    ? [t.ol(
                        {},
                        ...data.firewall.hits.map(r =>
                            t.li({ style: "overflow-wrap:anywhere;" }, `${r.id} · ${r.action}`)
                        ),
                    )]
                    : []),
                ...(data.serviceGateIds.length
                    ? [t.p(
                        {},
                        `Service token required by ${
                            data.serviceGateIds.join(", ")
                        }. The simulator does not verify a token.`,
                    )]
                    : []),
                ...data.adapters.map(adapter =>
                    t.details(
                        {},
                        t.summary({}, `${adapter.name} · ${adapter.status}`),
                        ...(adapter.decision != null
                            ? [t.pre({ style: "overflow:auto;" }, JSON.stringify(adapter.decision, null, 2))]
                            : []),
                    )
                ),
            );
        } catch (err) {
            previewStatus.textContent = err?.response?.message || err.message || "Could not simulate the request.";
        } finally {
            simulate.disabled = false;
        }
    }

    return t.div(
        {
            className: "studio-section studio-observability",
            onmount: () => {
                loadPolicy();
                loadDiscovery();
            },
        },
        t.div(
            { className: "studio-obs-body" },
            t.section(
                { className: "panel studio-obs-panel" },
                t.h3({}, "Live request policy"),
                t.p(
                    { className: "txt-hint" },
                    "Host, path, method and header rules run before hosted redirects and caches. Change the local policy file and restart to activate a policy.",
                ),
                status,
                configuration,
            ),
            t.section(
                { className: "panel studio-obs-panel" },
                t.h3({}, "Rule simulator"),
                t.p(
                    { className: "txt-hint" },
                    "Use fake header and query values. Add a firewallDraft array to test rules before activating them. Optional frontend adapters can use site and sitePath.",
                ),
                t.form({ onsubmit: run }, input, t.div({ className: "studio-monitor-actions" }, simulate)),
                previewStatus,
                preview,
            ),
            t.section(
                { className: "panel studio-obs-panel" },
                t.h3({}, "Live API discovery"),
                t.p(
                    { className: "txt-hint" },
                    "Only router templates, methods, counts and timestamps are kept here. No inputs, record IDs, headers or request bodies are stored.",
                ),
                discoveryStatus,
                t.button(
                    { type: "button", className: "btn transparent", onclick: loadDiscovery },
                    "Refresh observations",
                ),
                observations,
            ),
        ),
    );
}
