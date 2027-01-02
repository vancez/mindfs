import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { after, before, test } from "node:test";
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { createServer } from "vite";

let server;
let ToolCallCard;
let buildDetailSections;
let isMarkdownImageOnlyText;
let truncateToolDetailText;
let MAX_TOOL_DETAIL_CHARS;
let formatToolCallFallbackResult;
let searchSessionTimeline;
let I18nProvider;

before(async () => {
  server = await createServer({
    root: fileURLToPath(new URL("../", import.meta.url)),
    server: { middlewareMode: true },
    appType: "custom",
    logLevel: "error",
  });
  ({
    ToolCallCard,
    buildDetailSections,
    isMarkdownImageOnlyText,
    truncateToolDetailText,
    MAX_TOOL_DETAIL_CHARS,
  } = await server.ssrLoadModule("/src/components/stream/ToolCallCard.tsx"));
  ({ formatToolCallFallbackResult } = await server.ssrLoadModule(
    "/src/components/SessionViewer.tsx",
  ));
  ({ searchSessionTimeline } = await server.ssrLoadModule(
    "/src/components/sessionSearch.ts",
  ));
  ({ I18nProvider } = await server.ssrLoadModule("/src/i18n/index.tsx"));
});

after(async () => {
  await server?.close();
});

function renderToolCard(props) {
  return renderToStaticMarkup(
    React.createElement(
      I18nProvider,
      null,
      React.createElement(ToolCallCard, {
        callId: "call_test",
        status: "complete",
        defaultExpanded: true,
        ...props,
      }),
    ),
  );
}

