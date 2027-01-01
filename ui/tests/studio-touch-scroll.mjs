import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { randomBytes } from "node:crypto";
import { mkdir, mkdtemp, rm } from "node:fs/promises";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { chromium, devices } from "playwright-core";
import { GROUPS, SECTIONS } from "../src/studio/studioSections.js";

const [binary, videoDir, groupFilter, themeFilter] = process.argv.slice(2);
assert(binary, "Usage: node ui/tests/studio-touch-scroll.mjs /path/to/novabase [video-directory]");
if (videoDir) await mkdir(videoDir, { recursive: true });
const db = await mkdtemp(join(tmpdir(), "nova-studio-touch-"));
const net = createServer();
await new Promise(r => net.listen(0, "127.0.0.1", r));
const port = net.address().port;
await new Promise(r => net.close(r));
const base = `http://127.0.0.1:${port}`;
const email = "studio-owner@example.test";
const password = randomBytes(24).toString("hex");
const fixtureId = randomBytes(3).toString("hex");
const collection = `mobile_projects_${fixtureId}`;
const phone = { ...devices["iPhone 13"], deviceScaleFactor: 1 };
const benchSelector = ".studio-workbench";
let server, browser;

async function api(path, data, token) {
    const res = await fetch(base + path, {
        method: "POST",
        headers: { "content-type": "application/json", ...(token ? { authorization: token } : {}) },
        body: JSON.stringify(data),
    });
    if (!res.ok) throw new Error(`${path} returned ${res.status}: ${await res.text()}`);
    return res.json();
}

async function swipe(cdp, box, direction) {
    // Start on the page gutter, not inside a text editor that is meant
    // to scroll independently when editing a long value.
    const x = Math.round(box.x + box.width - 9);
    const start = Math.round(box.y + box.height * (direction > 0 ? 0.88 : 0.18));
    const end = Math.round(box.y + box.height * (direction > 0 ? 0.18 : 0.88));
    const send = (type, y) =>
        cdp.send("Input.dispatchTouchEvent", {
            type,
            touchPoints: y === undefined ? [] : [{ x, y }],
        });
    await send("touchStart", start);
    for (let i = 1; i <= 7; i++) await send("touchMove", start + (end - start) * i / 7);
    await send("touchEnd");
}

async function testRoute(page, cdp, id, viewport, record) {
    const section = SECTIONS.find(x => x.id === id);
    const hash = `#/studio/${id}` + (id === "table" ? `?collection=${collection}` : "");
    await page.setViewportSize(viewport);
    await page.evaluate(hash => location.hash = hash, hash);
    await page.getByRole("heading", { name: section.label, level: 1, exact: true }).waitFor();
    const bench = page.locator(benchSelector);
    if (id === "table") await bench.getByText("Fixture project 001", { exact: true }).waitFor();
    if (id === "replication-health") await bench.getByText("12 frames behind", { exact: false }).waitFor();
    if (id === "schema") await bench.getByText(collection, { exact: true }).waitFor();
    if (id === "api") await bench.locator(".studio-apidocs-content .api-preview-table").first().waitFor();
    if (id === "sql") {
        await bench.locator("textarea.studio-sql-editor").fill(`SELECT name FROM ${collection} ORDER BY name;`);
        await bench.getByRole("button", { name: "Run", exact: false }).first().click();
        await bench.getByText("Fixture project 032", { exact: true }).waitFor();
        await page.evaluate(() => document.activeElement.blur());
    }
    const read = () =>
        bench.evaluate(el => {
            const box = el.getBoundingClientRect();
            return {
                top: el.scrollTop,
                max: el.scrollHeight - el.clientHeight,
                insideViewport: box.top >= 0 && box.bottom <= innerHeight + 1 && box.width <= innerWidth + 1,
                badPanes: [...el.querySelectorAll(
                    ":scope > .studio-section, :scope > .studio-table, :scope > .studio-table-editor, "
                        + ":scope > .studio-content, .studio-grid-wrap, .studio-erd-stage, .studio-apidocs-sidebar, "
                        + ".studio-apidocs-content, .studio-fn-files",
                )].filter(pane =>
                    pane.clientHeight > 0 && pane.scrollHeight > pane.clientHeight + 2
                    && getComputedStyle(pane).overflowY !== "visible"
                ).map(pane => pane.className),
            };
        });
    // Allow asynchronously loaded content and resized panels to settle before measuring.
    await page.waitForTimeout(140);
    let state = await read();
    assert(state.insideViewport, `${id}: workbench clipped by viewport`);
    assert.deepEqual(state.badPanes, [], `${id}: nested pane steals or clips page scroll`);
    assert(state.top <= 1, `${id}: route did not begin at top (${state.top})`);
    let shortLayout = false;
    if (state.max < 12) {
        // Do not pad short or empty pages just to make them move. Retest with
        // less visible height, like when a phone keyboard covers the bottom.
        await page.setViewportSize({ width: viewport.width, height: 390 });
        await page.waitForTimeout(180);
        state = await read();
        assert(state.insideViewport, `${id}: reduced-height workbench clipped`);
        assert.deepEqual(state.badPanes, [], `${id}: reduced-height pane steals or clips scroll`);
        shortLayout = true;
    }
    assert(state.max >= 12, `${id}: fixture did not exercise vertical scrolling even at reduced height`);
    const box = await bench.boundingBox();
    assert(box && box.height > 50, `${id}: unusably small touch target`);
    if (record) await page.waitForTimeout(320);
    const start = state.top;
    for (let i = 0; i < 28 && state.top < state.max - 2; i++) {
        await swipe(cdp, box, 1);
        await page.waitForTimeout(record ? 235 : 140);
        const next = await read();
        assert(
            next.top > state.top || next.top >= next.max - 2,
            `${id}: upward swipe stopped at ${next.top}/${next.max}`,
        );
        state = next;
    }
    assert(
        state.top > start + 8 && state.top >= state.max - 2,
        `${id}: bottom unreachable (${state.top}/${state.max})`,
    );
    assert.deepEqual(state.badPanes, [], `${id}: nested pane overflow after scrolling`);
    if (record) await page.waitForTimeout(420);
    const bottom = state.top;
    await swipe(cdp, box, -1);
    await page.waitForTimeout(record ? 230 : 140);
    assert((await read()).top < bottom - 4, `${id}: downward swipe did not return toward top`);
    return { id, pixels: bottom, height: shortLayout ? 390 : viewport.height };
}

