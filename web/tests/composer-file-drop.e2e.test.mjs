import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { after, before, test } from "node:test";
import { chromium } from "playwright-core";
import { createServer } from "vite";
import { findBrowserExecutable, getFreePort } from "./browserExecutable.mjs";

// Valid 1x1 transparent PNG
const VALID_PNG_BASE64 =
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==";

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

test("dragging single and multiple files (including images with missing MIME, SVG, HEIC, and corrupt images) attaches cleanly", async () => {
  const page = await browser.newPage({
    viewport: { width: 1280, height: 720 },
    locale: "zh-CN",
  });
  page.setDefaultTimeout(10000);

  await page.route("**/api/agents/memory*", (route) =>
    route.fulfill({ json: { total_memory_bytes: 0, agents: [] } }),
  );
  await page.route("**/api/agents*", (route) =>
    route.fulfill({
      json: {
        agents: [
          {
            name: "claude",
            available: true,
            last_used: true,
            default_model_id: "claude-sonnet-4-5",
            models: [{ id: "claude-sonnet-4-5", name: "Claude Sonnet 4.5" }],
          },
        ],
      },
    }),
  );
  await page.route("**/api/shells*", (route) => route.fulfill({ json: { shells: [] } }));

  const uploadedSummary = [];
  await page.route("**/api/upload*", async (route) => {
    const bodyText = route.request().postData() || "";
    const matches = [...bodyText.matchAll(/filename="([^"]+)"(?:\r\nContent-Type:\s*([^\r\n]+))?/g)];
    const files = matches.map((match) => ({
      name: match[1],
      mime: match[2] || "",
      path: `.mindfs/upload/2026-12-27/${match[1]}`,
      size: 10,
    }));
    uploadedSummary.push(...files);
    return route.fulfill({ json: { files } });
  });

  const { port } = server.httpServer.address();
  await page.goto(`http://127.0.0.1:${port}/tests/composer-file-drop.html`);
  await page.waitForSelector('[data-onboarding="message-input"] .token-editor-input');

  // 1. Plain text drag must NOT show the file drop overlay.
  await page.evaluate(() => {
    const inputBox = document.querySelector('[data-onboarding="message-input"]');
    const dt = new DataTransfer();
    dt.setData("text/plain", "hello text");
    inputBox.dispatchEvent(new DragEvent("dragenter", { bubbles: true, cancelable: true, dataTransfer: dt }));
    inputBox.dispatchEvent(new DragEvent("dragover", { bubbles: true, cancelable: true, dataTransfer: dt }));
  });
  assert.equal(await page.locator('[data-onboarding="message-input"]').getAttribute("data-file-drag-over"), null);

  // 2. Dragover with a single file highlights the input box; drop attaches it and clears highlight.
  await page.evaluate(() => {
    const editor = document.querySelector(".token-editor-input");
    const dt = new DataTransfer();
    dt.items.add(new File(["hello"], "notes.txt", { type: "text/plain" }));
    editor.dispatchEvent(new DragEvent("dragenter", { bubbles: true, cancelable: true, dataTransfer: dt }));
    editor.dispatchEvent(new DragEvent("dragover", { bubbles: true, cancelable: true, dataTransfer: dt }));
  });
  assert.equal(await page.locator('[data-onboarding="message-input"]').getAttribute("data-file-drag-over"), "1");

  await page.evaluate(() => {
    const editor = document.querySelector(".token-editor-input");
    const dt = new DataTransfer();
    dt.items.add(new File(["hello"], "notes.txt", { type: "text/plain" }));
    editor.dispatchEvent(new DragEvent("drop", { bubbles: true, cancelable: true, dataTransfer: dt }));
  });
  assert.equal(await page.locator('[data-onboarding="message-input"]').getAttribute("data-file-drag-over"), null);
  await page.waitForSelector('span:text-is("notes.txt")');

  // 3. Drag multiple mixed files: valid PNG (no MIME), SVG (no MIME), HEIC, corrupt PNG, and PDF.
  await page.evaluate((pngBase64) => {
    const raw = atob(pngBase64);
    const pngBytes = new Uint8Array(raw.length);
    for (let i = 0; i < raw.length; i += 1) {
      pngBytes[i] = raw.charCodeAt(i);
    }
    const svgText = '<svg xmlns="http://www.w3.org/2000/svg" width="16" height="16"><rect width="16" height="16" fill="#2563eb"/></svg>';
    const editor = document.querySelector(".token-editor-input");
    const dt = new DataTransfer();
    dt.items.add(new File([pngBytes], "shot.png", { type: "" }));
    dt.items.add(new File([svgText], "icon.svg", { type: "" }));
    dt.items.add(new File(["fake-heic"], "IMG_0001.heic", { type: "image/heic" }));
    dt.items.add(new File(["not-a-valid-png"], "broken.png", { type: "image/png" }));
    dt.items.add(new File(["%PDF-1.7"], "spec.pdf", { type: "application/pdf" }));
    editor.dispatchEvent(new DragEvent("drop", { bubbles: true, cancelable: true, dataTransfer: dt }));
  }, VALID_PNG_BASE64);

  // Valid PNG and SVG (despite empty initial MIME) render as non-draggable preview thumbnails.
  await page.waitForSelector('img[alt="shot.png"]');
  await page.waitForSelector('img[alt="icon.svg"]');
  assert.equal(await page.locator('img[alt="shot.png"]').getAttribute("draggable"), "false");
  assert.equal(await page.locator('img[alt="icon.svg"]').getAttribute("draggable"), "false");

  // HEIC renders immediately as a file chip; corrupt PNG falls back from <img> onError to a file chip!
  await page.waitForSelector('span:text-is("IMG_0001.heic")');
  await page.waitForSelector('span:text-is("broken.png")');
  await page.waitForSelector('span:text-is("spec.pdf")');
  assert.equal(await page.locator('img[alt="broken.png"]').count(), 0);
  assert.equal(await page.locator('img[alt="IMG_0001.heic"]').count(), 0);

  // Editor text must remain empty (drop did not insert stray paths or URLs into Lexical).
  assert.equal((await page.locator(".token-editor-input").innerText()).trim(), "");

  // 4. Send and verify all 6 dropped files are uploaded with normalized image MIME types.
  await page.locator('[data-onboarding="send-action"]').click();
  await page.waitForFunction(() => (window.__sentPayloads?.length || 0) === 1);

  assert.deepEqual(
    uploadedSummary.map((item) => [item.name, item.mime]),
    [
      ["notes.txt", "text/plain"],
      ["shot.png", "image/png"],
      ["icon.svg", "image/svg+xml"],
      ["IMG_0001.heic", "image/heic"],
      ["broken.png", "image/png"],
      ["spec.pdf", "application/pdf"],
    ],
  );
  const sentPayload = await page.evaluate(() => window.__sentPayloads?.[0] || "");
  assert.match(sentPayload, /\[file: \.mindfs\/upload\/2026-12-27\/notes\.txt\]/);
  assert.match(sentPayload, /\[file: \.mindfs\/upload\/2026-12-27\/shot\.png\]/);
  assert.match(sentPayload, /\[file: \.mindfs\/upload\/2026-12-27\/icon\.svg\]/);
  assert.match(sentPayload, /\[file: \.mindfs\/upload\/2026-12-27\/IMG_0001\.heic\]/);
  assert.match(sentPayload, /\[file: \.mindfs\/upload\/2026-12-27\/broken\.png\]/);
  assert.match(sentPayload, /\[file: \.mindfs\/upload\/2026-12-27\/spec\.pdf\]/);

  await page.close();
});
