import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { createECDH, randomBytes } from "node:crypto";
import { once } from "node:events";
import { access, mkdir, mkdtemp, readFile, rm } from "node:fs/promises";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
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
        env: { ...process.env, NB_PUSH_PAUSED: "1" },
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
    assert.equal(await desktop.locator(".app-main-nav a.active").count(), 1);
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
                await width(desktop, s.id);
                await verifyStudioContrast(desktop, scheme);
                if (s.id === "web-push") {
                    await desktop.getByRole("button", { name: "New campaign", exact: true }).waitFor();
                    await desktop.getByRole("heading", { name: "Campaign history", exact: true }).waitFor();
                }
                if (["auth-settings", "backups", "schema", "observability", "web-push"].includes(s.id)) {
                    await screen(desktop, `studio-${s.id}-${scheme}`);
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
    await go(desktop, "#/studio/web-push");
    await theme(desktop, "Light");
    await desktop.getByRole("button", { name: "New campaign", exact: true }).click();
    await desktop.getByRole("textbox", { name: "Campaign name" }).fill("Order update");
    await desktop.getByRole("textbox", { name: "Notification title" }).fill("Your order is ready");
    await desktop.getByRole("textbox", { name: "Notification body" }).fill("Pick it up at the front desk.");
    await desktop.getByRole("heading", { name: "Message preview" }).waitFor();
    const testEmail = "push-user@example.test";
    const userRes = await fetch(url + "/api/collections/users/records", {
        method: "POST",
        headers: { "content-type": "application/json", authorization: auth.token },
        body: JSON.stringify({ email: testEmail, password: pass, passwordConfirm: pass }),
    });
    assert.equal(userRes.status, 200);
    const user = await userRes.json();
    const userAuth = await fetch(url + "/api/collections/users/auth-with-password", {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({ identity: testEmail, password: pass }),
    }).then(r => r.json());
    assert(userAuth.token, "fixture user auth failed");
    const ecdh = createECDH("prime256v1");
    const publicKey = ecdh.generateKeys().toString("base64url");
    const sub = await fetch(url + "/api/novabase/push/subscriptions", {
        method: "POST",
        headers: { "content-type": "application/json", authorization: userAuth.token },
        body: JSON.stringify({
            endpoint: "https://push.example.test/messaging-fixture",
            keys: { p256dh: publicKey, auth: randomBytes(16).toString("base64url") },
        }),
    });
    assert.equal(sub.status, 200);
    await desktop.getByRole("textbox", { name: "Target value" }).fill(user.id);
    await desktop.getByRole("button", { name: "Review campaign", exact: true }).click();
    await desktop.getByText("1 installation for 1 user. Queue as soon as you confirm.").waitFor();
    await desktop.getByRole("button", { name: "Confirm and queue", exact: true }).click();
    await desktop.getByText(/Campaign saved:/).waitFor();

    await screen(desktop, "messaging-compose");
    await desktop.getByRole("button", { name: "Campaigns", exact: true }).click();
    await desktop.getByRole("button", { name: "View results", exact: true }).click();
    await desktop.getByText("Campaign scheduled. 1 installation in the audience.", { exact: true }).waitFor();
    await screen(desktop, "messaging-results");
    await desktop.getByRole("button", { name: "Connect an app", exact: true }).click();
    await desktop.getByRole("textbox", { name: "App name", exact: true }).fill("Order updates");
    await desktop.getByRole("textbox", { name: "App identifier" }).fill("com.example.orders");
    await desktop.getByRole("combobox", { name: "Client platform" }).selectOption("android");
    await desktop.getByRole("button", { name: "Create messaging app" }).click();
    await desktop.getByRole("button", { name: "Download NovaBase config" }).waitFor();
    const downloadPending = desktop.waitForEvent("download");
    await desktop.getByRole("button", { name: "Download NovaBase config" }).click();
    const downloaded = await downloadPending;
    assert.equal(downloaded.suggestedFilename(), "novabase-messaging-android.json");
    const manifest = JSON.parse(await readFile(await downloaded.path(), "utf8"));
    assert.equal(manifest.appId, "com.example.orders");
    assert.equal(manifest.platform, "android");
    assert.equal(manifest.transports.android, false);
    assert.equal(Boolean(manifest.vapidPublicKey), true);
    assert.equal(/private|credential|secret/i.test(JSON.stringify(manifest)), false);
    await desktop.getByRole("button", { name: "Download NovaBase config" }).scrollIntoViewIfNeeded();
    await screen(desktop, "messaging-connect");
    await desktop.getByRole("button", { name: "Transport setup", exact: true }).click();
    await desktop.getByRole("heading", { name: "Android push", exact: true }).waitFor();
    await desktop.getByText("Off", { exact: true }).first().waitFor();
    await screen(desktop, "messaging-transports");
    await desktop.getByRole("button", { name: "Installations", exact: true }).click();
    await desktop.getByRole("cell", { name: user.id, exact: true }).waitFor();
    await screen(desktop, "messaging-installations");
    console.log(
        "Messaging composer, generated app config, optional transport statuses and installation registry passed",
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
    await go(mobile, "#/studio/web-push");
    await mobile.getByRole("button", { name: "New campaign", exact: true }).click();
    await mobile.getByRole("textbox", { name: "Notification title" }).waitFor();
    await width(mobile, "phone Messaging Compose");
    await screen(mobile, "messaging-phone-compose");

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
