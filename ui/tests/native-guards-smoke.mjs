import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { createHash, randomBytes } from "node:crypto";
import { once } from "node:events";
import { mkdir, mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { chromium } from "playwright-core";

const [arg, screenshots] = process.argv.slice(2);
if (!arg) throw Error("Usage: node ui/tests/native-guards-smoke.mjs NOVABASE_BINARY [SCREENSHOTS_DIR]");
const binary = resolve(arg);
const root = await mkdtemp(join(tmpdir(), "nb-native-guards-"));
const data = join(root, "data");
const publicDir = join(root, "public");
const email = "guards-admin@example.test";
const password = randomBytes(24).toString("hex");
const boot = createServer();
await new Promise((done) => boot.listen(0, "127.0.0.1", done));
const address = `127.0.0.1:${boot.address().port}`;
await new Promise((done) => boot.close(done));
const base = `http://${address}`;
const wait = (ms) => new Promise((done) => setTimeout(done, ms));
const sri = (content) => `sha256-${createHash("sha256").update(content).digest("base64")}`;
const good = "document.documentElement.dataset.approved = \"yes\";";
const unknown = "document.documentElement.dataset.unexpected = \"yes\";";
const external = "document.documentElement.dataset.pinned = \"yes\";";
let server, browser, auth;

async function request(method, path, body, status = 200, admin = true, type = "application/json") {
    const headers = admin && auth ? { authorization: auth.token } : {};
    if (body !== undefined) headers["content-type"] = type;
    const resp = await fetch(base + path, {
        method,
        headers,
        body: body === undefined || typeof body === "string" ? body : JSON.stringify(body),
    });
    const raw = await resp.text();
    assert.equal(resp.status, status, `${method} ${path}: ${raw}`);
    return raw ? JSON.parse(raw) : undefined;
}
async function start() {
    server = spawn(binary, [
        "serve",
        `--dir=${data}`,
        `--publicDir=${publicDir}`,
        "--hooksWatch=false",
        `--http=${address}`,
    ], { cwd: root, stdio: ["ignore", "pipe", "pipe"] });
    let logs = "";
    server.stdout.on("data", (v) => {
        logs += v;
    });
    server.stderr.on("data", (v) => {
        logs += v;
    });
    for (let i = 0; i < 100; i++) {
        if (server.exitCode !== null) throw Error(`Server exited: ${logs}`);
        try {
            if ((await fetch(`${base}/api/health`)).ok) return;
        } catch {}
        await wait(80);
    }
    throw Error(`Server did not start: ${logs}`);
}
async function stop() {
    if (server?.exitCode === null) {
        server.kill();
        await once(server, "exit");
    }
}
const panel = "/api/novabase";
try {
    await mkdir(publicDir, { recursive: true });
    await writeFile(join(publicDir, "asset.js"), external);
    await writeFile(
        join(publicDir, "index.html"),
        `<!doctype html><title>Checkout script fixture</title><html><body><script>${good}</script><script>${unknown}</script><script src="/asset.js"></script><button onclick="document.documentElement.dataset.handler='yes'">Button</button></body></html>`,
    );
    execFileSync(binary, ["superuser", "upsert", email, password, `--dir=${data}`], { cwd: root });
    await start();
    auth = await request("POST", "/api/collections/_superusers/auth-with-password", { identity: email, password });
    for (const endpoint of ["api-contract", "log-streams", "script-guard"]) {
        await request("GET", `${panel}/${endpoint}`, undefined, 401, false);
    }
    const target = "/api/collections/guard_orders/records";
    const collection = await request("POST", "/api/collections", {
        name: "guard_orders",
        type: "base",
        createRule: "",
        updateRule: "",
        listRule: "",
        fields: [{ type: "number", name: "quantity", onlyInt: true }],
    });
    const generated = await request("GET", `${panel}/api-contract/generated`);
    assert(generated.paths[target]);
    const spec = {
        openapi: "3.1.0",
        paths: {
            [target]: {
                post: {
                    requestBody: {
                        required: true,
                        content: { "application/json": { schema: { $ref: "#/components/schemas/Order" } } },
                    },
                },
            },
            [`${target}/{id}`]: {
                patch: {
                    requestBody: {
                        required: true,
                        content: {
                            "application/json": {
                                schema: { type: "object", properties: { quantity: { type: "integer" } } },
                            },
                        },
                    },
                },
            },
        },
        components: {
            schemas: {
                Order: {
                    type: "object",
                    required: ["quantity"],
                    additionalProperties: false,
                    properties: { quantity: { type: "integer", minimum: 1, maximum: 500 } },
                },
            },
        },
    };
    const policy = (mode) => ({ mode, document: spec });
    assert.equal((await request("POST", `${panel}/api-contract/preview`, policy("enforce"))).guardedOperations, 2);
    await request("PUT", `${panel}/api-contract`, policy("report"));
    const observed = await request("POST", target, { quantity: 0 });
    assert.equal(observed.quantity, 0);
    assert.equal((await request("GET", `${panel}/api-contract`)).violations, 1);
    await request("PUT", `${panel}/api-contract`, policy("enforce"));
    await request("POST", target, { quantity: "abc" }, 400);
    await request("POST", target, "{\"quantity\":5,\"quantity\":6}", 400);
    await request("POST", target, "{\"quantity\":6} trailing", 400);
    await request("POST", target, "quantity=1", 415, true, "application/x-www-form-urlencoded");
    await request("POST", `/api/collections/${collection.id}/records`, { quantity: "abc" }, 400);
    await request("POST", "/api/collections/GUARD_ORDERS/records", { quantity: "abc" }, 400);
    const accepted = await request("POST", target, { quantity: 6 });
    assert.equal(accepted.quantity, 6);
    await request("PATCH", `${target}/${accepted.id}`, { "quantity+": 3 }, 400);
    assert.equal((await request("GET", target)).totalItems, 2, "contract failures must not write records");
    const settings = await request("GET", "/api/settings");
    await request("PATCH", "/api/settings", {
        ...settings,
        batch: { ...settings.batch, enabled: true, maxRequests: 8 },
        logs: { ...settings.logs, maxDays: 1, minLevel: 0 },
    });
    await request(
        "POST",
        "/api/batch",
        { requests: [{ method: "POST", url: target, body: { quantity: "abc" } }] },
        400,
    );
    await request("POST", "/api/batch", {
        requests: [{ method: "PUT", url: target, body: { id: accepted.id, quantity: "abc" } }],
    }, 400);
    assert.equal(
        (await request("POST", "/api/batch", {
            requests: [{ method: "PUT", url: target, body: { id: accepted.id, quantity: 4 } }],
        }))[0].body.quantity,
        4,
    );
    assert.equal(
        (await request("POST", "/api/batch", { requests: [{ method: "POST", url: target, body: { quantity: 7 } }] }))[0]
            .body.quantity,
        7,
    );

    await request("PUT", `${panel}/log-streams/test-errors`, {
        enabled: true,
        destination: "https",
        endpoint: "https://logs.example.test/ingest",
        minLevel: 0,
    }, 400);
    await request("PUT", `${panel}/log-streams/test-errors`, {
        enabled: true,
        destination: "file",
        minLevel: 0,
        kind: "request",
        minStatus: 400,
    });
    await request("POST", `${target}?private=example@example.test`, { quantity: "demo-password" }, 400);
    await wait(3800);
    const shipped = await request("POST", `${panel}/log-streams/test-errors/run`);
    assert.equal(shipped.state, "delivered");
    const path = join(data, "log_streams", "test-errors");
    const files = await readdir(path);
    assert.equal(files.length, 1);
    const redacted = await readFile(join(path, files[0]), "utf8");
    assert(!/example@|demo-password|private=/.test(redacted));
    const shippedRows = redacted.trim().split("\n").map(JSON.parse);
    assert(shippedRows.some((r) => r.method === "POST" && r.status === 400 && r.capturedUtc.endsWith("Z")));
    assert(shippedRows.every((r) => r.kind === "request" && r.status >= 400));

    const approve = [{ integrity: sri(good) }, { source: "/asset.js", integrity: sri(external) }];
    await request("PUT", `${panel}/script-guard/public`, { mode: "report", approved: approve });
    const report = await fetch(`${base}/orders/checkout`);
    assert(!report.headers.has("content-security-policy"));
    assert((await report.text()).includes(unknown));
    const inv = (await request("GET", `${panel}/script-guard/public`)).pages[0];
    assert.equal(inv.page, "index.html");
    assert.equal(inv.details.scriptCount, 3);
    assert.equal(inv.details.inlineHandlers, 1);
    assert(inv.details.scripts.some((item) => item.digest === sri(unknown) && !item.approved));
    await request("PUT", `${panel}/script-guard/public`, { mode: "enforce", approved: approve });
    const response = await fetch(`${base}/orders/checkout`, { headers: { range: "bytes=0-5", "if-none-match": "*" } });
    assert.equal(response.status, 200);
    assert.equal(response.headers.get("cache-control"), "no-store");
    assert(response.headers.get("content-security-policy").includes("script-src 'nonce-"));
    const head = await fetch(`${base}/orders/checkout`, { method: "HEAD" });
    assert.notEqual(head.headers.get("content-security-policy"), response.headers.get("content-security-policy"));
    browser = await chromium.launch({
        executablePath: process.env.CHROME_BIN || "/usr/bin/google-chrome",
        args: ["--no-sandbox"],
    });
    const page = await browser.newPage({ viewport: { width: 1360, height: 1000 } });
    await page.route("**/*", (route) => route.continue()); // disable HTTP caching for asset updates
    await page.goto(`${base}/orders/checkout`);
    await page.getByRole("button", { name: "Button" }).click();
    const ran = () =>
        page.evaluate(
            () => [
                document.documentElement.dataset.approved,
                document.documentElement.dataset.pinned,
                document.documentElement.dataset.unexpected,
                document.documentElement.dataset.handler,
            ],
        );
    assert.deepEqual(await ran(), ["yes", "yes", undefined, undefined]);
    await writeFile(join(publicDir, "asset.js"), "document.documentElement.dataset.pinned = \"changed\";");
    await page.reload();
    assert.deepEqual(await ran(), ["yes", undefined, undefined, undefined]);
    await stop();
    await start();
    assert.equal((await request("GET", `${panel}/api-contract`)).mode, "enforce");
    assert.equal((await request("GET", `${panel}/script-guard/public`)).policy.mode, "enforce");
    assert.equal((await request("GET", `${panel}/log-streams`)).streams[0].cursor, shipped.cursor);

    if (screenshots) await mkdir(screenshots, { recursive: true });
    const errors = [];
    page.on("pageerror", (err) => errors.push(err.message));
    page.setDefaultTimeout(7000);
    await page.goto(`${base}/_/#/studio/native-guards`);
    await page.waitForURL("**/#/login");
    await page.locator("#login_identity").fill(email);
    await page.locator("#login_pass").fill(password);
    await page.locator("form.auth-with-password-form button.next").click();
    await page.locator(".dashboard-header").waitFor();
    await page.goto(`${base}/_/#/studio/native-guards`);
    try {
        await page.getByText("test-errors", { exact: true }).waitFor();
    } catch (err) {
        console.error(page.url(), errors, await page.locator("body").innerText());
        throw err;
    }
    if (screenshots) await page.screenshot({ path: join(screenshots, "log-streams-desktop.png") });
    await page.getByRole("button", { name: "API Contract Guard", exact: true }).click();
    await page.getByRole("button", { name: "Preview coverage" }).click();
    await page.getByText(`POST ${target}`, { exact: true }).waitFor();
    if (screenshots) await page.screenshot({ path: join(screenshots, "api-contract-desktop.png") });
    await page.getByRole("button", { name: "Script Guard", exact: true }).click();
    await page.getByText("index.html", { exact: true }).waitFor();
    assert.equal(await page.getByText("Unexpected", { exact: true }).count(), 1);
    if (screenshots) await page.screenshot({ path: join(screenshots, "script-guard-desktop.png") });
    await page.setViewportSize({ width: 390, height: 844 });
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1));
    await page.getByRole("button", { name: "Save script policy" }).scrollIntoViewIfNeeded();
    assert(await page.getByRole("button", { name: "Save script policy" }).isVisible());
    if (screenshots) await page.screenshot({ path: join(screenshots, "script-guard-mobile.png") });
    assert.deepEqual(errors, []);
    console.log(
        "PASS native guards: API report/enforce, aliases, modifiers, batch and restart; Log Streams filtering and redaction; Script Guard SPA inventory, CSP, SRI, restart; desktop/mobile Studio.",
    );
} finally {
    if (browser) await browser.close();
    await stop();
    await rm(root, { recursive: true, force: true });
}
