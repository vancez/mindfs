import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { after, before, test } from "node:test";
import { chromium } from "playwright-core";
import { createServer } from "vite";
import { findBrowserExecutable, getFreePort } from "./browserExecutable.mjs";

let server;
let browser;

before(async () => {
  const executablePath = await findBrowserExecutable();
  assert.ok(executablePath, "Requires an installed Chromium browser");
  server = await createServer({
    root: fileURLToPath(new URL("../", import.meta.url)),
    server: { host: "127.0.0.1", port: await getFreePort() },
    logLevel: "error",
  });
  await server.listen();
  browser = await chromium.launch({ executablePath, headless: true });
});

after(async () => {
  await browser?.close();
  await server?.close();
});

for (const scenario of [
  { name: "mobile Gemini wraps identically while loading and loaded", mobile: true, model: "gemini-3", expectMultiRow: true },
  { name: "mobile Claude/GPT reserves group prefix width while loading", mobile: true, model: "claude-sonnet-4-5", expectMultiRow: true },
  { name: "desktop stays single row while loading and loaded", mobile: false, model: "gemini-3", expectMultiRow: false },
]) {
  test(scenario.name, async () => {
    const page = await browser.newPage({
      viewport: scenario.mobile ? { width: 390, height: 640 } : { width: 1280, height: 640 },
      locale: "zh-CN",
    });
    page.setDefaultTimeout(10000);

    let releaseMemory;
    let releaseQuota;
    const memoryGate = new Promise((resolve) => { releaseMemory = resolve; });
    const quotaGate = new Promise((resolve) => { releaseQuota = resolve; });

    await page.route("**/api/agents/memory*", async (route) => {
      await memoryGate;
      return route.fulfill({
        json: {
          total_memory_bytes: Math.round(1.1 * 1024 ** 3),
          agents: [{ name: "antigravity", process_count: 1, memory_bytes: Math.round(1.1 * 1024 ** 3), session_count: 1 }],
        },
      });
    });

    await page.route("**/api/agents/antigravity/quota*", async (route) => {
      await quotaGate;
      return route.fulfill({
        json: {
          available: true,
          fetched_at: Math.floor(Date.now() / 1000),
          groups: [
            {
              name: "Gemini",
              buckets: [
                { id: "gemini-5h", name: "5-Hour", window: "5h", remaining_fraction: 0.84, remaining_percent: 84 },
                { id: "gemini-weekly", name: "Weekly", window: "weekly", remaining_fraction: 0.79, remaining_percent: 79 },
              ],
            },
            {
              name: "Claude / GPT",
              buckets: [
                { id: "3p-5h", name: "5-Hour", window: "5h", remaining_fraction: 0.84, remaining_percent: 84 },
                { id: "3p-weekly", name: "Weekly", window: "weekly", remaining_fraction: 0.79, remaining_percent: 79 },
              ],
            },
          ],
        },
      });
    });

    const measure = () =>
      page.evaluate(() => {
        const overlay = document.querySelector('[data-testid="overlay-bar"]').getBoundingClientRect();
        const mem = document.querySelector('[data-mindfs-agent-memory="1"]').getBoundingClientRect();
        const quota = document.querySelector('[data-mindfs-antigravity-quota="1"]').getBoundingClientRect();
        return {
          overlayHeight: Math.ceil(overlay.height),
          memWidth: Number(mem.width.toFixed(1)),
          quotaWidth: Number(quota.width.toFixed(1)),
          quotaTop: Number(quota.top.toFixed(1)),
        };
      });

    try {
      const qs = new URLSearchParams({
        compact: scenario.mobile ? "1" : "0",
        model: scenario.model,
      });
      await page.goto(`${server.resolvedUrls.local[0]}tests/antigravity-quota-layout.html?${qs.toString()}`);
      await page.waitForSelector('[data-mindfs-antigravity-quota="1"]');

      const bothLoading = await measure();
      releaseMemory();
      await page.waitForFunction(() => document.querySelector('[data-mindfs-agent-memory="1"]')?.textContent?.includes("1.1 GB"));
      const quotaLoading = await measure();

      releaseQuota();
      await page.waitForFunction(() => document.querySelector('[data-mindfs-antigravity-quota="1"]')?.textContent?.includes("84%"));
      const allLoaded = await measure();

      assert.equal(bothLoading.overlayHeight, allLoaded.overlayHeight, "initial loading overlay height must match loaded height");
      assert.equal(quotaLoading.overlayHeight, allLoaded.overlayHeight, "quota loading overlay height must match loaded height");
      assert.equal(bothLoading.quotaTop, allLoaded.quotaTop, "quota pill vertical position must not jump on load");
      assert.equal(quotaLoading.quotaTop, allLoaded.quotaTop, "quota pill vertical position must stay fixed while quota fetches");
      assert.ok(
        Math.abs(quotaLoading.quotaWidth - allLoaded.quotaWidth) <= 2,
        `expected loading width (${quotaLoading.quotaWidth}) to match loaded width (${allLoaded.quotaWidth})`,
      );
      if (scenario.expectMultiRow) {
        assert.ok(allLoaded.overlayHeight >= 44, `expected multi-row overlay height >= 44, got ${allLoaded.overlayHeight}`);
      } else {
        assert.ok(allLoaded.overlayHeight <= 30, `expected single-row desktop overlay height <= 30, got ${allLoaded.overlayHeight}`);
      }
    } finally {
      await page.close();
    }
  });
}
