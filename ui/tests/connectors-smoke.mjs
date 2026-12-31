import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { randomBytes } from "node:crypto";
import { once } from "node:events";
import { mkdtemp, rm } from "node:fs/promises";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { resolve } from "node:path";
import { chromium } from "playwright-core";

const [binaryPath, screenshot] = process.argv.slice(2);
if (!binaryPath) throw Error("Usage: node tests/connectors-smoke.mjs /path/to/novabase [screenshot.png]");
const testProvider = process.env.NB_CONNECTOR_POSTMARK_SANDBOX === "1";
const binary = resolve(binaryPath);
const probe = createServer().listen(0, "127.0.0.1");
await once(probe, "listening");
const port = probe.address().port;
await new Promise(r => probe.close(r));
const url = `http://127.0.0.1:${port}`;
const dir = await mkdtemp(tmpdir() + "/nb-connectors-smoke-");
const email = "connectors-qa@example.test";
const pass = randomBytes(24).toString("hex");
const env = { ...process.env, NB_CONNECTORS_KEY: randomBytes(32).toString("hex") };
let server, browser;
try {
    execFileSync(binary, [`--dir=${dir}`, "superuser", "upsert", email, pass], { cwd: dir, env });
    server = spawn(binary, [`--dir=${dir}`, "serve", "--http", `127.0.0.1:${port}`], {
        cwd: dir,
        env,
        stdio: "ignore",
    });
    for (let i = 0;; i++) {
        try {
            if ((await fetch(url + "/api/health")).ok) break;
        } catch {}
        if (i === 99) throw Error("NovaBase did not start");
        await new Promise(r => setTimeout(r, 100));
    }
    assert.equal((await fetch(url + "/api/novabase/connectors")).status, 401);
    browser = await chromium.launch({
        executablePath: process.env.CHROME_BIN || "/usr/bin/google-chrome",
        args: ["--no-sandbox"],
    });
    const page = await browser.newPage({ viewport: { width: 1320, height: 920 } });
    page.setDefaultTimeout(15000);
    const errors = [];
    page.on("pageerror", e => errors.push(e.message));
    await page.goto(url + "/_/#/studio/connectors");
    await page.locator("#login_identity").fill(email);
    await page.locator("#login_pass").fill(pass);
    await page.locator("form.auth-with-password-form button.next").click();
    await page.locator(".dashboard-header").waitFor();
    await page.evaluate(() => {
        location.hash = "#/studio/connectors";
    });
    await page.getByText("Credentials are encrypted", { exact: false }).waitFor();
    await page.getByRole("heading", { name: "Connectors", exact: true, level: 1 }).waitFor();
    if (testProvider) {
        const postmark = page.getByRole("heading", { name: "Postmark", exact: true }).locator("..");
        await postmark.getByRole("button", { name: "Run no-delivery test" }).click();
        await page.getByText("Provider accepted the sandbox test. No message was delivered.", { exact: true })
            .waitFor();
    }
    if (screenshot) await page.screenshot({ path: screenshot, animations: "disabled" });
    assert.deepEqual(errors, []);
    console.log(
        testProvider
            ? "Connectors Studio and real Postmark sandbox passed (no delivery)."
            : "Connectors Studio passed (no provider calls).",
    );
} finally {
    await browser?.close();
    if (server && server.exitCode === null) {
        const ended = once(server, "exit");
        server.kill();
        await ended;
    }
    await rm(dir, { recursive: true, force: true });
}
