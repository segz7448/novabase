import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { randomBytes } from "node:crypto";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { chromium } from "playwright-core";

const [binaryArg, output] = process.argv.slice(2);
if (!binaryArg) throw Error("Usage: node tests/request-policy-smoke.mjs /path/to/novabase [screenshots]");
const binary = resolve(binaryArg);
if (output) await mkdir(output, { recursive: true });
const probe = createServer();
await new Promise(r => probe.listen(0, "127.0.0.1", r));
const port = probe.address().port;
await new Promise(r => probe.close(r));
const url = `http://127.0.0.1:${port}`;
const dir = await mkdtemp(join(tmpdir(), "nova-request-policy-"));
const policy = join(dir, "request-policy.json");
const contract = join(dir, "openapi.json");
const email = "policy-owner@example.test";
const pass = randomBytes(20).toString("hex");
let browser, server;
try {
    await writeFile(
        policy,
        JSON.stringify({
            firewall: [
                { id: "fixture-deny", action: "block", match: { paths: ["/demo"], methods: ["POST"] } },
            ],
        }),
    );
    await writeFile(contract, JSON.stringify({ openapi: "3.1.0", paths: {} }));
    execFileSync(binary, [`--dir=${dir}`, "superuser", "upsert", email, pass], { cwd: dir });
    server = spawn(binary, [`--dir=${dir}`, "serve", "--http", `127.0.0.1:${port}`], {
        cwd: dir,
        stdio: "ignore",
        env: { ...process.env, NOVABASE_REQUEST_POLICY: policy, NOVABASE_DISCOVERY_OPENAPI: contract },
    });
    let ready = false;
    for (let i = 0; i < 100 && !ready; i++) {
        try {
            ready = (await fetch(url + "/api/health?private=synthetic-query")).ok;
        } catch {}
        if (!ready) await new Promise(r => setTimeout(r, 80));
    }
    assert(ready, "local NovaBase server not ready");
    assert.equal((await fetch(url + "/demo", { method: "POST" })).status, 403);
    assert.equal((await fetch(url + "/api/request-policy/discovery")).status, 401);
    browser = await chromium.launch({
        executablePath: process.env.CHROME_BIN || "/usr/bin/google-chrome",
        args: ["--no-sandbox"],
    });
    for (const [name, size] of [["desktop", { width: 1440, height: 980 }], ["mobile", { width: 390, height: 844 }]]) {
        const page = await browser.newPage({ viewport: size, isMobile: name === "mobile", colorScheme: "dark" });
        page.setDefaultTimeout(8000);
        const errors = [];
        page.on("pageerror", err => errors.push(err.message));
        await page.goto(url + "/_/#/login");
        await page.locator("#login_identity").fill(email);
        await page.locator("#login_pass").fill(pass);
        await page.locator("form.auth-with-password-form button.next").click();
        await page.locator(".dashboard-header").waitFor();
        await page.evaluate(() => location.hash = "#/studio/request-policy");
        await page.getByRole("heading", { name: "Request policy", level: 1 }).waitFor();
        await page.getByText(/fixture-deny · block · 1 hit since restart/).waitFor();
        await page.getByText("GET /api/health", { exact: true }).waitFor();
        assert.equal(await page.getByText("synthetic-query").count(), 0);
        assert(
            await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1),
            `${name} layout overflows`,
        );
        await page.getByRole("textbox", { name: "Sample request JSON" }).fill(JSON.stringify(
            {
                host: "127.0.0.1",
                path: "/demo",
                method: "POST",
            },
            null,
            2,
        ));
        await page.getByRole("button", { name: "Simulate request" }).click();
        await page.getByText("Active firewall: block by fixture-deny.", { exact: true }).waitFor();
        if (output) {
            const editor = page.getByRole("textbox", { name: "Sample request JSON" });
            const discovery = page.getByRole("heading", { name: "Live API discovery" });
            if (name === "mobile") await editor.scrollIntoViewIfNeeded();
            await page.screenshot({ path: join(output, `request-policy-${name}.png`), fullPage: true });
            if (name === "mobile") {
                await discovery.scrollIntoViewIfNeeded();
                await page.screenshot({ path: join(output, "request-policy-mobile-discovery.png"), fullPage: true });
            }
        }
        assert.deepEqual(errors, []);
        await page.close();
    }
    console.log("Request policy live Linux/Chrome smoke passed on desktop and mobile layouts");
} finally {
    await browser?.close();
    if (server && server.exitCode === null) {
        const ended = new Promise(r => server.once("exit", r));
        server.kill();
        await ended;
    }
    await rm(dir, { recursive: true, force: true });
}
