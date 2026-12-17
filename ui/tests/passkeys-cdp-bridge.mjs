// The Python integration driver owns the passkey assertions. Playwright only
// launches its local Chromium on a private pipe and relays page CDP calls.
import { createInterface } from "node:readline";
import { chromium } from "playwright-core";

const chrome = process.argv[2];
const write = (value) => process.stdout.write(JSON.stringify(value) + "\n");
const incoming = createInterface({ input: process.stdin, terminal: false });
let browser;
try {
    browser = await chromium.launch({
        executablePath: chrome,
        headless: true,
        timeout: 10000,
        args: ["--no-sandbox", "--disable-dev-shm-usage"],
    });
    const page = await browser.newPage({ viewport: { width: 780, height: 790 } });
    const session = await page.context().newCDPSession(page);
    write({ ready: true });
    for await (const line of incoming) {
        let input;
        try {
            input = JSON.parse(line);
            if (input.stop === true) break;
            const result = await session.send(input.method, input.args || {});
            write({ id: input.id, result });
        } catch (error) {
            write({ id: input?.id, error: String(error?.message || error) });
        }
    }
} catch (error) {
    console.error("Chrome/CDP startup failed:", error?.message || error);
    process.exitCode = 1;
} finally {
    incoming.close();
    if (browser) await browser.close();
}
