import { anonymousAuth } from "@/studio/anonymousAuth";
import { ipFirewall } from "@/studio/ipFirewall";
// NovaBase Studio workbench shell.

import { analytics } from "@/studio/analytics";
import { apiDocs } from "@/studio/apiDocs";
import { authSettings } from "@/studio/authSettings";
import { authUsers } from "@/studio/authUsers";
import { backupsPage } from "@/studio/backupsPage";
import { crashReports } from "@/studio/crashReports";
import { dataImport } from "@/studio/dataImport";
import { featureFlags } from "@/studio/featureFlags";
import { fieldCrypt } from "@/studio/fieldCrypt";
import { functionsEditor } from "@/studio/functionsEditor";
import { geoSearch } from "@/studio/geoSearch";
import { inboxAdmin } from "@/studio/inboxAdmin";
import { liveQueries } from "@/studio/liveQueries";
import { logsViewer } from "@/studio/logsViewer";
import { novaFeatures } from "@/studio/novaFeatures";
import { observability } from "@/studio/observability";
import { platform } from "@/studio/platform";
import { policiesEditor } from "@/studio/policiesEditor";
import { policyTests } from "@/studio/policyTests";
import { promptRegressions } from "@/studio/promptRegressions";
import { pushAdmin } from "@/studio/pushAdmin";
import { realtimeViewer } from "@/studio/realtimeViewer";
import { remoteConfig } from "@/studio/remoteConfig";
import { requestTraces } from "@/studio/requestTraces";
import { revisions } from "@/studio/revisions";
import { s3Storage } from "@/studio/s3Storage";
import { schemaPlan } from "@/studio/schemaPlan";
import { schemaVisualizer } from "@/studio/schemaVisualizer";
import { sessionsAdmin } from "@/studio/sessionsAdmin";
import { sqlEditor } from "@/studio/sqlEditor";
import { sqliteAdvisor } from "@/studio/sqliteAdvisor";
import { storageSettings } from "@/studio/storageSettings";
import { tableEditor } from "@/studio/tableEditor";
import { ttlRules } from "@/studio/ttlRules";
import { workflows } from "@/studio/workflows";
import { workspaces } from "@/studio/workspaces";

