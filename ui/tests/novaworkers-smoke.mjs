import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { randomBytes } from "node:crypto";
import { once } from "node:events";
import { mkdir, mkdtemp, rm } from "node:fs/promises";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { chromium } from "playwright-core";

const [file, out] = process.argv.slice(2);
if (!file) throw new Error("Usage: node tests/novaworkers-smoke.mjs /path/to/novabase [screenshot-dir]");
const binary = resolve(file), root = await mkdtemp(join(tmpdir(), "novaworkers-smoke-"));
if (out) await mkdir(out, { recursive: true });
const probe = createServer();
await new Promise((done) => probe.listen(0, "127.0.0.1", done));
const port = probe.address().port;
await new Promise((done) => probe.close(done));
const url = `http://127.0.0.1:${port}`, dir = `--dir=${root}`;
const email = "workers-owner@example.test", password = randomBytes(24).toString("hex");
const workerPath = "/api/novabase/worker-run/seat-map/checkout";
const roomPath = "/api/novabase/worker-rooms/seat-map/stadium/commands";
let server, browser;
async function boot() {
    server = spawn(binary, [dir, "serve", "--http", `127.0.0.1:${port}`], {
        env: { ...process.env, NOVABASE_WORKERS: "1" },
        cwd: root,
    });
    let logs = "";
    server.stderr.on("data", (text) => logs += text);
    for (let i = 0; i < 100; i++) {
        if (server.exitCode !== null) throw new Error(`Server exited: ${logs}`);
        try {
            if ((await fetch(url + "/api/health")).ok) return;
        } catch { /* still starting */ }
        await sleep(60);
    }
    throw new Error(`Server did not start: ${logs}`);
}
async function stop(signal = "SIGTERM") {
    if (!server || server.exitCode !== null || server.signalCode !== null) return;
    const stopped = once(server, "exit");
    server.kill(signal);
    await stopped;
}
async function api(path, method = "GET", auth, data, status = 200) {
    const response = await fetch(url + path, {
        method,
        headers: {
            ...(auth ? { authorization: auth } : {}),
            ...(data ? { "content-type": "application/json" } : {}),
        },
        body: data ? JSON.stringify(data) : undefined,
    });
    const text = await response.text();
    assert.equal(response.status, status, `${method} ${path}: ${text}`);
    return text && JSON.parse(text);
}
async function login(collection, identity) {
    return (await api(`/api/collections/${collection}/auth-with-password`, "POST", null, { identity, password })).token;
}
async function screen(page, name, node) {
    if (!out) return;
    const options = { path: join(out, `nova-workers-${name}.png`), animations: "disabled" };
    await (node || page).screenshot(options);
}
const source = (version) =>
    `exports.fetch = (req) => ({status: 200, body: {version: ${version}, path: req.path}});
exports.room = (input, env, state) => {
    const count = (state?.count ?? 0) + 1;
    return { state: { count }, result: { count } };
};`;
try {
    execFileSync(binary, [dir, "superuser", "upsert", email, password], { cwd: root });
    await boot();
    const admin = await login("_superusers", email);
    const userEmail = "workers-member@example.test";
    await api("/api/collections/users/records", "POST", admin, {
        email: userEmail,
        password,
        passwordConfirm: password,
    });
    const member = await login("users", userEmail);
    const users = await api("/api/collections/users", "GET", admin);
    browser = await chromium.launch({
        executablePath: process.env.CHROME_BIN || "/usr/bin/google-chrome",
        args: ["--no-sandbox"],
    });
    const page = await browser.newPage({ viewport: { width: 1366, height: 900 }, colorScheme: "dark" });
    page.setDefaultTimeout(6500);
    const pageErrors = [];
    page.on("pageerror", (error) => pageErrors.push(error.message));
    page.on("dialog", (dialog) => dialog.accept());
    await page.goto(url + "/_/#/studio/nova-workers");
    await page.waitForURL("**/#/login");
    await page.locator("#login_identity").fill(email);
    await page.locator("#login_pass").fill(password);
    await page.locator("form.auth-with-password-form button.next").click();
    await page.locator(".dashboard-header").waitFor();
    await page.goto(url + "/_/#/studio/nova-workers");
    await page.getByRole("heading", { name: "NovaWorkers", level: 1 }).waitFor();
    await page.getByLabel("Worker name", { exact: true }).fill("seat-map");
    await page.getByLabel("Request access").selectOption("authenticated");
    await page.getByLabel("Auth collection ID").fill(users.id);
    await page.getByLabel("Stateful rooms", { exact: true }).selectOption("shared");
    await page.getByLabel("Routes (JSON)").fill("[{\"method\":\"GET\",\"path\":\"/checkout\"}]");
    await page.getByRole("button", { name: "Create worker", exact: true }).click();
    await page.getByText("Worker created. Publish a release to continue.").waitFor();
    for (const [version, label] of [[1, "Seat map stable"], [2, "Seat map preview"]]) {
        await page.getByLabel("Release label").fill(label);
        await page.getByLabel("JavaScript source").fill(source(version));
        await page.getByRole("button", { name: "Publish immutable release" }).click();
        await page.getByText(`Published v${version}. Live traffic is unchanged.`).waitFor();
    }
    await page.getByLabel("Stable release").selectOption("1");
    await page.getByRole("button", { name: "Apply rollout" }).click();
    await page.getByText("Rollout applied.").waitFor();
    await page.getByLabel("Canary release").selectOption("2");
    await page.getByLabel("Canary traffic (%)").fill("5");
    await page.getByRole("button", { name: "Apply rollout" }).click();
    await page.getByText("Live: stable v1, with 5% sent to canary v2.").waitFor();
    const rolloutPanel = page.locator("section").filter({
        has: page.getByRole("heading", { name: "Worker rollouts", exact: true }),
    });
    await page.getByRole("button", { name: "Apply rollout" }).waitFor();
    await screen(page, "rollout", rolloutPanel);
    await screen(page, "desktop");
    await api(workerPath, "GET", null, null, 404);
    const first = await api(roomPath, "POST", member, { id: "first", command: "claim", expectedRevision: 0 });
    assert.equal(first.result.count, 1);
    const repeat = await api(roomPath, "POST", member, { id: "first", command: "claim", expectedRevision: 0 });
    assert.deepEqual(first, repeat);
    await page.getByRole("button", { name: "Load rooms" }).click();
    await page.getByRole("button", { name: "Inspect state" }).click();
    const state = page.getByLabel(/stadium state/);
    assert.equal(JSON.parse(await state.inputValue()).count, 1);
    await screen(
        page,
        "room",
        page.locator("section").filter({ has: page.getByRole("heading", { name: "Stateful rooms", exact: true }) }),
    );
    await stop("SIGKILL");
    await boot();
    const second = await api(roomPath, "POST", member, { id: "second", command: "claim", expectedRevision: 1 });
    assert.equal(second.result.count, 2);
    assert.equal(second.version, first.version);
    await page.getByRole("button", { name: "Roll back to v1", exact: true }).last().click();
    await page.getByText("Restored v1 for all new traffic.").waitFor();
    assert.deepEqual(await api(workerPath, "GET", member), { version: 1, path: "/checkout" });
    await page.getByRole("button", { name: "Load rooms" }).click();
    await page.getByRole("button", { name: "Inspect state" }).click();
    assert.equal(JSON.parse(await page.getByLabel(/stadium state/).inputValue()).count, 2);
    await page.setViewportSize({ width: 390, height: 844 });
    await page.getByRole("heading", { name: "Worker rollouts", exact: true }).scrollIntoViewIfNeeded();
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1), "mobile page overflows");
    await screen(page, "mobile");
    await page.getByRole("button", { name: "Delete room state" }).click();
    await page.getByText("Room state deleted.").waitFor();
    await page.getByText("No rooms have committed state.").waitFor();
    assert.deepEqual(pageErrors, []);
    console.log(
        "PASS NovaWorkers Studio: worker setup, immutable publish, 5% split, auth, state inspection, SIGKILL/restart, rollback, room deletion, desktop/mobile layout",
    );
} finally {
    await browser?.close();
    await stop();
    await rm(root, { recursive: true, force: true });
}
