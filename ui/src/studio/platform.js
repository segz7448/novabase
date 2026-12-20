// NovaBase Studio: Platform section. One place that lists every NovaBase
// feature with its live status, plus the screens that used to exist only on
// the classic dashboard or only as raw collection JSON: AI providers with
// guardrails, API keys, webhooks and deliveries, queues, login lockouts,
// roles, and file history / offline sync status. Everything reads the real
// /api/novabase/* endpoints and the real system collections.

const api = (path, opts) => app.pb.send(path, Object.assign({ method: "GET", requestKey: null }, opts || {}));
const errText = (e) => {
    const base = e?.response?.message || e?.message || String(e);
    const fields = Object.entries(e?.response?.data || {}).map(([k, v]) => `${k}: ${v?.message || v}`);
    return fields.length ? `${base} ${fields.join("; ")}` : base;
};
const when = (v) => (v ? new Date(String(v).replace(" ", "T")).toLocaleString() : "");
const btn = (label, fn, cls = "btn transparent") => t.button({ type: "button", className: cls, onclick: fn }, label);

function table(cols, rows, empty) {
    if (!rows.length) return t.p({ className: "txt-hint" }, empty);
    return t.div(
        { className: "nb-table-wrap" },
        t.table(
            { className: "nb-table" },
            t.thead({}, t.tr({}, ...cols.map((c) => t.th({}, c.label)))),
            t.tbody(
                {},
                ...rows.map((r) =>
                    t.tr({}, ...cols.map((c) => t.td({}, c.render ? c.render(r) : String(r[c.key] ?? ""))))
                ),
            ),
        ),
    );
}

async function records(collection, query = "perPage=100") {
    try {
        return (await api(`/api/collections/${collection}/records?${query}`)).items || [];
    } catch (e) {
        if (e?.status == 404) return null; // plugin not registered
        if (e?.status == 400 && query.includes("sort=")) {
            // the collection has no such sort field: list it unsorted
            return records(collection, query.replace(/&?sort=[^&]*/, "").replace(/^&/, ""));
        }
        throw e;
    }
}

