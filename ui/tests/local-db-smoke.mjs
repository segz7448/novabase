// The browser database against a real server: SQL offline, atomic batches,
// persistence, single ownership, a killed browser mid-write, and removal.
import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { randomBytes } from "node:crypto";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { chromium } from "playwright-core";

const [binaryArg] = process.argv.slice(2);
if (!binaryArg) throw new Error("Usage: node tests/local-db-smoke.mjs /path/to/novabase");
const binary = resolve(binaryArg);
const probe = createServer();
await new Promise(r => probe.listen(0, "127.0.0.1", r));
const port = probe.address().port;
await new Promise(r => probe.close(r));
const url = `http://127.0.0.1:${port}`;
const root = await mkdtemp(join(tmpdir(), "nb-local-db-"));
const data = join(root, "data"), site = join(root, "site"), profile = join(root, "profile");
await mkdir(site);
await writeFile(join(site, "app.html"), "<!doctype html><meta charset=utf-8><title>local db</title>");
const env = { ...process.env, NOVABASE_OFFLINE_SYNC: "notes:title,body,stars" };
const email = "local-db@example.test", password = randomBytes(24).toString("hex");
execFileSync(binary, ["superuser", "upsert", email, password, "--dir", data], { env, stdio: "pipe" });
const server = spawn(binary, [
    "serve",
    "--dir",
    data,
    "--http",
    `127.0.0.1:${port}`,
    "--publicDir",
    site,
    "--hooksWatch=false",
], { env, stdio: "ignore" });
let context;
const api = async (path, body, token = "") => {
    const res = await fetch(url + path, {
        method: body ? "POST" : "GET",
        headers: { "Content-Type": "application/json", Authorization: token },
        body: body && JSON.stringify(body),
    });
    assert(res.ok, `${path}: ${res.status}`);
    return res.json();
};
const launch = async () => {
    context = await chromium.launchPersistentContext(profile, {
        headless: true,
        executablePath: process.env.CHROME_BIN || "/usr/bin/google-chrome",
        args: ["--no-sandbox"],
    });
    const page = await context.newPage();
    await page.goto(url + "/app.html");
    return page;
};
const open = (page) =>
    page.evaluate(async () => {
        const { LocalDatabase } = await import("/_/novabase/local-db.mjs");
        window.LocalDatabase = LocalDatabase;
        window.db = await LocalDatabase.open({ name: "smoke-account" });
        return { persistent: db.persistent, version: db.version };
    });
try {
    for (let i = 0;; i++) {
        try {
            await api("/api/health");
            break;
        } catch (error) {
            if (i > 80) throw error;
            await new Promise(r => setTimeout(r, 100));
        }
    }
    const auth = await api("/api/collections/_superusers/auth-with-password", { identity: email, password });
    await api("/api/collections", {
        name: "notes",
        type: "base",
        fields: [
            { name: "title", type: "text" },
            { name: "body", type: "text" },
            { name: "stars", type: "number" },
        ],
    }, auth.token);
    for (const [title, stars] of [["alpha", 2], ["beta", 5]]) {
        await api("/api/collections/notes/records", { title, body: "synthetic " + title, stars }, auth.token);
    }

    let page = await launch();
    const info = await open(page);
    assert.equal(info.persistent, true);
    await page.evaluate(async ({ token, record }) => {
        const { OfflineCollection } = await import("/_/novabase/offline.mjs");
        const notes = new OfflineCollection({
            collection: "notes",
            authCollectionId: record.collectionId,
            accountId: record.id,
            getToken: () => token,
        });
        await notes.sync();
        await db.mirror("notes", await notes.list());
        await db.exec("CREATE TABLE tags(title TEXT PRIMARY KEY, tag TEXT NOT NULL)");
        await db.exec("INSERT INTO tags VALUES (?, ?)", ["beta", "keep"]);
        await db.exec("CREATE VIRTUAL TABLE search USING fts5(id UNINDEXED, body)");
        await db.exec("INSERT INTO search SELECT id, body FROM notes");
    }, auth);

    await context.setOffline(true);
    const offline = await page.evaluate(async () => {
        const joined = await db.exec("SELECT n.title, n.stars, t.tag FROM notes n JOIN tags t USING (title)");
        const total = await db.exec("SELECT sum(stars) AS total FROM notes");
        const found = await db.exec("SELECT count(*) AS n FROM search WHERE search MATCH ?", ["alpha"]);
        const rejected = await db.batch([
            { sql: "INSERT INTO tags VALUES ('alpha','half')" },
            { sql: "INSERT INTO tags VALUES ('beta','duplicate')" },
        ]).then(() => false, () => true);
        const clobber = await db.mirror("tags", []).then(() => false, () => true);
        const badName = await db.mirror("x\"; DROP TABLE tags; --", []).then(() => false, () => true);
        const second = await LocalDatabase.open({ name: "smoke-account" }).then(() => false, () => true);
        const tags = await db.exec("SELECT * FROM tags");
        return { joined, total: total[0].total, found: found[0].n, rejected, clobber, badName, second, tags };
    });
    assert.deepEqual(offline.joined, [{ title: "beta", stars: 5, tag: "keep" }]);
    assert.equal(offline.total, 7);
    assert.equal(offline.found, 1);
    assert.deepEqual(offline.tags, [{ title: "beta", tag: "keep" }]);
    assert(offline.rejected && offline.clobber && offline.badName && offline.second, JSON.stringify(offline));
    await context.setOffline(false);

    // Kill the whole browser while a transaction is still writing.
    await page.evaluate(() => {
        window.settled = false;
        db.batch([
            { sql: "INSERT INTO tags VALUES ('uncommitted','lost')" },
            {
                sql: "CREATE TABLE bulk AS WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<1500000) SELECT i, hex(zeroblob(40)) AS pad FROM n",
            },
        ]).finally(() => window.settled = true);
    });
    await page.waitForTimeout(250);
    assert.equal(await page.evaluate(() => window.settled), false, "write finished before the kill");
    execFileSync("pkill", ["-9", "-f", profile]);
    await context.close().catch(() => {});
    await new Promise(r => setTimeout(r, 700));

    page = await launch();
    await open(page);
    const after = await page.evaluate(async () => ({
        tags: await db.exec("SELECT * FROM tags"),
        notes: (await db.exec("SELECT count(*) AS n FROM notes"))[0].n,
        bulk: (await db.exec("SELECT count(*) AS n FROM sqlite_schema WHERE name='bulk'"))[0].n,
        check: (await db.exec("PRAGMA integrity_check"))[0].integrity_check,
    }));
    assert.deepEqual(after, { tags: [{ title: "beta", tag: "keep" }], notes: 2, bulk: 0, check: "ok" });

    const removed = await page.evaluate(async () => {
        await db.destroy();
        window.db = await LocalDatabase.open({ name: "smoke-account" });
        const tables = (await db.exec("SELECT count(*) AS n FROM sqlite_schema"))[0].n;
        await db.destroy();
        return tables;
    });
    assert.equal(removed, 0);
    console.log(
        `PASS: browser SQLite ${info.version}, offline SQL over mirrored records, atomic batch, one owner, killed browser mid-write, removal`,
    );
} finally {
    await context?.close().catch(() => {});
    server.kill("SIGTERM");
    await rm(root, { recursive: true, force: true });
}
