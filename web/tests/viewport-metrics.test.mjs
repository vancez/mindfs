import assert from "node:assert/strict";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import { createServer } from "vite";

test("viewport offset is only applied by the mobile fixed layout", async (t) => {
  const server = await createServer({
    root: fileURLToPath(new URL("../", import.meta.url)),
    server: { middlewareMode: true },
    appType: "custom",
    logLevel: "error",
  });
  t.after(() => server.close());

  const { MOBILE_LAYOUT_QUERY, computeViewportOffsetTop } =
    await server.ssrLoadModule("/src/services/viewport.ts");

  assert.equal(MOBILE_LAYOUT_QUERY, "(max-width: 767px)");
  // Portrait web layout consumes the visual-viewport offset.
  assert.equal(computeViewportOffsetTop(false, true, 34), 34);
  // Landscape/desktop must not leak an offset into the next portrait layout.
  assert.equal(computeViewportOffsetTop(false, false, 34), 0);
  // Native shells pin #root at 0 and inject safe-area insets separately.
  assert.equal(computeViewportOffsetTop(true, true, 34), 0);
  // Defensive inputs.
  assert.equal(computeViewportOffsetTop(false, true, undefined), 0);
  assert.equal(computeViewportOffsetTop(false, true, Number.NaN), 0);
  assert.equal(computeViewportOffsetTop(false, true, -12), 0);
});

test("web viewport height clamps oversized or invalid visualViewport readings", async (t) => {
  const server = await createServer({
    root: fileURLToPath(new URL("../", import.meta.url)),
    server: { middlewareMode: true },
    appType: "custom",
    logLevel: "error",
  });
  t.after(() => server.close());

  const { computeWebViewportHeight } =
    await server.ssrLoadModule("/src/services/viewport.ts");

  // Keyboard open shrinks visualViewport below innerHeight.
  assert.equal(computeWebViewportHeight(874, 490), 490);
  // Normal state matches innerHeight.
  assert.equal(computeWebViewportHeight(874, 874), 874);
  // Oversized visualViewport (iOS standalone/mid-rotation glitch) must not
  // exceed innerHeight and push the footer off-screen.
  assert.equal(computeWebViewportHeight(874, 960), 874);
  assert.equal(computeWebViewportHeight(402, 874), 402);
  // Transient zero/NaN visualViewport falls back to innerHeight.
  assert.equal(computeWebViewportHeight(874, 0), 874);
  assert.equal(computeWebViewportHeight(874, Number.NaN), 874);
  assert.equal(computeWebViewportHeight(874, undefined), 874);
});

function createMockEventTarget() {
  const listeners = new Map();
  return {
    addEventListener(type, handler) {
      if (!listeners.has(type)) listeners.set(type, new Set());
      listeners.get(type).add(handler);
    },
    removeEventListener(type, handler) {
      listeners.get(type)?.delete(handler);
    },
    emit(type) {
      for (const handler of listeners.get(type) || []) {
        handler();
      }
    },
    listenerCount(type) {
      return listeners.get(type)?.size || 0;
    },
  };
}

test("iOS resume viewport sync triggers on visible/pageshow without blurring inputs", async (t) => {
  const server = await createServer({
    root: fileURLToPath(new URL("../", import.meta.url)),
    server: { middlewareMode: true },
    appType: "custom",
    logLevel: "error",
  });
  t.after(() => server.close());

  const { installIOSResumeViewportSync } =
    await server.ssrLoadModule("/src/services/viewport.ts");

  const docTarget = createMockEventTarget();
  const winTarget = createMockEventTarget();
  let resumeCount = 0;

  const doc = {
    visibilityState: "visible",
    addEventListener: docTarget.addEventListener,
    removeEventListener: docTarget.removeEventListener,
  };
  const win = {
    addEventListener: winTarget.addEventListener,
    removeEventListener: winTarget.removeEventListener,
  };

  // Non-iOS platforms must not attach listeners.
  const noopCleanup = installIOSResumeViewportSync({
    isIOS: false,
    doc,
    win,
    onResume: () => {
      resumeCount += 1;
    },
  });
  assert.equal(docTarget.listenerCount("visibilitychange"), 0);
  assert.equal(winTarget.listenerCount("pageshow"), 0);
  noopCleanup();

  // iOS syncs on visible and pageshow, and does nothing on hidden.
  const cleanup = installIOSResumeViewportSync({
    isIOS: true,
    doc,
    win,
    onResume: () => {
      resumeCount += 1;
    },
  });

  doc.visibilityState = "hidden";
  docTarget.emit("visibilitychange");
  assert.equal(resumeCount, 0);
  assert.equal(winTarget.listenerCount("pagehide"), 0);

  doc.visibilityState = "visible";
  docTarget.emit("visibilitychange");
  winTarget.emit("pageshow");
  assert.equal(resumeCount, 2);

  cleanup();
  assert.equal(docTarget.listenerCount("visibilitychange"), 0);
  assert.equal(winTarget.listenerCount("pageshow"), 0);
});