try {
    const bin = resolve(binary);
    execFileSync(bin, [`--dir=${db}`, "superuser", "upsert", email, password], { cwd: db });
    server = spawn(bin, [`--dir=${db}`, "serve", "--http", `127.0.0.1:${port}`], { cwd: db, stdio: "inherit" });
    for (let i = 0; i < 100; i++) {
        if (await fetch(base + "/api/health").then(r => r.ok).catch(() => false)) break;
        assert(i < 99, "fixture server failed to start");
        await new Promise(r => setTimeout(r, 100));
    }
    const { token } = await api("/api/collections/_superusers/auth-with-password", { identity: email, password });
    for (const name of [collection, ...Array.from({ length: 10 }, (_, i) => `mobile_${fixtureId}_${i + 1}`)]) {
        await api("/api/collections", { name, type: "base", fields: [{ name: "name", type: "text" }] }, token);
    }
    for (let i = 1; i <= 32; i++) {
        await api(
            `/api/collections/${collection}/records`,
            { name: `Fixture project ${String(i).padStart(3, "0")}` },
            token,
        );
    }
    browser = await chromium.launch({
        executablePath: process.env.CHROME_BIN || "/usr/bin/google-chrome",
        args: ["--no-sandbox"],
    });
    const runs = [];
    const viewports = [phone.viewport, { width: 320, height: 568 }];
    for (const viewport of (videoDir ? viewports.slice(0, 1) : viewports)) {
        for (const colorScheme of ["light", "dark"]) {
            if (themeFilter && colorScheme !== themeFilter) continue;
            const record = !!videoDir;
            for (const group of GROUPS) {
                if (groupFilter && group.name.toLowerCase() !== groupFilter) continue;
                const context = await browser.newContext({
                    ...phone,
                    viewport,
                    colorScheme,
                    ...(record ? { recordVideo: { dir: videoDir, size: viewport } } : {}),
                });
                try {
                    const page = await context.newPage();
                    page.setDefaultTimeout(12000);
                    const errors = [];
                    page.on("pageerror", error => errors.push(error.message));
                    const cdp = await context.newCDPSession(page);
                    await page.route("**/api/novabase/instance-sync/v1/admin/health", route =>
                        route.fulfill({
                            json: {
                                sampledAt: new Date().toISOString(),
                                slot: 0,
                                role: "hub",
                                observedLeaderSlot: 0,
                                local: { appliedPosition: 42, durablePosition: 42, queuedWriteWindows: 0 },
                                relay: { head: 42, discardedThrough: 30 },
                                replicas: Array.from({ length: 8 }, (_, slot) => ({
                                    slot,
                                    voter: slot < 3,
                                    confirmedPosition: slot === 5 ? 30 : 42,
                                    framesBehind: slot === 5 ? 12 : 0,
                                    holdsHistory: slot === 5,
                                })),
                            },
                        }));
                    // Each isolated browser context uses the real login. Studio auth is in memory.
                    await page.goto(base + "/_/#/login");
                    await page.locator("#login_identity").fill(email);
                    await page.locator("#login_pass").fill(password);
                    await page.locator("form.auth-with-password-form button.next").click();
                    await page.waitForURL("**/#/novabase");
                    await page.evaluate(
                        id => location.hash = "#/studio/" + id,
                        group.ids[0] === "table" ? "sql" : "table",
                    );
                    await page.locator(`html[data-color-scheme="${colorScheme}"] ${benchSelector}`).waitFor();
                    const results = [];
                    for (const id of group.ids) {
                        const result = await testRoute(page, cdp, id, viewport, record);
                        console.log("STUDIO", viewport.width, colorScheme, JSON.stringify(result));
                        results.push(result);
                    }
                    assert.deepEqual(errors, [], `${group.name}: browser errors`);
                    runs.push(...results);
                    if (record) {
                        const video = page.video();
                        await page.close();
                        await video.saveAs(join(videoDir, `${group.name.toLowerCase()}-${colorScheme}.webm`));
                        await video.delete();
                    }
                } finally {
                    await context.close();
                }
            }
        }
    }
    const routeCount = groupFilter
        ? GROUPS.find(g => g.name.toLowerCase() === groupFilter).ids.length
        : SECTIONS.length;
    assert.equal(runs.length, (videoDir ? 1 : 2) * (themeFilter ? 1 : 2) * routeCount);
    console.log(
        `PASS: ${runs.length} mobile route checks; ${
            runs.filter(r => r.pixels > 0).length
        } swipe-to-bottom checks with overflow.`,
    );
} finally {
    await browser?.close();
    server?.kill();
    await rm(db, { recursive: true, force: true });
}
