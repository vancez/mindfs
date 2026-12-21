import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { after, before, test } from "node:test";
import { chromium } from "playwright-core";
import { createServer } from "vite";
import { findBrowserExecutable, getFreePort } from "./browserExecutable.mjs";

let server, browser;

before(async () => {
  const executablePath = await findBrowserExecutable();
  assert.ok(executablePath, "Requires an installed Chromium browser");
  server = await createServer({
    root: fileURLToPath(new URL("../", import.meta.url)),
    server: { host: "127.0.0.1", port: await getFreePort() },
  });
  await server.listen();
  browser = await chromium.launch({ executablePath, headless: true });
});

after(async () => {
  await browser?.close();
  await server?.close();
});

for (const mode of ["single", "grouped", "flat"]) {
  test(`session worktree badge renders for linked worktrees only (${mode})`, async () => {
    const page = await browser.newPage({ viewport: { width: 480, height: 800 }, locale: "zh-CN" });
    page.setDefaultTimeout(10000);
    const errors = [];
    page.on("pageerror", (error) => errors.push(error.message));
    try {
      await page.goto(`${server.resolvedUrls.local[0]}tests/session-worktree-badge.html?mode=${mode}`);
      await page.getByText("Worktree session", { exact: true }).waitFor();

      // Header badge shows branch + path tooltip and triggers onWorktreeClick
      const headerBadge = page.locator("header [data-worktree-badge='1']");
      assert.equal(await headerBadge.count(), 1);
      assert.equal((await headerBadge.textContent())?.trim(), "feat/badge-ui");
      assert.match(
        (await headerBadge.getAttribute("title")) || "",
        /feat\/badge-ui \(task-5\) · D:\\mindfs\\\.worktree\\task-5/,
      );
      await headerBadge.click();
      assert.equal(
        await page.getByTestId("clicked-worktree").textContent(),
        "D:\\mindfs\\.worktree\\task-5",
      );

      // List badges: only the 2 linked worktree sessions get badges; main-plain & main-edited do not
      const listBadges = page.locator("button [data-worktree-badge='1']");
      assert.equal(await listBadges.count(), 2);
      const labels = (await listBadges.allTextContents()).map((s) => s.trim()).sort();
      assert.deepEqual(labels, ["feat/badge-ui", "session-1221-01"]);

      assert.deepEqual(errors, []);
    } finally {
      await page.close();
    }
  });
}
