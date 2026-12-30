import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { after, before, test } from "node:test";
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { createServer } from "vite";

let server;
let MarkdownViewer;
let I18nProvider;

before(async () => {
  server = await createServer({
    root: fileURLToPath(new URL("../", import.meta.url)),
    server: { middlewareMode: true },
    appType: "custom",
    logLevel: "error",
  });
  ({ MarkdownViewer } = await server.ssrLoadModule("/src/components/MarkdownViewer.tsx"));
  ({ I18nProvider } = await server.ssrLoadModule("/src/i18n/index.tsx"));
});

after(async () => {
  await server?.close();
});

function renderMarkdown(content) {
  return renderToStaticMarkup(
    React.createElement(
      I18nProvider,
      null,
      React.createElement(MarkdownViewer, { content }),
    ),
  );
}

test("renders CJK emphasis adjacent to Chinese punctuation without misaligning strong runs", () => {
  const html = renderMarkdown(
    "Codex 是三家里唯一支持**“压缩中”过渡态**的，但**详情最少——正常情况下就是一条不可展开的单行提示**。",
  );

  assert.match(html, /<strong>“压缩中”过渡态<\/strong>/);
  assert.match(html, /<strong>详情最少——正常情况下就是一条不可展开的单行提示<\/strong>/);
  assert.doesNotMatch(html, /<strong>的，但<\/strong>/);
  assert.doesNotMatch(html, /\*\*/);
});

test("renders CJK emphasis with Chinese brackets and parentheses", () => {
  const html = renderMarkdown("支持**（括号）**与**「引号」**以及**《书名》**。");

  assert.match(html, /<strong>（括号）<\/strong>/);
  assert.match(html, /<strong>「引号」<\/strong>/);
  assert.match(html, /<strong>《书名》<\/strong>/);
  assert.doesNotMatch(html, /\*\*/);
});

test("renders CJK GFM strikethrough while keeping single tilde ranges intact", () => {
  const html = renderMarkdown("支持~~“旧方案”~~新方案，耗时约 21~22 秒（6~7 步）。");

  assert.match(html, /<del>“旧方案”<\/del>/);
  assert.match(html, /21~22/);
  assert.match(html, /6~7/);
  assert.doesNotMatch(html, /<del>22/);
});
