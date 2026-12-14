// NovaBase Studio: per-collection API
// docs inside Studio: live endpoint reference, example requests and
// filter/sort/expand syntax, reusing the same docs components as the
// classic collection API preview (docsList, docsView, docsCreate, ...).
// Rendered as a page, not a modal: collection picker on top, operations
// nav on the left, doc content on the right.

import { aggregatePreview } from "@/studio/aggregatePreview";

function buildDocs(collection, setTab) {
    const docs = {
        "List/Search": async (c) => {
            const { docsList } = await import("../apiPreview/docsList");
            return docsList(c);
        },
        "View": async (c) => {
            const { docsView } = await import("../apiPreview/docsView");
            return docsView(c);
        },
    };

    if (collection.type == "base") docs["Aggregates"] = aggregatePreview;

    if (collection.type != "view") {
        docs["Create"] = async (c) => {
            const { docsCreate } = await import("../apiPreview/docsCreate");
            return docsCreate(c);
        };
        docs["Update"] = async (c) => {
            const { docsUpdate } = await import("../apiPreview/docsUpdate");
            return docsUpdate(c);
        };
        docs["Delete"] = async (c) => {
            const { docsDelete } = await import("../apiPreview/docsDelete");
            return docsDelete(c);
        };
        docs["Realtime"] = async (c) => {
            const { docsRealtime } = await import("../apiPreview/docsRealtime");
            return docsRealtime(c);
        };
        docs["Batch"] = async (c) => {
            const { docsBatch } = await import("../apiPreview/docsBatch");
            return docsBatch(c);
        };
    }

    if (collection.type == "auth") {
        docs[""] = null; // hr
        docs["List auth methods"] = async (c) => {
            const { docsListAuthMethods } = await import("../apiPreview/docsListAuthMethods");
            return docsListAuthMethods(c);
        };
        docs["Auth with password"] = collection.passwordAuth?.enabled
            ? async (c) => {
                const { docsAuthWithPassword } = await import("../apiPreview/docsAuthWithPassword");
                return docsAuthWithPassword(c);
            }
            : null;
        if (collection.name != "_superusers") {
            docs["Auth with OAuth2"] = collection.oauth2?.enabled
                ? async (c) => {
                    const { docsAuthWithOAuth2 } = await import("../apiPreview/docsAuthWithOAuth2");
                    return docsAuthWithOAuth2(c);
                }
                : null;
            docs["Auth with OTP"] = collection.otp?.enabled
                ? async (c) => {
                    const { docsAuthWithOTP } = await import("../apiPreview/docsAuthWithOTP");
                    return docsAuthWithOTP(c);
                }
                : null;
        }
        docs["Auth refresh"] = async (c) => {
            const { docsAuthRefresh } = await import("../apiPreview/docsAuthRefresh");
            return docsAuthRefresh(c);
        };
        if (collection.name != "_superusers") {
            docs["Verification"] = async (c) => {
                const { docsVerification } = await import("../apiPreview/docsVerification");
                return docsVerification(c);
            };
        }
        docs["Password reset"] = async (c) => {
            const { docsPasswordReset } = await import("../apiPreview/docsPasswordReset");
            return docsPasswordReset(c);
        };
        docs["Email change"] = async (c) => {
            const { docsEmailChange } = await import("../apiPreview/docsEmailChange");
            return docsEmailChange(c);
        };
    }

    return docs;
}

function typedSDKAction() {
    const panel = t.div({ ariaLive: "polite" });
    const generate = t.button({
        type: "button",
        className: "btn outline",
        onclick: async () => {
            generate.disabled = true;
            panel.replaceChildren(t.p({ className: "txt-hint" }, "Generating SDK from current collections..."));
            try {
                const response = await fetch(app.pb.buildURL("/api/novabase/sdk/typescript"), {
                    credentials: "omit",
                    redirect: "error",
                    cache: "no-store",
                    headers: { Authorization: app.pb.authStore.token },
                });
                if (!response.ok) throw new Error(`SDK generation failed (${response.status}).`);
                const source = await response.text();
                const save = t.button({
                    type: "button",
                    className: "btn btn-primary",
                    onclick: () => {
                        const url = URL.createObjectURL(new Blob([source], { type: "text/plain" }));
                        t.a({ href: url, download: "novabase.generated.ts" }).click();
                        setTimeout(() => URL.revokeObjectURL(url), 3000);
                    },
                }, "Download TypeScript");
                panel.replaceChildren(
                    t.h3({}, "Generated TypeScript SDK"),
                    t.p(
                        { className: "txt-hint" },
                        "App collection records, create/update contracts and JSON CRUD client. Access rules still apply.",
                    ),
                    save,
                    t.pre({ className: "studio-nova-out", textContent: source.split("\n").slice(0, 40).join("\n") }),
                );
            } catch (e) {
                panel.replaceChildren(t.p({ className: "txt-hint" }, e?.response?.message || e.message));
            } finally {
                generate.disabled = false;
            }
        },
    }, "Generate TypeScript SDK");
    return t.section({ className: "studio-settings-card" }, generate, panel);
}

