// NovaBase Studio: Supabase-class database workbench.
// Slice 1 ships the Table editor; later slices add SQL editor, Realtime,
// Auth, Functions and Policies sections.

import { apiDocs } from "@/studio/apiDocs";
import { authSettings } from "@/studio/authSettings";
import { authUsers } from "@/studio/authUsers";
import { backupsPage } from "@/studio/backupsPage";
import { functionsEditor } from "@/studio/functionsEditor";
import { logsViewer } from "@/studio/logsViewer";
import { observability } from "@/studio/observability";
import { novaFeatures } from "@/studio/novaFeatures";
import { policiesEditor } from "@/studio/policiesEditor";
import { realtimeViewer } from "@/studio/realtimeViewer";
import { schemaVisualizer } from "@/studio/schemaVisualizer";
import { sqlEditor } from "@/studio/sqlEditor";
import { storageSettings } from "@/studio/storageSettings";
import { tableEditor } from "@/studio/tableEditor";

const SECTIONS = [
    { id: "table", label: "Table editor", icon: "ri-table-2", hint: "Spreadsheet-style row editing" },
    { id: "sql", label: "SQL editor", icon: "ri-code-s-slash-line", hint: "Run raw SQL against the database" },
    { id: "realtime", label: "Realtime", icon: "ri-broadcast-line", hint: "Watch live record events" },
    { id: "auth", label: "Authentication", icon: "ri-user-3-line", hint: "Manage auth users" },
    { id: "auth-settings", label: "Auth settings", icon: "ri-lock-password-line", hint: "Providers, MFA, OTP, tokens" },
    { id: "storage", label: "Storage", icon: "ri-database-2-line", hint: "Filesystem / S3 / R2 storage" },
    { id: "api", label: "API reference", icon: "ri-book-open-line", hint: "Per-collection API docs" },
    { id: "novabase", label: "NovaBase", icon: "ri-rocket-2-line", hint: "NovaBase platform features" },
    { id: "policies", label: "RLS Policies", icon: "ri-shield-keyhole-line", hint: "Per-collection API rules" },
    { id: "logs", label: "Logs", icon: "ri-file-list-3-line", hint: "Request and audit logs" },
    { id: "schema", label: "Schema visualizer", icon: "ri-node-tree", hint: "Collections and their relations" },
    { id: "observability", label: "Observability", icon: "ri-pulse-line", hint: "Requests, errors and latency" },
    { id: "backups", label: "Backups", icon: "ri-archive-line", hint: "Create, restore and schedule backups" },
    { id: "functions", label: "Edge functions", icon: "ri-functions", hint: "JS hook files + egress" },
];

export function pageStudio(route) {
    app.store.title = "Studio";

    const section = SECTIONS.find((s) => s.id == route.params?.section) || SECTIONS[0];

    const data = store({
        section: section.id,
    });

    // build the section content ONCE, outside any reactive watcher, so the
    // editor's own store mutations don't rebuild the whole page
    const content = section.id == "sql"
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
        : section.id == "observability"
        ? observability(route)
        : section.id == "backups"
        ? backupsPage(route)
        : section.id == "functions"
        ? functionsEditor(route)
        : tableEditor(route);

    function navLink(s) {
        return t.a(
            {
                href: `#/studio/${s.id}`,
                className: () => `studio-nav-link ${data.section == s.id ? "active" : ""}`,
                title: s.hint,
            },
            t.i({ className: s.icon, ariaHidden: true }),
            t.span({ className: "txt" }, s.label),
        );
    }

    return t.div(
        {
            className: "page-wrapper full-height studio-page",
            onmount: () => document.body.classList.add("studio-dark"),
            onunmount: () => document.body.classList.remove("studio-dark"),
        },
        t.aside(
            { className: "studio-sidebar" },
            t.div(
                { className: "studio-brand" },
                t.i({ className: "ri-flashlight-fill", ariaHidden: true }),
                t.span({}, "Studio"),
            ),
            t.nav({ className: "studio-nav" }, ...SECTIONS.map(navLink)),
        ),
        t.div(
            { className: "studio-content" },
            content,
        ),
    );
}
