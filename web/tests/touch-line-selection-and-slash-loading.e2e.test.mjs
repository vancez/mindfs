import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { after, before, test } from "node:test";
import { chromium } from "playwright-core";
import { createServer } from "vite";
import { findBrowserExecutable, getFreePort } from "./browserExecutable.mjs";

const VIEWPORT = { width: 390, height: 844 };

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

async function dispatchTouchDrag(cdp, points) {
  const [first, ...rest] = points;
  await cdp.send("Input.dispatchTouchEvent", {
    type: "touchStart",
    touchPoints: [{ x: Math.round(first.x), y: Math.round(first.y) }],
  });
  for (const point of rest) {
    await cdp.send("Input.dispatchTouchEvent", {
      type: "touchMove",
      touchPoints: [{ x: Math.round(point.x), y: Math.round(point.y) }],
    });
    await new Promise((resolve) => setTimeout(resolve, 16));
  }
  await cdp.send("Input.dispatchTouchEvent", {
    type: "touchEnd",
    touchPoints: [],
  });
}

test("CodeViewer supports mobile touch drag-selection without scrolling or triggering left drawer swipe", async () => {
  const context = await browser.newContext({
    viewport: VIEWPORT,
    isMobile: true,
    hasTouch: true,
    deviceScaleFactor: 2,
    locale: "zh-CN",
  });
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  const cdp = await context.newCDPSession(page);

  try {
    await page.goto(`${server.resolvedUrls.local[0]}tests/touch-line-selection-and-slash-loading.html?view=code`);
    await page.waitForFunction(() => {
      const aside = document.querySelector("aside");
      return !!aside && getComputedStyle(aside).position === "fixed";
    });
    const gutter = page.locator('[data-code-gutter="1"]');
    await gutter.waitFor({ state: "visible" });
    const box = await gutter.boundingBox();
    assert.ok(box, "code gutter is visible");

    // Line height is 20px, top padding is 24px.
    const x = box.x + Math.min(18, box.width / 2);
    const lineY = (line) => box.y + 24 + (line - 1) * 20 + 10;

    // 1. Horizontal left-edge swipe starting on the gutter opens the left drawer without selecting any lines.
    await dispatchTouchDrag(cdp, [
      { x: 6, y: lineY(4) },
      { x: 40, y: lineY(4) + 2 },
      { x: 90, y: lineY(4) + 4 },
      { x: 160, y: lineY(4) + 6 },
      { x: 210, y: lineY(4) + 8 },
    ]);
    await page.waitForTimeout(450);
    assert.equal(
      await page.getByTestId("drawer-state").getAttribute("data-left"),
      "open",
      "horizontal left-edge swipe starting on gutter must still open the left sidebar drawer",
    );
    assert.deepEqual(
      JSON.parse((await page.getByTestId("code-ranges").textContent()) || "[]"),
      [],
      "horizontal left-edge swipe must not accidentally select any lines",
    );
    // Close the drawer by tapping the dimmed area on the right.
    await page.touchscreen.tap(VIEWPORT.width - 18, 300);
    await page.waitForTimeout(450);
    assert.equal(await page.getByTestId("drawer-state").getAttribute("data-left"), "closed");

    // 2. Vertical touch drag from line 2 to line 6 selects lines without scrolling or opening drawer.
    await dispatchTouchDrag(cdp, [
      { x, y: lineY(2) },
      { x: x + 2, y: lineY(3) },
      { x: x + 3, y: lineY(4) },
      { x: x + 2, y: lineY(5) },
      { x: x + 1, y: lineY(6) },
    ]);
    await page.waitForTimeout(100);

    const afterDrag = JSON.parse((await page.getByTestId("code-ranges").textContent()) || "[]");
    assert.deepEqual(afterDrag, [{ startLine: 2, endLine: 6 }]);
    assert.equal(
      await page.getByTestId("drawer-state").getAttribute("data-left"),
      "closed",
      "vertical touch drag on left-edge gutter must not open the left sidebar drawer",
    );
    const scrollTopAfterDrag = await page.getByTestId("code-scroll").evaluate((el) => el.scrollTop);
    assert.equal(scrollTopAfterDrag, 0, "touch drag on gutter must not scroll code container");

    // 3. Single tap on unselected line 10 selects it without synthetic mousedown double-toggling it off.
    await page.touchscreen.tap(x, lineY(10));
    await page.waitForTimeout(150);
    const afterTap = JSON.parse((await page.getByTestId("code-ranges").textContent()) || "[]");
    assert.deepEqual(afterTap, [
      { startLine: 2, endLine: 6 },
      { startLine: 10, endLine: 10 },
    ]);

    // 4. Touch drag over already-selected lines 3..5 deselects them (splitting 2..6 into 2 and 6).
    await dispatchTouchDrag(cdp, [
      { x, y: lineY(3) },
      { x, y: lineY(4) },
      { x, y: lineY(5) },
    ]);
    await page.waitForTimeout(100);
    const afterDeselect = JSON.parse((await page.getByTestId("code-ranges").textContent()) || "[]");
    assert.deepEqual(afterDeselect, [
      { startLine: 2, endLine: 2 },
      { startLine: 6, endLine: 6 },
      { startLine: 10, endLine: 10 },
    ]);
  } finally {
    await context.close();
  }
});

