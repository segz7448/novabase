// Studio check for Auto-number settings and live totals.
//   node tests/live-totals-smoke.mjs /path/to/novabase [screenshot-dir]
import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { mkdir, mkdtemp } from "node:fs/promises";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { chromium } from "playwright-core";

const [binaryArg, out] = process.argv.slice(2);
const binary = resolve(binaryArg);
if (out) await mkdir(out, { recursive: true });
const probe = createServer();
await new Promise(r => probe.listen(0, "127.0.0.1", r));
const port = probe.address().port;
await new Promise(r => probe.close(r));
const url = `http://127.0.0.1:${port}`;
const dir = await mkdtemp(tmpdir() + "/live-totals-");
const email = "owner@example.test", password = "smoke-password-123";
const env = { ...process.env, NOVABASE_AGGREGATES: "orders.amount" };
execFileSync(binary, ["superuser", "upsert", email, password, "--dir", dir], { env, stdio: "ignore" });
const server = spawn(binary, ["serve", "--dir", dir, "--http", `127.0.0.1:${port}`, "--automigrate=false"], {
    env,
    stdio: "ignore",
});
let browser;
try {
    for (let i = 0; i < 100; i++) {
        if (await fetch(url + "/api/health").then(r => r.ok, () => false)) break;
        await new Promise(r => setTimeout(r, 100));
    }
    let token = "";
    const api = async (path, body) => {
        const res = await fetch(url + path, {
            method: "POST",
            headers: { "content-type": "application/json", authorization: token },
            body: JSON.stringify(body),
        });
        assert(res.ok, `${path} ${res.status}`);
        return res.json();
    };
    token = (await api("/api/collections/_superusers/auth-with-password", { identity: email, password })).token;
    await api("/api/collections", {
        name: "orders",
        type: "base",
        fields: [{ name: "number", type: "number", autoNumber: true }, { name: "amount", type: "number" }],
    });
    await api("/api/collections/orders/records", { amount: 10 });

    browser = await chromium.launch({ executablePath: "/usr/bin/google-chrome" });
    const page = await browser.newPage({ viewport: { width: 1280, height: 900 } });
    const errors = [];
    page.on("pageerror", e => errors.push(e.message));
    await page.goto(url + "/_/");
    await page.locator("#login_identity").fill(email);
    await page.locator("#login_pass").fill(password);
    await page.locator("#login_pass").press("Enter");
    await page.waitForURL(u => !u.hash.includes("login"));
    await page.goto(url + "/_/#/studio/api");
    await page.locator(".studio-apidocs select").selectOption({ label: "orders (base)" });
    await page.getByText("Aggregates", { exact: true }).first().click();
    await page.getByRole("textbox", { name: "Aggregate fields" }).fill("amount");
    await page.getByRole("button", { name: "Watch live" }).click();
    await page.getByText("1 matching records").waitFor();
    await api("/api/collections/orders/records", { amount: 32 });
    await page.getByText("2 matching records").waitFor();
    await page.getByText("Sum 42").waitFor();
    if (out) await page.screenshot({ path: join(out, "live-totals.png") });

    await page.goto(url + "/_/#/collections?collection=orders");
    await page.waitForTimeout(800);
    await page.getByRole("button", { name: /edit collection|collection settings/i })
        .or(page.locator(".app-page button:has(i.ri-settings-3-line), header button:has(i.ri-settings-3-line)")).first()
        .click();
    await page.waitForTimeout(900);
    const toggles = page.locator(".modal button:has(i.ri-settings-3-line)");
    for (let i = 0; i < await toggles.count(); i++) await toggles.nth(i).click().catch(() => {});
    const box = page.getByLabel("Auto-number").first();
    await box.waitFor({ state: "attached", timeout: 5000 });
    assert(await box.isChecked());
    await box.scrollIntoViewIfNeeded().catch(() => {});
    if (out) await page.screenshot({ path: join(out, "auto-number.png") });
    assert.deepEqual(errors, []);
    console.log("studio smoke ok");
} catch (e) {
    if (browser && out) await browser.contexts()[0]?.pages()[0]?.screenshot({ path: join(out, "failure.png") });
    throw e;
} finally {
    await browser?.close();
    server.kill();
}
