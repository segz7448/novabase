import { anonymousAuth } from "@/studio/anonymousAuth";
import { connectors } from "@/studio/connectors";
import { frontendDeploys } from "@/studio/frontendDeploys";
import { ipFirewall } from "@/studio/ipFirewall";
// NovaBase Studio workbench shell.

import { analytics } from "@/studio/analytics";
import { apiDocs } from "@/studio/apiDocs";
import { authSettings } from "@/studio/authSettings";
import { authUsers } from "@/studio/authUsers";
import { backupsPage } from "@/studio/backupsPage";
import { callRooms } from "@/studio/callRooms";
import { crashReports } from "@/studio/crashReports";
import { dataImport } from "@/studio/dataImport";
import { featureFlags } from "@/studio/featureFlags";
import { fieldCrypt } from "@/studio/fieldCrypt";
import { functionsEditor } from "@/studio/functionsEditor";
import { geoSearch } from "@/studio/geoSearch";
import { inboxAdmin } from "@/studio/inboxAdmin";
import { liveQueries } from "@/studio/liveQueries";
import { logsViewer } from "@/studio/logsViewer";
import { messagingProjects } from "@/studio/messagingProjects";
import { nativeGuards } from "@/studio/nativeGuards";
import { novaFeatures } from "@/studio/novaFeatures";
import { novaWorkers } from "@/studio/novaWorkers";
import { observability } from "@/studio/observability";
import { platform } from "@/studio/platform";
import { policiesEditor } from "@/studio/policiesEditor";
import { policyTests } from "@/studio/policyTests";
import { promptRegressions } from "@/studio/promptRegressions";
import { reactiveQueries } from "@/studio/reactiveQueries";
import { realSpeed } from "@/studio/realSpeed";
import { foregroundAdmin, liveTelemetryAdmin, localTriggersAdmin } from "@/studio/realtimeAdmin";
import { realtimeViewer } from "@/studio/realtimeViewer";
import { remoteConfig } from "@/studio/remoteConfig";
import { replicationHealth } from "@/studio/replicationHealth";
import { requestPolicy } from "@/studio/requestPolicy";
import { requestTraces } from "@/studio/requestTraces";
import { revisions } from "@/studio/revisions";
import { s3Storage } from "@/studio/s3Storage";
import { schemaPlan } from "@/studio/schemaPlan";
import { schemaVisualizer } from "@/studio/schemaVisualizer";
import { sessionsAdmin } from "@/studio/sessionsAdmin";
import { sqlEditor } from "@/studio/sqlEditor";
import { sqliteAdvisor } from "@/studio/sqliteAdvisor";
import { storageLifecycle } from "@/studio/storageLifecycle";
import { storageSettings } from "@/studio/storageSettings";
import { tableEditor } from "@/studio/tableEditor";
import { transports } from "@/studio/transports";
import { ttlRules } from "@/studio/ttlRules";
import { workflows } from "@/studio/workflows";
import { workspaces } from "@/studio/workspaces";

import { GROUPS, SECTIONS } from "@/studio/studioSections";

export function pageStudio(route) {
    app.store.title = "Studio";

    const section = SECTIONS.find((s) => s.id == route.params?.section) || SECTIONS[0];

    const group = GROUPS.find((g) => g.ids.includes(section.id));
    const compact = window.matchMedia("(max-width: 900px)");
    const menu = t.button({
        type: "button",
        className: "studio-menu-toggle",
        ariaLabel: "Studio tools",
        "html-popovertarget": "studio-sidebar",
    }, t.i({ className: "ri-menu-2-line", ariaHidden: true }));

    // build the section content ONCE, outside any reactive watcher, so the
    // editor's own store mutations don't rebuild the whole page
    const content = section.id == "native-guards"
        ? nativeGuards()
        : section.id == "connectors"
        ? connectors()
        : section.id == "nova-workers"
        ? novaWorkers()
        : section.id == "foreground-campaigns"
        ? foregroundAdmin()
        : section.id == "local-triggers"
        ? localTriggersAdmin()
        : section.id == "live-telemetry"
        ? liveTelemetryAdmin()
        : section.id == "reactive-queries"
        ? reactiveQueries()
        : section.id == "live-queries"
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
        : section.id == "transports"
        ? transports()
        : section.id == "frontend-deploys"
        ? frontendDeploys()
        : section.id == "s3-storage"
        ? s3Storage()
        : section.id == "storage-lifecycle"
        ? storageLifecycle()
        : section.id == "real-speed"
        ? realSpeed()
        : section.id == "analytics"
        ? analytics()
        : section.id == "crash-reports"
        ? crashReports()
        : section.id == "web-push"
        ? messagingProjects()
        : section.id == "app-inbox"
        ? inboxAdmin()
        : section.id == "prompt-tests"
        ? promptRegressions()
        : section.id == "request-policy"
        ? requestPolicy()
        : section.id == "replication-health"
        ? replicationHealth()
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
        : section.id == "call-rooms"
        ? callRooms()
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
                    if (compact.matches) sidebar.hidePopover();
                },
                title: s.hint,
            },
            t.i({ className: s.icon, ariaHidden: true }),
            t.span({ className: "txt" }, s.label),
        );
        if (section.id === s.id) link.setAttribute("aria-current", "page");
        return link;
    }

    const sidebar = t.aside(
        {
            className: "studio-sidebar",
            id: "studio-sidebar",
            onmount: (el) => {
                const adapt = () => {
                    if (compact.matches) {
                        el.setAttribute("popover", "auto");
                    } else if (el.hasAttribute("popover")) {
                        el.hidePopover();
                        el.removeAttribute("popover");
                    }
                };
                adapt();
                compact.addEventListener("change", adapt);
                el.cleanup = () => compact.removeEventListener("change", adapt);
            },
            onunmount: (el) => el.cleanup?.(),
        },
        t.div(
            { className: "studio-brand" },
            t.span({ className: "studio-brand-mark" }, t.i({ className: "ri-terminal-box-line", ariaHidden: true })),
            t.div({}, t.strong({}, "Studio"), t.span({ className: "studio-brand-kicker" }, "Database workbench")),
            t.button({
                type: "button",
                className: "studio-menu-close",
                ariaLabel: "Close Studio tools",
                onclick: () => {
                    sidebar.hidePopover();
                    menu.focus();
                },
            }, t.i({ className: "ri-close-line", ariaHidden: true })),
        ),
        t.nav(
            { className: "studio-nav", ariaLabel: "Studio tools" },
            ...GROUPS.map((g, index) =>
                t.details(
                    { className: "studio-nav-group", open: group === g },
                    t.summary(
                        { className: "studio-nav-caption" },
                        t.span({ className: "studio-nav-index", ariaHidden: true }, `0${index + 1}`),
                        t.span({}, g.name),
                        t.i({ className: "ri-arrow-down-s-line studio-nav-chevron", ariaHidden: true }),
                    ),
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
        { className: "page-wrapper full-height studio-page" },
        sidebar,
        t.div(
            { className: "studio-content" },
            t.header(
                { className: "studio-context" },
                menu,
                t.div(
                    { className: "studio-context-eyebrow" },
                    "Studio",
                    t.i({ className: "ri-arrow-right-s-line", ariaHidden: true }),
                    group.name,
                ),
                t.div({ className: "studio-context-icon" }, t.i({ className: section.icon, ariaHidden: true })),
                t.div({ className: "studio-context-copy" }, t.h1({}, section.label), t.p({}, section.hint)),
            ),
            t.div({ className: "studio-workbench", role: "region", ariaLabel: section.label, tabIndex: 0 }, content),
        ),
    );
}