const SECTIONS = [
    { id: "table", label: "Table editor", icon: "ri-table-2", hint: "Spreadsheet-style row editing" },
    { id: "sql", label: "SQL editor", icon: "ri-code-s-slash-line", hint: "Run raw SQL against the database" },
    { id: "realtime", label: "Realtime", icon: "ri-broadcast-line", hint: "Watch live record events" },
    { id: "auth", label: "Authentication", icon: "ri-user-3-line", hint: "Manage auth users" },
    { id: "auth-settings", label: "Auth settings", icon: "ri-lock-password-line", hint: "Providers, MFA, OTP, tokens" },
    { id: "workspaces", label: "Workspaces", icon: "ri-team-line", hint: "Teams, tenant records and private files" },
    { id: "app-inbox", label: "App inbox", icon: "ri-inbox-line", hint: "Publish private in-app notifications" },
    { id: "web-push", label: "Web push", icon: "ri-notification-3-line", hint: "VAPID push to browsers and PWAs" },
    { id: "crash-reports", label: "Crash reports", icon: "ri-bug-line", hint: "Grouped app errors with stack traces" },
    { id: "analytics", label: "Analytics", icon: "ri-line-chart-line", hint: "Visitors, funnels and retention" },
    { id: "storage", label: "Storage", icon: "ri-database-2-line", hint: "Filesystem / S3 / R2 storage" },
    {
        id: "s3-storage",
        label: "S3 endpoint",
        icon: "ri-cloud-line",
        hint: "S3-compatible object storage with access keys",
    },
    {
        id: "field-encryption",
        label: "Field encryption",
        icon: "ri-shield-keyhole-line",
        hint: "AES-256-GCM per-field at rest",
    },
    { id: "api", label: "API reference", icon: "ri-book-open-line", hint: "Per-collection API docs" },
    { id: "novabase", label: "NovaBase", icon: "ri-rocket-2-line", hint: "NovaBase platform features" },
    {
        id: "policy-tests",
        label: "Policy tests",
        icon: "ri-list-check-3",
        hint: "Run saved CRUD rules using synthetic fixtures",
    },
    { id: "policies", label: "RLS Policies", icon: "ri-shield-keyhole-line", hint: "Per-collection API rules" },
    { id: "logs", label: "Logs", icon: "ri-file-list-3-line", hint: "Request and audit logs" },
    {
        id: "schema-plan",
        label: "Schema change plan",
        icon: "ri-git-pull-request-line",
        hint: "Review desired schema differences before changes",
    },
    { id: "schema", label: "Schema visualizer", icon: "ri-node-tree", hint: "Collections and their relations" },
    { id: "import", label: "Import", icon: "ri-upload-2-line", hint: "CSV/JSON import with column mapping" },
    {
        id: "auto-expiry",
        label: "Auto-expiry",
        icon: "ri-timer-line",
        hint: "TTL rules delete rows when a date passes",
    },
    { id: "history", label: "History", icon: "ri-history-line", hint: "Record snapshots, restore and drafts" },
    { id: "feature-flags", label: "Feature flags", icon: "ri-flag-line", hint: "Percentage rollout and rollback" },
    {
        id: "remote-config",
        label: "Remote config",
        icon: "ri-sliders-line",
        hint: "Versioned JSON config and A/B experiments",
    },
    {
        id: "live-queries",
        label: "Live queries",
        icon: "ri-radar-line",
        hint: "Subscribe to filtered lists over realtime",
    },
    {
        id: "geo-search",
        label: "Geo search",
        icon: "ri-map-pin-line",
        hint: "Nearby search over geoPoint fields",
    },
    {
        id: "ip-firewall",
        label: "IP firewall",
        icon: "ri-shield-check-line",
        hint: "Allowed and blocked API and Studio networks",
    },
    {
        id: "anonymous-auth",
        label: "Anonymous auth",
        icon: "ri-user-add-line",
        hint: "Guest sign-in and verified account upgrades",
    },
    {
        id: "sessions",
        label: "Sessions",
        icon: "ri-shield-user-line",
        hint: "List and revoke login sessions",
    },
    {
        id: "request-traces",
        label: "Request traces",
        icon: "ri-route-line",
        hint: "Follow calls, functions and background delivery",
    },
    {
        id: "sqlite-advisor",
        label: "SQLite advisor",
        icon: "ri-speed-up-line",
        hint: "Observed read latency and index candidates",
    },
    { id: "observability", label: "Observability", icon: "ri-pulse-line", hint: "Requests, errors and latency" },
    { id: "backups", label: "Backups", icon: "ri-archive-line", hint: "Create, restore and schedule backups" },
    {
        id: "platform",
        label: "Platform",
        icon: "ri-apps-2-line",
        hint: "Every feature, its status, keys, hooks, AI guardrails",
    },
    {
        id: "prompt-tests",
        label: "Prompt tests",
        icon: "ri-test-tube-line",
        hint: "Compare pinned prompt versions against saved test cases",
    },
    { id: "workflows", label: "Workflows", icon: "ri-flow-chart", hint: "Durable steps, timers and approvals" },
    { id: "functions", label: "Edge functions", icon: "ri-functions", hint: "JS hook files + egress" },
];

const GROUPS = [
    { name: "Build", ids: ["table", "sql", "schema", "schema-plan", "import", "auto-expiry", "history", "api"] },
    {
        name: "Access",
        ids: [
            "auth",
            "auth-settings",
            "policies",
            "policy-tests",
            "workspaces",
            "app-inbox",
            "web-push",
            "storage",
            "s3-storage",
            "field-encryption",
            "sessions",
            "anonymous-auth",
            "ip-firewall",
        ],
    },
    {
        name: "Operate",
        ids: [
            "observability",
            "crash-reports",
            "analytics",
            "request-traces",
            "sqlite-advisor",
            "feature-flags",
            "remote-config",
            "live-queries",
            "geo-search",
            "logs",
            "realtime",
            "backups",
        ],
    },
    { name: "Extend", ids: ["platform", "functions", "workflows", "prompt-tests", "novabase"] },
];

