import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { after, before, test } from "node:test";
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { createServer } from "vite";

let server;
let ToolCallCard;
let ThinkingBlock;
let I18nProvider;

before(async () => {
  server = await createServer({
    root: fileURLToPath(new URL("../", import.meta.url)),
    server: { middlewareMode: true },
    appType: "custom",
    logLevel: "error",
  });
  ({ ToolCallCard } = await server.ssrLoadModule(
    "/src/components/stream/ToolCallCard.tsx",
  ));
  ({ ThinkingBlock } = await server.ssrLoadModule(
    "/src/components/stream/ThinkingBlock.tsx",
  ));
  ({ I18nProvider } = await server.ssrLoadModule("/src/i18n/index.tsx"));
});

after(async () => {
  await server?.close();
});

function render(element) {
  return renderToStaticMarkup(
    React.createElement(I18nProvider, null, element),
  );
}

test("ThinkingBlock renders duration only when > 1s and supports live active elapsed time", () => {
  const shortHtml = render(
    React.createElement(ThinkingBlock, {
      content: "quick thought",
      durationMs: 900,
    }),
  );
  assert.doesNotMatch(shortHtml, /data-mindfs-block-duration/);

  const doneHtml = render(
    React.createElement(ThinkingBlock, {
      content: "deep thought",
      durationMs: 4200,
    }),
  );
  assert.match(doneHtml, /data-mindfs-block-duration="1"[^>]*>4\.2s</);

  const liveHtml = render(
    React.createElement(ThinkingBlock, {
      content: "thinking now",
      active: true,
      startedAt: Date.now() - 3400,
    }),
  );
  assert.match(liveHtml, /data-mindfs-block-duration="1"[^>]*>[34]s</);
});

test("ToolCallCard renders duration only when > 1s, supports live elapsed time, and skips ask_user", () => {
  const shortHtml = render(
    React.createElement(ToolCallCard, {
      callId: "call-short",
      kind: "read",
      title: "Read file",
      status: "complete",
      durationMs: 1000,
    }),
  );
  assert.doesNotMatch(shortHtml, /data-mindfs-block-duration/);

  const doneHtml = render(
    React.createElement(ToolCallCard, {
      callId: "call-done",
      kind: "execute",
      title: "npm test",
      status: "complete",
      durationMs: 2450,
    }),
  );
  assert.match(doneHtml, /data-mindfs-block-duration="1"[^>]*>2\.5s</);

  const metaFallbackHtml = render(
    React.createElement(ToolCallCard, {
      callId: "call-meta",
      kind: "execute",
      title: "legacy shell",
      status: "complete",
      meta: { durationMs: 65000 },
    }),
  );
  assert.match(metaFallbackHtml, /data-mindfs-block-duration="1"[^>]*>1m 5s</);

  const liveHtml = render(
    React.createElement(ToolCallCard, {
      callId: "call-live",
      kind: "execute",
      title: "long build",
      status: "running",
      startedAt: Date.now() - 5200,
    }),
  );
  assert.match(liveHtml, /data-mindfs-block-duration="1"[^>]*>[56]s</);

  const askUserHtml = render(
    React.createElement(ToolCallCard, {
      callId: "call-ask",
      kind: "ask_user",
      title: "Ask user",
      status: "complete",
      durationMs: 15000,
    }),
  );
  assert.doesNotMatch(askUserHtml, /data-mindfs-block-duration/);
});
