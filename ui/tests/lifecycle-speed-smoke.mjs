import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { randomBytes } from "node:crypto";
import { once } from "node:events";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { chromium } from "playwright-core";

const [arg, screenshots] = process.argv.slice(2);
if (!arg) throw new Error("Usage: node tests/lifecycle-speed-smoke.mjs /path/to/novabase [screenshot-dir]");
const binary = resolve(arg);
const probe = createServer();
await new Promise((r) => probe.listen(0, "127.0.0.1", r));
const port = probe.address().port;
await new Promise((r) => probe.close(r));
const url = `http://127.0.0.1:${port}`;
const dir = await mkdtemp(join(tmpdir(), "novabase-lifecycle-speed-"));
const db = join(dir, "db");
const site = join(dir, "public");
const email = "admin@example.test";
const pass = randomBytes(24).toString("hex");
let server;
let browser;
const errors = [];
try {
    if (screenshots) await mkdir(screenshots, { recursive: true });
    await mkdir(site);
    await writeFile(
        join(site, "index.html"),
        `<!doctype html><meta charset=utf-8><title>Speed fixture</title>
        <h1>Real browser performance fixture</h1><button id="job">Trigger interaction</button>
        <script type="module">
        import { observeRealSpeed } from '/_/novabase/real-speed.mjs';
        document.documentElement.dataset.collector = observeRealSpeed({stream: 'checkout'}) ? 'ready' : 'off';
        job.addEventListener('click', () => { const start = performance.now(); while (performance.now() - start < 60) {} });
        </script>`,
    );
    await writeFile(join(site, "plain.html"), "<!doctype html><title>Plain page</title><h1>Finished</h1>");
    execFileSync(binary, [`--dir=${db}`, "superuser", "upsert", email, pass], { cwd: dir });
    server = spawn(binary, [`--dir=${db}`, "serve", "--http", `127.0.0.1:${port}`, "--publicDir", site], {
        stdio: "ignore",
        cwd: dir,
    });
    for (let i = 0; i < 100; i++) {
        try {
            if ((await fetch(url + "/api/health")).ok) break;
        } catch {}
        if (i === 99) throw new Error("Local server did not start");
        await new Promise((r) => setTimeout(r, 100));
    }
    browser = await chromium.launch({
        executablePath: process.env.CHROME_BIN || "/usr/bin/google-chrome",
        args: ["--no-sandbox"],
    });
    async function open(viewport) {
        const page = await browser.newPage({ viewport });
        page.on("pageerror", (e) => errors.push(e.message));
        await page.goto(url + "/_/#/login");
        await page.locator("#login_identity").fill(email);
        await page.locator("#login_pass").fill(pass);
        await page.locator("form.auth-with-password-form button.next").click();
        await page.locator(".dashboard-header").waitFor();
        return page;
    }
    async function section(page, key, heading) {
        await page.evaluate((id) => (location.hash = `#/studio/${id}`), key);
        await page.getByRole("heading", { level: 1, name: heading }).waitFor();
        assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1));
    }
    const desktop = await open({ width: 1360, height: 980 });
    await section(desktop, "storage-lifecycle", "Storage lifecycle");
    await desktop.getByLabel("S3 bucket").fill("fixture-assets");
    await desktop.getByLabel("Key prefix", { exact: false }).fill("tmp/");
    await desktop.getByLabel("Expire objects", { exact: false }).fill("14");
    await desktop.getByLabel("Abort multipart uploads", { exact: false }).fill("2");
    await desktop.getByRole("button", { name: "Preview this rule" }).click();
    await desktop.getByText("Eligible in preview: 0 object(s), 0 upload(s).", { exact: true }).waitFor();
    await desktop.getByRole("button", { name: "Save rule" }).click();
    await desktop.getByText("Rule saved and paused.", { exact: true }).waitFor();
    await desktop.getByRole("cell", { name: "fixture-assets" }).waitFor();
    if (screenshots) {
        await desktop.screenshot({ path: join(screenshots, "storage-lifecycle.png"), animations: "disabled" });
    }

    await section(desktop, "real-speed", "Real-user speed");
    await desktop.getByLabel("New stream name").fill("checkout");
    await desktop.getByRole("button", { name: "Add paused stream" }).click();
    await desktop.getByRole("cell", { name: "Paused" }).waitFor();
    await desktop.getByRole("button", { name: "Enable", exact: true }).click();
    await desktop.getByRole("cell", { name: "Enabled" }).waitFor();

    const visitor = await browser.newPage();
    visitor.on("pageerror", (e) => errors.push(e.message));
    await visitor.context().addCookies([{ name: "fixture_cookie", value: "must_not_travel", url }]);
    await visitor.goto(url + "/");
    await visitor.locator("html[data-collector=ready]").waitFor();
    await visitor.locator("#job").click();
    await visitor.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))));
    const received = visitor.waitForResponse((r) => r.url().endsWith("/api/novabase/real-speed/collect"));
    // Dispatch while the document is still attached so Chromium's DevTools
    // session can inspect the keepalive request as well as its response.
    await visitor.evaluate(() => window.dispatchEvent(new PageTransitionEvent("pagehide")));
    const posted = await received;
    await visitor.goto(url + "/plain.html");
    assert.equal(posted.status(), 204);
    const request = posted.request();
    const payload = request.postDataJSON();
    const headers = await request.allHeaders();
    assert.equal(payload.stream, "checkout");
    assert(Number.isInteger(payload.ttfb));
    assert(Number.isInteger(payload.cls));
    assert(Number.isInteger(payload.lcp));
    assert(Number.isInteger(payload.inp));
    assert(Object.keys(payload).every((k) => ["stream", "ttfb", "lcp", "inp", "cls"].includes(k)));
    assert(!headers.cookie && !headers.referer && !headers.authorization);

    // A second page performs a real navigation away from the instrumented
    // document. Its detached request need not appear in the DevTools session.
    await visitor.goto(url + "/");
    await visitor.locator("html[data-collector=ready]").waitFor();
    await visitor.locator("#job").click();
    await visitor.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))));
    await visitor.goto(url + "/plain.html");
    const auth = await fetch(url + "/api/collections/_superusers/auth-with-password", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ identity: email, password: pass }),
    }).then(r => r.json());
    assert(auth.token);
    let ttfb = 0;
    for (let i = 0; i < 40; i++) {
        const totals = await fetch(url + "/api/novabase/real-speed/summary?stream=checkout", {
            headers: { Authorization: auth.token },
        }).then(r => r.json());
        ttfb = totals.metrics[0].samples;
        if (ttfb >= 2) break;
        await new Promise(r => setTimeout(r, 100));
    }
    assert.equal(ttfb, 2, "expected one sample per actual visit, including the navigation without a synthetic event");
    await desktop.getByRole("combobox", { name: "Days" }).selectOption("14");
    await desktop.getByRole("row").filter({ hasText: "TTFB (server response)" }).getByRole("cell", {
        name: "2",
        exact: true,
    }).waitFor();
    if (screenshots) {
        await desktop.locator(".studio-workbench").evaluate(el => {
            for (let node = el; node; node = node.parentElement) node.scrollTop = 0;
            el.querySelectorAll("*").forEach(n => n.scrollTop = 0);
        });
        await desktop.screenshot({ path: join(screenshots, "real-user-speed.png"), animations: "disabled" });
    }
    const mobile = await open({ width: 390, height: 844 });
    await section(mobile, "storage-lifecycle", "Storage lifecycle");
    await mobile.getByRole("cell", { name: "fixture-assets" }).waitFor();
    if (screenshots) {
        await mobile.screenshot({ path: join(screenshots, "storage-lifecycle-mobile.png"), animations: "disabled" });
    }
    await section(mobile, "real-speed", "Real-user speed");
    await mobile.getByRole("row").filter({ hasText: "TTFB (server response)" }).getByRole("cell", {
        name: "2",
        exact: true,
    }).waitFor();
    if (screenshots) {
        await mobile.screenshot({ path: join(screenshots, "real-user-speed-mobile.png"), animations: "disabled" });
    }
    assert.deepEqual(errors, []);
    console.log(
        "Storage lifecycle and real-user speed passed in desktop/mobile Chromium; same-origin collector reported all four metrics without cookies, credentials, or referrer.",
    );
} finally {
    await browser?.close();
    if (server && server.exitCode === null) {
        server.kill();
        await once(server, "exit");
    }
    await rm(dir, { recursive: true, force: true });
}