// ---- feature map ----------------------------------------------------------
// status(f) -> [state, note]; state is ready | setup | idle | cli.
function featureRows(f) {
    const c = f.config, n = f.counts;
    const status = versioningStatus(c);
    const has = (k) => n[k] !== null && n[k] !== undefined;
    const cnt = (k) => (has(k) ? n[k] : 0);
    const rows = [
        [
            "AI proxy + guardrails",
            "ai",
            has("ai_providers")
                ? (cnt("ai_providers")
                    ? ["ready", `${cnt("ai_providers")} provider(s), ${cnt("ai_traces")} traced call(s)`]
                    : ["idle", "No provider yet. Add one in the AI tab."])
                : ["setup", "AI plugin not registered"],
        ],
        [
            "API keys",
            "access",
            has("api_keys") ? ["ready", `${cnt("api_keys")} key(s)`] : ["setup", "API key plugin not registered"],
        ],
        [
            "Webhooks and agent hooks",
            "access",
            has("hooks")
                ? ["ready", `${cnt("hooks")} hook(s), ${cnt("hook_deliveries")} delivery record(s)`]
                : ["setup", "Hooks plugin not registered"],
        ],
        [
            "Queues and jobs",
            "access",
            has("queues")
                ? ["ready", `${cnt("queues")} queue(s), ${cnt("jobs")} job(s)`]
                : ["setup", "Queue plugin not registered"],
        ],
        ["Login lockouts (auth guard)", "access", ["ready", "Per-IP throttling on login"]],
        [
            "Roles and policies",
            "access",
            has("roles")
                ? [
                    "ready",
                    `${cnt("roles")} role(s), ${cnt("role_assignments")} assignment(s). Rules editor: RLS Policies.`,
                ]
                : ["setup", "Policies plugin not registered"],
        ],
        [
            "Approvals (agent actions)",
            "novabase",
            has("approvals")
                ? ["ready", `${cnt("approvals")} approval record(s). Review in the NovaBase section.`]
                : ["setup", "Approvals not registered"],
        ],
        [
            "Encrypted secrets",
            "novabase",
            c.secrets_key
                ? ["ready", `${cnt("secrets")} secret(s)`]
                : ["setup", "Set NB_SECRETS_KEY on the server to enable writes"],
        ],
        [
            "Audit chain",
            "novabase",
            c.audit_key
                ? ["ready", "Chain is keyed (tamper evident with a secret)"]
                : ["setup", "Chain works unkeyed. Set NB_AUDIT_KEY to key it."],
        ],
        [
            "OS sandbox",
            "novabase",
            c.sandbox_disabled
                ? ["setup", "Disabled by NB_SANDBOX_DISABLE"]
                : ["ready", "Needs bwrap and prlimit on the host"],
        ],
        [
            "Prompts registry",
            "data",
            has("prompts") ? ["ready", `${cnt("prompts")} prompt(s)`] : ["setup", "Prompts plugin not registered"],
        ],
        [
            "Feeds",
            "data",
            has("feeds") ? ["ready", `${cnt("feeds")} feed(s)`] : ["setup", "Feeds plugin not registered"],
        ],
        [
            "Vector fields and buckets",
            "data",
            has("vector_fields")
                ? ["ready", `${cnt("vector_fields")} vector field(s)`]
                : ["setup", "Vector plugin not registered"],
        ],
        [
            "Broadcast and presence",
            "data",
            has("broadcast_channels")
                ? [
                    "ready",
                    `${cnt("broadcast_channels")} channel(s), ${cnt("broadcast_routes")} database route(s), ${
                        cnt("presence_rooms")
                    } presence room(s)`,
                ]
                : ["setup", "Broadcast plugin not registered"],
        ],
        [
            "Web push",
            "access",
            has("push_subscriptions")
                ? [
                    "ready",
                    `${cnt("push_subscriptions")} subscription(s), ${cnt("push_deliveries")} delivery record(s)`,
                ]
                : ["setup", "Push plugin not registered"],
        ],
        [
            "Crash reports",
            "observability",
            has("crash_groups")
                ? ["ready", `${cnt("crash_groups")} group(s), ${cnt("crash_events")} stored report(s)`]
                : ["setup", "Crash plugin not registered"],
        ],
        [
            "Field encryption",
            "access",
            has("crypt_rules")
                ? (cnt("crypt_rules")
                    ? ["ready", `${cnt("crypt_rules")} encrypted field(s). Screen: Field encryption.`]
                    : ["idle", "No rules. Needs NB_CRYPT_KEY on the server."])
                : ["setup", "Field encryption plugin not registered"],
        ],
        [
            "Remote config and experiments",
            "data",
            has("rc_configs")
                ? [
                    "ready",
                    `${cnt("rc_configs")} config(s), ${cnt("rc_experiments")} experiment(s). Screen: Remote config.`,
                ]
                : ["setup", "Remote config plugin not registered"],
        ],
        [
            "Record auto-expiry",
            "data",
            has("ttl_rules")
                ? (cnt("ttl_rules")
                    ? ["ready", `${cnt("ttl_rules")} TTL rule(s), sweeping every minute`]
                    : ["idle", "No TTL rules. Add one in the Auto-expiry screen."])
                : ["setup", "TTL plugin not registered"],
        ],
        [
            "S3 endpoint",
            "access",
            has("s3_keys")
                ? ["ready", `${cnt("s3_keys")} access key(s), ${cnt("s3_objects")} object(s). Screen: S3 endpoint.`]
                : ["setup", "S3 plugin not registered"],
        ],
        [
            "Product analytics",
            "observability",
            has("analytics_events")
                ? ["ready", `${cnt("analytics_events")} event(s) stored (90 day retention)`]
                : ["setup", "Analytics plugin not registered"],
        ],
        [
            "Log monitors",
            "observability",
            has("log_monitors")
                ? ["ready", `${cnt("log_monitors")} monitor(s)`]
                : ["setup", "Monitor plugin not registered"],
        ],
        [
            "Marketplace hub",
            "data",
            c.hub_catalog
                ? ["ready", `${cnt("hub_installed")} installed`]
                : ["setup", "Set NB_HUB_CATALOG to a catalog URL"],
        ],
        [
            "Record history and drafts",
            "versioning",
            has("revision_rules")
                ? [
                    "ready",
                    `${cnt("revision_rules")} collection(s) tracked, ${cnt("revisions")} snapshot(s), ${
                        cnt("drafts")
                    } draft(s). Screen: History.`,
                ]
                : ["setup", "Revisions plugin not registered"],
        ],
        ["File history and restore", "versioning", status.files],
        ["Offline sync", "versioning", status.sync],
        ["OpenAPI export and drift check", "versioning", ["cli", "Command line: novabase openapi export / check"]],
        ["Migration rehearsal", "versioning", ["cli", "Command line: novabase rehearse-migrations"]],
        ["Backup verification", "versioning", [
            "cli",
            "Command line: novabase verify-backup (backups themselves: Backups section)",
        ]],
    ];
    return rows;
}

