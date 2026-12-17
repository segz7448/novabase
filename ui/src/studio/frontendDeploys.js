import { domainControls } from "@/studio/domainControls";
import "@/css/frontend-deploys.css";

const root = "/api/novabase/web";
const clean = { spa: false, notFoundPage: "", cache: [], redirects: [], images: [] };

export function frontendDeploys() {
    const api = (endpoint, options = {}) => app.pb.send(root + endpoint, { ...options, requestKey: null });
    const notFoundPage = t.input({
        className: "studio-input",
        ariaLabel: "Branded 404 page",
        placeholder: "/404.html",
    });
    const status = t.div({ ariaLive: "polite", className: "txt-hint" });
    const siteList = t.select({ className: "studio-input", ariaLabel: "Frontend site" });
    const name = t.input({ className: "studio-input", ariaLabel: "Site name", placeholder: "storefront" });
    const zip = t.input({
        type: "file",
        accept: ".zip,application/zip",
        ariaLabel: "ZIP archive",
        className: "studio-input",
    });
    const label = t.input({
        className: "studio-input",
        ariaLabel: "Release label",
        placeholder: "Optional release label",
    });
    const spa = t.input({ type: "checkbox", ariaLabel: "SPA navigation fallback" });
    const path = t.input({ className: "studio-input", ariaLabel: "Path to preview", placeholder: "/catalog" });
    const rows = t.div({ className: "frontend-releases" });
    const host = t.p({ className: "txt-hint" });
    const domains = domainControls(api, (value) => {
        status.textContent = value;
    });
    const siteLink = t.div({ className: "frontend-open" });
    let sites = [];
    let busy = false;
    let selected = "";
    const button = (title, run) => {
        const el = t.button({
            type: "button",
            className: "btn transparent"
                + (["Stage ZIP", "Create site", "Save web rules", "Activate this release"].includes(title)
                    ? " frontend-primary"
                    : ""),
        }, title);
        el.onclick = async () => {
            if (busy) return;
            el.disabled = true;
            busy = true;
            status.textContent = "Working…";
            try {
                await run();
                if (status.textContent == "Working…") status.textContent = "Done.";
            } catch (err) {
                status.textContent = err?.response?.message || err?.message || "Request failed.";
            } finally {
                busy = false;
                el.disabled = false;
            }
        };
        return el;
    };
    const area = (name, hint) => {
        const input = t.textarea({
            className: "studio-input",
            ariaLabel: name,
            rows: 6,
            spellcheck: false,
            style: "font-family:monospace;",
        });
        return {
            input,
            node: t.div({ className: "form-group" }, t.label({}, name), t.p({ className: "txt-hint" }, hint), input),
        };
    };
    const cache = area(
        "Cache rules",
        "Example: [{\"path\":\"/catalog\",\"subtree\":true,\"ttl\":600}]. Set TTL to 0 to bypass.",
    );
    const redirects = area(
        "Redirect rules",
        "Example: [{\"from\":\"/old-docs\",\"to\":\"/docs\",\"code\":308,\"keepQuery\":true}]. Targets stay inside this app.",
    );
    const images = area(
        "Image presets",
        "Example: [{\"name\":\"phone\",\"width\":420,\"height\":420,\"fit\":\"contain\",\"format\":\"auto\",\"quality\":76}]. Link to photo.jpg?variant=phone.",
    );
    const requireSite = () => {
        if (!selected) throw new Error("Select a site first.");
        return "/" + selected;
    };
    const load = async (keep = selected) => {
        const data = await api("");
        sites = data.sites || [];
        host.textContent = data.host
            ? `Public content host: ${data.host}. Studio and NovaBase APIs are not available on that host.`
            : "Public serving is off. Set NOVABASE_FRONTEND_HOST to a separate DNS name before publishing.";
        siteList.replaceChildren(
            t.option({ value: "" }, "Select a site"),
            ...sites.map((s) => t.option({ value: s.name }, s.name)),
        );
        siteList.value = sites.some((s) => s.name == keep) ? keep : "";
        await show(siteList.value);
    };
    const show = async (site) => {
        selected = site;
        const domainLoad = domains.load(site);
        domainLoad.catch((err) => {
            if (selected == site) status.textContent = err?.response?.message || err?.message;
        });
        const v = sites.find((v) => v.name == site);
        const s = v?.settings || clean;
        spa.checked = !!s.spa;
        notFoundPage.value = s.notFoundPage || "";
        cache.input.value = JSON.stringify(s.cache || [], null, 2);
        redirects.input.value = JSON.stringify(s.redirects || [], null, 2);
        images.input.value = JSON.stringify(s.images || [], null, 2);
        rows.replaceChildren();
        siteLink.replaceChildren();
        if (!v) return;
        if (v.siteUrl && v.active) {
            siteLink.append(
                t.a({ href: v.siteUrl, target: "_blank", rel: "noopener noreferrer" }, "Open published site"),
            );
        }
        const payload = await api("/" + site + "/releases");
        if (selected != site) return;
        if (!payload.releases?.length) rows.append(t.p({ className: "txt-hint" }, "No staged releases."));
        for (const r of payload.releases || []) {
            const active = payload.site?.active == r.id;
            rows.append(
                t.div(
                    { className: "frontend-card" },
                    t.p(
                        {},
                        t.strong({}, r.label || r.id.slice(0, 12)),
                        ` · ${r.fileCount} files · ${Math.ceil(r.size / 1024)} KiB${active ? " · Active" : ""}`,
                    ),
                    ...(active
                        ? [button("Unpublish", async () => {
                            if (!window.confirm("Take this site offline? Stored releases will be kept.")) {
                                status.textContent = "Canceled.";
                                return;
                            }
                            await api("/" + site + "/activate", { method: "POST", body: { release: "" } });
                            await load(site);
                        })]
                        : [
                            button("Activate this release", async () => {
                                if (!window.confirm("Switch the public site to this release?")) {
                                    status.textContent = "Canceled.";
                                    return;
                                }
                                await api("/" + site + "/activate", { method: "POST", body: { release: r.id } });
                                await load(site);
                            }),
                            button("Delete release", async () => {
                                if (!window.confirm("Permanently delete this inactive release?")) {
                                    status.textContent = "Canceled.";
                                    return;
                                }
                                await api("/" + site + "/releases/" + r.id, { method: "DELETE" });
                                await show(site);
                            }),
                        ]),
                ),
            );
        }
    };
    siteList.onchange = () =>
        show(siteList.value).catch((err) => {
            status.textContent = err?.response?.message || err.message;
        });
    const render = t.div(
        { className: "studio-frontend" },
        t.h2({}, "Publish a frontend"),
        t.p(
            {},
            "Stage a frontend ZIP and switch the live site to a verified release. Activate an older release to roll back.",
        ),
        host,
        status,
        t.div(
            { className: "frontend-card" },
            t.h3({}, "Sites"),
            siteList,
            name,
            button("Create site", async () => {
                const value = name.value.trim();
                if (!value) throw new Error("Enter a site name.");
                if (sites.some((r) => r.name == value)) throw new Error("That site already exists. Select it instead.");
                await api("", { method: "POST", body: { name: value, settings: clean } });
                name.value = "";
                await load(value);
            }),
            siteLink,
            button("Delete site", async () => {
                const target = requireSite();
                if (!window.confirm("Permanently delete this unpublished site and every stored release?")) {
                    status.textContent = "Canceled.";
                    return;
                }
                await api(target, { method: "DELETE" });
                await load("");
            }),
        ),
        t.div(
            { className: "frontend-card" },
            t.h3({}, "Releases"),
            t.p({ className: "txt-hint" }, "Put index.html at the ZIP root. Staging does not publish it."),
            label,
            zip,
            button("Stage ZIP", async () => {
                const target = requireSite();
                const file = zip.files?.[0];
                if (!file || file.size > 16 * 1024 * 1024) throw new Error("Choose a ZIP no bigger than 16 MiB.");
                const token = app.pb.authStore.token;
                const response = await fetch(app.pb.buildURL(root + target + "/releases"), {
                    method: "POST",
                    headers: {
                        Authorization: token,
                        "Content-Type": "application/zip",
                        "X-Nova-Release-Label": label.value,
                    },
                    body: file,
                });
                const result = await response.json();
                if (!response.ok) throw new Error(result.message || "Upload failed.");
                zip.value = "";
                label.value = "";
                await show(selected);
                status.textContent = "ZIP staged. It is not live until you select Activate.";
            }),
            rows,
        ),
        domains.node,
        t.div(
            { className: "frontend-card" },
            t.h3({}, "Cache, redirects and images"),
            t.label({}, spa, " Serve index.html for browser navigation to missing app routes"),
            t.label({}, "Branded 404 page", notFoundPage),
            t.p(
                { className: "txt-hint" },
                "Optional. Put this HTML file in the release. Missing URLs still return HTTP 404. Leave blank to use the default.",
            ),
            cache.node,
            redirects.node,
            images.node,
            button("Save web rules", async () => {
                requireSite();
                const settings = {
                    spa: spa.checked,
                    notFoundPage: notFoundPage.value.trim(),
                    cache: JSON.parse(cache.input.value),
                    redirects: JSON.parse(redirects.input.value),
                    images: JSON.parse(images.input.value),
                };
                await api("", { method: "POST", body: { name: selected, settings } });
                await load(selected);
            }),
            button("Purge site cache", async () => {
                const r = await api(requireSite() + "/purge", { method: "POST" });
                status.textContent = `Purged ${r.purged} cached responses.`;
            }),
            path,
            button("Preview path", async () => {
                const r = await api(requireSite() + "/preview", { method: "POST", body: { path: path.value } });
                status.textContent = r.redirectCode
                    ? `Redirect ${r.redirectCode} to ${r.redirectTo}.`
                    : r.cacheTTL
                    ? `Cache TTL: ${r.cacheTTL} seconds.`
                    : "No redirect. Cache bypassed.";
            }),
        ),
    );
    load().catch((err) => {
        status.textContent = err?.response?.message || err.message;
    });
    return render;
}
