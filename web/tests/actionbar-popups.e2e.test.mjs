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

async function installControllableViewport(page) {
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
    window.__setMockKeyboardViewport = (height, offsetTop = 0, emitEvents = true) => {
      viewport.height = height;
      viewport.offsetTop = offsetTop;
      document.documentElement.style.setProperty("--mindfs-viewport-height", `${height}px`);
      document.documentElement.style.setProperty("--mindfs-viewport-offset-top", `${offsetTop}px`);
      if (emitEvents) {
        for (const handler of listeners.get("resize") || []) {
          handler(new Event("resize"));
        }
        for (const handler of listeners.get("scroll") || []) {
          handler(new Event("scroll"));
        }
      }
    };
  });
}

async function setupRoutes(page) {
  await page.route("**/api/agents", (route) =>
    route.fulfill({
      json: {
        agents: [
          {
            name: "antigravity",
            installed: true,
            available: true,
            default_model_id: "gemini-3",
            models: [{ id: "gemini-3", name: "Gemini 3" }],
          },
        ],
        shells: [
          { id: "pwsh", label: "pwsh", command: "pwsh", default: true },
          { id: "ps", label: "ps", command: "powershell" },
          { id: "bash", label: "bash", command: "bash" },
          { id: "wsl", label: "wsl", command: "wsl" },
          { id: "cmd", label: "cmd", command: "cmd" },
        ],
      },
    }),
  );
  await page.route("**/api/agents/memory*", (route) =>
    route.fulfill({
      json: {
        total_memory_bytes: Math.round(1.2 * 1024 ** 3),
        agents: [{ name: "antigravity", process_count: 1, memory_bytes: Math.round(1.2 * 1024 ** 3), session_count: 1 }],
      },
    }),
  );
  await page.route("**/api/agents/antigravity/quota*", (route) =>
    route.fulfill({
      json: {
        available: true,
        fetched_at: Math.floor(Date.now() / 1000),
        groups: [
          {
            name: "Gemini",
            buckets: [
              { id: "gemini-5h", name: "5-Hour", window: "5h", remaining_fraction: 0.96, remaining_percent: 96 },
              { id: "gemini-weekly", name: "Weekly", window: "weekly", remaining_fraction: 0.29, remaining_percent: 29 },
            ],
          },
        ],
      },
    }),
  );
  await page.route("**/api/git/branches*", (route) =>
    route.fulfill({ json: { branches: [{ name: "main", current: true }] } }),
  );
}