const stateLabel = { ready: "Ready", setup: "Needs setup", idle: "Empty", cli: "CLI" };
const hashFor = { novabase: "#/studio/novabase", observability: "#/studio/observability" };
const TAB_FOR = {};

async function mapTab(box, setStatus, open) {
    const f = await api("/api/novabase/features");
    const rows = featureRows(f);
    box.replaceChildren(
        t.p(
            { className: "txt-hint" },
            "Live status of every NovaBase feature on this server. Nothing here shows a secret value, only whether it is set.",
        ),
        table(
            [
                { label: "Feature", render: (r) => r[0] },
                {
                    label: "Status",
                    render: (r) =>
                        t.span({ className: "studio-monitor-state", "data-state": r[2][0] }, stateLabel[r[2][0]]),
                },
                { label: "Detail", render: (r) => r[2][1] },
                {
                    label: "Where",
                    render: (r) => (TAB_FOR[r[1]]
                        ? btn("Open", () => open(TAB_FOR[r[1]]))
                        : t.a({ href: hashFor[r[1]] }, "Open")),
                },
            ],
            rows,
            "No data",
        ),
    );
}

// ---- AI providers and guardrails ---------------------------------------------
function parseJsonArray(text, label) {
    const s = text.trim();
    if (!s) return [];
    let v;
    try {
        v = JSON.parse(s);
    } catch (e) {
        throw new Error(`${label} must be valid JSON: ${e.message}`);
    }
    if (!Array.isArray(v)) throw new Error(`${label} must be a JSON array.`);
    return v;
}

