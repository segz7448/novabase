import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { createECDH, generateKeyPairSync, randomBytes } from "node:crypto";
import { once } from "node:events";
import { access, mkdir, mkdtemp, readFile, rm } from "node:fs/promises";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { chromium } from "playwright-core";
import { GROUPS, SECTIONS } from "../src/studio/studioSections.js";
const [binaryArg, out] = process.argv.slice(2);
if (!binaryArg) throw new Error("Usage: node tests/dashboard-smoke.mjs /path/to/novabase [screenshot-dir]");
const binary = resolve(binaryArg);
if (out) await mkdir(out, { recursive: true });
const probe = createServer();
await new Promise(r => probe.listen(0, "127.0.0.1", r));
const port = probe.address().port;
await new Promise(r => probe.close(r));
const url = `http://127.0.0.1:${port}`;
const db = await mkdtemp(tmpdir() + "/studio-design-test-");
const email = "workspace-owner@example.test";
const pass = randomBytes(24).toString("hex");
const collection = "projects_" + randomBytes(3).toString("hex");
let server, browser;
const errors = [];
const screen = async (p, name) => out && p.screenshot({ path: join(out, `nova-${name}.png`), animations: "disabled" });
const width = async (p, name) =>
    assert(
        await p.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1),
        `${name} overflows the viewport`,
    );
async function verifyVerticalScroll(container, name) {
    const result = await container.evaluate((root) => {
        const section = root.firstElementChild;
        const required = Math.max(
            root.scrollHeight,
            section?.scrollHeight || 0,
            section?.getBoundingClientRect().height || 0,
        ) > root.clientHeight + 2;
        const candidates = [root, section].filter((el) => {
            if (!el) return false;
            const overflow = getComputedStyle(el).overflowY;
            return ["auto", "scroll"].includes(overflow) && el.scrollHeight > el.clientHeight + 2;
        });
        const moved = candidates.some((el) => {
            el.scrollTop = el.scrollHeight;
            const reached = el.scrollTop > 0;
            el.scrollTop = 0;
            return reached;
        });
        return { required, moved };
    });
    if (result.required) assert(result.moved, `${name} content extends beyond its viewport without vertical scroll`);
}
const go = async (p, hash) => {
    if (!p.url().startsWith(url + "/_/")) return p.goto(url + "/_/" + hash);
    await p.evaluate(hash => location.hash = hash, hash);
    await p.waitForTimeout(110);
};
const observe = (page) => page.on("pageerror", (e) => errors.push([new URL(page.url()).hash, e.message]));
async function theme(page, name) {
    const button = page.getByRole("button", { name: "Color scheme" });
    await button.click();
    await page.locator("#color-scheme-dropdown").getByRole("button", { name, exact: true }).click();
}

async function verifyStudioContrast(page, scheme) {
    await page.locator(`html[data-color-scheme="${scheme}"] .studio-page`).waitFor();
    const checks = await page.locator(".studio-page").evaluate((el) => {
        const color = (name) => {
            const probe = document.createElement("span");
            probe.style.color = `var(${name})`;
            el.append(probe);
            const vals = window.getComputedStyle(probe).color.match(/[\d.]+/g).map(Number);
            probe.remove();
            return vals;
        };
        const luminance = ([r, g, b]) =>
            [r, g, b].map(v => v / 255).map(v => v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4).reduce(
                (total, v, i) => total + v * [0.2126, 0.7152, 0.0722][i],
                0,
            );
        return [
            ["--studioText", "--studioBgAlt"],
            ["--studioTextMuted", "--studioSurface"],
            ["--studioOnAccent", "--studioAccent"],
            ["--studioOnAccent", "--studioAccentHover"],
            ["--workspace-on-selected", "--studioAccentDim"],
            ["--studioDanger", "--studioBgAlt"],
            ["--studioWarning", "--studioBgAlt"],
            ["--studioSuccess", "--studioBgAlt"],
        ].map(([fg, bg]) => {
            const a = luminance(color(fg)), b = luminance(color(bg));
            return [fg, bg, (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05)];
        });
    });
    for (const [fg, bg, ratio] of checks) {
        assert(ratio >= 4.5, `${scheme}: ${fg} on ${bg} has contrast ${ratio.toFixed(2)}`);
    }
}

