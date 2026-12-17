import { GROUPS, SECTIONS } from "@/studio/studioSections";

export function dashboardFinder() {
    const entries = () => [
        ...app.store.headerLinks.filter((link) => link.href.startsWith("#/")).map((link) => ({
            ...link,
            area: "Workspace",
        })),
        ...Object.values(app.store.settingsNavGroups).flat().filter((link) => link.href !== "#/settings").map((
            link,
        ) => ({
            ...link,
            area: "Settings",
        })),
        ...GROUPS.flatMap((group) =>
            group.ids.map((id) => {
                const section = SECTIONS.find((entry) => entry.id === id);
                return { ...section, area: `Studio / ${group.name}`, href: `#/studio/${id}` };
            })
        ),
    ];
    let dialog;
    let results;
    let status;
    let previousFocus;
    const input = t.input({
        type: "search",
        className: "dashboard-finder-input",
        placeholder: "Find tables, policies, backups…",
        ariaLabel: "Find a workspace page",
        autocomplete: "off",
        autofocus: true,
        oninput: () => render(),
    });

    function render() {
        const terms = input.value.toLowerCase().trim().split(/\s+/).filter(Boolean);
        const matches = entries().filter((entry) => {
            const text = `${entry.label} ${entry.area} ${entry.hint || ""}`.toLowerCase();
            return terms.every((term) => text.includes(term));
        });
        const visible = terms.length ? matches : matches.slice(0, app.store.headerLinks.length);
        results.replaceChildren(...visible.map((entry) =>
            t.a(
                {
                    href: entry.href,
                    className: "dashboard-finder-result",
                    onclick: () => dialog.close(),
                },
                t.i({ className: entry.icon, ariaHidden: true }),
                t.span({ className: "dashboard-finder-label" }, entry.label),
                t.small({}, entry.area),
                t.i({ className: "ri-arrow-right-up-line", ariaHidden: true }),
            )
        ));
        status.textContent = !visible.length
            ? "No matching pages. Try a different word."
            : `${visible.length} ${visible.length === 1 ? "page" : "pages"}`;
        results.scrollTop = 0;
    }

    function open() {
        if (dialog.open) return;
        previousFocus = document.activeElement;
        input.value = "";
        render();
        dialog.showModal();
        input.focus();
    }

    function keyboard(e) {
        if (!["ArrowDown", "ArrowUp", "Enter"].includes(e.key)) return;
        const links = Array.from(results.querySelectorAll("a"));
        if (!links.length) return;
        const index = links.indexOf(document.activeElement);
        if (e.key === "Enter") {
            if (document.activeElement === input) {
                e.preventDefault();
                links[0].click();
            }
            return;
        }
        if (index < 0 && document.activeElement !== input) return;
        e.preventDefault();
        const next = index < 0
            ? (e.key === "ArrowDown" ? 0 : links.length - 1)
            : index + (e.key === "ArrowDown" ? 1 : -1);
        if (next < 0 || next >= links.length) input.focus();
        else links[next].focus();
    }

    function shortcut(e) {
        if (e.key.toLowerCase() !== "k" || (!e.metaKey && !e.ctrlKey) || e.altKey || e.defaultPrevented) return;
        if (document.querySelector(".modal, dialog[open], :popover-open")) return;
        e.preventDefault();
        open();
    }

    const trigger = t.button(
        {
            type: "button",
            className: "header-link dashboard-finder-trigger",
            ariaLabel: "Find a page",
            ariaKeyShortcuts: "Control+K Meta+K",
            onclick: open,
            onmount: () => window.addEventListener("keydown", shortcut),
            onunmount: () => window.removeEventListener("keydown", shortcut),
        },
        t.i({ className: "ri-search-2-line", ariaHidden: true }),
        t.span({}, "Find a page"),
        t.kbd({ ariaHidden: true }, /Mac|iPhone|iPad/.test(navigator.platform) ? "⌘ K" : "Ctrl K"),
    );
    results = t.div({ className: "dashboard-finder-results" });
    status = t.p({ className: "dashboard-finder-status", role: "status" });
    dialog = t.dialog(
        {
            className: "dashboard-finder",
            ariaLabel: "Workspace navigation",
            onkeydown: keyboard,
            onclose: () => previousFocus?.focus(),
        },
        t.div(
            { className: "dashboard-finder-head" },
            t.i({ className: "ri-search-2-line", ariaHidden: true }),
            input,
            t.button({
                type: "button",
                className: "dashboard-finder-close",
                ariaLabel: "Close page finder",
                onclick: () => dialog.close(),
            }, t.i({ className: "ri-close-line", ariaHidden: true })),
        ),
        results,
        status,
    );
    return [trigger, dialog];
}