test("GitDiffViewer supports mobile touch drag-selection and tap toggling on new-file line numbers", async () => {
  const context = await browser.newContext({
    viewport: VIEWPORT,
    isMobile: true,
    hasTouch: true,
    deviceScaleFactor: 2,
    locale: "zh-CN",
  });
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  const cdp = await context.newCDPSession(page);

  try {
    await page.goto(`${server.resolvedUrls.local[0]}tests/touch-line-selection-and-slash-loading.html?view=diff`);
    const line1 = page.locator('[data-diff-new-line="1"]');
    const line4 = page.locator('[data-diff-new-line="4"]');
    const line6 = page.locator('[data-diff-new-line="6"]');
    await line1.waitFor({ state: "visible" });

    const box1 = await line1.boundingBox();
    const box4 = await line4.boundingBox();
    const box6 = await line6.boundingBox();
    assert.ok(box1 && box4 && box6, "diff line number cells are visible");

    // 1. Touch drag from new line 1 down through deleted line to new line 4.
    await dispatchTouchDrag(cdp, [
      { x: box1.x + box1.width / 2, y: box1.y + box1.height / 2 },
      { x: box1.x + box1.width / 2, y: (box1.y + box4.y) / 2 },
      { x: box4.x + box4.width / 2, y: box4.y + box4.height / 2 },
    ]);
    await page.waitForTimeout(100);

    const afterDrag = JSON.parse((await page.getByTestId("diff-ranges").textContent()) || "[]");
    assert.deepEqual(afterDrag, [{ startLine: 1, endLine: 4 }]);

    // 2. Single tap on line 6 adds line 6 and stays selected.
    await page.touchscreen.tap(box6.x + box6.width / 2, box6.y + box6.height / 2);
    await page.waitForTimeout(150);
    const afterTap = JSON.parse((await page.getByTestId("diff-ranges").textContent()) || "[]");
    assert.deepEqual(afterTap, [
      { startLine: 1, endLine: 4 },
      { startLine: 6, endLine: 6 },
    ]);
  } finally {
    await context.close();
  }
});

