import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { after, before, test } from "node:test";
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { createServer } from "vite";

let server;
let ToolCallCard;
let I18nProvider;

before(async () => {
  server = await createServer({
    root: fileURLToPath(new URL("../", import.meta.url)),
    server: { middlewareMode: true },
    appType: "custom",
    logLevel: "error",
  });
  ({ ToolCallCard } = await server.ssrLoadModule("/src/components/stream/ToolCallCard.tsx"));
  ({ I18nProvider } = await server.ssrLoadModule("/src/i18n/index.tsx"));
});

after(async () => {
  await server?.close();
});

test("search tool output renders verbatim instead of as markdown", () => {
  // Grep separates context groups with "--" lines. Through Markdown that line
  // turns the preceding group into a setext heading (big bold text), so the
  // card used to render mixed font sizes and swallowed line breaks.
  const text = [
    "D:\\repo\\utils\\turnPrompt.ts-544-        return {",
    "miniprogram\\utils\\turnPrompt.ts-545-          action: 'trigger',",
    "D:\\repo\\utils\\turnPrompt.ts-553-      }",
    "--",
    "miniprogram\\pages\\game\\game.ts-3858-        : null;",
    "D:\\repo\\pages\\game\\game.ts-3859-    if (openingCandidate) {",
  ].join("\n");

  const html = renderToStaticMarkup(
    React.createElement(
      I18nProvider,
      null,
      React.createElement(ToolCallCard, {
        kind: "search",
        title: "你来防守|轮到你防守",
        callId: "call_test",
        status: "complete",
        content: [{ type: "text", text }],
        defaultExpanded: true,
      }),
    ),
  );

  assert.match(html, /<pre/);
  assert.doesNotMatch(html, /<h2/);
  assert.match(html, /turnPrompt\.ts-544-/);
});
