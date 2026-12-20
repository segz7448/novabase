import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { randomBytes, randomUUID } from "node:crypto";
import { once } from "node:events";
import { closeSync, openSync } from "node:fs";
import { copyFile, mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { chromium } from "playwright-core";

const [binaryArg, out] = process.argv.slice(2);
if (!binaryArg) throw new Error("Run with the freshly built NovaBase binary and optional screenshot directory");
const binary = resolve(binaryArg), root = await mkdtemp(join(tmpdir(), "nb-realtime-test-"));
if (out) await mkdir(out, { recursive: true });
const probe = createServer();
await new Promise(resolve => probe.listen(0, "127.0.0.1", resolve));
const port = probe.address().port;
await new Promise(resolve => probe.close(resolve));
const origin = `http://127.0.0.1:${port}`,
    db = join(root, "data"),
    pub = join(root, "public"),
    fns = join(root, "functions");
const env = {
    ...process.env,
    NOVABASE_OFFLINE_SYNC: "orders:owner,title,score,status;receipts:owner,title,score,status",
};
const adminEmail = "studio@example.test",
    pass = "Test1-" + randomBytes(20).toString("hex"),
    log = join(root, "server.log");
let server, browser, admin, actor, peer, orderCollection;
const pause = ms => new Promise(resolve => setTimeout(resolve, ms));
const until = async (check, message, limit = 12000) => {
    const deadline = Date.now() + limit;
    while (Date.now() < deadline) {
        const result = await check();
        if (result) return result;
        await pause(100);
    }
    throw new Error(message);
};
const req = async (method, path, body, who, status = 200, headers = {}) => {
    const res = await fetch(origin + path, {
        method,
        headers: { "Content-Type": "application/json", ...(who ? { Authorization: who.token } : {}), ...headers },
        body: body === undefined ? undefined : JSON.stringify(body),
        signal: AbortSignal.timeout(7000),
    });
    const text = await res.text();
    assert.equal(res.status, status, `${method} ${path}: ${text}`);
    return text ? JSON.parse(text) : undefined;
};
const auth = (collection, identity) =>
    req("POST", `/api/collections/${collection}/auth-with-password`, { identity, password: pass });
async function start() {
    const fd = openSync(log, "a");
    server = spawn(binary, [
        `--dir=${db}`,
        "serve",
        "--hooksWatch=false",
        `--functionsDir=${fns}`,
        `--publicDir=${pub}`,
        `--http=127.0.0.1:${port}`,
    ], { env, cwd: root, stdio: ["ignore", fd, fd] });
    closeSync(fd);
    await until(
        async () => {
            try {
                return (await fetch(origin + "/api/health")).ok;
            } catch {
                return false;
            }
        },
        "server startup",
        14000,
    );
}
async function stop(signal = "SIGTERM") {
    if (server?.exitCode === null && server?.signalCode === null) {
        const exited = once(server, "exit");
        server.kill(signal);
        await exited;
    }
}
const saveShot = async (page, name, omit) => {
    if (out) {
        await page.screenshot({
            path: join(out, `${name}.png`),
            animations: "disabled",
            ...(omit ? { mask: [page.locator(omit)] } : {}),
        });
    }
};
const record = (c, id = "") => `/api/collections/${c}/records${id ? "/" + id : ""}`;
const sync = (c, id) => `/api/novabase/sync/${c}/${id}`;
const atomic = (id, operations, who = actor, status = 200) =>
    req("POST", "/api/novabase/sync/change-sets", { id, operations }, who, status);
const fields = [{ name: "owner", type: "text", required: true }, { name: "title", type: "text", required: true }, {
    name: "score",
    type: "number",
}, { name: "status", type: "text" }];
const rule = "@request.auth.id != \"\" && owner = @request.auth.id";
const messages = [];
try {
    await mkdir(pub);
    await mkdir(fns);
    await copyFile(
        new URL("../node_modules/novabase/dist/pocketbase.es.mjs", import.meta.url),
        join(pub, "client.mjs"),
    );
    await writeFile(
        join(pub, "fixture.html"),
        `<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>NovaBase realtime test app</title><style>body{margin:0;color:#eef3fc;background:#111b2c;font:17px system-ui}main{max-width:710px;margin:36px auto;padding:0 24px}header,article,aside{border:1px solid #45617f;border-radius:12px;background:#192b42;padding:16px 22px;margin:14px 0}h1,h2{margin:5px 0 12px}p,li{line-height:1.5}aside{background:#163947}a{color:#9df1ff}button{font:inherit;margin-left:12px;background:#263e60;color:white;border:1px solid #7cabc8;border-radius:7px;padding:5px 10px}.note{color:#afc6dc}</style><main><header><h1>Realtime field test</h1><p class="note">NovaBase · isolated loopback server · synthetic accounts and records</p></header><article><h2 id="headline">Connecting</h2><ul id="results"></ul></article><div id="campaign"></div></main></html>`,
    );
    execFileSync(binary, [`--dir=${db}`, "superuser", "upsert", adminEmail, pass], { cwd: root, env, stdio: "pipe" });
    await start();
    admin = await auth("_superusers", adminEmail);
    for (const who of ["field", "peer"]) {
        const email = who + "@example.test";
        await req("POST", record("users"), { email, password: pass, passwordConfirm: pass, name: who }, admin);
    }
    actor = await auth("users", "field@example.test");
    peer = await auth("users", "peer@example.test");
    for (const name of ["orders", "receipts"]) {
        const col = await req("POST", "/api/collections", {
            name,
            type: "base",
            fields,
            listRule: rule,
            viewRule: rule,
            createRule: "@request.auth.id != \"\" && @request.body.owner = @request.auth.id",
            updateRule: rule + " && @request.body.owner:changed = false",
            deleteRule: rule,
        }, admin);
        if (name === "orders") orderCollection = col.id;
    }
    const add = (title, score, who = actor) =>
        req("POST", record("orders"), { owner: who.record.id, title, score, status: "open" }, who);
    const a = await add("Order A", 10),
        b = await add("Order B", 20),
        c = await add("Order C", 20),
        hidden = await add("Private fourth order", 99, peer);
    browser = await chromium.launch({
        executablePath: process.env.CHROME_BIN || "/usr/bin/google-chrome",
        args: ["--no-sandbox", "--disable-dev-shm-usage"],
    });
    const context = await browser.newContext({ viewport: { width: 840, height: 710 } }), page = await context.newPage();
    page.on("pageerror", err => messages.push(err.message));
    await page.goto(origin + "/fixture.html");
    await page.evaluate(async ({ actor, peer, origin }) => {
        const { default: PB, BaseAuthStore } = await import("/client.mjs");
        window.make = (account) => {
            const pb = new PB(origin, new BaseAuthStore());
            if (account) pb.authStore.save(account.token, account.record);
            return pb;
        };
        window.pb = make(actor);
        window.peer = make(peer);
        window.paint = (title, rows) => {
            document.querySelector("#headline").textContent = title;
            document.querySelector("#results").replaceChildren(
                ...rows.map(text => Object.assign(document.createElement("li"), { textContent: text })),
            );
        };
    }, { actor, peer, origin });
    // 2. Ordered authoritative window is stable even across ties and rows
    // entering/leaving the boundary; unauthorized rows do not enter the list.
    await page.evaluate(async () => {
        const { novaBaseLiveQuery } = await import("/_/novabase/livequery.mjs");
        window.closeTop = await novaBaseLiveQuery(pb).subscribeList("orders", "status='open'", (items, deltas) => {
            window.nbTop = items.map(v => v.id);
            window.deltas = deltas;
            paint(
                "Live Top 2",
                items.map(r => `${r.title} · score ${r.score}`).concat(deltas.map(d => `${d.type} · ${d.id}`)),
            );
        }, { sort: "-score", limit: 2 });
    });
    assert.deepEqual(await page.evaluate(() => window.nbTop), [b.id, c.id].sort());
    await req("PATCH", record("orders", a.id), { score: 30 }, actor);
    await page.waitForFunction(id => window.nbTop[0] === id, a.id);
    assert((await page.evaluate(() => window.deltas)).some(d => d.type === "add" && d.id === a.id));
    await req("PATCH", record("orders", a.id), { status: "closed" }, actor);
    await page.waitForFunction(id => window.nbTop.length === 2 && !window.nbTop.includes(id), a.id);
    assert.deepEqual(await page.evaluate(() => window.nbTop), [b.id, c.id].sort());
    await saveShot(page, "01-live-top-two");
    await context.setOffline(true);
    await req("PATCH", record("orders", b.id), { score: 29 }, actor);
    await context.setOffline(false);
    await page.waitForFunction(id => window.nbTop[0] === id, b.id, { timeout: 10000 });
    await page.evaluate(() => closeTop());
    console.log("PASS live list: tied order, boundary enter/leave, refill, deltas and owner isolation");
    // 3. Foreground invalidation stages, never activates by itself.
    const cfg = "/api/novabase/rc/config/checkout";
    await req("PUT", cfg, { value: { banner: "Spring" } }, admin);
    await page.evaluate(async () => {
        const { novaBaseRemoteConfig } = await import("/_/novabase/remoteconfig.mjs");
        window.rc = novaBaseRemoteConfig({ client: make() }).watch("checkout", v => {
            paint("Remote Config update staged", [
                `Active: ${rc.current().value.banner}`,
                `Available: ${v.value.banner} (version ${v.version})`,
                "The app chooses when to activate.",
            ]);
        }, { fallback: { banner: "Default" } });
        await rc.ready;
    });
    await page.waitForFunction(() => rc.pending()?.version === 1);
    assert.equal(await page.evaluate(() => rc.current().value.banner), "Default");
    assert(await page.evaluate(() => rc.activate(1)));
    await req("PUT", cfg, { value: { banner: "Summer" } }, admin);
    await page.waitForFunction(() => rc.pending()?.version === 2);
    await saveShot(page, "02-config-staged");
    await context.setOffline(true);
    await req("POST", cfg + "/rollback", { version: 1 }, admin);
    await context.setOffline(false);
    await page.waitForFunction(() => rc.pending()?.version === 3, null, { timeout: 10000 });
    assert(await page.evaluate(() => !rc.activate(2) && rc.activate(3) && rc.current().value.banner === "Spring"));
    await page.evaluate(() => rc.stop());
    console.log(
        "PASS Remote Config: staged publish, explicit activation, stale activation rejected, missed rollback recovered",
    );
    // 8. Invalid authorization and stale revisions roll back every operation.
    const receipt = await req("POST", record("receipts"), {
        owner: actor.record.id,
        title: "Transfer pending",
        score: 0,
    }, actor);
    const rev = async (c, id, who = actor) => (await req("GET", sync(c, id), undefined, who)).revision;
    const aRev = await rev("orders", a.id), receiptRev = await rev("receipts", receipt.id);
    const edit = { kind: "update", collection: "orders", id: a.id, revision: aRev, values: { score: 35 } };
    await atomic(
        randomUUID(),
        [edit, { ...edit, id: hidden.id, revision: await rev("orders", hidden.id, peer) }],
        actor,
        404,
    );
    assert.equal((await req("GET", record("orders", a.id), undefined, actor)).score, 30);
    // Ensure a failed set also rolls back enqueue from an earlier matching operation.
    await req("PUT", "/api/novabase/record-triggers/rollback-probe", {
        event: "update",
        collection: orderCollection,
        field: "score",
        equals: "35",
        function: "not_deployed",
        enabled: true,
    }, admin);
    const stale = await atomic(
        randomUUID(),
        [edit, {
            kind: "update",
            collection: "receipts",
            id: receipt.id,
            revision: "0".repeat(32),
            values: { title: "Never committed" },
        }],
        actor,
        409,
    );
    assert.deepEqual(stale, { code: "revision_conflict", operation: 1 });
    assert.equal((await req("GET", record("orders", a.id), undefined, actor)).score, 30);
    const batchId = randomUUID();
    const ops = [{ ...edit, values: { score: 42 } }, {
        kind: "update",
        collection: "receipts",
        id: receipt.id,
        revision: receiptRev,
        values: { title: "Transfer posted" },
    }];
    assert.equal((await atomic(batchId, ops)).replayed, false);
    await stop();
    await start();
    assert.equal((await atomic(batchId, ops)).replayed, true);
    assert.equal((await atomic(batchId, [{ ...ops[0], values: { score: 66 } }, ops[1]], actor, 409)).code, "id_reused");
    assert.equal((await req("GET", record("orders", a.id), undefined, actor)).score, 42);
    assert.equal((await req("GET", record("receipts", receipt.id), undefined, actor)).title, "Transfer posted");
    assert.equal((await req("GET", "/api/novabase/record-triggers/history", undefined, admin)).items.length, 0);
    console.log(
        "PASS atomic changes: two collections, stale and unauthorized rollback, durable acknowledgment after restart, rolled-back trigger absent",
    );
    // 1. Real browser goes offline, restarts the watch, and reconciles.
    await page.evaluate(async () => {
        const { OfflineCollection } = await import("/_/novabase/offline.mjs");
        window.openWatch = () => {
            window.store = new OfflineCollection({
                authCollectionId: pb.authStore.record.collectionId,
                accountId: pb.authStore.record.id,
                collection: "orders",
                getToken: () => pb.authStore.token,
            });
            window.closeWatch = store.watch(pb, s => {
                window.snapshot = s;
                paint(`Watch: ${s.source}`, s.items.map(r => `${r.values.title ?? r.id} · ${r.status}`));
            });
        };
        openWatch();
    });
    await page.waitForFunction(() => window.snapshot?.items?.filter(v => v.status === "confirmed").length === 3);
    await context.setOffline(true);
    await page.evaluate(
        ({ a, b }) =>
            Promise.all([
                store.update(a, { title: "Edited in a tunnel" }),
                store.update(b, { title: "My local change" }),
            ]),
        { a: a.id, b: b.id },
    );
    await page.waitForFunction(() => snapshot?.items?.filter(v => v.status === "pending").length === 2);
    await page.evaluate(async () => {
        await closeWatch();
        openWatch();
    });
    await page.waitForFunction(() =>
        snapshot?.source === "cache" && snapshot.items.filter(v => v.status === "pending").length === 2
    );
    await saveShot(page, "03-watch-offline");
    await req("PATCH", record("orders", b.id), { title: "Changed on another device" }, actor);
    await context.setOffline(false);
    await page.waitForFunction(() =>
        snapshot?.source === "server" && snapshot.items.some(v => v.status === "conflict")
        && snapshot.items.some(v => v.status === "confirmed" && v.values.title === "Edited in a tunnel")
    );
    await saveShot(page, "04-watch-reconciled");
    await page.evaluate(({ peer }) => pb.authStore.save(peer.token, peer.record), { peer });
    await page.waitForFunction(() => snapshot?.source === "signed-out" && snapshot.items.length === 0);
    await page.evaluate(({ actor }) => pb.authStore.save(actor.token, actor.record), { actor });
    console.log(
        "PASS offline watch: immediate pending, persisted watch restart, reconnect confirmed/conflict, account switch clears visible rows",
    );
    await page.evaluate(() => {
        openWatch();
        return closeWatch();
    });
    const latest = await rev("orders", a.id);
    await context.setOffline(true);
    const group = await page.evaluate(async ({ id, r, owner }) => {
        const group = await store.queueChangeSet([{
            kind: "update",
            id,
            revision: r,
            values: { title: "Grouped stock move" },
        }, {
            kind: "create",
            collection: "receipts",
            id: "fieldreceipt001",
            values: { title: "Grouped stock receipt", owner },
        }]);
        openWatch();
        return group.id;
    }, { id: a.id, r: latest, owner: actor.record.id });
    await page.waitForFunction(id => snapshot?.changes.some(c => c.group === id && c.status === "pending"), group);
    await page.evaluate(() => closeWatch());
    await context.setOffline(false);
    let lost = false;
    const route = "**/api/novabase/sync/change-sets";
    await page.route(route, async r => {
        const body = r.request().postDataJSON();
        if (body?.id === group && !lost) {
            const delivered = await r.fetch();
            assert.equal(delivered.status(), 200);
            lost = true;
            await r.abort();
        } else await r.continue();
    });
    assert(
        await page.evaluate(async () => {
            try {
                await store.sync();
                return false;
            } catch {
                return true;
            }
        }),
    );
    assert(lost);
    assert.equal(
        (await req("GET", record("receipts", "fieldreceipt001"), undefined, actor)).title,
        "Grouped stock receipt",
    );
    await page.unroute(route);
    await stop();
    await start();
    const recovered = await page.evaluate(() => store.sync());
    assert.equal(recovered.groupsApplied, 1);
    assert.equal((await req("GET", record("orders", a.id), undefined, actor)).title, "Grouped stock move");
    assert.equal((await req("GET", record("receipts"), undefined, actor)).totalItems, 2);
    await page.evaluate(() =>
        paint("Atomic outbox: ACK recovered", [
            "Stock move confirmed",
            "Transfer receipt confirmed",
            "One set, one commit, even after the browser lost the reply.",
        ])
    );
    await saveShot(page, "09-atomic-ack-recovered");
    console.log(
        "PASS browser atomic outbox: offline group survives reopen, transport drops a committed acknowledgment, same group safely replays after server restart",
    );

    // 4. Current room permissions, last-device departure and leases.
    await req("POST", record("_nb_presence_rooms"), { name: "desk", access_rule: "@request.auth.id != \"\"" }, admin);
    const pr = "/api/novabase/presence";
    await req("PUT", pr + "/last-seen", { enabled: true }, actor, 204);
    const ids = await page.evaluate(async ({ actor }) => {
        window.c1 = make(actor);
        window.c2 = make(actor);
        await Promise.all([
            c1.realtime.subscribe("novabase/presence/desk", () => {}),
            c2.realtime.subscribe("novabase/presence/desk", () => {}),
        ]);
        return [c1.realtime.clientId, c2.realtime.clientId];
    }, { actor });
    const lease = { clientId: ids[0], kind: "lock", resource: "canvas" };
    await req("PUT", pr + "/desk/leases", lease, actor);
    await req("PUT", pr + "/desk/leases", { ...lease, clientId: ids[1] }, actor, 409);
    await req("PUT", pr + "/desk/leases", lease, peer, 403);
    assert.equal((await req("GET", pr + "/desk/leases/lock/canvas", undefined, peer)).items.length, 1);
    const last = pr + "/desk/last-seen/users/" + actor.record.id;
    await page.evaluate(() => c1.realtime.unsubscribe());
    await until(
        async () => (await req("GET", pr + "/desk", undefined, peer)).users[0]?.connections === 1,
        "one of two presence connections did not close",
    );
    await req("GET", last, undefined, peer, 404);
    await page.evaluate(() => c2.realtime.unsubscribe());
    await until(async () => {
        const r = await fetch(origin + last, { headers: { Authorization: peer.token } });
        return r.ok && (await r.json()).online === false;
    }, "no final last-seen departure");
    await req("PUT", pr + "/last-seen", { enabled: false }, actor, 204);
    await req("GET", last, undefined, peer, 404);
    await req("PUT", pr + "/last-seen", { enabled: true }, actor, 204);
    const stranded = await page.evaluate(async ({ actor }) => {
        window.c3 = make(actor);
        await c3.realtime.subscribe("novabase/presence/desk", () => {});
        return c3.realtime.clientId;
    }, { actor });
    await req("PUT", pr + "/desk/leases", { ...lease, clientId: stranded, resource: "restart-lock" }, actor);
    await stop("SIGKILL");
    await page.evaluate(() => c3.realtime.unsubscribe());
    await start();
    assert.equal((await req("GET", pr + "/desk/leases/lock/restart-lock", undefined, peer)).items.length, 0);
    assert.equal((await req("GET", last, undefined, peer)).online, false);
    console.log(
        "PASS presence: cross-account lease denied, second device preserves online state, consented last-seen survives restart and boot clears stranded locks",
    );
    // 5. Functions retry from the queue and workflows are started once.
    const trigger = "/api/novabase/record-triggers";
    await req("PUT", trigger + "/fulfill", {
        event: "update",
        collection: orderCollection,
        field: "status",
        equals: "paid",
        became: true,
        function: "fulfill",
        enabled: true,
        maxAttempts: 5,
    }, admin);
    await req("PUT", trigger + "/audit", {
        event: "update",
        collection: orderCollection,
        field: "status",
        equals: "paid",
        became: true,
        workflow: { name: "audit-order", steps: [{ name: "pause", kind: "wait", seconds: 1 }] },
        enabled: true,
    }, admin);
    await req("PATCH", record("orders", c.id), { status: "paid" }, actor);
    const prior = await until(
        async () =>
            (await req("GET", trigger + "/history", undefined, admin)).items.find(r =>
                r.bindingId === "fulfill" && r.outcome === "retry"
            ),
        "function missing retry",
    );
    await stop();
    await writeFile(
        join(fns, "fulfill.js"),
        "// @auth none\n(ctx) => ({status:ctx.body.eventId && ctx.body.recordId ? 200 : 500})\n",
    );
    await start();
    await until(
        async () =>
            (await req("GET", trigger + "/history", undefined, admin)).items.find(r =>
                r.eventId === prior.eventId && r.attempt > prior.attempt && r.outcome === "delivered"
            ),
        "function retry did not survive restart",
        18000,
    );
    await req("PATCH", record("orders", c.id), { title: "Paid order edited" }, actor);
    const runs = await until(async () => {
        const r = await req("GET", "/api/novabase/workflows", undefined, admin);
        return JSON.stringify(r).includes("audit-order") && r;
    }, "no workflow run");
    assert.equal(JSON.stringify(runs).split("audit-order").length, 2);
    assert(
        !(await req("GET", trigger + "/history", undefined, admin)).items.some(r => r.bindingId === "rollback-probe"),
    );
    console.log(
        "PASS local triggers: transition-only matching, rollback isolation, stable retry ID across process restart, local workflow start",
    );
    // 6. An actual visible browser banner and server-verified receipts.
    await req("PUT", "/api/novabase/foreground/campaigns/first-transfer", {
        event: "transfer.first",
        conversionEvent: "help.completed",
        collection: actor.record.collectionId,
        audienceRule: `id = '${actor.record.id}'`,
        cap: 1,
        startsMs: Date.now() - 60000,
        endsMs: Date.now() + 600000,
        enabled: true,
        content: {
            title: "First transfer complete",
            body: "Learn how to check your transfer receipt.",
            link: "/fixture.html#help",
            style: "banner",
        },
    }, admin);
    await page.evaluate(async () => {
        const { novaBaseForeground, mountForegroundCard } = await import("/_/novabase/foreground.mjs");
        window.campaign = novaBaseForeground(pb);
        await campaign.event("transfer.first", {
            render: (content, clicked) => mountForegroundCard(document.querySelector("#campaign"), content, clicked),
        });
        paint("Foreground campaign preview", ["The banner below came from the live campaign endpoint."]);
    });
    await page.getByText("First transfer complete").waitFor();
    await saveShot(page, "05-foreground-banner");
    await page.getByRole("link", { name: "Learn more" }).click();
    await page.evaluate(() => campaign.event("help.completed"));
    assert.equal(await page.evaluate(() => campaign.event("transfer.first")), null);
    assert.equal(
        (await req("POST", "/api/novabase/foreground/event", { event: "transfer.first", id: randomUUID() }, peer))
            .message,
        null,
    );
    await req("PUT", "/api/novabase/foreground/opt-out", { optOut: true }, actor, 204);
    assert.equal(await page.evaluate(() => campaign.event("transfer.first")), null);
    await until(async () => {
        const { items } = await req("GET", "/api/novabase/foreground/campaigns", undefined, admin);
        return items[0].clicks === 1 && items[0].conversions === 1 && items[0].impressions === 1;
    }, "missing campaign receipts");
    console.log(
        "PASS campaign: real browser display, click and conversion, audience isolation, display cap and opt-out",
    );
    // 7. Studio receives a real debug event and existing Monitor records a
    // release-specific transition and durable notification once.
    const studio = await context.newPage();
    studio.on("pageerror", e => messages.push(e.message));
    await studio.goto(origin + "/_/#/login");
    await studio.locator("#login_identity").fill(adminEmail);
    await studio.locator("#login_pass").fill(pass);
    await studio.locator("form.auth-with-password-form button.next").click();
    await studio.waitForURL("**/#/novabase");
    await studio.evaluate(() => location.hash = "#/studio/local-triggers");
    await studio.getByText("Attempt history", { exact: true }).waitFor();
    await studio.getByText(prior.eventId, { exact: true }).first().scrollIntoViewIfNeeded();
    await saveShot(studio, "06-local-trigger-retry");
    await studio.evaluate(() => location.hash = "#/studio/foreground-campaigns");
    await studio.getByText("1 impression", { exact: true }).scrollIntoViewIfNeeded();
    await saveShot(studio, "07-studio-campaign-results");
    await studio.evaluate(() => location.hash = "#/studio/live-telemetry");
    await studio.getByRole("button", { name: "Create debug session" }).click();
    await studio.locator("[aria-label=\"Debug token\"]").waitFor();
    const token = await studio.locator("[aria-label=\"Debug token\"]").inputValue();
    await page.evaluate(async token => {
        const { novaBaseDebugTelemetry } = await import("/_/novabase/telemetry.mjs");
        await novaBaseDebugTelemetry(token)("transfer.receipt.viewed");
    }, token);
    await studio.getByText("transfer.receipt.viewed", { exact: true }).waitFor();
    await saveShot(studio, "08-studio-live-telemetry");
    await studio.getByRole("button", { name: "Stop session" }).click();
    await req("POST", "/api/novabase/telemetry/debug", { event: "after.expiry" }, undefined, 403, {
        "X-NovaBase-Debug": token,
    });
    const mon = await req("POST", record("_nb_log_monitors"), {
        name: "Storefront release crashes",
        metric: "client_crash_count",
        client_app: "storefront",
        client_version: "1.2.0",
        threshold: 2,
        window_minutes: 5,
        enabled: true,
    }, admin);
    await req("POST", record("_nb_log_monitors"), {
        name: "Storefront reopened errors",
        metric: "client_crash_regressions",
        client_app: "storefront",
        client_version: "1.2.0",
        threshold: 1,
        window_minutes: 5,
        enabled: true,
    }, admin);
    const crash = "/api/novabase/crash";
    const first = await req(
        "POST",
        crash + "/report",
        { message: "Receipt page could not render", app: "storefront", version: "1.2.0" },
        actor,
        201,
    );
    await req(
        "POST",
        crash + "/report",
        { message: "Noise from different release", app: "storefront", version: "1.1.9" },
        actor,
        201,
    );
    await req("PATCH", crash + "/groups/" + first.group, { status: "resolved" }, admin);
    await req(
        "POST",
        crash + "/report",
        { message: "Receipt page could not render", app: "storefront", version: "1.2.0" },
        actor,
        201,
    );
    const monitors = "/api/novabase/log-monitors";
    for (let i = 0; i < 2; i++) await req("POST", monitors + "/evaluate", undefined, admin);
    const monitor = await req("GET", record("_nb_log_monitors", mon.id), undefined, admin);
    assert.equal(monitor.last_value, 2);
    assert.equal(monitor.state, "firing");
    const notices = await req("GET", monitors + "/notifications", undefined, admin);
    assert.equal(notices.notifications.filter(n => n.monitorId === mon.id && n.transition === "firing").length, 1);
    assert.equal(notices.notifications.length, 2);
    await studio.evaluate(() => location.hash = "#/studio/observability");
    await studio.getByText("Storefront release crashes", { exact: true }).first().scrollIntoViewIfNeeded();
    await saveShot(studio, "10-release-crash-alert");
    console.log(
        "PASS telemetry: real Studio stream, revoked debug capability, release count/reopen alerts, deduped firing history",
    );
    assert.deepEqual(messages, []);
} catch (e) {
    console.error((await readFile(log, "utf8").catch(() => "")).split("\n").slice(-35).join("\n"));
    throw e;
} finally {
    await browser?.close();
    await stop();
    await rm(root, { recursive: true, force: true });
}