async function aiTab(box, setStatus) {
    const items = await records("_nb_ai_providers");
    if (items === null) {
        box.replaceChildren(t.p({ className: "txt-hint" }, "The AI proxy plugin is not registered on this server."));
        return;
    }
    let editing = null;
    const field = (label, el) => t.label({}, label, el);
    const inp = (attrs) => t.input(Object.assign({ className: "studio-input" }, attrs));
    const f = {
        name: inp({ required: true, placeholder: "openai" }),
        base_url: inp({ type: "url", required: true, placeholder: "https://api.openai.com" }),
        key_env: inp({ placeholder: "OPENAI_API_KEY (name of the server env variable)" }),
        default_model: inp({}),
        allowed_models: inp({ placeholder: "comma separated, empty = any" }),
        daily_token_limit: inp({ type: "number", min: 0 }),
        cache_ttl: inp({ type: "number", min: 0 }),
        allow_users: t.input({ type: "checkbox" }),
        enabled: t.input({ type: "checkbox" }),
        max_chars: inp({ type: "number", min: 0, placeholder: "0 = no cap" }),
        pii: t.select(
            { className: "studio-input" },
            t.option({ value: "" }, "Off"),
            t.option({ value: "block" }, "Block"),
            t.option({ value: "redact" }, "Redact"),
        ),
        blocklist: t.textarea({ className: "studio-input", rows: 3, placeholder: "One blocked phrase per line" }),
        tripwires: t.textarea({
            className: "studio-input",
            rows: 3,
            placeholder: "[{\"name\":\"jailbreak\",\"pattern\":\"(?i)ignore previous\",\"action\":\"block\"}]",
        }),
        output_tripwires: t.textarea({
            className: "studio-input",
            rows: 3,
            placeholder: "[{\"name\":\"leak\",\"pattern\":\"BEGIN PRIVATE KEY\",\"action\":\"block\"}]",
        }),
    };
    const title = t.h3({}, "New provider");
    const list = t.div({});
    function fill(r) {
        editing = r;
        title.textContent = r ? `Edit ${r.name}` : "New provider";
        const g = (r && r.guardrails && typeof r.guardrails == "object") ? r.guardrails : {};
        for (
            const k of [
                "name",
                "base_url",
                "key_env",
                "default_model",
                "allowed_models",
                "daily_token_limit",
                "cache_ttl",
            ]
        ) f[k].value = r?.[k] ?? "";
        f.allow_users.checked = !!r?.allow_users;
        f.enabled.checked = r ? !!r.enabled : true;
        f.max_chars.value = g.max_chars || "";
        f.pii.value = g.pii || "";
        f.blocklist.value = (g.blocklist || []).join("\n");
        f.tripwires.value = (g.tripwires || []).length ? JSON.stringify(g.tripwires, null, 2) : "";
        f.output_tripwires.value = (g.output_tripwires || []).length ? JSON.stringify(g.output_tripwires, null, 2) : "";
    }
    function collect() {
        const guardrails = {};
        const mc = Number(f.max_chars.value);
        if (mc > 0) guardrails.max_chars = Math.floor(mc);
        if (f.pii.value) guardrails.pii = f.pii.value;
        const bl = f.blocklist.value.split("\n").map((s) => s.trim()).filter(Boolean);
        if (bl.length) guardrails.blocklist = bl;
        const tw = parseJsonArray(f.tripwires.value, "Prompt tripwires");
        const otw = parseJsonArray(f.output_tripwires.value, "Output tripwires");
        for (const [label, arr] of [["Prompt tripwire", tw], ["Output tripwire", otw]]) {
            for (const w of arr) {
                if (!w || typeof w.pattern != "string" || !w.pattern) throw new Error(`${label} needs a pattern.`);
                if (typeof w.name != "string" || !w.name.trim()) throw new Error(`${label} needs a name.`);
                if (w.action && !["block", "flag"].includes(w.action)) {
                    throw new Error(`${label} action must be block or flag.`);
                }
            }
        }
        if (tw.length) guardrails.tripwires = tw;
        if (otw.length) guardrails.output_tripwires = otw;
        return {
            name: f.name.value.trim(),
            base_url: f.base_url.value.trim(),
            key_env: f.key_env.value.trim(),
            default_model: f.default_model.value.trim(),
            allowed_models: f.allowed_models.value.trim(),
            daily_token_limit: Number(f.daily_token_limit.value) || 0,
            cache_ttl: Number(f.cache_ttl.value) || 0,
            allow_users: f.allow_users.checked,
            enabled: f.enabled.checked,
            guardrails: Object.keys(guardrails).length ? guardrails : null,
        };
    }
    async function save(ev) {
        ev.preventDefault();
        try {
            const body = collect();
            if (editing) {
                await api(`/api/collections/_nb_ai_providers/records/${editing.id}`, { method: "PATCH", body });
            } else await api("/api/collections/_nb_ai_providers/records", { method: "POST", body });
            setStatus(`Saved provider ${body.name}.`);
            await aiTab(box, setStatus);
        } catch (e) {
            setStatus(errText(e), true);
        }
    }
    async function remove(r) {
        if (!confirm(`Delete provider "${r.name}"? Callers using it will start failing.`)) return;
        try {
            await api(`/api/collections/_nb_ai_providers/records/${r.id}`, { method: "DELETE" });
            setStatus(`Deleted ${r.name}.`);
            await aiTab(box, setStatus);
        } catch (e) {
            setStatus(errText(e), true);
        }
    }
    const gsum = (r) => {
        const g = r.guardrails && typeof r.guardrails == "object" ? r.guardrails : {};
        const parts = [];
        if (g.pii) parts.push(`PII ${g.pii}`);
        if (g.max_chars) parts.push(`max ${g.max_chars} chars`);
        if (g.blocklist?.length) parts.push(`${g.blocklist.length} blocked phrase(s)`);
        if (g.tripwires?.length) parts.push(`${g.tripwires.length} prompt tripwire(s)`);
        if (g.output_tripwires?.length) parts.push(`${g.output_tripwires.length} output tripwire(s)`);
        return parts.length ? parts.join(", ") : "none";
    };
    fill(null);
    list.replaceChildren(
        table(
            [
                { label: "Name", key: "name" },
                { label: "Base URL", key: "base_url" },
                { label: "Model", key: "default_model" },
                { label: "On", render: (r) => (r.enabled ? "yes" : "no") },
                { label: "Guardrails", render: gsum },
                { label: "", render: (r) => t.span({}, btn("Edit", () => fill(r)), btn("Delete", () => remove(r))) },
            ],
            items,
            "No AI providers yet. Create one below.",
        ),
    );
    const form = t.form(
        { className: "studio-monitor-form", onsubmit: save },
        field("Name", f.name),
        field("Base URL", f.base_url),
        field("API key env variable", f.key_env),
        field("Default model", f.default_model),
        field("Allowed models", f.allowed_models),
        field("Daily token limit (0 = none)", f.daily_token_limit),
        field("Cache seconds (0 = off)", f.cache_ttl),
        field("Signed-in users may call it", f.allow_users),
        field("Enabled", f.enabled),
        t.h3({}, "Guardrails"),
        field("Max prompt characters", f.max_chars),
        field("PII handling", f.pii),
        field("Blocklist", f.blocklist),
        field("Prompt tripwires (JSON array)", f.tripwires),
        field("Output tripwires (JSON array)", f.output_tripwires),
        t.div(
            { className: "studio-monitor-actions" },
            t.button({ type: "submit", className: "btn btn-primary" }, "Save provider"),
            btn("New provider", () => fill(null)),
        ),
    );
    box.replaceChildren(
        t.p(
            { className: "txt-hint" },
            "Providers sit behind POST /api/novabase/ai/chat. Guardrails run before the call and on complete answers. If output tripwires are set, callers must use stream=false. Traces store rule names and counts, never prompt text. API keys are read from the named server env variable and are never stored here.",
        ),
        list,
        title,
        form,
    );
}

