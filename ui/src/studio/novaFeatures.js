// NovaBase Studio: NovaBase features section. One visible home inside
// Studio for the NovaBase-only platform features: Turbo Engine X100,
// OS sandbox, encrypted secrets store, hybrid search, AI proxy traces,
// agent action policy (approvals) and the audit log. Everything talks to
// the real /api/novabase/* endpoints; unconfigured features surface the
// raw server answer instead of pretending.

function send(path, opts) {
    return app.pb.send(path, Object.assign({ method: "GET" }, opts || {}));
}

export function novaFeatures() {
    let statusEl = null;

    function setStatus(msg, kind) {
        if (statusEl) {
            statusEl.textContent = msg || "";
            statusEl.className = "studio-settings-status " + (kind || "");
        }
    }

    function card(titleText, desc, ...children) {
        return t.div(
            { className: "studio-settings-card" },
            t.h3({ className: "studio-settings-title" }, titleText),
            desc ? t.p({ className: "studio-settings-desc" }, desc) : null,
            ...children,
        );
    }

    function out(cls) {
        return t.pre({ className: "studio-nova-out " + (cls || ""), textContent: "..." });
    }

    function show(el, value) {
        el.textContent = typeof value == "string" ? value : JSON.stringify(value, null, 2);
    }

    function errText(err) {
        return err?.response?.message || err?.message || String(err);
    }

    // ---- Turbo Engine X100 -------------------------------------------------
    const turboOut = out();
    async function turboTest() {
        show(turboOut, "Running two identical record list requests...");
        try {
            const cols = await send("/api/collections?perPage=200&sort=name");
            const target = (cols.items || []).find((c) => !c.system && !c.name.startsWith("_") && c.type != "view")
                || (cols.items || []).find((c) => !c.name.startsWith("_") && c.type != "view");
            if (!target) {
                show(turboOut, "Create a collection first. The test needs one collection to read twice.");
                return;
            }
            const run = () =>
                fetch(`/api/collections/${encodeURIComponent(target.name)}/records?perPage=1`, {
                    headers: { Authorization: app.pb.authStore.token },
                }).then(async (r) => ({
                    cache: r.headers.get("X-NovaBase-Cache") || "(header missing)",
                    status: r.status,
                }));
            const t1 = performance.now();
            const r1 = await run();
            const m1 = Math.round(performance.now() - t1);
            const t2 = performance.now();
            const r2 = await run();
            const m2 = Math.round(performance.now() - t2);
            let stats = null;
            try {
                stats = await send("/api/novabase/stats?hours=24");
            } catch (err) { /* stats optional */ }
            show(turboOut, {
                collection: target.name,
                first_request: { cache: r1.cache, ms: m1 },
                second_request: { cache: r2.cache, ms: m2 },
                verdict: r2.cache == "hit"
                    ? "Turbo Engine X100 served the second identical request from memory."
                    : "Cache did not report a hit (TTL or cache disabled?)",
                traffic_stats_24h: stats || "(unavailable)",
            });
        } catch (err) {
            show(turboOut, "Cache test failed: " + errText(err));
        }
    }
    const turboCard = card(
        "Turbo Engine X100",
        "Response cache + GC tuning. The test fires two identical record requests: the second must come back with X-NovaBase-Cache: hit.",
        t.button(
            { type: "button", className: "btn btn-sm studio-provider-add studio-nova-turbo", onclick: turboTest },
            "Run cache test",
        ),
        turboOut,
    );

    // ---- OS sandbox ----------------------------------------------------------
    const sandboxOut = out();
    async function sandboxRun() {
        const argvRaw = document.querySelector("[name=\"nova_sandbox_argv\"]")?.value || "echo hello from sandbox";
        show(sandboxOut, "Running in the OS sandbox (no network, 10s cap)...");
        try {
            const res = await send("/api/novabase/sandbox/run", {
                method: "POST",
                body: { argv: argvRaw.split(" ").filter((s) => s), timeout: 10 },
            });
            show(sandboxOut, res);
        } catch (err) {
            show(sandboxOut, "Sandbox run failed: " + errText(err));
        }
    }
    const sandboxCard = card(
        "OS sandbox",
        "Runs a command in a bubblewrap jail: no network, capped CPU/memory/time. Requires bwrap + prlimit on the host.",
        t.div(
            { className: "studio-provider-addbar" },
            t.input({
                type: "text",
                name: "nova_sandbox_argv",
                className: "studio-input",
                value: "echo hello from sandbox",
            }),
            t.button(
                {
                    type: "button",
                    className: "btn btn-sm studio-provider-add studio-nova-sandbox",
                    onclick: sandboxRun,
                },
                "Run",
            ),
        ),
        sandboxOut,
    );

    // ---- Secrets store -------------------------------------------------------
    const secretsOut = out();
    async function secretsList() {
        try {
            const res = await send("/api/novabase/secrets");
            show(secretsOut, res);
        } catch (err) {
            show(secretsOut, "Secrets list failed: " + errText(err));
        }
    }
    async function secretSet() {
        const name = document.querySelector("[name=\"nova_secret_name\"]")?.value.trim();
        const value = document.querySelector("[name=\"nova_secret_value\"]")?.value;
        if (!name || !value) {
            show(secretsOut, "Name and value are both required.");
            return;
        }
        try {
            const res = await send("/api/novabase/secrets/" + encodeURIComponent(name), {
                method: "PUT",
                body: { value },
            });
            await secretsList();
        } catch (err) {
            show(secretsOut, "Store failed: " + errText(err));
        }
    }
    async function secretDelete() {
        const name = document.querySelector("[name=\"nova_secret_name\"]")?.value.trim();
        if (!name) {
            show(secretsOut, "Type the secret name to delete.");
            return;
        }
        try {
            await send("/api/novabase/secrets/" + encodeURIComponent(name), { method: "DELETE" });
            await secretsList();
        } catch (err) {
            show(secretsOut, "Delete failed: " + errText(err));
        }
    }
    const secretsCard = card(
        "Encrypted secrets store",
        "Names are listed, values are never readable back. Writes require NB_SECRETS_KEY on the server; encryption_ready reports it.",
        t.div(
            { className: "studio-provider-addbar" },
            t.input({ type: "text", name: "nova_secret_name", className: "studio-input", placeholder: "SECRET_NAME" }),
            t.input({
                type: "password",
                name: "nova_secret_value",
                className: "studio-input",
                placeholder: "value",
                autocomplete: "new-password",
            }),
            t.button({
                type: "button",
                className: "btn btn-sm studio-provider-add studio-nova-secret-set",
                onclick: secretSet,
            }, "Set"),
            t.button({
                type: "button",
                className: "btn btn-sm btn-danger studio-nova-secret-del",
                onclick: secretDelete,
            }, "Delete"),
            t.button({
                type: "button",
                className: "btn btn-sm studio-provider-add studio-nova-secret-list",
                onclick: secretsList,
            }, "Refresh"),
        ),
        secretsOut,
    );

    // ---- Hybrid search ---------------------------------------------------------
    const hybridOut = out();
    async function hybridRun() {
        const col = document.querySelector("[name=\"nova_hybrid_col\"]")?.value.trim() || "products";
        const q = document.querySelector("[name=\"nova_hybrid_q\"]")?.value;
        show(hybridOut, "Searching...");
        try {
            const res = await send("/api/novabase/hybrid/" + encodeURIComponent(col), {
                method: "POST",
                body: { q, limit: 5 },
            });
            show(hybridOut, res);
        } catch (err) {
            show(hybridOut, "Hybrid search failed: " + errText(err));
        }
    }
    const hybridCard = card(
        "Hybrid search",
        "Text (FTS5) + vector fused with weighted Reciprocal Rank Fusion. Send a query against any collection.",
        t.div(
            { className: "studio-provider-addbar" },
            t.input({ type: "text", name: "nova_hybrid_col", className: "studio-input", value: "products" }),
            t.input({ type: "text", name: "nova_hybrid_q", className: "studio-input", placeholder: "search query" }),
            t.button({
                type: "button",
                className: "btn btn-sm studio-provider-add studio-nova-hybrid",
                onclick: hybridRun,
            }, "Search"),
        ),
        hybridOut,
    );

    // ---- AI proxy --------------------------------------------------------------
    const aiOut = out();
    async function aiTraces() {
        try {
            const res = await send("/api/novabase/ai/traces");
            show(aiOut, res);
        } catch (err) {
            show(aiOut, "Traces failed: " + errText(err));
        }
    }
    const aiCard = card(
        "AI proxy",
        "Guardrailed proxy in front of AI providers (POST /api/novabase/ai/chat). This panel shows the last 100 traced actions with a summary.",
        t.button(
            { type: "button", className: "btn btn-sm studio-provider-add studio-nova-ai", onclick: aiTraces },
            "Load traces",
        ),
        aiOut,
    );

    // ---- Agent action policy ------------------------------------------------------
    const policyOut = out();
    async function approvalsList() {
        try {
            const res = await send("/api/novabase/approvals");
            show(policyOut, res);
        } catch (err) {
            show(policyOut, "Approvals failed: " + errText(err));
        }
    }
    const policyCard = card(
        "Agent action policy",
        "Approval queue for API-key agent actions. Pending items can be approved or denied from the list.",
        t.button({
            type: "button",
            className: "btn btn-sm studio-provider-add studio-nova-approvals",
            onclick: approvalsList,
        }, "Load approvals"),
        policyOut,
    );

    // ---- Audit log ------------------------------------------------------------------
    const auditOut = out();
    async function auditVerify() {
        try {
            const res = await send("/api/novabase/audit/verify");
            show(auditOut, res);
        } catch (err) {
            show(auditOut, "Verify failed: " + errText(err));
        }
    }
    async function auditTail() {
        try {
            const res = await app.pb.collection("_nb_audit").getList(1, 10, { sort: "-created" });
            show(auditOut, {
                total_entries: res.totalItems,
                recent: res.items.map((r) => ({
                    event: r.event,
                    collection: r.collection,
                    actor: r.actor,
                    created: r.created,
                })),
            });
        } catch (err) {
            show(auditOut, "Audit read failed: " + errText(err));
        }
    }
    const auditCard = card(
        "Audit log",
        "Hash-chained record of every write. Verify recomputes the whole chain and reports the first broken entry.",
        t.div(
            { className: "studio-provider-addbar" },
            t.button({
                type: "button",
                className: "btn btn-sm studio-provider-add studio-nova-audit-tail",
                onclick: auditTail,
            }, "Recent entries"),
            t.button({
                type: "button",
                className: "btn btn-sm studio-provider-add studio-nova-audit-verify",
                onclick: auditVerify,
            }, "Verify chain"),
        ),
        auditOut,
    );

    statusEl = t.div({ className: "studio-settings-status" });

    return t.div(
        { className: "studio-section studio-nova" },
        t.div(
            { className: "studio-toolbar" },
            t.h2({ className: "studio-heading" }, "NovaBase"),
            statusEl,
        ),
        t.div(
            { className: "studio-settings-body" },
            turboCard,
            sandboxCard,
            secretsCard,
            hybridCard,
            aiCard,
            policyCard,
            auditCard,
        ),
    );
}
