// NovaBase Studio: S3 storage screen. Create and revoke S3 access keys, see
// buckets and usage, and get the endpoint details for standard S3 tools.

export function s3Storage() {
    const api = (path, opts) =>
        app.pb.send("/api/novabase/s3-admin" + path, Object.assign({ requestKey: null }, opts || {}));
    const keysWrap = t.div({});
    const bucketsWrap = t.div({});
    const created = t.div({});

    const name = t.input({ className: "studio-input", ariaLabel: "Key name", placeholder: "backup-server" });
    const create = t.button({ type: "button", className: "btn btn-primary" }, "Create access key");
    create.onclick = async () => {
        if (!name.value.trim()) return;
        create.disabled = true;
        try {
            const r = await api("/keys", { method: "POST", body: { name: name.value.trim() } });
            created.textContent = "";
            created.append(
                t.p({ className: "txt-hint" }, "Save the secret now: it is never shown again."),
                t.pre(
                    { style: "white-space:pre-wrap;word-break:break-all;font-size:.85rem;" },
                    `endpoint:   ${location.origin}/api/novabase/s3\naccess key: ${r.accessKey}\nsecret key: ${r.secretKey}\nregion:     us-east-1 (any value works)\nstyle:      path`,
                ),
            );
            name.value = "";
            loadKeys();
        } catch (err) {
            created.textContent = "";
            created.append(t.p({ className: "txt-hint" }, err?.response?.message || "Could not create the key."));
        } finally {
            create.disabled = false;
        }
    };

    async function loadKeys() {
        keysWrap.textContent = "";
        try {
            const r = await api("/keys");
            if (!r.items.length) {
                keysWrap.append(t.p({ className: "txt-hint" }, "No access keys yet."));
                return;
            }
            keysWrap.append(
                t.div(
                    { className: "nb-table-wrap" },
                    t.table(
                        { className: "nb-table" },
                        t.thead(
                            {},
                            t.tr({}, t.th({}, "Name"), t.th({}, "Access key"), t.th({}, "Created"), t.th({}, "")),
                        ),
                        t.tbody(
                            {},
                            ...r.items.map((k) => {
                                const del = t.button({ type: "button", className: "btn transparent" }, "Revoke");
                                del.onclick = async () => {
                                    if (!window.confirm(`Revoke ${k.name}? Tools using it stop working immediately.`)) {
                                        return;
                                    }
                                    del.disabled = true;
                                    try {
                                        await api("/keys/" + encodeURIComponent(k.id), { method: "DELETE" });
                                        loadKeys();
                                    } catch (err) {
                                        del.textContent = err?.response?.message || "Error";
                                    }
                                };
                                return t.tr(
                                    {},
                                    t.td({}, k.name),
                                    t.td({}, k.access),
                                    t.td({}, new Date(k.createdMs).toLocaleString()),
                                    t.td({}, del),
                                );
                            }),
                        ),
                    ),
                ),
            );
        } catch (err) {
            keysWrap.append(t.p({ className: "txt-hint" }, err?.response?.message || "Could not load keys."));
        }
    }

    async function loadBuckets() {
        bucketsWrap.textContent = "";
        try {
            const r = await api("/buckets");
            if (!r.items.length) {
                bucketsWrap.append(t.p({ className: "txt-hint" }, "No buckets yet."));
                return;
            }
            bucketsWrap.append(
                t.div(
                    { className: "nb-table-wrap" },
                    t.table(
                        { className: "nb-table" },
                        t.thead({}, t.tr({}, t.th({}, "Bucket"), t.th({}, "Objects"), t.th({}, "Bytes"))),
                        t.tbody(
                            {},
                            ...r.items.map((b) =>
                                t.tr({}, t.td({}, b.name), t.td({}, String(b.objects)), t.td({}, String(b.bytes)))
                            ),
                        ),
                    ),
                ),
            );
        } catch (err) {
            bucketsWrap.append(t.p({ className: "txt-hint" }, err?.response?.message || "Could not load buckets."));
        }
    }

    loadKeys();
    loadBuckets();

    return t.div(
        {},
        t.section(
            { className: "studio-settings-card" },
            t.h3({}, "S3-compatible storage"),
            t.p(
                { className: "txt-hint" },
                "NovaBase answers the S3 protocol, so the AWS CLI, rclone and every S3 SDK can use it as object storage: set the endpoint to this server's /api/novabase/s3, use path-style addressing and any region. Objects live in the data directory under s3/ and are covered by backups. Create an access key per tool.",
            ),
            t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, "Key name"), name),
            create,
            created,
        ),
        t.section(
            { className: "studio-settings-card" },
            t.h3({}, "Access keys"),
            keysWrap,
            t.h3({}, "Buckets"),
            bucketsWrap,
        ),
    );
}