export function pageStudio(route) {
    app.store.title = "Studio";

    const section = SECTIONS.find((s) => s.id == route.params?.section) || SECTIONS[0];

    const group = GROUPS.find((g) => g.ids.includes(section.id));
    let sidebar;
    const compact = window.matchMedia("(max-width: 760px)");
    function closeMenu() {
        sidebar?.closest(".studio-page")?.classList.remove("studio-menu-open");
        menu.setAttribute("aria-expanded", "false");
    }
    const menu = t.button({
        type: "button",
        className: "studio-menu-toggle",
        ariaLabel: "Studio navigation",
        onclick: () => {
            const open = sidebar.closest(".studio-page").classList.toggle("studio-menu-open");
            menu.setAttribute("aria-expanded", String(open));
        },
    }, t.i({ className: "ri-menu-line", ariaHidden: true }));
    menu.setAttribute("aria-expanded", "false");
    menu.setAttribute("aria-controls", "studio-sidebar");

    // build the section content ONCE, outside any reactive watcher, so the
    // editor's own store mutations don't rebuild the whole page
    const content = section.id == "live-queries"
        ? liveQueries()
        : section.id == "geo-search"
        ? geoSearch()
        : section.id == "sessions"
        ? sessionsAdmin()
        : section.id == "anonymous-auth"
        ? anonymousAuth()
        : section.id == "ip-firewall"
        ? ipFirewall()
        : section.id == "history"
        ? revisions()
        : section.id == "field-encryption"
        ? fieldCrypt()
        : section.id == "remote-config"
        ? remoteConfig()
        : section.id == "auto-expiry"
        ? ttlRules()
        : section.id == "import"
        ? dataImport()
        : section.id == "s3-storage"
        ? s3Storage()
        : section.id == "analytics"
        ? analytics()
        : section.id == "crash-reports"
        ? crashReports()
        : section.id == "web-push"
        ? pushAdmin()
        : section.id == "app-inbox"
        ? inboxAdmin()
        : section.id == "prompt-tests"
        ? promptRegressions()
        : section.id == "request-traces"
        ? requestTraces()
        : section.id == "sqlite-advisor"
        ? sqliteAdvisor()
        : section.id == "schema-plan"
        ? schemaPlan()
        : section.id == "policy-tests"
        ? policyTests()
        : section.id == "workspaces"
        ? workspaces()
        : section.id == "workflows"
        ? workflows()
        : section.id == "sql"
        ? sqlEditor(route)
        : section.id == "realtime"
        ? realtimeViewer(route)
        : section.id == "auth"
        ? authUsers(route)
        : section.id == "auth-settings"
        ? authSettings(route)
        : section.id == "storage"
        ? storageSettings(route)
        : section.id == "api"
        ? apiDocs(route)
        : section.id == "novabase"
        ? novaFeatures(route)
        : section.id == "policies"
        ? policiesEditor(route)
        : section.id == "logs"
        ? logsViewer(route)
        : section.id == "schema"
        ? schemaVisualizer(route)
        : section.id == "feature-flags"
        ? featureFlags()
        : section.id == "observability"
        ? observability(route)
        : section.id == "backups"
        ? backupsPage(route)
        : section.id == "platform"
        ? platform(route)
        : section.id == "functions"
        ? functionsEditor(route)
        : tableEditor(route);

    function navLink(s) {
        const link = t.a(
            {
                href: `#/studio/${s.id}`,
                className: `studio-nav-link ${section.id == s.id ? "active" : ""}`,
                onclick: () => {
                    if (compact.matches) closeMenu();
                },
                title: s.hint,
            },
            t.i({ className: s.icon, ariaHidden: true }),
            t.span({ className: "txt" }, s.label),
        );
        if (section.id === s.id) link.setAttribute("aria-current", "page");
        return link;
    }

    sidebar = t.aside(
        { className: "studio-sidebar", id: "studio-sidebar" },
        t.div(
            { className: "studio-brand" },
            t.span({ className: "studio-brand-mark" }, t.i({ className: "ri-flashlight-fill", ariaHidden: true })),
            t.div({}, t.strong({}, "NovaBase"), t.span({ className: "studio-brand-kicker" }, "STUDIO / WORKSPACE")),
        ),
        t.nav(
            { className: "studio-nav", ariaLabel: "Studio sections" },
            ...GROUPS.map((g) =>
                t.div(
                    { className: "studio-nav-group" },
                    t.div({ className: "studio-nav-caption" }, g.name),
                    ...g.ids.map((id) => navLink(SECTIONS.find((s) => s.id === id))),
                )
            ),
        ),
        t.div(
            { className: "studio-brand-footer" },
            t.i({ className: "ri-cpu-line", ariaHidden: true }),
            "Turbo Engine X100",
        ),
    );
    return t.div(
        {
            className: "page-wrapper full-height studio-page",
            onkeydown: (e) => {
                if (e.key === "Escape" && sidebar.closest(".studio-page").classList.contains("studio-menu-open")) {
                    closeMenu();
                    menu.focus();
                }
            },
        },
        sidebar,
        t.div(
            { className: "studio-content" },
            t.header(
                { className: "studio-context" },
                menu,
                t.div(
                    { className: "studio-context-eyebrow" },
                    group.name,
                    t.i({ className: "ri-arrow-right-s-line", ariaHidden: true }),
                    "WORKSPACE",
                ),
                t.div({ className: "studio-context-icon" }, t.i({ className: section.icon, ariaHidden: true })),
                t.div({ className: "studio-context-copy" }, t.h1({}, section.label), t.p({}, section.hint)),
            ),
            t.div({ className: "studio-workbench", role: "region", ariaLabel: section.label }, content),
        ),
    );
}
