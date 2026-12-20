import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { randomBytes } from "node:crypto";
import { once } from "node:events";
import { mkdir, mkdtemp, rm } from "node:fs/promises";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { chromium } from "playwright-core";

const [binary, output] = process.argv.slice(2);
assert(binary, "Usage: node ui/tests/studio-credential-memory.mjs /path/to/novabase [evidence-dir]");
if (output) await mkdir(output, { recursive: true });
const data = await mkdtemp(join(tmpdir(), "nova-studio-session-"));
const probe = createServer();
await new Promise(done => probe.listen(0, "127.0.0.1", done));
const port = probe.address().port;
await new Promise(done => probe.close(done));
const base = `http://127.0.0.1:${port}`;
const address = "studio-security-fixture@example.test";
const password = randomBytes(24).toString("hex");
const legacyKeys = ["__pb_superusers__/_", "pbLastFileToken"];
let server, browser;
try {
    const bin = resolve(binary);
    execFileSync(bin, [`--dir=${data}`, "superuser", "upsert", address, password], { cwd: data, stdio: "pipe" });
    server = spawn(bin, [`--dir=${data}`, "serve", "--http", `127.0.0.1:${port}`], {
        cwd: data,
        stdio: ["ignore", "inherit", "inherit"],
    });
    for (let i = 0; i < 100; i++) {
        if (await fetch(base + "/api/health").then(r => r.ok).catch(() => false)) break;
        assert(i < 99, "fixture server failed to start");
        await new Promise(done => setTimeout(done, 100));
    }
    browser = await chromium.launch({
        executablePath: process.env.CHROME_BIN || "/usr/bin/google-chrome",
        args: ["--no-sandbox"],
    });
    const page = await browser.newPage({ viewport: { width: 900, height: 740 } });
    await page.addInitScript(keys => {
        if (!sessionStorage.getItem("synthetic-legacy-state-seeded")) {
            sessionStorage.setItem("synthetic-legacy-state-seeded", "true");
            keys.forEach(k => localStorage.setItem(k, "synthetic-prior-credential"));
        }
    }, legacyKeys);
    await page.goto(base + "/_/#/login");
    const signIn = async () => {
        await page.locator("#login_identity").fill(address);
        await page.locator("#login_pass").fill(password);
        await page.locator("form.auth-with-password-form button.next").click();
        await page.locator(".dashboard-header").waitFor();
    };
    await page.locator("#login_identity").waitFor();
    assert(await page.evaluate(keys => keys.every(k => localStorage.getItem(k) === null), legacyKeys));
    await signIn();
    assert.deepEqual(
        await page.evaluate(async () => {
            const admin = app.pb.authStore.token;
            const [fileA, fileB] = await Promise.all([app.getFileToken(), app.getFileToken()]);
            const stores = [...Object.values(localStorage), ...Object.values(sessionStorage)];
            const inStorage = [admin, fileA].some(token => token && stores.some(value => value.includes(token)));
            return {
                signedIn: !!admin && app.pb.authStore.isValid,
                sameFileToken: !!fileA && fileA === fileB,
                inStorage,
            };
        }),
        { signedIn: true, sameFileToken: true, inStorage: false },
    );
    if (output) await page.screenshot({ path: join(output, "signed-in.png"), animations: "disabled" });
    await page.reload();
    await page.locator("#login_identity").waitFor();
    assert(await page.evaluate(() => !app.pb.authStore.isValid && !app.pb.authStore.token));
    if (output) await page.screenshot({ path: join(output, "reload-sign-in.png"), animations: "disabled" });
    await signIn();
    assert(
        await page.evaluate(async () => {
            const pending = app.getFileToken();
            app.pb.authStore.clear();
            const token = await pending.catch(() => undefined);
            return !token && !app.pb.authStore.token && !await app.getFileToken();
        }),
    );
    await page.locator("#login_identity").waitFor();
    console.log(
        "PASS Studio Chromium: legacy credentials removed; real sign-in and file token work; local/session storage clear of tokens; reload and logout require sign-in; pending file token cannot restore after logout.",
    );
} finally {
    await browser?.close();
    if (server?.exitCode === null) {
        const done = once(server, "exit");
        server.kill();
        await done;
    }
    await rm(data, { force: true, recursive: true });
}
