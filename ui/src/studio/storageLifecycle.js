export function storageLifecycle() {
    const api = (path, opts = {}) =>
        app.pb.send("/api/novabase/s3-admin/lifecycle" + path, { requestKey: null, ...opts });
    const bucket = t.input({ className: "studio-input", type: "text", required: true, placeholder: "assets" });
    const prefix = t.input({ className: "studio-input", type: "text", placeholder: "tmp/ (optional)" });
    const expiry = t.input({ className: "studio-input", type: "number", min: 0, max: 3650, value: 0, required: true });
    const idle = t.input({ className: "studio-input", type: "number", min: 0, max: 3650, value: 0, required: true });
    const enabled = t.input({ type: "checkbox" });
    const save = t.button({ type: "submit", className: "btn btn-primary" }, "Save rule");
    const preview = t.button({ type: "button", className: "btn transparent" }, "Preview this rule");
    const output = t.p({ className: "txt-hint", role: "status" });
    const list = t.div({});
    const previewAll = t.button({ type: "button", className: "btn transparent" }, "Preview enabled rules");
    const run = t.button({ type: "button", className: "btn btn-danger" }, "Run cleanup now");
    const controls = [save, preview, previewAll, run];
    const field = (label, input) =>
        t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, label), input);
    const read = () => ({
        bucket: bucket.value.trim(),
        prefix: prefix.value,
        expireDays: Number(expiry.value),
        inactiveDays: Number(idle.value),
        enabled: enabled.checked,
    });
    const form = t.form(
        {},
        field("S3 bucket", bucket),
        field("Key prefix (blank matches the whole bucket)", prefix),
        field("Expire objects after this many days (0 = off)", expiry),
        field("Abort multipart uploads after this many inactive days (0 = off)", idle),
        t.label({}, enabled, " Enable automatic deletion"),
        t.div({ style: "display:flex;gap:.5rem;flex-wrap:wrap;margin-top:.8rem;" }, preview, save),
    );

    async function action(fn) {
        for (const button of controls) button.disabled = true;
        try {
            await fn();
        } catch (e) {
            output.textContent = e?.response?.message || "Could not update lifecycle rules.";
        } finally {
            for (const button of controls) button.disabled = false;
        }
    }

    async function refresh() {
        const data = await api("/rules");
        list.textContent = "";
        if (!data.items.length) {
            list.append(t.p({ className: "txt-hint" }, "No rules yet. Nothing is deleted automatically."));
            return;
        }
        list.append(
            t.div(
                { className: "nb-table-wrap" },
                t.table(
                    { className: "nb-table" },
                    t.thead(
                        {},
                        t.tr(
                            {},
                            ...["Bucket", "Prefix", "Object age", "Upload inactivity", "Status", "Actions"].map((v) =>
                                t.th({}, v)
                            ),
                        ),
                    ),
                    t.tbody(
                        {},
                        ...data.items.map((rule) => {
                            const edit = t.button({ type: "button", className: "btn transparent" }, "Edit");
                            edit.onclick = () => {
                                bucket.value = rule.bucket;
                                prefix.value = rule.prefix;
                                expiry.value = rule.expireDays;
                                idle.value = rule.inactiveDays;
                                enabled.checked = rule.enabled;
                                bucket.focus();
                                output.textContent = "Saving updates the rule for this exact bucket and prefix.";
                            };
                            const remove = t.button({ type: "button", className: "btn transparent" }, "Remove");
                            remove.onclick = () =>
                                action(async () => {
                                    if (
                                        !window.confirm(`Remove the lifecycle rule for ${rule.bucket}/${rule.prefix}?`)
                                    ) return;
                                    await api("/rules/" + rule.id, { method: "DELETE" });
                                    await refresh();
                                    output.textContent =
                                        "Rule removed. Previously deleted files cannot be restored here.";
                                });
                            const days = (n) => n ? `${n} d` : "Off";
                            return t.tr(
                                {},
                                t.td({}, rule.bucket),
                                t.td({}, rule.prefix || "All keys"),
                                t.td({}, days(rule.expireDays)),
                                t.td({}, days(rule.inactiveDays)),
                                t.td({}, rule.enabled ? "Enabled" : "Paused"),
                                t.td({}, edit, remove),
                            );
                        }),
                    ),
                ),
            ),
        );
    }

    function show(r, dry) {
        output.textContent =
            `${dry ? "Eligible in preview" : "Deleted"}: ${r.objects} object(s), ${r.uploads} upload(s).`
            + (r.more ? " More items match than fit in a single batch." : "")
            + (r.failed ? ` ${r.failed} cleanup step(s) failed or were skipped.` : "");
    }
    form.onsubmit = (e) => {
        e.preventDefault();
        action(async () => {
            const rule = read();
            if (
                rule.enabled
                && !window.confirm(
                    `Enable recurring permanent deletion for ${rule.bucket}/${rule.prefix || "(all keys)"}?`,
                )
            ) return;
            await api("/rules", { method: "PUT", body: rule });
            await refresh();
            output.textContent = rule.enabled
                ? "Rule enabled. Matching objects or abandoned parts can be removed at the next sweep."
                : "Rule saved and paused.";
        });
    };
    preview.onclick = () => {
        if (!form.reportValidity()) return;
        action(async () => show(await api("/preview", { method: "POST", body: read() }), true));
    };
    previewAll.onclick = () => action(async () => show(await api("/preview"), true));
    run.onclick = () =>
        action(async () => {
            if (
                !window.confirm(
                    "Run all enabled rules now? Matching objects and abandoned parts will be permanently deleted.",
                )
            ) return;
            show(await api("/sweep", { method: "POST", body: { confirm: true } }), false);
        });
    action(refresh);

    return t.div(
        {},
        t.section(
            { className: "studio-settings-card" },
            t.h3({}, "Storage lifecycle"),
            t.p(
                { className: "txt-hint" },
                "Manage the built-in S3 endpoint only. Prefixes are case-sensitive and literal. Enabled rules run every 10 minutes. Object age starts at the last write. Upload age starts at the most recent part or initiation.",
            ),
            form,
            output,
        ),
        t.section(
            { className: "studio-settings-card" },
            t.h3({}, "Lifecycle rules"),
            list,
            t.div({ style: "display:flex;gap:.5rem;flex-wrap:wrap;margin-top:.8rem;" }, previewAll, run),
        ),
    );
}