test("mode, agent, and shell popups follow anchor across keyboard dismiss and shell popup is not occluded", async () => {
  const page = await browser.newPage({
    viewport: { width: 390, height: 844 },
    isMobile: true,
    locale: "zh-CN",
  });
  page.setDefaultTimeout(10000);
  await installControllableViewport(page);
  await setupRoutes(page);

  try {
    await page.goto(`${server.resolvedUrls.local[0]}tests/actionbar-popups.html`);
    await page.waitForSelector('[data-onboarding="mode-selector"] button');
    await page.waitForFunction(() =>
      document.querySelector('[data-mindfs-agent-memory="1"]')?.textContent?.includes("1.2 GB"),
    );

    // 1. Open keyboard (shrink viewport to 460px), open ModeSelector, then dismiss keyboard.
    await page.evaluate(() => window.__setMockKeyboardViewport(460, 0, true));
    await page.locator('[data-onboarding="mode-selector"] button').click();
    const modeItem = page.getByRole("button", { name: "命令执行" });
    await modeItem.waitFor({ state: "visible" });

    const measureGap = (anchorSelector, itemText) =>
      page.evaluate(({ anchorSelector: sel, itemText: text }) => {
        const anchor = document.querySelector(sel).getBoundingClientRect();
        const item = Array.from(document.querySelectorAll("button")).find(
          (el) => el.textContent?.trim() === text,
        );
        const menu = item?.parentElement?.getBoundingClientRect();
        return {
          anchorTop: anchor.top,
          menuTop: menu?.top ?? null,
          menuBottom: menu?.bottom ?? null,
          gap: menu ? anchor.top - menu.bottom : null,
        };
      }, { anchorSelector, itemText });

    const modeWhileKeyboardOpen = await measureGap('[data-onboarding="mode-selector"]', "命令执行");
    assert.ok(modeWhileKeyboardOpen.anchorTop < 500, `expected anchor above keyboard, got ${modeWhileKeyboardOpen.anchorTop}`);
    assert.ok(Math.abs(modeWhileKeyboardOpen.gap - 8) <= 2, `expected ~8px gap while keyboard open, got ${modeWhileKeyboardOpen.gap}`);

    // Keyboard closes: viewport returns to full height (844px).
    await page.evaluate(() => window.__setMockKeyboardViewport(844, 0, true));
    await page.waitForFunction(() => {
      const anchor = document.querySelector('[data-onboarding="mode-selector"]')?.getBoundingClientRect();
      const item = Array.from(document.querySelectorAll("button")).find(
        (el) => el.textContent?.trim() === "命令执行",
      );
      const menu = item?.parentElement?.getBoundingClientRect();
      return anchor && menu && anchor.top > 700 && Math.abs((anchor.top - menu.bottom) - 8) <= 2;
    });

    const modeAfterKeyboardClose = await measureGap('[data-onboarding="mode-selector"]', "命令执行");
    assert.ok(modeAfterKeyboardClose.anchorTop > 700, `expected anchor back at bottom, got ${modeAfterKeyboardClose.anchorTop}`);
    assert.ok(Math.abs(modeAfterKeyboardClose.gap - 8) <= 2, `mode menu must follow anchor down, got gap=${modeAfterKeyboardClose.gap}`);

    // 2. Switch to command mode and verify ShellSelector popup is NOT occluded by overlay badges (1.2 GB / quota).
    await modeItem.click();
    const shellTrigger = page.locator('button[title="Shell"]');
    await shellTrigger.waitFor({ state: "visible" });

    // Open keyboard, open ShellSelector, dismiss keyboard without visualViewport event (only root CSS var update) to test observer/settle path too.
    await page.evaluate(() => window.__setMockKeyboardViewport(460, 0, true));
    await shellTrigger.click();
    const cmdOption = page.getByRole("button", { name: "cmd", exact: true });
    await cmdOption.waitFor({ state: "visible" });

    await page.evaluate(() => window.__setMockKeyboardViewport(844, 0, false));
    await page.waitForFunction(() => {
      const anchor = document.querySelector('button[title="Shell"]')?.parentElement?.getBoundingClientRect();
      const item = Array.from(document.querySelectorAll("button")).find(
        (el) => el.textContent?.trim() === "cmd",
      );
      const menu = item?.parentElement?.getBoundingClientRect();
      return anchor && menu && anchor.top > 700 && Math.abs((anchor.top - menu.bottom) - 8) <= 2;
    });

    // Verify every shell option (including `cmd` right over the `1.2 GB` badge band) is topmost at its center point.
    const hitResults = await page.evaluate(() => {
      const labels = ["pwsh", "ps", "bash", "wsl", "cmd"];
      return labels.map((label) => {
        const button = Array.from(document.querySelectorAll("button")).find(
          (el) => el.textContent?.trim() === label && el.getAttribute("title") !== "Shell",
        );
        const rect = button.getBoundingClientRect();
        const hit = document.elementFromPoint(rect.left + rect.width / 2, rect.top + rect.height / 2);
        return {
          label,
          ok: hit === button || button.contains(hit),
          hitText: hit?.textContent?.trim() ?? null,
        };
      });
    });
    for (const item of hitResults) {
      assert.equal(item.ok, true, `shell option "${item.label}" was occluded by "${item.hitText}"`);
    }

    // Selecting `cmd` from the portaled menu updates the button label and closes the menu.
    await cmdOption.click();
    assert.equal((await shellTrigger.textContent())?.trim(), "cmd");
    await page.getByRole("button", { name: "bash", exact: true }).waitFor({ state: "detached" });

    // 3. Switch back to chat mode and verify AgentSelector also follows keyboard dismissal.
    await page.locator('[data-onboarding="mode-selector"] button').click();
    await page.getByRole("button", { name: "agent 对话" }).click();
    await page.evaluate(() => window.__setMockKeyboardViewport(460, 0, true));
    await page.locator('[data-onboarding="agent-selector"] button').click();
    const agentOption = page.locator('button[title="gemini-3"]');
    await agentOption.waitFor({ state: "visible" });

    await page.evaluate(() => window.__setMockKeyboardViewport(844, 0, true));
    await page.waitForFunction(() => {
      const anchor = document.querySelector('[data-onboarding="agent-selector"]')?.getBoundingClientRect();
      const menu = Array.from(document.querySelectorAll("button"))
        .find((el) => el.textContent?.trim() === "antigravity")
        ?.closest('[style*="position: fixed"]')
        ?.getBoundingClientRect();
      return anchor && menu && anchor.top > 700 && Math.abs((anchor.top - menu.bottom) - 8) <= 2;
    });
  } finally {
    await page.close();
  }
});