// ---- access, jobs ------------------------------------------------------------
async function accessTab(box, setStatus) {
    const [keys, guard, queues, hooks, deliveries, roles, assigns] = await Promise.all([
        api("/api/novabase/keys").then((r) => r.items || []).catch(() => null),
        api("/api/novabase/authguard").catch(() => null),
        api("/api/novabase/queues").then((r) => r.queues || {}).catch(() => null),
        records("_nb_hooks"),
        records("_nb_hook_deliveries", "perPage=25&sort=-created"),
        records("_nb_roles"),
        records("_nb_role_assignments"),
    ]);
    const secretBox = t.div({});
    const name = t.input({ className: "studio-input", placeholder: "Key name, e.g. mobile-app" });
    const rate = t.input({
        className: "studio-input",
        type: "number",
        min: 1,
        value: 600,
        title: "Requests per minute",
    });
    const scopes = t.input({ className: "studio-input", placeholder: "Scopes (optional), e.g. mcp:read" });
    const allowedCollections = t.input({
        className: "studio-input",
        placeholder: "MCP collection allowlist, e.g. posts,comments",
    });
    async function create() {
        if (!name.value.trim()) return setStatus("Give the key a name.", true);
        try {
            const res = await api("/api/novabase/keys", {
                method: "POST",
                body: {
                    name: name.value.trim(),
                    rate_limit: Number(rate.value) || 600,
                    window_seconds: 60,
                    scopes: scopes.value,
                    collections: allowedCollections.value,
                },
            });
            secretBox.replaceChildren(
                t.p({}, "Copy this key now. It is shown once."),
                t.code({}, res.key || res.token || ""),
            );
            setStatus("Key created.");
            await accessTab(box, setStatus).then(() => box.prepend(secretBox));
        } catch (e) {
            setStatus(errText(e), true);
        }
    }
    async function revoke(k) {
        if (!confirm(`Revoke key "${k.name}"? Clients using it stop working immediately.`)) return;
        try {
            await api(`/api/novabase/keys/${k.id}`, { method: "DELETE" });
            setStatus("Key revoked.");
            await accessTab(box, setStatus);
        } catch (e) {
            setStatus(errText(e), true);
        }
    }
    async function unlock(e) {
        try {
            await api(`/api/novabase/authguard/${encodeURIComponent(e.ip)}`, { method: "DELETE" });
            setStatus(`Cleared lockout for ${e.ip}.`);
            await accessTab(box, setStatus);
        } catch (err) {
            setStatus(errText(err), true);
        }
    }
    const q = queues ? Object.entries(queues).map(([k, v]) => Object.assign({ name: k }, v)) : [];
    box.replaceChildren(
        t.h3({}, "API keys"),
        t.div(
            { className: "studio-monitor-form" },
            name,
            rate,
            scopes,
            allowedCollections,
            btn("Create key", create, "btn btn-primary"),
        ),
        keys === null ? t.p({ className: "txt-hint" }, "API key plugin not available.") : table(
            [
                { label: "Name", key: "name" },
                { label: "Prefix", key: "prefix" },
                { label: "Limit / min", render: (k) => String(k.rate_limit) },
                { label: "Scopes", render: (k) => k.scopes || "none" },
                { label: "Last used", render: (k) => when(k.last_used) || "never" },
                { label: "", render: (k) => btn("Revoke", () => revoke(k)) },
            ],
            keys,
            "No keys yet.",
        ),
        t.h3({}, "Login lockouts"),
        guard === null ? t.p({ className: "txt-hint" }, "Auth guard not available.") : table(
            [{ label: "IP", key: "ip" }, { label: "Retry in (s)", key: "retryAfter" }, {
                label: "Strikes",
                key: "strikes",
            }, { label: "", render: (e) => btn("Clear", () => unlock(e)) }],
            guard.entries || [],
            `No lockouts. Limit: ${guard.maxFailures ?? "?"} failures per ${
                Math.round((guard.windowSec || 0) / 60)
            } min.`,
        ),
        t.h3({}, "Queues"),
        queues === null ? t.p({ className: "txt-hint" }, "Queue plugin not available.") : table(
            [
                { label: "Queue", key: "name" },
                { label: "Pending", render: (r) => String(r.pending ?? 0) },
                { label: "Running", render: (r) => String(r.running ?? 0) },
                { label: "Done", render: (r) => String(r.done ?? 0) },
                { label: "Dead", render: (r) => String(r.dead ?? 0) },
            ],
            q,
            "No queues yet.",
        ),
        t.h3({}, "Webhooks and agent hooks"),
        hooks === null ? t.p({ className: "txt-hint" }, "Hooks plugin not available.") : table(
            [
                { label: "Name", key: "name" },
                { label: "Kind", key: "kind" },
                { label: "Collection", key: "collection" },
                { label: "Events", render: (h) => [].concat(h.events || []).join(", ") },
                { label: "On", render: (h) => (h.enabled ? "yes" : "no") },
            ],
            hooks,
            "No hooks. Add one in the _nb_hooks collection.",
        ),
        t.a({ href: "#/collections?collection=_nb_hooks", className: "btn sm secondary" }, "Edit hooks"),
        t.h4({}, "Recent deliveries"),
        deliveries === null ? "" : table(
            [{ label: "When", render: (d) => when(d.created) }, { label: "Hook", key: "hook" }, {
                label: "Event",
                key: "event",
            }, {
                label: "Result",
                render: (
                    d,
                ) => (d.success ? "ok " + (d.status || "") : "failed " + (d.status || "") + " " + (d.error || "")),
            }, { label: "Tries", key: "attempts" }],
            deliveries,
            "No deliveries yet.",
        ),
        t.h3({}, "Roles"),
        roles === null ? t.p({ className: "txt-hint" }, "Roles are not available.") : table(
            [{ label: "Role", key: "name" }, { label: "Description", key: "description" }, {
                label: "Assignments",
                render: (r) => String((assigns || []).filter((a) => a.role == r.id).length),
            }],
            roles,
            "No roles yet. Create them in the _nb_roles collection or from a policy template.",
        ),
    );
}

