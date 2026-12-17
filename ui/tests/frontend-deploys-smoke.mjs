import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { randomBytes } from "node:crypto";
import { once } from "node:events";
import { mkdir, mkdtemp, rm } from "node:fs/promises";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { chromium } from "playwright-core";

const [binaryArg, out] = process.argv.slice(2);
if (!binaryArg) throw new Error("Usage: node tests/frontend-deploys-smoke.mjs /path/to/novabase [screenshot-dir]");
const binary = resolve(binaryArg);
if (out) await mkdir(out, { recursive: true });
const probe = createServer();
await new Promise(r => probe.listen(0, "127.0.0.1", r));
const port = probe.address().port;
await new Promise(r => probe.close(r));
const url = `http://127.0.0.1:${port}`;
const db = await mkdtemp(tmpdir() + "/novabase-frontend-test-");
const email = "frontend-owner@example.test";
const password = randomBytes(24).toString("hex");
const env = {
    ...process.env,
    NOVABASE_FRONTEND_HOST: "content.novabase.test",
    NOVABASE_DOMAIN_TARGET: "ingress.novabase.test",
    NOVABASE_DOMAIN_IPS: "192.0.2.16,2001:db8::16",
};
let proc, browser;
try {
    execFileSync(binary, ["--dir=" + db, "superuser", "upsert", email, password], { env });
    proc = spawn(binary, ["--dir=" + db, "serve", "--http", `127.0.0.1:${port}`], { env });
    let logs = "";
    proc.stdout.on("data", b => {
        logs += b.toString();
    });
    proc.stderr.on("data", b => {
        logs += b.toString();
    });
    for (let i = 0; i < 80; i++) {
        if (proc.exitCode != null) throw new Error(logs);
        try {
            if ((await fetch(url + "/api/health")).ok) break;
        } catch {}
        if (i == 79) throw new Error(logs);
        await new Promise(r => setTimeout(r, 75));
    }
    const zip = join(db, "example.zip");
    execFileSync("python3", [
        "-c",
        "import sys,zipfile; z=zipfile.ZipFile(sys.argv[1],'w');z.writestr('index.html','<h1>Storefront</h1>');z.close()",
        zip,
    ]);
    browser = await chromium.launch({
        executablePath: process.env.CHROME_BIN || "/usr/bin/google-chrome",
        args: ["--no-sandbox"],
    });
    const errors = [];
    const desktop = await browser.newPage({ viewport: { width: 1440, height: 950 }, colorScheme: "light" });
    desktop.on("pageerror", err => errors.push(err.message));
    desktop.on("dialog", dialog => dialog.accept());
    await desktop.goto(url + "/_/#/studio/frontend-deploys");
    await desktop.waitForURL("**/#/login");
    await desktop.locator("#login_identity").fill(email);
    await desktop.locator("#login_pass").fill(password);
    await desktop.locator("form.auth-with-password-form button.next").click();
    await desktop.waitForURL(url + "/_/#/**");
    await desktop.getByRole("navigation").first().waitFor();
    await desktop.goto(url + "/_/#/studio/frontend-deploys");
    await desktop.getByRole("heading", { name: "Frontend deploys", exact: true }).first().waitFor();
    await desktop.getByRole("textbox", { name: "Site name", exact: true }).fill("storefront");
    await desktop.getByRole("button", { name: "Create site" }).click();
    await desktop.getByText("No staged releases.").waitFor();
    await desktop.getByRole("textbox", { name: "Release label", exact: true }).fill("December catalog");
    await desktop.locator("input[type=\"file\"]").setInputFiles(zip);
    await desktop.getByRole("button", { name: "Stage ZIP" }).click();
    await desktop.getByText("December catalog", { exact: true }).waitFor();
    await desktop.getByRole("button", { name: "Activate this release" }).click();
    await desktop.getByRole("link", { name: "Open published site" }).waitFor();
    await desktop.getByRole("textbox", { name: "Custom hostname", exact: true }).fill("shop.example.test");
    await desktop.getByRole("button", { name: "Get DNS records" }).click();
    await desktop.getByText("shop.example.test · Pending DNS", { exact: true }).waitFor();
    await desktop.getByText("_novabase.shop.example.test", { exact: true }).waitFor();
    await desktop.getByText("192.0.2.16", { exact: true }).waitFor();
    if (out) {
        await desktop.getByRole("heading", { name: "Custom domains" }).scrollIntoViewIfNeeded();
        await desktop.screenshot({ path: join(out, "frontend-custom-domains.png"), animations: "disabled" });
    }

    await desktop.getByRole("textbox", { name: "Redirect rules", exact: true }).fill(
        "[{\"from\":\"/old\",\"to\":\"/new\",\"code\":308}]",
    );
    await desktop.getByRole("button", { name: "Save web rules" }).click();
    await desktop.waitForFunction(() => document.querySelector("[aria-live=\"polite\"]")?.textContent == "Done.");
    await desktop.getByRole("textbox", { name: "Path to preview", exact: true }).fill("/old");
    await desktop.getByRole("button", { name: "Preview path" }).click();
    await desktop.getByText("Redirect 308 to /new.").waitFor();
    await desktop.locator(".studio-frontend").evaluate(el => {
        for (let n = el; n; n = n.parentElement) n.scrollTop = 0;
    });
    if (out) await desktop.screenshot({ path: join(out, "frontend-desktop.png"), animations: "disabled" });
    await desktop.setViewportSize({ width: 390, height: 844 });
    assert(
        await desktop.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1),
        "frontend Studio view overflows mobile width",
    );
    if (out) {
        await desktop.screenshot({ path: join(out, "frontend-mobile.png"), animations: "disabled" });
        await desktop.getByText("_novabase.shop.example.test", { exact: true }).scrollIntoViewIfNeeded();
        await desktop.screenshot({ path: join(out, "frontend-custom-domains-mobile.png"), animations: "disabled" });
    }
    assert.deepEqual(errors, []);
    console.log(
        "PASS: Studio created, uploaded, published, configured and previewed a site at desktop and mobile widths",
    );
} finally {
    if (browser) await browser.close();
    if (proc && proc.exitCode == null) {
        proc.kill();
        await once(proc, "exit");
    }
    await rm(db, { recursive: true, force: true });
}