test("ActionBar slash command menu shows loading first and reveals /btw together with backend commands", async () => {
  const context = await browser.newContext({
    viewport: VIEWPORT,
    isMobile: false,
    locale: "zh-CN",
  });
  const page = await context.newPage();
  page.setDefaultTimeout(10000);

  let releaseCandidates;
  let candidateRequests = 0;

  await page.route("**/api/agents", (route) =>
    route.fulfill({
      json: {
        agents: [
          {
            name: "claude",
            protocol: "claude-sdk",
            installed: true,
            available: true,
            default_model_id: "claude-sonnet",
            models: [{ id: "claude-sonnet", name: "Claude Sonnet" }],
          },
        ],
        shells: [],
      },
    }),
  );
  await page.route("**/api/agents/memory*", (route) =>
    route.fulfill({ json: { total_memory_bytes: 0, agents: [] } }),
  );
  await page.route("**/api/candidates*", async (route) => {
    candidateRequests += 1;
    await new Promise((resolve) => {
      releaseCandidates = resolve;
    });
    await route.fulfill({
      json: {
        items: [
          { type: "slash_command", name: "compact", description: "Compact context" },
          { type: "skill", name: "review", description: "Review changes" },
        ],
        total: 2,
        truncated: false,
      },
    });
  });

  try {
    await page.goto(`${server.resolvedUrls.local[0]}tests/touch-line-selection-and-slash-loading.html?view=slash`);
    const editor = page.locator('[contenteditable="true"]').first();
    await editor.waitFor({ state: "visible" });
    await editor.click();
    await page.keyboard.type("/");

    // Immediately while debouncing / fetching, loading state is shown and /btw is NOT shown yet.
    const loadingBanner = page.locator('[data-slash-candidates-loading="1"]');
    await loadingBanner.waitFor({ state: "visible" });
    assert.match((await loadingBanner.textContent()) || "", /加载中/);
    assert.equal(await page.locator('[role="option"]').count(), 0, "/btw must not appear before backend responds");

    // Wait until the debounced backend request actually arrives, verify /btw is still withheld.
    await new Promise((resolve, reject) => {
      const deadline = Date.now() + 5000;
      const check = () => {
        if (candidateRequests > 0 && typeof releaseCandidates === "function") {
          resolve();
        } else if (Date.now() > deadline) {
          reject(new Error("Timed out waiting for /api/candidates request"));
        } else {
          setTimeout(check, 30);
        }
      };
      check();
    });
    assert.equal(await loadingBanner.isVisible(), true);
    assert.equal(await page.locator('[role="option"]').count(), 0);

    // Release backend response: loading disappears and /btw + /compact + /review appear together.
    releaseCandidates();
    await loadingBanner.waitFor({ state: "detached" });
    const options = await page.locator('[role="option"]').allTextContents();
    assert.equal(options.length, 3);
    assert.match(options[0], /\/btw/);
    assert.match(options[1], /\/compact/);
    assert.match(options[2], /\/review/);

    // Typing another query enters loading again, and Escape cleanly dismisses the loading popup.
    await page.keyboard.type("c");
    await loadingBanner.waitFor({ state: "visible" });
    assert.equal(await page.locator('[role="option"]').count(), 0);
    await page.keyboard.press("Escape");
    await loadingBanner.waitFor({ state: "detached" });
  } finally {
    await context.close();
  }
});