// ---- data ---------------------------------------------------------------------
async function dataTab(box) {
    const [prompts, feeds, mutes, presence, channels] = await Promise.all([
        api("/api/novabase/prompts").then((r) => r.items || []).catch(() => null),
        records("_nb_feeds"),
        api("/api/novabase/feed/mutes").then((r) => r.items || []).catch(() => null),
        api("/api/novabase/presence").catch(() => null),
        records("_nb_channels"),
    ]);
    box.replaceChildren(
        t.h3({}, "Prompts"),
        prompts === null
            ? t.p({ className: "txt-hint" }, "Prompts plugin not available.")
            : table(
                [{ label: "Name", key: "name" }, { label: "Version", key: "version" }, {
                    label: "Updated",
                    render: (p) => when(p.updated || p.created),
                }],
                prompts,
                "No prompts yet.",
            ),
        t.h3({}, "Feeds"),
        feeds === null
            ? t.p({ className: "txt-hint" }, "Feeds plugin not available.")
            : table(
                [{ label: "Name", key: "name" }, { label: "Created", render: (r) => when(r.created) }],
                feeds,
                "No feeds yet.",
            ),
        t.h4({}, "Feed mutes"),
        mutes === null
            ? ""
            : table(
                [{ label: "Feed", key: "feed" }, { label: "User", key: "user" }, {
                    label: "Muted",
                    render: (m) => when(m.created),
                }],
                mutes,
                "No mutes.",
            ),
        t.h3({}, "Broadcast channels"),
        channels === null
            ? t.p({ className: "txt-hint" }, "Broadcast plugin not available.")
            : table(
                [{ label: "Channel", key: "name" }, {
                    label: "Subscribe",
                    render: (c) => (c.subscribe_superuser_only
                        ? "superusers"
                        : c.subscribe_authenticated_only
                        ? "signed-in users"
                        : c.subscribe_rule
                        ? "rule"
                        : "locked"),
                }, {
                    label: "Publish",
                    render: (c) => (c.publish_superuser_only ? "superusers" : c.publish_rule ? "rule" : "locked"),
                }],
                channels,
                "No channels yet.",
            ),
        t.h3({}, "Who is online"),
        presence === null
            ? t.p({ className: "txt-hint" }, "Presence not available.")
            : table(
                [{ label: "User", render: (u) => u.name || `${u.collection}:${u.id}` }, {
                    label: "Connections",
                    render: (u) => String(u.connections ?? 1),
                }, { label: "Since", render: (u) => when(u.since) }],
                presence.users || [],
                `${presence.online ?? 0} online.`,
            ),
    );
}