try {
    execFileSync(binary, [`--dir=${db}`, "superuser", "upsert", email, pass], { cwd: db });
    await access(join(db, "data.db"));
    server = spawn(binary, [`--dir=${db}`, "serve", "--http", `127.0.0.1:${port}`], {
        stdio: "ignore",
        cwd: db,
        env: { ...process.env, NB_PUSH_PAUSED: "1", NB_PUSH_STORAGE_KEY: randomBytes(16).toString("hex") },
    });
    for (let i = 0; i < 100; i++) {
        try {
            if ((await fetch(url + "/api/health")).ok) break;
        } catch {}
        if (i === 99) throw new Error("local server did not start");
        await new Promise(r => setTimeout(r, 100));
    }
    const auth = await fetch(url + "/api/collections/_superusers/auth-with-password", {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({ identity: email, password: pass }),
    }).then(r => r.json());
    assert(auth.token, "superuser fixture auth failed");
    const seedResponse = await fetch(url + "/api/collections", {
        method: "POST",
        headers: { "content-type": "application/json", authorization: auth.token },
        body: JSON.stringify({
            name: collection,
            type: "base",
            fields: [{ name: "name", type: "text", required: true }, {
                name: "status",
                type: "select",
                values: ["Active", "Planned"],
            }, { name: "score", type: "number" }],
        }),
    });
    assert(seedResponse.ok, await seedResponse.text());
    for (
        const item of [{ name: "Orion", status: "Active", score: 96 }, { name: "Vega", status: "Planned", score: 84 }, {
            name: "Andromeda",
            status: "Active",
            score: 91,
        }]
    ) {
        const r = await fetch(url + `/api/collections/${collection}/records`, {
            method: "POST",
            headers: { "content-type": "application/json", authorization: auth.token },
            body: JSON.stringify(item),
        });
        assert(r.ok, await r.text());
    }
    browser = await chromium.launch({
        executablePath: process.env.CHROME_BIN || "/usr/bin/google-chrome",
        args: ["--no-sandbox"],
    });
    const desktop = await browser.newPage({ viewport: { width: 1440, height: 970 }, colorScheme: "light" });
    desktop.setDefaultTimeout(5000);
    observe(desktop);
    await go(desktop, "#/studio/sql");
    await desktop.waitForURL("**/#/login");
    await desktop.locator("#login_identity").fill(email);
    await desktop.locator("#login_pass").fill(pass);
    await desktop.locator("#login_pass").fill("");
    await screen(desktop, "login");
    await desktop.locator("#login_pass").fill(pass);
    await desktop.locator("form.auth-with-password-form button.next").click();
    await desktop.locator(".dashboard-header").waitFor();
    await desktop.waitForURL("**/#/novabase");
    await desktop.getByRole("heading", { name: "Operations overview" }).waitFor();
    await desktop.getByText("Requests per hour", { exact: true }).waitFor();
    assert.equal(await desktop.locator(".app-main-nav a.active").count(), 1);
    assert.equal(await desktop.locator(".app-main-nav a[href=\"#/novabase\"]").getAttribute("href"), "#/novabase");
    assert.deepEqual(
        await desktop.locator(".app-main-nav .header-link").evaluateAll((links) =>
            links.map((link) => link.getAttribute("href"))
        ),
        ["#/novabase", "#/collections", "#/studio/table", "#/logs", "#/settings"],
    );
    await screen(desktop, "post-login");
    await desktop.locator(".app-main-nav a[href=\"#/collections\"]").click();
    await desktop.waitForURL("**/#/collections*");
    await desktop.locator(".page-content").first().waitFor();
    await desktop.locator(".app-main-nav a[href=\"#/novabase\"]").click();
    await desktop.getByRole("heading", { name: "Operations overview" }).waitFor();
    await desktop.getByText("Requests per hour", { exact: true }).waitFor();
    await screen(desktop, "overview");
    await desktop.getByRole("button", { name: "API keys", exact: true }).click();
    await desktop.locator(".nb-form").waitFor();
    for (const view of ["Agent hooks", "Audit log", "Queues", "Overview"]) {
        await desktop.getByRole("button", { name: view, exact: true }).click();
        assert.equal(
            await desktop.getByRole("button", { name: view, exact: true }).getAttribute("aria-pressed"),
            "true",
            view,
        );
    }
    await desktop.keyboard.press("Control+k");
    const finder = desktop.getByRole("dialog", { name: "Workspace navigation" });
    await finder.waitFor();
    const search = finder.getByRole("searchbox");
    await search.fill("whatthereisnot");
    await finder.getByRole("status").getByText("No matching pages.", { exact: false }).waitFor();
    await search.fill("policy tests");
    await finder.getByRole("link", { name: /Policy tests/ }).waitFor();
    await screen(desktop, "finder");
    await search.press("ArrowDown");
    assert.equal(
        await finder.getByRole("link", { name: /Policy tests/ }).evaluate(el => el === document.activeElement),
        true,
    );
    await desktop.keyboard.press("Enter");
    await desktop.waitForURL("**/#/studio/policy-tests");
    await finder.waitFor({ state: "hidden" });
    await desktop.getByRole("button", { name: "Find a page" }).click();
    await desktop.keyboard.press("Escape");
    await finder.waitFor({ state: "hidden" });
    assert.equal(
        await desktop.getByRole("button", { name: "Find a page" }).evaluate(el => el === document.activeElement),
        true,
    );
    const replicationPath = "**/api/novabase/instance-sync/v1/admin/health";
    const healthFixture = {
        sampledAt: new Date().toISOString(),
        slot: 0,
        role: "hub",
        observedLeaderSlot: 0,
        local: { appliedPosition: 80, durablePosition: 80, queuedWriteWindows: 0 },
        relay: { head: 81, discardedThrough: 47 },
        replicas: [
            { slot: 0, voter: true, confirmedPosition: 80, framesBehind: 1, holdsHistory: false },
            { slot: 1, voter: true, confirmedPosition: 81, framesBehind: 0, holdsHistory: false },
            { slot: 2, voter: true, confirmedPosition: 81, framesBehind: 0, holdsHistory: false },
            { slot: 3, voter: false, confirmedPosition: 47, framesBehind: 34, holdsHistory: true },
        ],
    };
    await go(desktop, "#/studio/replication-health");
    await desktop.getByText("Elected instance replication is not enabled here.").waitFor();
    await desktop.route(replicationPath, route => route.fulfill({ json: healthFixture }));
    await desktop.getByRole("button", { name: "Refresh positions" }).click();
    await desktop.getByText(/34 frames behind/).waitFor();
    await desktop.getByText("Keeps the oldest unconfirmed frames.").waitFor();
    await width(desktop, "replication health");
    await screen(desktop, "replication-health");
    await desktop.unroute(replicationPath);
    await desktop.route(replicationPath, route =>
        route.fulfill({
            json: { ...healthFixture, slot: 3, role: "writer", observedLeaderSlot: null, relay: null },
        }));
    await desktop.getByRole("button", { name: "Refresh positions" }).click();
    await desktop.getByText(/Open Studio on a voter/).waitFor();
    await desktop.unroute(replicationPath);
    await desktop.route(replicationPath, route => route.fulfill({ status: 503, json: {} }));
    await desktop.getByRole("button", { name: "Refresh positions" }).click();
    await desktop.getByText("Could not load replication positions. Try refreshing.").waitFor();
    assert.equal(await desktop.getByText("Group positions", { exact: true }).count(), 0);
    await desktop.unroute(replicationPath);
    assert.equal(new Set(GROUPS.flatMap(x => x.ids)).size, SECTIONS.length);
    for (const palette of ["Light", "Dark"]) {
        const scheme = palette.toLowerCase();
        await theme(desktop, palette);
        for (const s of SECTIONS) {
            try {
                await go(desktop, "#/studio/" + s.id);
                await desktop.getByRole("heading", { name: s.label, level: 1, exact: true }).waitFor();
                await desktop.locator(".studio-workbench > *").first().waitFor({ state: "attached" });
                assert.equal(
                    await desktop.locator(".studio-nav-link[aria-current=\"page\"]").getAttribute("href"),
                    "#/studio/" + s.id,
                );
                assert.equal(await desktop.locator(".studio-nav-link[aria-current=\"page\"]").isVisible(), true);
                await verifyVerticalScroll(desktop.locator(".studio-workbench"), `${s.id} Studio`);
                await width(desktop, s.id);
                await verifyStudioContrast(desktop, scheme);
                if (s.id === "web-push") {
                    await desktop.getByRole("button", { name: "Create project", exact: true }).waitFor();
                    await desktop.getByRole("heading", { name: "Your projects", exact: true }).waitFor();
                }
                if (
                    [
                        "auth-settings",
                        "backups",
                        "schema",
                        "observability",
                        "web-push",
                        "platform",
                        "real-speed",
                        "analytics",
                        "frontend-deploys",
                        "call-rooms",
                    ].includes(s.id)
                ) {
                    await screen(desktop, `studio-${s.id}-${scheme}-top`);
                    const scrollTarget = await desktop.locator(".studio-workbench").evaluate((workbench) => {
                        const section = workbench.firstElementChild;
                        if (workbench.scrollHeight > workbench.clientHeight + 2) return ".studio-workbench";
                        const overflow = section && getComputedStyle(section).overflowY;
                        return section && ["auto", "scroll"].includes(overflow)
                                && section.scrollHeight > section.clientHeight + 2
                            ? ".studio-workbench > *"
                            : "";
                    });
                    if (scrollTarget) {
                        await desktop.locator(scrollTarget).evaluate((el) => el.scrollTop = el.scrollHeight);
                        await screen(desktop, `studio-${s.id}-${scheme}-bottom`);
                        await desktop.locator(scrollTarget).evaluate((el) => el.scrollTop = 0);
                    }
                }
            } catch (e) {
                errors.push([s.id, scheme, e.message]);
            }
        }
        console.log(`${SECTIONS.length} Studio routes and eight token-pair contrast checks tested in ${palette} mode`);
        for (
            const path of [
                `collections?collection=${collection}`,
                "logs",
                "settings",
                "settings/mail",
                "settings/storage",
                "settings/backups",
                "settings/crons",
                "settings/export-collections",
                "settings/import-collections",
                "settings/sql",
            ]
        ) {
            await go(desktop, "#/" + path);
            await desktop.locator(".page-content").first().waitFor();
            await width(desktop, path);
            if (path.startsWith("collections") || path === "settings") {
                await screen(desktop, `${path.split("?")[0]}-${scheme}`);
            }
        }
        console.log(`10 classic admin routes tested in ${palette} mode`);
    }
    const updateSettings = await fetch(url + "/api/settings", {
        method: "PATCH",
        headers: { "content-type": "application/json", authorization: auth.token },
        body: JSON.stringify({ meta: { appURL: url } }),
    });
    assert.equal(updateSettings.status, 200);
    await go(desktop, "#/studio/web-push");
    await theme(desktop, "Light");
    await desktop.getByRole("button", { name: "Create project", exact: true }).click();
    await desktop.getByRole("textbox", { name: "Project name" }).fill("Order notifications");
    await desktop.getByRole("textbox", { name: "Project ID" }).fill("orders");
    await desktop.getByRole("button", { name: "Create NovaBase project" }).click();
    await desktop.getByRole("heading", { name: "Add an app", exact: true }).waitFor();
    assert.equal(await desktop.getByRole("button", { name: "Compose", exact: true }).count(), 0);
    await screen(desktop, "projects-overview");
    async function addApp(platform, identifier, filename) {
        await desktop.getByRole("button", { name: `Register ${platform} app`, exact: true }).click();
        await desktop.getByRole("textbox", { name: "App nickname", exact: true }).fill(`Orders ${platform}`);
        if (platform !== "Web") {
            await desktop.getByRole("textbox", {
                name: platform === "Android" ? "Android package name" : "Apple bundle ID",
                exact: true,
            }).fill(identifier);
        }
        if (platform === "iOS") {
            await desktop.getByRole("textbox", { name: "App Store ID", exact: true }).fill("1234567890");
        }
        await desktop.getByRole("button", { name: "Register app", exact: true }).click();
        let raw;
        if (platform !== "Web") {
            const trigger = desktop.getByRole("button", { name: `Download ${filename}`, exact: true });
            await trigger.waitFor();
            const pending = desktop.waitForEvent("download");
            await trigger.click();
            const download = await pending;
            assert.equal(download.suggestedFilename(), filename);
            raw = await readFile(await download.path(), "utf8");
        } else {
            await desktop.getByRole("button", { name: "Copy Web config object", exact: true }).waitFor();
            assert.equal(await desktop.getByRole("button", { name: /Download/ }).count(), 0);
            await desktop.getByText(/npm install.*novabase-client.tgz/).waitFor();
        }
        await screen(desktop, "projects-" + platform.toLowerCase());
        await desktop.getByText("View public configuration", { exact: true }).click();
        const pre = desktop.getByText(
            platform === "Web"
                ? /const novaBaseConfig/
                : platform === "Android"
                ? /configuration_version/
                : /PLIST_VERSION/,
        );
        await pre.waitFor();
        if (platform === "Web") {
            raw = (await pre.textContent()).replace("const novaBaseConfig = ", "").replace(/;$/, "");
        }
        assert.equal(/private_key|access_token|nbmsg_|installationSecret/i.test(raw), false);
        await desktop.getByText("View public configuration", { exact: true }).scrollIntoViewIfNeeded();
        await screen(desktop, "projects-fields-" + platform.toLowerCase());
        await desktop.getByRole("button", { name: "Back to project overview", exact: true }).click();
        return raw;
    }
    const web = JSON.parse(await addApp("Web", "orders-web", "novabase-config.json"));
    assert.equal(web.projectId, "orders");
    assert.equal(web.serverUrl, url);
    assert.equal(web.authDomain, new URL(url).host);
    assert.match(web.publicClientKey, /^nbpub_[0-9a-f]{48}$/);
    assert.equal(web.messagingSenderId, web.projectNumber);
    const android = JSON.parse(await addApp("Android", "com.example.orders", "novabase-services.json"));
    assert.equal(android.project_info.project_id, "orders");
    assert.equal(android.client[0].client_info.android_client_info.package_name, "com.example.orders");
    assert.equal(android.project_info.project_number, web.projectNumber);
    assert.equal(android.client[0].api_key[0].current_key, web.publicClientKey);
    assert.deepEqual(android.client[0].oauth_client, []);
    assert.equal(android.configuration_version, "1");
    assert.notEqual(android.client[0].client_info.app_id, web.appId);
    const ios = await addApp("iOS", "com.example.orders", "NovaBaseService-Info.plist");
    const iosKeys = await desktop.evaluate(raw => {
        const nodes = new DOMParser().parseFromString(raw, "application/xml").querySelectorAll("dict key");
        return Object.fromEntries([...nodes].map(n => [n.textContent, n.nextElementSibling.textContent]));
    }, ios);
    assert.equal(iosKeys.PROJECT_ID, "orders");
    assert.equal(iosKeys.BUNDLE_ID, "com.example.orders");
    assert.equal(iosKeys.PUBLIC_CLIENT_KEY, web.publicClientKey);
    assert.equal(iosKeys.MESSAGING_SENDER_ID, web.projectNumber);
    assert.equal(iosKeys.PLIST_VERSION, "1");
    assert.equal(iosKeys.APP_STORE_ID, "1234567890");
    assert.equal(web.services.realtime.path, "/api/realtime");
    assert.equal(android.client[0].services.auth_service.collection, "users");
    assert.equal(iosKeys.REALTIME_PATH, "/api/realtime");
    await screen(desktop, "projects-apps");
    await desktop.getByRole("button", { name: "General settings", exact: true }).click();
    await desktop.getByRole("button", { name: "Re-download configuration", exact: true }).first().waitFor();
    await desktop.getByRole("button", { name: "View and copy Web config", exact: true }).waitFor();
    await screen(desktop, "projects-general-settings");
    await desktop.getByRole("button", { name: "Messaging settings", exact: true }).click();
    await desktop.getByRole("textbox", { name: "Project VAPID public key" }).waitFor();
    await desktop.getByText("Off", { exact: true }).first().waitFor();
    const apns = desktop.getByRole("heading", { name: "Apple APNs configuration", exact: true });
    await apns.waitFor();
    const devSlot = desktop.locator("section").filter({
        has: desktop.getByRole("heading", { name: "Development (sandbox)", exact: true }),
    }).last();
    const sample = generateKeyPairSync("ec", {
        namedCurve: "prime256v1",
        privateKeyEncoding: { type: "pkcs8", format: "pem" },
        publicKeyEncoding: { type: "spki", format: "pem" },
    }).privateKey;
    await devSlot.getByLabel("APNs Authentication Key file", { exact: true }).setInputFiles({
        name: "fixture.p8",
        mimeType: "application/octet-stream",
        buffer: Buffer.from(sample),
    });
    await devSlot.getByRole("textbox", { name: "Key ID", exact: true }).fill("KEY1234567");
    await devSlot.getByRole("textbox", { name: "Team ID", exact: true }).fill("TEAM123456");
    await devSlot.getByRole("button", { name: "Save APNs Authentication Key", exact: true }).click();
    await desktop.getByText("Installed · Key ID KEY1234567", { exact: true }).waitFor();
    await apns.scrollIntoViewIfNeeded();
    await screen(desktop, "projects-apns-slots");
    await desktop.getByRole("button", { name: "Service accounts", exact: true }).click();
    await desktop.getByText("No server sending credentials yet.", { exact: true }).waitFor();
    await desktop.getByRole("textbox", { name: "Credential name" }).fill("Fixture backend");
    await desktop.getByRole("button", { name: "Generate new private key", exact: true }).click();
    await desktop.getByRole("dialog", { name: "Generate a server-only private key" }).waitFor();
    await screen(desktop, "projects-service-account-warning");
    await desktop.getByRole("button", { name: "Cancel", exact: true }).click();
    await desktop.getByText("No server sending credentials yet.", { exact: true }).waitFor();

    const testEmail = "push-user@example.test";
    const userRes = await fetch(url + "/api/collections/users/records", {
        method: "POST",
        headers: { "content-type": "application/json", authorization: auth.token },
        body: JSON.stringify({ email: testEmail, password: pass, passwordConfirm: pass }),
    });
    assert.equal(userRes.status, 200);
    const user = await userRes.json();
    const ecdh = createECDH("prime256v1");
    const keys = { p256dh: ecdh.generateKeys().toString("base64url"), auth: randomBytes(16).toString("base64url") };
    const installed = await desktop.evaluate(async ({ config, identity, password, keys }) => {
        const { initializeNovaBase } = await import("/_/novabase/project.mjs");
        const nova = initializeNovaBase(config);
        await nova.signIn(identity, password);
        const { publicKey } = await nova.client.send(config.paths.vapidKey);
        const result = await nova.client.send(config.paths.subscription, {
            method: "POST",
            body: {
                endpoint: "https://push.example.test/project-messaging-fixture",
                keys,
                appId: nova.appId,
                applicationServerKey: publicKey,
            },
        });
        return { projectId: nova.projectId, installation: result.id };
    }, { config: web, identity: testEmail, password: pass, keys });
    assert.equal(installed.projectId, "orders");
    assert(installed.installation, "Web bootstrap did not register an installation");
    await desktop.getByRole("button", { name: "Messaging", exact: true }).click();
    await desktop.getByRole("button", { name: "New campaign", exact: true }).click();
    await desktop.getByRole("textbox", { name: "Campaign name" }).fill("Order update");
    await desktop.getByRole("textbox", { name: "Notification title" }).fill("Your order is ready");
    await desktop.getByRole("textbox", { name: "Notification body" }).fill("Pick it up at the front desk.");
    await desktop.getByRole("textbox", { name: "Target value" }).fill(user.id);
    await desktop.getByRole("button", { name: "Review campaign", exact: true }).click();
    await desktop.getByText("1 installation for 1 user. Queue as soon as you confirm.").waitFor();
    await desktop.getByRole("button", { name: "Confirm and queue", exact: true }).click();
    await desktop.getByText(/Campaign saved:/).waitFor();
    await desktop.getByRole("button", { name: "Campaigns", exact: true }).click();
    await desktop.getByRole("button", { name: "View results", exact: true }).click();
    await desktop.getByText("Campaign scheduled. 1 installation in the audience.", { exact: true }).waitFor();
    await screen(desktop, "projects-messaging-tab");
    await desktop.getByRole("button", { name: "Installations", exact: true }).click();
    await desktop.getByRole("cell", { name: user.id, exact: true }).waitFor();
    console.log(
        "Projects: create, register three platform apps, download and read each config, initialize the Web client, and access secondary Messaging passed",
    );
    await go(desktop, `#/studio/table?collection=${collection}`);
    await desktop.getByText("Orion", { exact: true }).waitFor();
    await screen(desktop, "studio-dark");
    await theme(desktop, "Light");
    await verifyStudioContrast(desktop, "light");
    await screen(desktop, "studio-light");
    const group = desktop.locator(".studio-nav-group").filter({ hasText: "Operate" });
    await group.locator("summary").click();
    await group.locator("a[href=\"#/studio/observability\"]").click();
    await desktop.getByRole("heading", { name: "Observability", level: 1 }).waitFor();
    await theme(desktop, "Auto");
    await desktop.emulateMedia({ colorScheme: "dark" });
    await verifyStudioContrast(desktop, "dark");
    await desktop.emulateMedia({ colorScheme: "light" });
    await verifyStudioContrast(desktop, "light");
    await theme(desktop, "Dark");
    await verifyStudioContrast(desktop, "dark");
    await go(desktop, "#/novabase");
    await desktop.getByText("Requests per hour", { exact: true }).waitFor();
    await screen(desktop, "dark");
    const mobile = await browser.newPage({
        viewport: { width: 390, height: 844 },
        isMobile: true,
        hasTouch: true,
        deviceScaleFactor: 1,
    });
    mobile.setDefaultTimeout(5000);
    observe(mobile);
    await go(mobile, "#/login");
    await mobile.locator("#login_identity").fill(email);
    await mobile.locator("#login_pass").fill(pass);
    await mobile.locator("form.auth-with-password-form button.next").click();
    await mobile.locator(".dashboard-header").waitFor();
    await mobile.route(replicationPath, route => route.fulfill({ json: healthFixture }));
    await go(mobile, "#/studio/replication-health");
    await mobile.getByText(/34 frames behind/).waitFor();
    await width(mobile, "replication health mobile");
    await screen(mobile, "replication-health-mobile");
    await mobile.getByText(/34 frames behind/).scrollIntoViewIfNeeded();
    await screen(mobile, "replication-health-mobile-lag");
    await mobile.unroute(replicationPath);
    await go(mobile, "#/studio/web-push");
    await mobile.getByRole("button", { name: "Open project", exact: true }).click();
    await mobile.getByRole("heading", { name: "Add an app", exact: true }).waitFor();
    await width(mobile, "phone Projects overview");
    await screen(mobile, "projects-phone");
    await go(mobile, `#/studio/table?collection=${collection}`);
    await mobile.getByText("Orion", { exact: true }).waitFor();
    await width(mobile, "phone table");
    await screen(mobile, "phone");
    const menu = mobile.getByRole("button", { name: "Studio tools" });
    await menu.click();
    const sidebar = mobile.locator("#studio-sidebar:popover-open");
    await sidebar.waitFor();
    await screen(mobile, "phone-menu");
    await mobile.keyboard.press("Escape");
    await sidebar.waitFor({ state: "hidden" });
    await menu.click();
    await sidebar.getByRole("link", { name: "SQL editor", exact: true }).click();
    await mobile.getByRole("heading", { name: "SQL editor", level: 1 }).waitFor();
    await sidebar.waitFor({ state: "hidden" });
    await width(mobile, "phone SQL");
    const editor = mobile.locator("textarea.studio-sql-editor");
    {
        await editor.fill("SELECT 1729 AS design_smoke;");
        await mobile.getByRole("button", { name: /Run/ }).click();
        await mobile.getByText("1729", { exact: true }).waitFor();
        console.log("Local SQL editor executed a read query");
    }
    await go(mobile, "#/novabase");
    await mobile.getByRole("heading", { name: "Operations overview" }).waitFor();
    await width(mobile, "phone overview");
    await screen(mobile, "phone-overview");
    await mobile.setViewportSize({ width: 320, height: 740 });
    await width(mobile, "320px phone overview");
    await go(mobile, `#/studio/table?collection=${collection}`);
    await mobile.getByText("Orion", { exact: true }).waitFor();
    await width(mobile, "320px phone table");
    await mobile.getByRole("button", { name: "Studio tools" }).click();
    await mobile.getByRole("button", { name: "Close Studio tools" }).click();
    await mobile.locator("#studio-sidebar:popover-open").waitFor({ state: "hidden" });
    await theme(mobile, "Dark");
    await verifyStudioContrast(mobile, "dark");
    await mobile.getByRole("button", { name: "Studio tools" }).click();
    await mobile.locator("#studio-sidebar:popover-open").waitFor();
    await screen(mobile, "phone-menu-dark");
    await mobile.getByRole("button", { name: "Close Studio tools" }).click();
    await mobile.getByRole("button", { name: "Account menu" }).click();
    await mobile.getByRole("button", { name: "Logout" }).click();
    await mobile.waitForURL("**/#/login");
    assert.deepEqual(errors, [], "uncaught UI errors");
    console.log(
        "Login, all dashboard views, finder search/keyboard, sidebar drawer, Light/Dark/Auto switching, phone layout and logout passed",
    );
} finally {
    await browser?.close();
    if (server && server.exitCode === null && server.signalCode === null) {
        const finished = once(server, "exit");
        server.kill();
        await finished;
    }
    await rm(db, { recursive: true, force: true });
}

execFileSync(process.execPath, [fileURLToPath(new URL("./studio-touch-scroll.mjs", import.meta.url)), binary], {
    stdio: "inherit",
});