export function apiDocs() {
    const state = {
        collections: [],
        current: null,
        docs: {},
        activeTab: "",
    };

    let selectEl = null;
    let navEl = null;
    let contentEl = null;
    let headerEl = null;

    function renderNav() {
        if (!navEl) return;
        const items = [];
        for (let title in state.docs) {
            if (!title) {
                items.push(t.hr());
                continue;
            }
            const isDisabled = !state.docs[title];
            items.push(
                t.button(
                    {
                        type: "button",
                        className: "nav-item" + (state.activeTab == title ? " active" : ""),
                        disabled: isDisabled,
                        title: isDisabled ? "Not enabled for the collection" : "",
                        onclick: () => {
                            if (!isDisabled) activate(title);
                        },
                    },
                    title,
                ),
            );
        }
        navEl.replaceChildren(...items);
    }

    async function activate(title) {
        const c = state.current;
        if (!c || !state.docs[title]) return;
        state.activeTab = title;
        renderNav();
        if (headerEl) headerEl.textContent = title + " (" + c.name + ")";
        contentEl?.replaceChildren(t.p({ className: "txt-hint" }, "Loading..."));
        try {
            const el = await state.docs[title](c);
            contentEl?.replaceChildren(el);
        } catch (err) {
            contentEl?.replaceChildren(
                t.p({ className: "txt-hint" }, "Failed to load: " + (err?.message || err)),
            );
        }
    }

    function select(id) {
        const c = state.collections.find((x) => x.id == id);
        if (!c) return;
        state.current = c;
        state.docs = buildDocs(c);
        state.activeTab = "";
        renderNav();
        activate("List/Search");
    }

    async function loadCollections() {
        try {
            const list = await app.pb.collections.getList(1, 200, { sort: "name" });
            state.collections = list.items.filter((c) => !c.system);
            if (selectEl) {
                selectEl.replaceChildren(
                    ...state.collections.map((c) => t.option({ value: c.id }, c.name + " (" + c.type + ")")),
                );
            }
            if (state.collections.length) {
                const users = state.collections.find((c) => c.name == "users");
                select(users ? users.id : state.collections[0].id);
                if (selectEl) selectEl.value = users ? users.id : state.collections[0].id;
            }
        } catch (err) {
            if (contentEl) {
                contentEl.replaceChildren(
                    t.p({ className: "txt-hint" }, "Failed to load collections: " + (err?.message || err)),
                );
            }
        }
    }

    selectEl = t.select({
        className: "studio-input studio-settings-select",
        onchange: (e) => select(e.target.value),
    });
    navEl = t.nav({ className: "api-preview-nav" });
    headerEl = t.h6({ className: "studio-apidocs-header" });
    contentEl = t.div({ className: "api-preview-content studio-apidocs-content" });

    return t.div(
        {
            className: "studio-section studio-apidocs",
            onmount: () => loadCollections(),
        },
        t.div(
            { className: "studio-toolbar" },
            t.h2({ className: "studio-heading" }, "API reference"),
            t.span({ className: "txt-hint" }, "Collection:"),
            selectEl,
        ),
        typedSDKAction(),
        t.div(
            { className: "studio-apidocs-body" },
            t.aside({ className: "api-preview-sidebar studio-apidocs-sidebar" }, navEl),
            t.div(
                { className: "studio-apidocs-main" },
                headerEl,
                contentEl,
            ),
        ),
    );
}
