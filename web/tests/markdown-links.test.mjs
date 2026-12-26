import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { after, before, test } from "node:test";
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { createServer } from "vite";
import { shouldScrollMarkdownTarget } from "../src/components/markdownTargetScroll.ts";

let server;
let MarkdownViewer;
let I18nProvider;
let normalizeLocalHrefForSanitize;
let resolveMarkdownHref;

before(async () => {
  server = await createServer({
    root: fileURLToPath(new URL("../", import.meta.url)),
    server: { middlewareMode: true },
    appType: "custom",
    logLevel: "error",
  });
  ({ MarkdownViewer } = await server.ssrLoadModule("/src/components/MarkdownViewer.tsx"));
  ({ I18nProvider } = await server.ssrLoadModule("/src/i18n/index.tsx"));
  ({ normalizeLocalHrefForSanitize, resolveMarkdownHref } = await server.ssrLoadModule(
    "/src/components/markdownLinks.ts",
  ));
});

after(async () => {
  await server?.close();
});

function renderMarkdownWithFileClick(content, currentPath = "") {
  return renderToStaticMarkup(
    React.createElement(
      I18nProvider,
      null,
      React.createElement(MarkdownViewer, {
        content,
        currentPath,
        onFileClick: () => {},
      }),
    ),
  );
}

test("resolves Windows file://, POSIX file://, drive paths, and relative paths", () => {
  assert.equal(
    resolveMarkdownHref(
      "",
      "file:///D:/mindfs/server/internal/kanban/orchestration_execution.go#L51-L113",
    ),
    "D:/mindfs/server/internal/kanban/orchestration_execution.go#L51-L113",
  );
  assert.equal(
    resolveMarkdownHref("", "file:///D:/my%20docs/plan.md#L10"),
    "D:/my docs/plan.md#L10",
  );
  assert.equal(
    resolveMarkdownHref("", "file://localhost/D:/mindfs/README.md"),
    "D:/mindfs/README.md",
  );
  assert.equal(
    resolveMarkdownHref("", "file:///Users/alice/project/README.md#L5-L9"),
    "/Users/alice/project/README.md#L5-L9",
  );
  assert.equal(
    resolveMarkdownHref("", "D:\\mindfs\\web\\src\\App.tsx:42"),
    "D:/mindfs/web/src/App.tsx:42",
  );
  assert.equal(
    resolveMarkdownHref("", "./README.md:10"),
    "README.md:10",
  );
  assert.equal(
    resolveMarkdownHref("docs/guide.md", "../README.md#L3"),
    "README.md#L3",
  );
  // Malformed percent encoding should not throw.
  assert.equal(
    resolveMarkdownHref("", "docs/100%done.md"),
    "docs/100%done.md",
  );
});

test("renders local file links as clickable anchors instead of stripping href to empty", () => {
  const cases = [
    "[exec](file:///D:/mindfs/server/internal/kanban/orchestration_execution.go#L51-L113)",
    "[pkg](file:///D:/mindfs/web/package.json#L37)",
    "[posix](file:///Users/alice/project/README.md#L10-L20)",
    "[winSlash](D:/mindfs/web/src/App.tsx)",
    "[winBackslash](C:\\project\\README.md)",
    "[winBackslash2](D:\\mindfs\\web\\src\\App.tsx)",
    "[topLine](README.md:10)",
    "[makefileLine](Makefile:25)",
    "[winRelLine](web\\src\\App.tsx:10)",
    "[rel](web/src/App.tsx)",
  ];

  for (const markdown of cases) {
    const html = renderMarkdownWithFileClick(markdown);
    assert.match(
      html,
      /<a href="#"[^>]*style="[^"]*cursor:pointer/,
      `expected clickable local file link for: ${markdown}\ngot: ${html}`,
    );
    assert.doesNotMatch(html, /\bnode="/);
  }
});

test("still strips dangerous URL schemes like javascript:, vbscript:, and data:", () => {
  assert.equal(normalizeLocalHrefForSanitize("javascript:alert(1)"), "javascript:alert(1)");
  assert.equal(normalizeLocalHrefForSanitize("javascript:1"), "javascript:1");
  assert.equal(normalizeLocalHrefForSanitize("vbscript:msgbox(1)"), "vbscript:msgbox(1)");
  assert.equal(normalizeLocalHrefForSanitize("data:text/html,<script>alert(1)</script>"), "data:text/html,<script>alert(1)</script>");

  for (const markdown of [
    "[xss1](javascript:alert(1))",
    "[xss2](JAVASCRIPT:1)",
    "[xss3](vbscript:msgbox(1))",
    "[xss4](data:text/html;base64,PHNjcmlwdD4=)",
    '<a href="javascript:alert(1)">xss5</a>',
  ]) {
    const html = renderMarkdownWithFileClick(markdown);
    assert.doesNotMatch(html, /cursor:pointer/, `unsafe link must not be clickable: ${markdown}\ngot: ${html}`);
    assert.doesNotMatch(html, /javascript:|vbscript:|data:/i, `unsafe scheme leaked: ${markdown}\ngot: ${html}`);
  }
});