// ---- versioning and sync ----------------------------------------------------------
function versioningStatus(c) {
    const files = !c.file_versions
        ? ["setup", "Set NOVABASE_FILE_VERSION_FIELD=collection.field and restart."]
        : c.s3_storage
        ? ["setup", "File history requires local storage. S3 is enabled."]
        : c.file_versions_ready
        ? ["ready", `Tracking ${c.file_versions}. Keeps up to ten previous files per record.`]
        : [
            "setup",
            `${c.file_versions} must point to an existing, visible, single-file field in a non-system collection.`,
        ];
    const sync = !c.offline_sync
        ? ["setup", "Set NOVABASE_OFFLINE_SYNC=notes:title,body;tasks:title and restart."]
        : c.offline_sync_ready
        ? [
            "ready",
            `Enabled for ${c.offline_sync}. Clients can list and queue creates, edits and deletes. Conflicts require review.`,
        ]
        : [
            "setup",
            `${c.offline_sync} must name existing base collections and visible text, boolean, number, select or date fields.`,
        ];
    return { files, sync };
}

async function versioningTab(box, setStatus) {
    const { config: c } = await api("/api/novabase/features");
    const { files, sync } = versioningStatus(c);
    const recordInput = (label) =>
        t.input({ className: "studio-input", ariaLabel: label, placeholder: "Record ID", required: true });
    const recId = recordInput("File history record ID");
    const syncId = recordInput("Offline sync record ID");
    const collection = t.select(
        { className: "studio-input", ariaLabel: "Offline sync collection" },
        ...String(c.offline_sync || "").split(";").filter(Boolean).map((x) => {
            const name = x.trim().split(":")[0];
            return t.option({ value: name }, name);
        }),
    );
    const syncList = t.div({ ariaLive: "polite" });
    const listButton = btn("Check first page", async () => {
        listButton.disabled = true;
        try {
            const page = await api(`/api/novabase/sync/${encodeURIComponent(collection.value)}`);
            const count = page.items.length;
            syncList.replaceChildren(
                hint(
                    `${count} ${count === 1 ? "record" : "records"} on the first page${
                        page.nextCursor ? " (more available)" : ""
                    }. This preview uses Studio administrator access.`,
                ),
            );
        } catch (e) {
            syncList.replaceChildren(hint(errText(e)));
        } finally {
            listButton.disabled = false;
        }
    });
    const out = t.div({ ariaLive: "polite" });
    const syncOut = t.pre({ className: "studio-nova-out", ariaLive: "polite", textContent: "No revision loaded." });
    const historyButton = t.button({ type: "submit", className: "btn btn-primary" }, "Show history");
    const syncButton = t.button({ type: "submit", className: "btn btn-primary" }, "Pull revision");
    const hint = (msg) => t.p({ className: "txt-hint" }, msg);
    let historySeq = 0, syncSeq = 0, restoring = false;
    recId.addEventListener("input", () => {
        historySeq++;
        historyButton.disabled = false;
        out.replaceChildren();
    });
    syncId.addEventListener("input", () => {
        syncSeq++;
        syncButton.disabled = false;
        syncOut.textContent = "No revision loaded.";
    });
    async function history(id = recId.value.trim()) {
        if (!id) return setStatus("Enter a file history record ID.", true);
        const seq = ++historySeq;
        const path = `/api/novabase/file-versions/${encodeURIComponent(id)}`;
        historyButton.disabled = true;
        out.replaceChildren(hint("Loading file history..."));
        try {
            const { versions } = await api(path);
            if (seq != historySeq) return;
            out.replaceChildren(table(
                [
                    { label: "Version", key: "id" },
                    { label: "File", key: "name" },
                    { label: "Size", render: (v) => `${v.size} B` },
                    { label: "Saved", render: (v) => when(v.created) },
                    {
                        label: "Action",
                        render: (v) =>
                            btn("Restore", async (ev) => {
                                if (
                                    restoring || seq != historySeq
                                    || !confirm(
                                        `Restore ${v.name} to record ${id}? The current file will be kept in history.`,
                                    )
                                ) return;
                                restoring = true;
                                ev.currentTarget.disabled = true;
                                historyButton.disabled = true;
                                recId.disabled = true;
                                try {
                                    await api(`${path}/${encodeURIComponent(v.id)}/restore`, { method: "POST" });
                                    setStatus(`Restored the file for record ${id}.`);
                                    await history(id);
                                } catch (e) {
                                    setStatus(errText(e), true);
                                    const current = out.querySelectorAll("button");
                                    for (const button of current) button.disabled = false;
                                } finally {
                                    restoring = false;
                                    historyButton.disabled = false;
                                    recId.disabled = false;
                                }
                            }),
                    },
                ],
                versions || [],
                "No earlier versions for this record.",
            ));
        } catch (e) {
            if (seq == historySeq) {
                out.replaceChildren(hint(e.status == 404 ? "No accessible record found for that ID." : errText(e)));
            }
        } finally {
            if (seq == historySeq && !restoring) historyButton.disabled = false;
        }
    }
    async function pull() {
        const id = syncId.value.trim();
        if (!id) return setStatus("Enter an offline sync record ID.", true);
        const seq = ++syncSeq;
        syncButton.disabled = true;
        syncOut.textContent = "Loading revision...";
        try {
            const res = await api(
                `/api/novabase/sync/${encodeURIComponent(collection.value)}/${encodeURIComponent(id)}`,
            );
            if (seq == syncSeq) syncOut.textContent = JSON.stringify(res, null, 2);
        } catch (e) {
            if (seq == syncSeq) {
                syncOut.textContent = e.status == 404
                    ? "No accessible record found for that ID."
                    : errText(e);
            }
        } finally {
            if (seq == syncSeq) syncButton.disabled = false;
        }
    }
    box.replaceChildren(
        t.h3({}, "File history and restore"),
        hint(files[1]),
        files[0] == "ready"
            ? t.form(
                {
                    className: "studio-monitor-form",
                    onsubmit: (e) => {
                        e.preventDefault();
                        if (!restoring) history();
                    },
                },
                recId,
                historyButton,
            )
            : "",
        out,
        t.h3({}, "Offline sync"),
        hint(sync[1]),
        sync[0] == "ready"
            ? t.form(
                {
                    className: "studio-monitor-form",
                    onsubmit: (e) => {
                        e.preventDefault();
                        pull();
                    },
                },
                collection,
                syncId,
                syncButton,
                listButton,
            )
            : "",
        syncList,
        sync[0] == "ready" ? syncOut : "",
        t.h3({}, "Command line tools"),
        t.pre({
            className: "studio-nova-out",
            textContent: [
                "novabase openapi export --collections collections.json --version-label v1 > openapi.json",
                "novabase openapi check current.json --baseline baseline.json",
                "novabase rehearse-migrations   (applies migrations to an isolated copy)",
                "novabase verify-backup <backup.zip>   (extracts and checks both SQLite databases)",
            ].join("\n"),
        }),
    );
}