test("buildDetailSections and ToolCallCard render direct http(s), data:image, and blob image items as <img>", () => {
  const cases = [
    { path: "https://example.com/pic.png", text: "remote pic" },
    { path: "data:image/png;base64,iVBORw0KGgo=", text: "inline png" },
    { path: "blob:https://example.com/uuid-1", text: "blob preview" },
  ];

  for (const item of cases) {
    const sections = buildDetailSections([{ type: "image", ...item }], [], undefined, "read");
    assert.equal(sections.length, 1);
    assert.deepEqual(sections[0], {
      type: "image",
      src: item.path,
      alt: item.text,
      isDirectUrl: true,
    });

    const html = renderToolCard({
      kind: "read",
      title: "Read image",
      content: [{ type: "image", ...item }],
    });
    assert.match(html, /<img\b/);
    assert.ok(html.includes(`src="${item.path}"`), `expected src=${item.path} in ${html}`);
    assert.ok(html.includes(`alt="${item.text}"`), `expected alt=${item.text} in ${html}`);
    assert.match(html, /max-width:\s*100%/i);
    assert.match(html, /<img[^>]*role="button"[^>]*tabindex="0"/);
    assert.match(html, /cursor:\s*pointer/i);
    if (item.path.startsWith("data:")) {
      assert.doesNotMatch(html, /title="data:image/i);
    }
  }
});

test("workspace image items normalize paths and fall back to text or path without rootId", () => {
  const sections = buildDetailSections(
    [
      { type: "image", path: "D:\\repo\\.mindfs\\upload\\123\\shot.png", text: "shot.png" },
      { type: "image", path: "./assets/diagram.webp" },
      { type: "image", path: "", text: "fallback only" },
      { type: "image", path: "", text: "" },
    ],
    [],
    "D:\\repo",
    "read",
  );
  assert.equal(sections.length, 3);
  assert.deepEqual(sections[0], {
    type: "image",
    src: ".mindfs/upload/123/shot.png",
    alt: "shot.png",
    displayPath: ".mindfs/upload/123/shot.png",
    isDirectUrl: false,
  });
  assert.deepEqual(sections[1], {
    type: "image",
    src: "assets/diagram.webp",
    alt: "",
    displayPath: "assets/diagram.webp",
    isDirectUrl: false,
  });
  assert.deepEqual(sections[2], {
    type: "image",
    src: "",
    alt: "fallback only",
    displayPath: "",
    isDirectUrl: false,
  });

  // Without rootId, workspace-relative image shows text or path fallback instead of blank or broken img.
  const htmlWithText = renderToolCard({
    kind: "read",
    title: "Read screenshot",
    content: [{ type: "image", path: ".mindfs/upload/123/shot.png", text: "Screenshot alt" }],
  });
  assert.doesNotMatch(htmlWithText, /<img\b/);
  assert.match(htmlWithText, /Screenshot alt/);

  const htmlPathOnly = renderToolCard({
    kind: "read",
    title: "Read diagram",
    content: [{ type: "image", path: ".mindfs/upload/123/diagram.png" }],
  });
  assert.doesNotMatch(htmlPathOnly, /<img\b/);
  assert.match(htmlPathOnly, /\.mindfs\/upload\/123\/diagram\.png/);
});

test("unsafe data:text/html in image item is not treated as a direct image URL", () => {
  const sections = buildDetailSections(
    [{ type: "image", path: "data:text/html;base64,PHNjcmlwdD4=", text: "bad" }],
    [],
    undefined,
    "read",
  );
  assert.equal(sections.length, 1);
  assert.equal(sections[0].isDirectUrl, false);

  const html = renderToolCard({
    kind: "read",
    title: "Unsafe image",
    content: [{ type: "image", path: "data:text/html;base64,PHNjcmlwdD4=", text: "safe fallback" }],
  });
  assert.doesNotMatch(html, /<img\b/);
  assert.match(html, /safe fallback/);
});

test("read/search text containing only Markdown image link(s) renders via MarkdownViewer instead of verbatim code", () => {
  assert.equal(isMarkdownImageOnlyText("![image.png](.mindfs/upload/abc/image.png)"), true);
  assert.equal(
    isMarkdownImageOnlyText(
      "\n![a.png](.mindfs/upload/1/a.png)\n\n![b.png](https://example.com/b.png \"b\")\n",
    ),
    true,
  );
  assert.equal(
    isMarkdownImageOnlyText("![shot](data:image/png;base64,iVBORw0KGgo=)"),
    true,
  );
  assert.equal(isMarkdownImageOnlyText("# Title\n![a.png](a.png)"), false);
  assert.equal(isMarkdownImageOnlyText("1: ![a.png](a.png)"), false);
  assert.equal(isMarkdownImageOnlyText("docs/a.md:10:![a.png](a.png)"), false);
  assert.equal(isMarkdownImageOnlyText("[link](a.png)"), false);
  assert.equal(isMarkdownImageOnlyText("![a.png](a.png) extra text"), false);

  // Markdown image link with direct data URL in read kind renders <img> and NOT <pre>.
  const dataMd = "![shot.png](data:image/png;base64,iVBORw0KGgo=)";
  const readSections = buildDetailSections([{ type: "text", text: dataMd }], [], undefined, "read");
  assert.equal(readSections.length, 1);
  assert.equal(readSections[0].type, "text");
  assert.equal(readSections[0].isVerbatimCode, false);

  const readHtml = renderToolCard({
    kind: "read",
    title: "Read image",
    content: [{ type: "text", text: dataMd }],
  });
  assert.doesNotMatch(readHtml, /<pre\b/);
  assert.match(readHtml, /<img[^>]*src="data:image\/png;base64,iVBORw0KGgo="[^>]*alt="shot\.png"/);

  // Workspace markdown image link in search kind also skips verbatim code fence.
  const wsMd = "![image.png](.mindfs/upload/123/image.png)";
  const searchSections = buildDetailSections([{ type: "text", text: wsMd }], [], undefined, "search");
  assert.equal(searchSections.length, 1);
  assert.equal(searchSections[0].isVerbatimCode, false);

  const searchHtml = renderToolCard({
    kind: "search",
    title: "Find image",
    content: [{ type: "text", text: wsMd }],
  });
  assert.doesNotMatch(searchHtml, /<pre\b/);
  assert.match(searchHtml, /image\.png/);

  // Regular read file output (with line numbers and markdown image inside code) stays verbatim code block.
  const codeText = "Showing lines 1-2 of 2\n1: # README\n2: ![image.png](.mindfs/upload/123/image.png)";
  const codeSections = buildDetailSections(
    [{ type: "text", text: codeText, path: "README.md" }],
    [],
    undefined,
    "read",
  );
  assert.equal(codeSections.length, 1);
  assert.equal(codeSections[0].isVerbatimCode, true);

  const codeHtml = renderToolCard({
    kind: "read",
    title: "README.md",
    content: [{ type: "text", text: codeText, path: "README.md" }],
  });
  assert.match(codeHtml, /<pre\b/);
  assert.doesNotMatch(codeHtml, /<img\b/);
});

test("formatToolCallFallbackResult prefers meta.output over meta.input and keeps read empty", () => {
  assert.equal(
    formatToolCallFallbackResult({
      kind: "other",
      meta: { input: '{"query":"foo"}', output: "actual tool output" },
    }),
    "actual tool output",
  );

  assert.equal(
    formatToolCallFallbackResult({
      kind: "other",
      meta: { input: '{"query":"foo"}', output: "   " },
    }),
    '{"query":"foo"}',
  );

  assert.equal(
    formatToolCallFallbackResult({
      kind: "todo",
      meta: {
        input: JSON.stringify({
          todos: [
            { content: "done item", status: "completed" },
            { content: "active item", status: "in_progress", activeForm: "working" },
          ],
        }),
      },
    }),
    "- [x] done item\n- [ ] working _(in progress)_",
  );

  assert.equal(
    formatToolCallFallbackResult({
      kind: "read",
      meta: { input: '{"path":"a.ts"}', output: "file text" },
    }),
    "",
  );

  // ToolCallCard renders meta.output when no content is present, rather than meta.input.
  const html = renderToolCard({
    kind: "other",
    title: "mcp_tool",
    meta: { input: '{"secret_arg":"only_input"}', output: "real_output_body" },
    getFallbackResult: formatToolCallFallbackResult,
  });
  assert.match(html, /real_output_body/);
  assert.doesNotMatch(html, /only_input/);

  // When content is present, meta.input is not shown.
  const withContentHtml = renderToolCard({
    kind: "other",
    title: "mcp_tool",
    content: [{ type: "text", text: "structured_result" }],
    meta: { input: '{"secret_arg":"only_input"}' },
    getFallbackResult: formatToolCallFallbackResult,
  });
  assert.match(withContentHtml, /structured_result/);
  assert.doesNotMatch(withContentHtml, /only_input/);
});

test("oversized text is safely truncated with notice without freezing and large image data URIs stay intact", () => {
  const shortText = "hello world";
  assert.equal(truncateToolDetailText(shortText), shortText);

  const line = "const value = { key: 'sample', count: 42 };\n";
  const hugeCode = line.repeat(Math.ceil((400 * 1024) / line.length));
  assert.ok(hugeCode.length > MAX_TOOL_DETAIL_CHARS * 2);

  const t0 = performance.now();
  const sections = buildDetailSections(
    [{ type: "text", text: hugeCode, path: "bundle.ts" }],
    [],
    undefined,
    "read",
  );
  const html = renderToolCard({
    kind: "read",
    title: "bundle.ts",
    content: [{ type: "text", text: hugeCode, path: "bundle.ts" }],
  });
  const elapsedMs = performance.now() - t0;

  assert.equal(sections.length, 1);
  assert.match(sections[0].markdown, /… \[truncated \d+ chars\]/);
  // Large verbatim code skips syntax-highlight token explosion.
  assert.ok(sections[0].markdown.startsWith("```\n"), "expected unhighlighted fence for >64KiB code");
  assert.match(html, /… \[truncated \d+ chars\]/);
  assert.ok(elapsedMs < 1000, `rendering 400KB read output took too long: ${elapsedMs.toFixed(1)}ms`);

  // Large base64 image data URI (>128KiB) must not be truncated.
  const largeDataUri = `data:image/png;base64,${"A".repeat(MAX_TOOL_DETAIL_CHARS + 1024)}`;
  const imgSections = buildDetailSections(
    [{ type: "image", path: largeDataUri, text: "large.png" }],
    [],
    undefined,
    "read",
  );
  assert.equal(imgSections.length, 1);
  assert.equal(imgSections[0].src.length, largeDataUri.length);

  const mdImgOnly = `![large.png](${largeDataUri})`;
  const mdSections = buildDetailSections(
    [{ type: "text", text: mdImgOnly }],
    [],
    undefined,
    "read",
  );
  assert.equal(mdSections.length, 1);
  assert.equal(mdSections[0].markdown.length, mdImgOnly.length);
});

test("sessionSearch aligns with image content and output-before-input fallback", () => {
  const timeline = [
    {
      id: "t-img",
      type: "tool",
      toolCall: {
        callId: "c-img",
        kind: "read",
        status: "complete",
        title: "Read img",
        content: [
          { type: "image", path: ".mindfs/a.png", text: "needle alt" },
          { type: "text", text: "needle caption" },
        ],
        meta: { input: "needle input" },
      },
    },
    {
      id: "t-fallback",
      type: "tool",
      toolCall: {
        callId: "c-fb",
        kind: "other",
        status: "complete",
        title: "Generic tool",
        meta: { input: "needle input", output: "needle output" },
      },
    },
  ];
  const matches = searchSessionTimeline(timeline, "needle");
  assert.deepEqual(
    matches.map((m) => [m.itemIndex, m.field, m.fieldIndex]),
    [
      [0, "content", 0],
      [1, "output", 0],
    ],
  );
});

test("read sections show the relative file path above the code block", () => {
  const text = "Showing lines 1-2 of 2\n1: const a = 1;\n2: const b = 2;";
  const sections = buildDetailSections(
    [{ type: "text", text }],
    [{ path: "D:\\mindfs\\web\\src\\App.tsx" }],
    "D:\\mindfs",
    "read",
  );
  assert.equal(sections.length, 1);
  assert.equal(sections[0].type, "text");
  assert.equal(sections[0].displayPath, "web/src/App.tsx");

  const html = renderToolCard({
    kind: "read",
    title: "App.tsx",
    content: [{ type: "text", text }],
    locations: [{ path: "D:\\mindfs\\web\\src\\App.tsx" }],
    rootPath: "D:\\mindfs",
  });
  assert.match(html, /web\/src\/App\.tsx/);

  const searchSections = buildDetailSections(
    [{ type: "text", text: "foo.ts:1:match" }],
    [{ path: "D:\\mindfs\\foo.ts" }],
    "D:\\mindfs",
    "search",
  );
  assert.equal(searchSections[0].displayPath, undefined);

  const noLocation = buildDetailSections(
    [{ type: "text", text }],
    [],
    "D:\\mindfs",
    "read",
  );
  assert.equal(noLocation[0].displayPath, undefined);
});
