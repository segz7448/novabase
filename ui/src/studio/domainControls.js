// The control plane stays on the NovaBase admin origin. Only a verified host
// is bound to a published static site; this screen never writes registrar DNS.
export function domainControls(api, report) {
    const hostname = t.input({
        className: "studio-input",
        ariaLabel: "Custom hostname",
        placeholder: "shop.example.com",
    });
    const target = t.input({
        className: "studio-input",
        ariaLabel: "Redirect to hostname",
        placeholder: "Optional verified apex or www",
    });
    const modes = t.select({ className: "studio-input", ariaLabel: "HTTPS mode" });
    const info = t.p({ className: "txt-hint" });
    const list = t.div({ className: "frontend-releases" });
    const form = t.div({});
    let selected = "";
    let generation = 0;
    const action = (label, run, primary = false) => {
        const b = t.button(
            { type: "button", className: `btn transparent${primary ? " frontend-primary" : ""}` },
            label,
        );
        b.onclick = async () => {
            b.disabled = true;
            try {
                await run();
            } catch (err) {
                report(err?.response?.message || err?.message || "Could not complete the domain action.");
            } finally {
                b.disabled = false;
            }
        };
        return b;
    };
    const record = (type, name, value) =>
        t.li({}, t.strong({}, `${type} `), t.code({}, name), " → ", t.code({}, value));
    const root = site => `/${site}/domains`;
    function entry(d, site) {
        const dns = d.dns || {};
        const records = [record("TXT", dns.txtName, dns.txtValue)];
        if (dns.cnameTarget) records.push(record("CNAME (for a subdomain)", dns.cnameName, dns.cnameTarget));
        for (const ip of dns.addresses || []) {
            records.push(record(ip.includes(":") ? "AAAA (IPv6)" : "A (IPv4)", d.host, ip));
        }
        const path = root(site) + "/" + encodeURIComponent(d.host);
        return t.div(
            { className: "frontend-card" },
            t.h4(
                {},
                d.host,
                " · ",
                { pending: "Pending DNS", needs_verification: "Needs verification", verified: "DNS verified" }[d.status]
                    || d.status,
            ),
            d.aliasTo ? t.p({}, `Redirects to https://${d.aliasTo} after both are verified.`) : null,
            t.ol(
                {},
                t.li({}, "Add the ownership TXT record."),
                t.li(
                    {},
                    "Point the hostname at your NovaBase server. Use the CNAME for a subdomain, or the listed A/AAAA records, never both on the same hostname.",
                ),
                t.li({}, "Click Check DNS after your DNS provider publishes the change."),
            ),
            t.ul({ className: "frontend-domain-records" }, ...records),
            t.p(
                { className: "txt-hint" },
                d.note || "Keep the TXT and routing records in place for recurring verification.",
            ),
            t.p({}, d.https),
            d.verifiedUntil
                ? t.p(
                    { className: "txt-hint" },
                    `Proof valid through ${new Date(d.verifiedUntil * 1000).toLocaleString()}.`,
                )
                : null,
            d.status == "verified"
                ? t.a(
                    { href: `https://${d.host}/`, target: "_blank", rel: "noopener noreferrer" },
                    "Try site over HTTPS",
                )
                : null,
            action("Check DNS", async () => {
                const next = await api(path + "/check", { method: "POST", body: {} });
                if (selected == site) {
                    report(next.note || `DNS proof verified for ${d.host}.`);
                    await load(site);
                }
            }, true),
            action("Detach domain", async () => {
                if (
                    !window.confirm(
                        `Detach ${d.host}? NovaBase will stop hosting that name. Attaching it again requires new DNS proof.`,
                    )
                ) return;
                await api(path, { method: "DELETE" });
                if (selected == site) {
                    report(`${d.host} was detached. DNS was not changed.`);
                    await load(site);
                }
            }),
        );
    }
    const load = async (site) => {
        selected = site;
        const turn = ++generation;
        list.replaceChildren();
        form.hidden = true;
        if (!site) {
            info.textContent = "Select a site to attach a custom domain.";
            return;
        }
        const r = await api(root(site));
        if (turn !== generation) return;
        info.textContent = r.enabled
            ? "Use a domain you control. NovaBase gives you the exact DNS records; it does not change them for you."
            : "Custom domains are disabled. Configure NOVABASE_DOMAIN_TARGET or NOVABASE_DOMAIN_IPS on your server.";
        modes.replaceChildren(
            t.option({ value: "proxy" }, "TLS at my reverse proxy"),
            ...(r.acme ? [t.option({ value: "acme" }, "Automatic HTTPS (configured ACME CA)")] : []),
            ...(r.imported ? [t.option({ value: "imported" }, "Import my own certificate")] : []),
        );
        form.hidden = !r.enabled;
        for (const d of r.domains || []) list.append(entry(d, site));
    };
    form.append(
        hostname,
        modes,
        target,
        action("Get DNS records", async () => {
            const site = selected;
            if (!site || !hostname.value.trim()) throw new Error("Choose a site and enter its custom hostname.");
            const d = await api(root(site), {
                method: "POST",
                body: { host: hostname.value.trim(), tlsMode: modes.value, aliasTo: target.value.trim() },
            });
            if (selected == site) {
                hostname.value = "";
                target.value = "";
                report(`DNS records ready for ${d.host}.`);
                await load(site);
            }
        }, true),
    );
    const node = t.div(
        { className: "frontend-card" },
        t.h3({}, "Custom domains"),
        info,
        t.p(
            { className: "txt-hint" },
            "The apex and www are separate names. Verify the primary name first. When attaching the second name, you can choose to redirect it to the primary. DNS verification does not mean a certificate has been issued.",
        ),
        form,
        list,
    );
    return { node, load };
}