test("keeps external links intact", () => {
  const html = renderMarkdownWithFileClick("[site](https://example.com/docs)");
  assert.match(html, /<a href="https:\/\/example\.com\/docs"[^>]*cursor:pointer/);
});

test("allows data:image and blob: URLs on img src while still blocking unsafe data: URLs", () => {
  const pngData = "data:image/png;base64,iVBORw0KGgo=";
  const webpData = "data:image/webp;base64,UklGRg==";
  const blobUrl = "blob:https://example.com/preview-1";

  const mdImgHtml = renderMarkdownWithFileClick(`![shot](${pngData})`);
  assert.match(mdImgHtml, /<img[^>]*src="data:image\/png;base64,iVBORw0KGgo="[^>]*alt="shot"/);

  const rawImgHtml = renderMarkdownWithFileClick(`<img src="${webpData}" alt="raw" />`);
  assert.match(rawImgHtml, /<img[^>]*src="data:image\/webp;base64,UklGRg=="[^>]*alt="raw"/);

  const blobImgHtml = renderMarkdownWithFileClick(`![blob](${blobUrl})`);
  assert.match(blobImgHtml, /<img[^>]*src="blob:https:\/\/example\.com\/preview-1"[^>]*alt="blob"/);

  const badImgHtml = renderMarkdownWithFileClick("![bad](data:text/html;base64,PHNjcmlwdD4=)");
  assert.doesNotMatch(badImgHtml, /data:text\/html/i);
  assert.doesNotMatch(badImgHtml, /<img\b/i);

  const dataHrefHtml = renderMarkdownWithFileClick(`[link](${pngData})`);
  assert.doesNotMatch(dataHrefHtml, /data:image/i);
  assert.match(mdImgHtml, /<img[^>]*role="button"[^>]*tabindex="0"[^>]*style="cursor:pointer"/);
  assert.match(blobImgHtml, /<img[^>]*role="button"[^>]*tabindex="0"[^>]*style="cursor:pointer"/);
  assert.doesNotMatch(mdImgHtml, /title="data:image/i);
});

test("standalone markdown images are clickable while images inside links defer to the link", () => {
  const standaloneExternal = renderMarkdownWithFileClick("![desktop](https://example.com/desktop.webp)");
  assert.match(
    standaloneExternal,
    /<img[^>]*src="https:\/\/example\.com\/desktop\.webp"[^>]*role="button"[^>]*tabindex="0"[^>]*style="cursor:pointer"/,
    `expected interactive standalone external image, got: ${standaloneExternal}`,
  );

  const linkedExternal = renderMarkdownWithFileClick(
    "[![desktop](https://example.com/desktop.webp)](https://example.com/docs)",
  );
  assert.match(linkedExternal, /<a href="https:\/\/example\.com\/docs"/);
  assert.doesNotMatch(
    linkedExternal,
    /<img[^>]*role="button"/,
    `image inside external link must not become a nested button: ${linkedExternal}`,
  );

  const linkedInline = renderMarkdownWithFileClick(
    "[![inline](data:image/png;base64,iVBORw0KGgo=)](README.md)",
  );
  assert.match(linkedInline, /<a href="#"[^>]*style="[^"]*cursor:pointer/);
  assert.doesNotMatch(
    linkedInline,
    /<img[^>]*role="button"/,
    `inline image inside local link must not become a nested button: ${linkedInline}`,
  );

  const linkedLocal = renderMarkdownWithFileClick(
    "[![desktop](https://example.com/desktop.webp)](README.md)",
  );
  assert.match(linkedLocal, /<a href="#"[^>]*style="[^"]*cursor:pointer/);
  assert.doesNotMatch(
    linkedLocal,
    /<img[^>]*role="button"/,
    `image inside local link must not become a nested button: ${linkedLocal}`,
  );

  const markdownViewer = readFileSync(new URL("../src/components/MarkdownViewer.tsx", import.meta.url), "utf8");
  const btwDrawer = readFileSync(new URL("../src/components/BTWDrawer.tsx", import.meta.url), "utf8");
  const app = readFileSync(new URL("../src/App.tsx", import.meta.url), "utf8");

  assert.match(
    markdownViewer,
    /<MarkdownImage[\s\S]*?onFileClick=\{hasFileClick \? handleOpenFile : undefined\}/,
    "MarkdownViewer should pass onFileClick into MarkdownImage",
  );
  assert.match(
    markdownViewer,
    /if \(canOpenLocalFile\) \{\s*onFileClick\?\.\(resolvedFilePath\);/,
    "MarkdownImage click should open resolved local image files via onFileClick",
  );
  assert.match(
    markdownViewer,
    /else if \(canPreviewInline\) \{\s*setPreviewOpen\(true\);/,
    "MarkdownImage click should open inline images in ImagePreview",
  );
  assert.match(btwDrawer, /<MarkdownViewer[\s\S]*?onFileClick=\{onFileClick\}/);
  assert.match(app, /<BTWDrawer[\s\S]*?onFileClick=\{handleBTWDrawerFileClick\}/);
});

test("session markdown file links open directly without switching sidebar to related files", () => {
  const app = readFileSync(new URL("../src/App.tsx", import.meta.url), "utf8");
  const sessionViewer = readFileSync(
    new URL("../src/components/SessionViewer.tsx", import.meta.url),
    "utf8",
  );

  const linkHandlerStart = app.indexOf("const handleSelectedSessionFileLinkClick =");
  const linkHandlerEnd = app.indexOf("const drawerSessionSnapshot =", linkHandlerStart);
  assert.ok(
    linkHandlerStart >= 0 && linkHandlerEnd > linkHandlerStart,
    "main session file link handler should exist",
  );
  const linkHandler = app.slice(linkHandlerStart, linkHandlerEnd);
  assert.doesNotMatch(
    linkHandler,
    /setProjectTreeTabRequest/,
    "markdown file links must not force-switch the sidebar to the related files tab",
  );
  assert.match(
    linkHandler,
    /actionHandlersRef\.current\.open\(\{\s*path:\s*trimmed,\s*root\s*\}\)/,
    "markdown file links should open the target file directly",
  );
  assert.match(app, /onFileLinkClick=\{handleSelectedSessionFileLinkClick\}/);
  assert.match(app, /onFileLinkClick=\{handleDrawerSessionFileLinkClick\}/);
  assert.match(
    sessionViewer,
    /const handleMarkdownFileClick = useCallback\(\(path: string\) => \{\s*if \(onFileLinkClickRef\.current\) \{\s*onFileLinkClickRef\.current\(path\);/,
    "SessionViewer markdown file clicks should route to onFileLinkClick",
  );
});

test("CodeViewer and MarkdownViewer wait for visibility and honor targetLineNonce when scrolling to target lines", () => {
  const app = readFileSync(new URL("../src/App.tsx", import.meta.url), "utf8");
  const fileViewer = readFileSync(new URL("../src/components/FileViewer.tsx", import.meta.url), "utf8");
  const codeViewer = readFileSync(new URL("../src/components/CodeViewer.tsx", import.meta.url), "utf8");
  const markdownViewer = readFileSync(new URL("../src/components/MarkdownViewer.tsx", import.meta.url), "utf8");

  assert.match(app, /const targetLineNonce = parsedLocation\.targetLine\s*\?\s*requestId\s*:\s*undefined;/);
  assert.match(fileViewer, /<CodeViewer[\s\S]*?targetLineNonce=\{file\.targetLineNonce\}[\s\S]*?isVisible=\{isVisible\}[\s\S]*?scrollContainerRef=\{scrollRef\}/);
  assert.match(fileViewer, /<MarkdownViewer[\s\S]*?targetLineNonce=\{file\.targetLineNonce\}[\s\S]*?scrollContainerRef=\{scrollRef\}[\s\S]*?isVisible=\{isVisible\}/);
  assert.match(codeViewer, /if \(!isVisible \|\| !targetLine \|\| targetLine < 1\) return;/);
  assert.match(codeViewer, /scrollElementIntoCenter\(target, scrollContainerRef\?\.current\)/);
  assert.match(markdownViewer, /if \(!isVisible \|\| !targetLine \|\| targetLine < 1/);
  assert.match(markdownViewer, /prev\.targetLineNonce === next\.targetLineNonce/);
  assert.match(markdownViewer, /!shouldScrollMarkdownTarget\(/);
  assert.match(
    markdownViewer,
    /lastScrolledTargetAvailableRef\.current = targetAvailable;/,
  );
});

test("markdown target scroll locks repeated out-of-range fallbacks and retries once the target line exists", () => {
  const key = "20000:7";
  // First attempt on a truncated preview scrolls to the fallback block.
  assert.equal(shouldScrollMarkdownTarget("", key, false, false), true);
  // Repeated visibility/content refreshes while the line is still out of
  // range must not keep jumping back to the fallback block.
  assert.equal(shouldScrollMarkdownTarget(key, key, false, false), false);
  // Full content arrives with the requested line: scroll again and lock it.
  assert.equal(shouldScrollMarkdownTarget(key, key, false, true), true);
  // Already scrolled to an available target: do not re-scroll on refreshes.
  assert.equal(shouldScrollMarkdownTarget(key, key, true, true), false);
  // A new navigation nonce always retries.
  assert.equal(shouldScrollMarkdownTarget(key, "20000:8", true, true), true);
  // Content shrinking so the target is out of range again allows one fallback.
  assert.equal(shouldScrollMarkdownTarget(key, key, true, false), true);
});
