// NovaBase Studio: Field encryption screen. Per-field AES-256-GCM at rest,
// transparent decryption on API reads.

export function fieldCrypt() {
    const api = (path, opts) => app.pb.send(path, Object.assign({ requestKey: null }, opts || {}));
    const state = { collections: [] };

    const collection = t.select({ className: "studio-input", ariaLabel: "Collection" });
    const field = t.select({ className: "studio-input", ariaLabel: "Text field" });
    const add = t.button({ type: "button", className: "btn btn-primary" }, "Encrypt field");
    const output = t.p({ role: "status" });
    const rulesWrap = t.div({});
    const keyStatus = t.p({ className: "txt-hint" });

    async function loadCollections() {
        const r = await api("/api/collections?perPage=200");
        state.collections = (r.items || []).filter((c) => c.type == "base" && !c.system);
        collection.textContent = "";
        for (const c of state.collections) {
            collection.append(t.option({ value: c.name }, c.name));
        }
        loadFields();
    }
    function loadFields() {
        const c = state.collections.find((x) => x.name == collection.value);
        field.textContent = "";
        for (
            const f of (c?.fields || []).filter((f) => !f.system && ["text", "email", "url", "editor"].includes(f.type))
        ) {
            field.append(t.option({ value: f.name }, `${f.name} (${f.type})`));
        }
    }
    collection.onchange = loadFields;

    add.onclick = async () => {
        if (!collection.value || !field.value) return;
        add.disabled = true;
        try {
            const r = await api("/api/novabase/crypt/rules", {
                method: "PUT",
                body: { collection: collection.value, field: field.value },
            });
            output.textContent = r.encrypted
                ? `Rule saved. ${r.encrypted} existing row(s) encrypted.`
                : "Rule saved. Values write encrypted from now on.";
            load();
        } catch (err) {
            output.textContent = err?.response?.message || "Could not save the rule.";
        } finally {
            add.disabled = false;
        }
    };

    async function load() {
        rulesWrap.textContent = "";
        try {
            const r = await api("/api/novabase/crypt/rules");
            keyStatus.textContent = r.keySet
                ? "Key: set on the server (NB_CRYPT_KEY)."
                : "Key: NOT set. Set NB_CRYPT_KEY (64 hex chars or a passphrase) on the server before adding rules.";
            if (!r.items.length) {
                rulesWrap.append(t.p({ className: "txt-hint" }, "No encrypted fields yet."));
                return;
            }
            rulesWrap.append(
                t.div(
                    { className: "nb-table-wrap" },
                    t.table(
                        { className: "nb-table" },
                        t.thead(
                            {},
                            t.tr({}, t.th({}, "Collection"), t.th({}, "Field"), t.th({}, "Since"), t.th({}, "")),
                        ),
                        t.tbody(
                            {},
                            ...r.items.map((rule) => {
                                const del = t.button(
                                    { type: "button", className: "btn transparent" },
                                    "Decrypt and remove",
                                );
                                del.onclick = async () => {
                                    if (
                                        !window.confirm(
                                            `Remove encryption from ${rule.collection}.${rule.field}? Stored values return to plaintext.`,
                                        )
                                    ) return;
                                    del.disabled = true;
                                    try {
                                        const r = await api("/api/novabase/crypt/rules", {
                                            method: "DELETE",
                                            body: { collection: rule.collection, field: rule.field },
                                        });
                                        output.textContent = `Removed. ${r.decrypted} row(s) restored to plaintext.`;
                                        load();
                                    } catch (err) {
                                        del.textContent = err?.response?.message || "Error";
                                    }
                                };
                                return t.tr(
                                    {},
                                    t.td({}, rule.collection),
                                    t.td({}, rule.field),
                                    t.td({}, new Date(rule.createdMs).toLocaleString()),
                                    t.td({}, del),
                                );
                            }),
                        ),
                    ),
                ),
            );
        } catch (err) {
            rulesWrap.append(t.p({ className: "txt-hint" }, err?.response?.message || "Could not load rules."));
        }
    }

    loadCollections();
    load();

    return t.div(
        {},
        t.section(
            { className: "studio-settings-card" },
            t.h3({}, "Field-level encryption"),
            t.p(
                { className: "txt-hint" },
                "Chosen fields store AES-256-GCM ciphertext in SQLite and in backups, and decrypt transparently on API reads. Even a copied database file shows scrambled text. Ciphertext is bound to its field and cannot be moved. Filtering and search do not work on encrypted fields. Adding a rule encrypts the existing rows; removing it restores plaintext.",
            ),
            keyStatus,
            t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, "Collection"), collection),
            t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, "Field"), field),
            add,
            output,
        ),
        t.section({ className: "studio-settings-card" }, t.h3({}, "Encrypted fields"), rulesWrap),
    );
}