const TABS = [
    { id: "map", label: "Feature map", run: mapTab },
    { id: "ai", label: "AI providers", run: aiTab },
    { id: "access", label: "Keys, hooks, queues", run: accessTab },
    { id: "data", label: "Data features", run: dataTab },
    { id: "versioning", label: "History and sync", run: versioningTab },
];

TABS.forEach((x) => {
    TAB_FOR[x.id] = x;
});

export function platform(route) {
    const wanted = route?.query?.tab?.[0];
    let tab = TABS.find((x) => x.id == wanted) || TABS[0];
    const status = t.p({ className: "studio-settings-status", role: "status" });
    const body = t.div({ className: "studio-platform-body" });
    const nav = t.div({ className: "studio-monitor-actions" });
    let seq = 0;
    function setStatus(msg, err) {
        status.textContent = msg || "";
        status.classList.toggle("err", !!err);
    }
    async function open(next) {
        tab = next;
        const my = ++seq;
        setStatus("");
        nav.replaceChildren(
            ...TABS.map((x) =>
                t.button({
                    type: "button",
                    className: "btn " + (x.id == tab.id ? "btn-primary" : "transparent"),
                    onclick: () => open(x),
                }, x.label)
            ),
        );
        body.replaceChildren(t.p({ className: "txt-hint" }, "Loading..."));
        try {
            const box = t.div({});
            await tab.run(box, setStatus, open);
            if (my == seq) body.replaceChildren(box);
        } catch (e) {
            if (my == seq) body.replaceChildren(t.p({ className: "txt-hint" }, errText(e)));
        }
    }
    return t.div(
        { className: "studio-section studio-observability", onmount: () => open(tab) },
        t.div({ className: "studio-obs-body" }, t.section({ className: "panel studio-obs-panel" }, nav, status, body)),
    );
}