test("ActionBar candidate popup adapts height to mobile keyboard viewport without top clipping", async () => {
  const context = await browser.newContext({
    viewport: VIEWPORT,
    isMobile: true,
    hasTouch: true,
    locale: "zh-CN",
  });
  const page = await context.newPage();
  page.setDefaultTimeout(10000);

  await page.addInitScript(() => {
    const listeners = new Map();
    const viewport = {
      width: 390,
      height: 844,
      offsetTop: 0,
      offsetLeft: 0,
      pageTop: 0,
      pageLeft: 0,
      scale: 1,
      addEventListener(type, handler) {
        if (!listeners.has(type)) listeners.set(type, new Set());
        listeners.get(type).add(handler);
      },
      removeEventListener(type, handler) {
        listeners.get(type)?.delete(handler);
      },
    };
    Object.defineProperty(window, "visualViewport", {
      configurable: true,
      get: () => viewport,
    });
    window.__setMockKeyboard = (height, safeAreaTop = 44) => {
      viewport.height = height;
      document.documentElement.style.setProperty("--mindfs-viewport-height", `${height}px`);
      document.documentElement.style.setProperty("--mindfs-safe-area-top", `${safeAreaTop}px`);
      for (const handler of listeners.get("resize") || []) {
        handler(new Event("resize"));
      }
    };
  });

  await page.route("**/api/agents", (route) =>
    route.fulfill({
      json: {
        agents: [
          {
            name: "claude",
            protocol: "claude-sdk",
            installed: true,
            available: true,
            default_model_id: "claude-sonnet",
            models: [{ id: "claude-sonnet", name: "Claude Sonnet" }],
          },
        ],
        shells: [],
      },
    }),
  );
  await page.route("**/api/agents/memory*", (route) =>
    route.fulfill({ json: { total_memory_bytes: 0, agents: [] } }),
  );
  await page.route("**/api/candidates*", (route) =>
    route.fulfill({
      json: {
        items: Array.from({ length: 18 }, (_, i) => ({
          type: "skill",
          name: `cmd-${i + 1}`,
          description: `Description for command ${i + 1}`,
        })),
        total: 18,
        truncated: false,
      },
    }),
  );

  try {
    await page.goto(`${server.resolvedUrls.local[0]}tests/touch-line-selection-and-slash-loading.html?view=slash`);
    await page.evaluate(() => window.__setMockKeyboard(380, 44));
    const editor = page.locator('[contenteditable="true"]').first();
    await editor.waitFor({ state: "visible" });
    await editor.click();
    await page.keyboard.type("/");

    const menu = page.locator('[data-candidate-menu="1"]');
    await page.locator('[role="option"]').first().waitFor({ state: "visible" });
    await page.waitForTimeout(100);

    const metricsWithKeyboard = await page.evaluate(() => {
      const m = document.querySelector('[data-candidate-menu="1"]').getBoundingClientRect();
      const input = document.querySelector('[data-onboarding="message-input"]').getBoundingClientRect();
      return { menuTop: m.top, menuBottom: m.bottom, menuHeight: m.height, inputTop: input.top };
    });
    assert.ok(
      metricsWithKeyboard.menuTop >= 44 + 7,
      `candidate popup top (${metricsWithKeyboard.menuTop}) must stay below top safe area (44px) when keyboard is open`,
    );
    assert.ok(
      metricsWithKeyboard.menuBottom <= metricsWithKeyboard.inputTop - 6,
      `candidate popup bottom (${metricsWithKeyboard.menuBottom}) must stay above input (${metricsWithKeyboard.inputTop})`,
    );
    assert.ok(
      metricsWithKeyboard.menuHeight < 300,
      `candidate popup height (${metricsWithKeyboard.menuHeight}) should shrink to fit half-screen keyboard viewport`,
    );

    // Dismiss keyboard: popup expands back up cleanly.
    await page.evaluate(() => window.__setMockKeyboard(844, 44));
    await page.waitForFunction(() => {
      const m = document.querySelector('[data-candidate-menu="1"]')?.getBoundingClientRect();
      return m && m.height >= 390;
    });
    const metricsWithoutKeyboard = await page.evaluate(() => {
      const m = document.querySelector('[data-candidate-menu="1"]').getBoundingClientRect();
      return { menuTop: m.top, menuHeight: m.height };
    });
    assert.ok(
      metricsWithoutKeyboard.menuHeight >= 390 && metricsWithoutKeyboard.menuHeight <= 420,
      `expected popup to expand back near 416px when keyboard closes, got ${metricsWithoutKeyboard.menuHeight}`,
    );
  } finally {
    await context.close();
  }
});

test("single mobile tap on composer while viewing a file focuses immediately and attaches file reference", async () => {
  const context = await browser.newContext({
    viewport: VIEWPORT,
    isMobile: true,
    hasTouch: true,
    locale: "zh-CN",
  });
  const page = await context.newPage();
  page.setDefaultTimeout(10000);

  await page.route("**/api/agents", (route) =>
    route.fulfill({
      json: {
        agents: [
          {
            name: "claude",
            protocol: "claude-sdk",
            installed: true,
            available: true,
            default_model_id: "claude-sonnet",
            models: [{ id: "claude-sonnet", name: "Claude Sonnet" }],
          },
        ],
        shells: [],
      },
    }),
  );
  await page.route("**/api/agents/memory*", (route) =>
    route.fulfill({ json: { total_memory_bytes: 0, agents: [] } }),
  );

  try {
    await page.goto(
      `${server.resolvedUrls.local[0]}tests/touch-line-selection-and-slash-loading.html?view=slash&attachFile=1`,
    );
    const editor = page.locator('[contenteditable="true"]').first();
    await editor.waitFor({ state: "visible" });
    const box = await editor.boundingBox();
    assert.ok(box, "editor is visible");

    // Tap the lower half of the composer input — previously touchstart inserted the
    // file-reference bar below the input and shifted the input upward before touchend,
    // preventing focus on the first tap.
    await page.touchscreen.tap(box.x + 40, box.y + box.height - 8);
    await page.waitForTimeout(100);

    const focused = await editor.evaluate((el) => document.activeElement === el);
    assert.equal(focused, true, "single mobile tap must focus the composer immediately");
    await page.getByText("example.ts").waitFor({ state: "visible" });
  } finally {
    await context.close();
  }
});
