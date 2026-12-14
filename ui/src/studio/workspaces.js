const endpoint = "/api/novabase/workspaces";
const api = (path = "", method = "GET", body) => app.pb.send(endpoint + path, { method, body, requestKey: null });
const btn = (text, onclick) => t.button({ type: "button", className: "btn transparent", onclick }, text);
const input = (label, placeholder, value = "") =>
    t.input({ className: "studio-input", ariaLabel: label, placeholder, value, required: true });
const hint = (text) => t.p({ className: "txt-hint" }, text);
const card = (head, ...children) =>
    t.article({ className: "studio-obs-card studio-monitor-card" }, t.h3({}, head), ...children);
export function workspaces() {
    const list = t.div({ className: "studio-monitor-list" });
    const detail = t.div({ className: "studio-monitor-list" });
    const status = t.p({ className: "studio-settings-status", role: "status" });
    let active = false, busy = false, selected = "";
    const name = input("Workspace name", "Workspace name");
    const auth = input("Owner auth collection ID", "Owner auth collection ID");
    const account = input("Owner account ID", "Owner account ID");
    async function action(fn) {
        if (!active || busy) return;
        busy = true;
        status.textContent = "";
        status.classList.remove("err");
        try {
            await fn();
        } catch (err) {
            if (active) {
                status.textContent = err?.response?.message || err?.message || "Workspace request failed.";
                status.classList.add("err");
            }
        } finally {
            busy = false;
        }
    }
    const submit = (text, fields, fn) =>
        t.form(
            {
                className: "studio-monitor-form",
                onsubmit: (e) => {
                    e.preventDefault();
                    action(fn);
                },
            },
            ...fields,
            t.button({ type: "submit", className: "btn btn-primary" }, text),
        );
    function roles(initial = "viewer", owner = false) {
        const values = ["viewer", "editor", "admin", ...(owner ? ["owner"] : [])];
        const select = t.select(
            { className: "studio-input", ariaLabel: "Workspace role" },
            ...values.map(r => t.option({ value: r }, r)),
        );
        select.value = initial;
        return select;
    }
    async function load() {
        const { workspaces: items } = await api();
        if (!active) return;
        list.replaceChildren(
            ...(items.length
                ? items.map(w =>
                    btn(w.name, () =>
                        action(async () => {
                            selected = w.id;
                            await open();
                        }))
                )
                : [hint("No workspaces yet.")]),
        );
        if (selected) await open();
    }
    async function open() {
        const path = "/" + encodeURIComponent(selected);
        const [team, roster, invitations, docs, stored] = await Promise.all([
            api(path),
            api(path + "/members"),
            api(path + "/invites"),
            api(path + "/documents"),
            api(path + "/files"),
        ]);
        if (!active) return;
        const newName = input("New workspace name", "New name", team.name);
        const inviteAuth = input("Invitee auth collection ID", "Invitee auth collection ID");
        const inviteAccount = input("Invitee account ID", "Invitee account ID");
        const inviteRole = roles();
        const code = t.code({ className: "studio-nova-out", ariaLive: "polite" });
        const addOwnerAuth = input("New owner auth collection ID", "New owner auth collection ID");
        const addOwnerAccount = input("New owner account ID", "New owner account ID");
        const memberPath = (a, u) => `${path}/members/${encodeURIComponent(a)}/${encodeURIComponent(u)}`;
        detail.replaceChildren(
            card(
                team.name,
                hint(`ID: ${team.id}. Workspaces use their own isolated documents and files.`),
                submit("Rename", [newName], async () => {
                    await api(path, "PATCH", { name: newName.value });
                    await load();
                }),
                btn("Delete workspace", () =>
                    action(async () => {
                        if (!window.confirm(`Delete ${team.name}, its documents, files and membership?`)) return;
                        await api(path, "DELETE");
                        selected = "";
                        detail.replaceChildren();
                        await load();
                    })),
            ),
            card(
                "Members",
                ...roster.members.map(m => {
                    const sel = roles(m.role, true), link = memberPath(m.authCollection, m.account);
                    return t.div(
                        {},
                        hint(`${m.authCollection} / ${m.account}`),
                        submit("Save role", [sel], async () => {
                            if (!window.confirm(`Set role to ${sel.value}?`)) return;
                            await api(link, "PATCH", { role: sel.value });
                            await open();
                        }),
                        btn("Remove member", () =>
                            action(async () => {
                                if (!window.confirm("Remove this member's access?")) return;
                                await api(link, "DELETE");
                                await open();
                            })),
                    );
                }),
                submit("Appoint owner", [addOwnerAuth, addOwnerAccount], async () => {
                    if (!window.confirm("Appoint this account as a workspace owner?")) return;
                    await api(memberPath(addOwnerAuth.value, addOwnerAccount.value), "PATCH", { role: "owner" });
                    await open();
                }),
            ),
            card(
                "Invite an existing app account",
                hint("Share the single-use code privately. Only the named account can redeem it."),
                submit("Create 24-hour invite", [inviteAuth, inviteAccount, inviteRole], async () => {
                    const out = await api(path + "/invites", "POST", {
                        authCollection: inviteAuth.value,
                        account: inviteAccount.value,
                        role: inviteRole.value,
                        hours: 24,
                    });
                    code.textContent = out.code;
                }),
                code,
                ...invitations.invites.map(i =>
                    t.div(
                        {},
                        hint(`${i.account} · ${i.role} · expires ${new Date(i.expiresAt).toLocaleString()}`),
                        btn("Revoke invite", () =>
                            action(async () => {
                                await api(`${path}/invites/${encodeURIComponent(i.id)}`, "DELETE");
                                await open();
                            })),
                    )
                ),
            ),
            card(
                "Workspace documents",
                hint(
                    docs.nextCursor
                        ? "Showing first 50 documents. Use the paginated API for more."
                        : `${docs.documents.length} documents`,
                ),
                t.ul({}, ...docs.documents.map(d => t.li({}, d.key))),
            ),
            card(
                "Workspace files",
                hint(
                    stored.nextCursor
                        ? "Showing first 50 files. Use the paginated API for more."
                        : `${stored.files.length} files`,
                ),
                t.ul({}, ...stored.files.map(f => t.li({}, `${f.name} (${f.size} bytes)`))),
            ),
        );
    }
    return t.div(
        {
            className: "studio-section studio-observability",
            onmount: () => {
                active = true;
                action(load);
            },
            onunmount: () => {
                active = false;
            },
        },
        t.div(
            { className: "studio-obs-body" },
            t.section(
                { className: "panel studio-obs-panel" },
                t.h3({}, "Teams and workspaces"),
                hint("Give each team a private document and file store with its own members and roles."),
                status,
                btn("Refresh", () => action(load)),
                list,
                detail,
                card(
                    "Provision a workspace",
                    submit("Create workspace", [name, auth, account], async () => {
                        const w = await api("", "POST", {
                            name: name.value,
                            authCollection: auth.value,
                            account: account.value,
                        });
                        selected = w.id;
                        await load();
                    }),
                ),
            ),
        ),
    );
}
