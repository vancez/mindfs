import assert from "node:assert/strict";
import { performance } from "node:perf_hooks";
import { fileURLToPath } from "node:url";
import { after, before, test } from "node:test";
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { unified } from "unified";
import remarkParse from "remark-parse";
import remarkGfm from "remark-gfm";
import remarkMath from "remark-math";
import remarkRehype from "remark-rehype";
import rehypeRaw from "rehype-raw";
import rehypeSanitize, { defaultSchema } from "rehype-sanitize";
import rehypeKatex from "rehype-katex";
import { createServer } from "vite";
import { remarkRepairAutolinks } from "../src/components/markdownAutolinks.ts";
import { normalizeMarkdownMathDelimiters } from "../src/components/markdownMathDelimiters.ts";

let server;
let searchMod;
let highlightMod;
let inlineTokenMod;
let InlineTokenText;

before(async () => {
  server = await createServer({
    root: fileURLToPath(new URL("../", import.meta.url)),
    server: { middlewareMode: true },
    appType: "custom",
    logLevel: "error",
  });
  searchMod = await server.ssrLoadModule("/src/components/sessionSearch.ts");
  highlightMod = await server.ssrLoadModule("/src/components/SearchHighlight.tsx");
  inlineTokenMod = await server.ssrLoadModule("/src/components/inlineTokenModel.ts");
  ({ InlineTokenText } = await server.ssrLoadModule("/src/components/InlineTokenText.tsx"));
});

after(async () => {
  await server?.close();
});

test("empty or whitespace queries return no matches", () => {
  const timeline = [{ id: "u", type: "user_text", content: "hello" }];
  assert.deepEqual(searchMod.searchSessionTimeline(timeline, ""), []);
  assert.deepEqual(searchMod.searchSessionTimeline(timeline, "   "), []);
});

test("searches user, assistant, thought, tool, plan and task content case-insensitively", () => {
  const timeline = [
    { id: "u", type: "user_text", content: "Hello there HELLO" },
    { id: "a", type: "assistant_text", content: "A hello reply" },
    { id: "th", type: "thought", content: "thinking about HELLO" },
    {
      id: "t",
      type: "tool",
      toolCall: {
        callId: "c1",
        kind: "read",
        status: "complete",
        title: "Read hello.txt",
        content: [{ type: "text", text: "hello from tool output" }],
      },
    },
    { id: "p", type: "plan", planUpdate: { content: "hello plan" } },
    {
      id: "td",
      type: "todo",
      todoUpdate: { items: [{ content: "hello todo", status: "pending" }] },
    },
    {
      id: "tk",
      type: "tasks",
      tasksUpdate: { items: [{ id: "1", subject: "hello task", status: "pending" }] },
    },
    { id: "miss", type: "assistant_text", content: "nothing to see" },
  ];
  const matches = searchMod.searchSessionTimeline(timeline, "  hello ");
  assert.deepEqual(
    matches.map((m) => [m.itemIndex, m.itemType, m.field, m.start, m.requiresExpand]),
    [
      [0, "user_text", "content", 0, false],
      [0, "user_text", "content", 12, false],
      [1, "assistant_text", "content", 2, false],
      [2, "thought", "content", 15, true],
      [3, "tool", "title", 5, false],
      [3, "tool", "content", 0, true],
      [4, "plan", "content", 0, false],
      [5, "todo", "todo", 0, false],
      [6, "tasks", "task", 0, false],
    ],
  );
});

test("tool fields mirror displayed output without double counting mirrored meta", () => {
  const timeline = [
    {
      id: "t1",
      type: "tool",
      toolCall: {
        callId: "c1",
        kind: "read",
        status: "complete",
        title: "Read file",
        content: [{ type: "text", text: "needle output" }],
        meta: { output: "needle output", input: "needle input" },
        locations: [{ path: "src/needle.ts", line: 3 }],
      },
    },
    {
      id: "t2",
      type: "tool",
      toolCall: {
        callId: "c2",
        kind: "execute",
        status: "complete",
        title: "Run check",
        meta: { command: "grep needle", output: "needle result" },
      },
    },
  ];
  const matches = searchMod.searchSessionTimeline(timeline, "needle");
  assert.deepEqual(
    matches.map((m) => [m.itemIndex, m.field, m.requiresExpand]),
    [
      [0, "content", true],
      [0, "location", true],
      [1, "command", true],
      [1, "output", true],
    ],
  );
});

test("snippets include surrounding context and collapse whitespace", () => {
  const text = `${"a".repeat(40)}\n  target   words\n${"b".repeat(60)}`;
  const start = text.indexOf("target");
  const snippet = searchMod.buildSessionSearchSnippet(text, start, "target".length);
  assert.ok(snippet.startsWith("…"));
  assert.ok(snippet.endsWith("…"));
  assert.ok(snippet.includes("target words"));
  assert.ok(!snippet.includes("\n"));
});

test("highlight segments split text case-insensitively", () => {
  const parts = highlightMod.splitHighlightedText("Hello hello HELLO", "hello");
  assert.deepEqual(parts, [
    { text: "Hello", matched: true },
    { text: " ", matched: false },
    { text: "hello", matched: true },
    { text: " ", matched: false },
    { text: "HELLO", matched: true },
  ]);
  assert.equal(highlightMod.splitHighlightedText("Hello", "missing"), null);
  assert.equal(highlightMod.splitHighlightedText("Hello", "  "), null);
});

test("rehype highlight wraps markdown text and code but skips katex subtrees", () => {
  const tree = {
    type: "root",
    children: [
      {
        type: "element",
        tagName: "p",
        properties: {},
        children: [{ type: "text", value: "find find" }],
      },
      {
        type: "element",
        tagName: "pre",
        properties: {},
        children: [
          {
            type: "element",
            tagName: "code",
            properties: {},
            children: [{ type: "text", value: "find inside code" }],
          },
        ],
      },
      {
        type: "element",
        tagName: "span",
        properties: { className: ["katex"] },
        children: [{ type: "text", value: "find in math" }],
      },
    ],
  };
  highlightMod.rehypeHighlightSessionSearch({
    query: "find",
    active: true,
  })(tree);
  const paragraph = tree.children[0];
  assert.deepEqual(
    paragraph.children.map((child) => [child.tagName || "#text", child.type]),
    [["mark", "element"], ["#text", "text"], ["mark", "element"]],
  );
  assert.deepEqual(paragraph.children[0].properties.className, [
    highlightMod.SESSION_SEARCH_HIT_CLASS,
    highlightMod.SESSION_SEARCH_HIT_ACTIVE_CLASS,
  ]);
  assert.deepEqual(
    tree.children[1].children[0].children.map((child) => [
      child.tagName || "#text",
      child.type,
      child.tagName === "mark" ? child.children[0].value : child.value,
    ]),
    [
      ["mark", "element", "find"],
      ["#text", "text", " inside code"],
    ],
  );
  assert.deepEqual(tree.children[2].children, [
    { type: "text", value: "find in math" },
  ]);
});

test("rehype highlight marks only the active occurrence", () => {
  const tree = {
    type: "root",
    children: [
      {
        type: "element",
        tagName: "p",
        properties: {},
        children: [{ type: "text", value: "find one find two find" }],
      },
    ],
  };
  highlightMod.rehypeHighlightSessionSearch({
    query: "find",
    active: true,
    activeOccurrence: 1,
  })(tree);
  const marks = tree.children[0].children.filter(
    (child) => child.tagName === "mark",
  );
  assert.equal(marks.length, 3);
  assert.deepEqual(
    marks.map((mark) =>
      mark.properties.className.includes(highlightMod.SESSION_SEARCH_HIT_ACTIVE_CLASS),
    ),
    [false, true, false],
  );
});

test("countHighlightOccurrences counts case-insensitive matches", () => {
  assert.equal(highlightMod.countHighlightOccurrences("Foo foo FOO", "foo"), 3);
  assert.equal(highlightMod.countHighlightOccurrences("none", "foo"), 0);
  assert.equal(highlightMod.countHighlightOccurrences("anything", "  "), 0);
});

test("prose occurrence counts code and ignores math, raw HTML and link destinations", () => {
  const markdown = [
    "prose needle here",
    "",
    "`needle` inline",
    "",
    "```",
    "needle",
    "```",
    "",
    "[needle link](http://example.com/needle) and needle end",
  ].join("\n");
  const starts = [];
  for (let from = 0; ; ) {
    const at = markdown.indexOf("needle", from);
    if (at < 0) break;
    starts.push(at);
    from = at + "needle".length;
  }
  assert.equal(starts.length, 6);
  assert.deepEqual(
    starts.map((start) =>
      searchMod.computeProseMatchOccurrence(markdown, "needle", start),
    ),
    [0, 1, 2, 3, -1, 4],
  );
});

test("prose occurrence ignores hidden structural Markdown and keeps rendered autolink text", () => {
  const cases = [
    { markdown: "1. alpha\n2. beta\nvalue 2 here", query: "2", expected: [-1, 0] },
    { markdown: "see <https://example.com/a?x=2> end", query: "2", expected: [0] },
    { markdown: "see <https://example.com/a?x=2> end", query: "example", expected: [0] },
    { markdown: "math $x 2$ end 2", query: "2", expected: [-1, 0] },
    { markdown: "para\n\n    code 2\n\nend 2", query: "2", expected: [0, 1] },
    { markdown: "> ```\n> code 2\n> ```\nend 2", query: "2", expected: [0, 1] },
    { markdown: "<pre>html 2</pre>\n\nend 2", query: "2", expected: [-1, 0] },
  ];
  for (const { markdown, query, expected } of cases) {
    const starts = [];
    const lower = markdown.toLowerCase();
    for (let from = 0; ; ) {
      const at = lower.indexOf(query, from);
      if (at < 0) break;
      starts.push(at);
      from = at + query.length;
    }
    assert.deepEqual(
      starts.map((start) =>
        searchMod.computeProseMatchOccurrence(markdown, query, start),
      ),
      expected,
      markdown,
    );
  }
});

test("user message search counts only the text rendered by InlineTokenText", () => {
  const content =
    "see [file: /workspace/needle/src/Report.md] and [read file: /img/photo.png] [use skill: needle-skill] tail needle";
  const timeline = [{ id: "u", type: "user_text", content }];
  const fields = searchMod.collectSessionSearchFields(timeline[0]);
  const visible = inlineTokenMod.inlineTokenVisibleText(
    inlineTokenMod.stripImageAttachmentTokens(content),
  );
  assert.equal(fields.length, 1);
  assert.equal(fields[0].text, visible);
  assert.equal(searchMod.searchSessionTimeline(timeline, "needle").length, 2);
  assert.equal(searchMod.searchSessionTimeline(timeline, "file").length, 0);
  assert.equal(searchMod.searchSessionTimeline(timeline, "photo").length, 0);
  assert.equal(searchMod.searchSessionTimeline(timeline, "workspace").length, 0);
  assert.equal(searchMod.searchSessionTimeline(timeline, "Report.md").length, 1);
});

test("user message active occurrence highlights the matching rendered token segment", () => {
  const content = "alpha [file: /repo/src/Report.md] beta alpha";
  const timeline = [{ id: "u", type: "user_text", content }];
  const matches = searchMod.searchSessionTimeline(timeline, "alpha");
  assert.equal(matches.length, 2);
  const active = matches[1];
  const activeOccurrence = matches.filter(
    (match) => match.field === active.field && match.start < active.start,
  ).length;
  const html = renderToStaticMarkup(
    React.createElement(InlineTokenText, {
      content: inlineTokenMod.stripImageAttachmentTokens(content),
      highlightQuery: "alpha",
      highlightActive: true,
      highlightActiveOccurrence: activeOccurrence,
    }),
  );
  assert.equal(
    (html.match(/mindfs-session-search-hit-active/g) || []).length,
    1,
  );
  assert.match(
    html,
    /Report\.md[\s\S]*mindfs-session-search-hit-active[^>]*>alpha</,
  );
});

async function renderMarkedTree(source, query, activeOccurrence) {
  const normalized = normalizeMarkdownMathDelimiters(source);
  const processor = unified()
    .use(remarkParse)
    .use(remarkGfm, { singleTilde: false })
    .use(remarkMath)
    .use(remarkRepairAutolinks)
    .use(remarkRehype, { allowDangerousHtml: true })
    .use(rehypeRaw)
    .use(rehypeSanitize, defaultSchema)
    .use(rehypeKatex)
    .use(() =>
      highlightMod.rehypeHighlightSessionSearch({
        query,
        active: activeOccurrence !== undefined,
        activeOccurrence,
      }),
    );
  return processor.run(processor.parse(normalized));
}

function summarizeMarks(tree) {
  const texts = [];
  let active = 0;
  (function walk(node) {
    if (!node) return;
    if (node.type === "element" && node.tagName === "mark") {
      const rawClasses = node.properties?.className;
      const classes = Array.isArray(rawClasses)
        ? rawClasses.map(String)
        : typeof rawClasses === "string"
          ? rawClasses.split(/\s+/)
          : [];
      let text = "";
      (function collect(child) {
        if (child.type === "text") text += child.value;
        if (child.children) child.children.forEach(collect);
      })(node);
      texts.push(text);
      if (classes.includes(highlightMod.SESSION_SEARCH_HIT_ACTIVE_CLASS)) {
        active += 1;
      }
      return;
    }
    if (node.children) node.children.forEach(walk);
  })(tree);
  return { texts, active };
}

function occurrenceOrdinals(markdown, query) {
  const lower = markdown.toLowerCase();
  const needle = query.toLowerCase();
  const ordinals = [];
  let cursor = 0;
  for (;;) {
    const at = lower.indexOf(needle, cursor);
    if (at < 0) break;
    ordinals.push(
      searchMod.computeProseMatchOccurrence(markdown, query, at),
    );
    cursor = at + needle.length;
  }
  return ordinals;
}

async function assertMarkOrdinalParity(cases) {
  for (const { markdown, query, expected } of cases) {
    const baseline = summarizeMarks(await renderMarkedTree(markdown, query));
    const ordinals = occurrenceOrdinals(markdown, query);
    if (expected) {
      assert.deepEqual(ordinals, expected, markdown);
    }
    const kept = ordinals.filter((ordinal) => ordinal >= 0);
    assert.equal(
      baseline.texts.length,
      kept.length,
      `mark count mismatch for ${JSON.stringify(markdown)} (${JSON.stringify(ordinals)})`,
    );
    assert.deepEqual(
      kept,
      kept.map((_, index) => index),
      `ordinals must be dense asc (${JSON.stringify(ordinals)}) for ${JSON.stringify(markdown)}`,
    );
    for (const text of baseline.texts) {
      assert.equal(text.toLowerCase(), query.toLowerCase());
    }
    for (let ordinal = 0; ordinal < baseline.texts.length; ordinal += 1) {
      const active = summarizeMarks(
        await renderMarkedTree(markdown, query, ordinal),
      );
      assert.equal(
        active.active,
        1,
        `active occurrence ${ordinal} should mark exactly one node in ${JSON.stringify(markdown)}`,
      );
    }
    if (ordinals.some((ordinal) => ordinal < 0)) {
      const none = summarizeMarks(await renderMarkedTree(markdown, query, -1));
      assert.equal(none.active, 0);
    }
  }
}

test("markdown search ordinals match real sanitized/rehype rendering for hidden tags", async () => {
  await assertMarkOrdinalParity([
    {
      markdown: "see <style>.needle { color: red }</style> end needle",
      query: "needle",
      expected: [0, 1],
    },
    {
      markdown: "<mark>needle</mark> then needle",
      query: "needle",
      expected: [0, 1],
    },
    {
      markdown: "<textarea>needle</textarea> end needle",
      query: "needle",
      expected: [0, 1],
    },
    {
      markdown: "<svg><text>needle</text></svg> end needle",
      query: "needle",
      expected: [0, 1],
    },
    {
      markdown: "<script>needle</script> end needle",
      query: "needle",
      expected: [-1, 0],
    },
    {
      markdown: "a <kbd>needle</kbd> end needle",
      query: "needle",
      expected: [-1, 0],
    },
    {
      markdown: "<pre>needle</pre> end needle",
      query: "needle",
      expected: [-1, 0],
    },
    {
      markdown: "a <code>needle</code> end needle",
      query: "needle",
      expected: [0, 1],
    },
  ]);
});

test("markdown search ordinals mirror standalone bracket math normalization", async () => {
  await assertMarkOrdinalParity([
    {
      markdown: "\\[\nx 2\nend 2",
      query: "2",
      expected: [0, 1],
    },
    {
      markdown: "\\[\nx 2\n\\] extra\nend 2",
      query: "2",
      expected: [0, 1],
    },
    {
      markdown: "\\[\nx 2\n\\]\nend 2",
      query: "2",
      expected: [-1, 0],
    },
    {
      markdown: "\\[\nx 2\n\n\\]\nend 2",
      query: "2",
      expected: [0, 1],
    },
    {
      markdown: "- item\n  \\[\n  x 2\n- end 2",
      query: "2",
      expected: [0, 1],
    },
  ]);
});

test("markdown search ordinals decode HTML5 named entities and keep escaped/unknown text", async () => {
  await assertMarkOrdinalParity([
    { markdown: "&alpha; then alpha", query: "alpha", expected: [-1, 0] },
    { markdown: "&rarr; then rarr", query: "rarr", expected: [-1, 0] },
    { markdown: "&larr; then larr", query: "larr", expected: [-1, 0] },
    { markdown: "&euro; then euro", query: "euro", expected: [-1, 0] },
    { markdown: "&le; then le", query: "le", expected: [-1, 0] },
    { markdown: "&Alpha; then Alpha", query: "Alpha", expected: [-1, 0] },
    { markdown: "\\&amp; then amp", query: "amp", expected: [0, 1] },
    {
      markdown: "&notanentity; then notanentity",
      query: "notanentity",
      expected: [0, 1],
    },
  ]);
});

test("markdown search ordinals handle fence/quote/CRLF and table-vs-setext", async () => {
  await assertMarkOrdinalParity([
    {
      markdown: "```\n> ```\nstill code 2\n```\nend 2",
      query: "2",
      expected: [0, 1],
    },
    {
      markdown: "```\r\n> ```\r\nstill code 2\r\n```\r\nend 2",
      query: "2",
      expected: [0, 1],
    },
    {
      markdown: "> ```\n> code 2\n> ```\nend 2",
      query: "2",
      expected: [0, 1],
    },
    {
      markdown: "a | b\n---\nend |",
      query: "|",
      expected: [0, 1],
    },
    {
      markdown: "a | b\n--- | ---\n1 | 2",
      query: "|",
      expected: [-1, -1, -1],
    },
    {
      markdown: "a | b | c\n--- | ---\n1 | 2",
      query: "|",
      expected: [0, 1, 2, 3],
    },
  ]);
});

test("inline code backslashes stay literal and keep rendered ordinals aligned", async () => {
  await assertMarkOrdinalParity([
    { markdown: "`\\` then needle", query: "needle", expected: [0] },
    { markdown: "`needle\\` and needle", query: "needle", expected: [0, 1] },
    { markdown: "\\` not code `needle` needle", query: "needle", expected: [0, 1] },
    { markdown: "```\nneedle\\end\n```\nneedle", query: "needle", expected: [0, 1] },
    { markdown: "`code` only, then `needle`", query: "needle", expected: [0] },
  ]);
});

test("markdown mask stays fast and reuses cached results across keystrokes", () => {
  searchMod.clearMarkdownMaskCache();
  const unit =
    "Sentence needle with `code needle`, [link needle](https://example.com/needle), $x needle$, &amp; needle &alpha;.\n\n";
  let markdown = "";
  while (markdown.length < 337000) markdown += unit;
  const last = markdown.lastIndexOf("needle");
  const started = performance.now();
  const first = searchMod.computeProseMatchOccurrence(
    markdown,
    "needle",
    last,
  );
  const afterFirst = performance.now();
  const second = searchMod.computeProseMatchOccurrence(
    markdown,
    "needle",
    last,
  );
  const afterSecond = performance.now();
  assert.ok(first >= 0);
  assert.equal(second, first);
  assert.ok(
    afterFirst - started < 1500,
    `cold 337KB mask took ${(afterFirst - started).toFixed(1)}ms`,
  );
  assert.ok(
    afterSecond - afterFirst < 250,
    `cached 337KB occurrence took ${(afterSecond - afterFirst).toFixed(1)}ms`,
  );
  searchMod.clearMarkdownMaskCache();
});

test("numeric HTML entities count as rendered occurrences before later raw matches", async () => {
  const markdown = "&#50; then 2";
  const finalStart = markdown.lastIndexOf("2");
  assert.equal(
    searchMod.computeProseMatchOccurrence(markdown, "2", finalStart),
    1,
  );
  const active = summarizeMarks(await renderMarkedTree(markdown, "2", 1));
  assert.equal(active.active, 1);
});


test("prototype-named entities stay literal without throwing", async () => {
  await assertMarkOrdinalParity([
    {
      markdown: "a &constructor; and constructor",
      query: "constructor",
      expected: [0, 1],
    },
    {
      markdown: "a &toString; and toString",
      query: "toString",
      expected: [0, 1],
    },
    {
      markdown: "a &hasOwnProperty; and hasOwnProperty",
      query: "hasOwnProperty",
      expected: [0, 1],
    },
  ]);
});

test("blockquote blank marker lines reset paragraph/list/code state", async () => {
  await assertMarkOrdinalParity([
    {
      markdown: "> para\n>\n> 2. item 2",
      query: "2",
      expected: [-1, 0],
    },
    {
      markdown: "> para\n>\n>     code 2\n> end 2",
      query: "2",
      expected: [0, 1],
    },
    {
      markdown: "> - a\n>\n>   2. b 2",
      query: "2",
      expected: [-1, 0],
    },
    {
      markdown: ">\n>     code 2\n> end 2",
      query: "2",
      expected: [0, 1],
    },
  ]);
});

test("multiline image alt and reference image alt are hidden like rendered images", async () => {
  await assertMarkOrdinalParity([
    {
      markdown: "![alt\nneedle](img.png) and needle",
      query: "needle",
      expected: [-1, 0],
    },
    {
      markdown: "![needle\nmore](img.png) and needle",
      query: "needle",
      expected: [-1, 0],
    },
    {
      markdown: "![alt\nneedle][ref] and needle\n\n[ref]: img.png",
      query: "needle",
      expected: [-1, 0],
    },
    {
      markdown: "![alt\n\nneedle](img.png) and needle",
      query: "needle",
      expected: [0, 1],
    },
  ]);
});

test("bracket math interrupt rules follow paragraph interrupt semantics", async () => {
  await assertMarkOrdinalParity([
    {
      markdown: "\\[\n2. x 2\n\\]\nend 2",
      query: "2",
      expected: [-1, -1, 0],
    },
    {
      markdown: "\\[\nx 2\n</span>\n\\]\nend 2",
      query: "2",
      expected: [-1, 0],
    },
    {
      markdown: "\\[\n1. x 2\n\\]\nend 2",
      query: "2",
      expected: [0, 1],
    },
  ]);
});

test("raw HTML blocks keep visible text without markdown parsing", async () => {
  await assertMarkOrdinalParity([
    {
      markdown: "<style>\n`code`\n</style>\nend code",
      query: "code",
      expected: [0, 1],
    },
    {
      markdown: "<style>\n    code 2\n* item 2\n</style>\nend 2",
      query: "2",
      expected: [0, 1, 2],
    },
    {
      markdown: "<div>\n- code 2\n</div>\n\nend 2",
      query: "2",
      expected: [0, 1],
    },
  ]);
});

test("invalid numeric entities render as replacement characters", async () => {
  const markdown = "&#0; then 0";
  const rawStart = markdown.lastIndexOf("0");
  assert.equal(
    searchMod.computeProseMatchOccurrence(markdown, "0", rawStart),
    0,
  );
  const active = summarizeMarks(await renderMarkedTree(markdown, "0", 0));
  assert.equal(active.active, 1);
});

test("blockquote blank marker lines reset state for CRLF content", async () => {
  const crlf = String.fromCharCode(13, 10);
  await assertMarkOrdinalParity([
    {
      markdown: `> para${crlf}>${crlf}>     code 2${crlf}> end 2`,
      query: "2",
      expected: [0, 1],
    },
  ]);
});


test("raw HTML verbatim state ends with blockquote and list containers", async () => {
  await assertMarkOrdinalParity([
    {
      markdown: "- item\n  <div>foo</div>\n- next `needle` needle",
      query: "needle",
      expected: [0, 1],
    },
    {
      markdown: "- item\n  <div>foo</div>\n- next [docs](https://example.com/needle) needle",
      query: "needle",
      expected: [-1, 0],
    },
    {
      markdown: "- item\n  <div>foo</div>\n- next **needle** needle",
      query: "needle",
      expected: [0, 1],
    },
    {
      markdown: "- item\n  <div>foo</div>\n2. next 2",
      query: "2",
      expected: [-1, 0],
    },
    {
      markdown: "- item\n  <div>foo</div>\n- next - flag",
      query: "-",
      expected: [-1, -1, 0],
    },
    {
      markdown: "> <div>\n> t\n`needle` needle",
      query: "needle",
      expected: [0, 1],
    },
    {
      markdown: "> <div>\n> text\n- item 2",
      query: "-",
      expected: [-1],
    },
    {
      markdown: "- item\n  <style>\n  `needle`\n- next `needle` needle",
      query: "needle",
      expected: [0, 1, 2],
    },
  ]);
});

test("multiline image alt stops at block boundaries, not soft line breaks", async () => {
  await assertMarkOrdinalParity([
    {
      markdown: "![alt\n- item](url)",
      query: "item",
      expected: [0],
    },
    {
      markdown: "![alt\n# needle](url) needle",
      query: "needle",
      expected: [0, 1],
    },
    {
      markdown: "![alt\n```\nneedle\n```\nend needle",
      query: "needle",
      expected: [0, 1],
    },
    {
      markdown: "![alt\n> needle](url) and needle",
      query: "needle",
      expected: [0, 1],
    },
    {
      markdown: "![alt\n| a |\n| - |\n| needle |",
      query: "needle",
      expected: [0],
    },
    {
      markdown: "![alt\n<div>\n](url) needle",
      query: "needle",
      expected: [0],
    },
    {
      markdown: "![needle\n  more](url) and needle",
      query: "needle",
      expected: [-1, 0],
    },
  ]);
});

test("setext underlines interrupt bracket math, empty list markers do not", async () => {
  await assertMarkOrdinalParity([
    {
      markdown: "\\[\nx 2\n-\n\\]\nend 2",
      query: "2",
      expected: [0, 1],
    },
    {
      markdown: "\\[\nx 2\n- \n\\]\nend 2",
      query: "2",
      expected: [0, 1],
    },
    {
      markdown: "\\[\nx 2\n+ \n\\]\nend 2",
      query: "2",
      expected: [-1, 0],
    },
    {
      markdown: "\\[\nx 2\n* \n\\]\nend 2",
      query: "2",
      expected: [-1, 0],
    },
  ]);
});


test("raw HTML verbatim container check strips exactly the opening quote depth", async () => {
  await assertMarkOrdinalParity([
    {
      markdown: "- item\n  <div>foo</div>\n> `needle` needle",
      query: "needle",
      expected: [0, 1],
    },
    {
      markdown: "- item\n  <div>foo</div>\n> [a](https://x.com/needle) needle",
      query: "needle",
      expected: [-1, 0],
    },
    {
      markdown: "- item\n  <div>foo</div>\n> - list `needle` needle",
      query: "needle",
      expected: [0, 1],
    },
    {
      markdown: "<p>\n> `needle` needle",
      query: "needle",
      expected: [0, 1],
    },
    {
      markdown: "<style>\n> `needle` needle\n</style>\nend needle",
      query: "needle",
      expected: [0, 1, 2],
    },
    {
      markdown: "> <div>\n> text\n> `needle` needle",
      query: "needle",
      expected: [0, 1],
    },
    {
      markdown: "- item\n  <div>foo</div>\n  > `needle` needle",
      query: "needle",
      expected: [0, 1],
    },
  ]);
});

test("blockquote lazy continuation keeps multiline image alt while deeper quotes break it", async () => {
  await assertMarkOrdinalParity([
    {
      markdown: "> ![alt\nneedle](url) and needle",
      query: "needle",
      expected: [-1, 0],
    },
    {
      markdown: "> ![needle\nmore](url) and needle",
      query: "needle",
      expected: [-1, 0],
    },
    {
      markdown: "![alt\n> needle](url) and needle",
      query: "needle",
      expected: [0, 1],
    },
  ]);
});


test("blockquote lazy list markers end the quote instead of forming multiline images", async () => {
  await assertMarkOrdinalParity([
    {
      markdown: "> ![alt\n2. x](url) and x",
      query: "x",
      expected: [0, 1],
    },
    {
      markdown: "> ![alt\n0. x](url) and x",
      query: "x",
      expected: [0, 1],
    },
    {
      markdown: "> ![alt\n10. x](url) and x",
      query: "x",
      expected: [0, 1],
    },
    {
      markdown: "> ![alt\n00. x](url) and x",
      query: "x",
      expected: [0, 1],
    },
    {
      markdown: "> ![alt\n2) x](url) and x",
      query: "x",
      expected: [0, 1],
    },
    {
      markdown: "> ![alt\n1. x](url) and x",
      query: "x",
      expected: [0, 1],
    },
    {
      markdown: "> ![alt\n2. needle](url) and needle",
      query: "needle",
      expected: [0, 1],
    },
    {
      markdown: "![alt\n2. x](url) and x",
      query: "x",
      expected: [-1, 0],
    },
  ]);
});

test("case-sensitive, whole-word, and regex search options filter matches accurately", () => {
  const timeline = [
    {
      id: "t-go",
      type: "tool",
      toolCall: {
        callId: "read-session-go",
        kind: "read",
        status: "complete",
        title: "session.go",
        content: [
          {
            type: "text",
            text: [
              "SubagentType: attr.SubagentType,",
              "ticker := time.NewTicker(subagentPollInterval)",
              "// handle subagent lifecycle --subagent-flag",
            ].join("\n"),
          },
        ],
      },
    },
  ];

  // Default: case-insensitive substring
  assert.equal(searchMod.searchSessionTimeline(timeline, "subagent").length, 5);

  // Case-sensitive
  const caseMatches = searchMod.searchSessionTimeline(timeline, "Subagent", {
    caseSensitive: true,
  });
  assert.equal(caseMatches.length, 2);

  // Whole-word (case-insensitive): matches standalone `subagent` and `-subagent-`
  const wordMatches = searchMod.searchSessionTimeline(timeline, "subagent", {
    wholeWord: true,
  });
  assert.equal(wordMatches.length, 2);
  assert.deepEqual(
    wordMatches.map((m) => timeline[0].toolCall.content[0].text.slice(m.start, m.start + m.length)),
    ["subagent", "subagent"],
  );

  // Whole-word with punctuation prefix (`--subagent-flag`)
  const flagMatches = searchMod.searchSessionTimeline(timeline, "--subagent-flag", {
    wholeWord: true,
  });
  assert.equal(flagMatches.length, 1);

  // Regex (case-insensitive vs case-sensitive)
  const regexInsensitive = searchMod.searchSessionTimeline(timeline, "Subagent\\w+", {
    regex: true,
  });
  assert.equal(regexInsensitive.length, 3);
  const regexSensitive = searchMod.searchSessionTimeline(timeline, "Subagent\\w+", {
    regex: true,
    caseSensitive: true,
  });
  assert.equal(regexSensitive.length, 2);

  // Regex + whole-word backtracking: `sub|subagent` matches whole word `subagent`
  const regexWord = searchMod.searchSessionTimeline(timeline, "sub|subagent", {
    regex: true,
    wholeWord: true,
  });
  assert.equal(regexWord.length, 2);
  assert.deepEqual(
    regexWord.map((m) => timeline[0].toolCall.content[0].text.slice(m.start, m.start + m.length)),
    ["subagent", "subagent"],
  );

  // Zero-length regex patterns never infinite-loop and return no empty matches
  assert.deepEqual(searchMod.searchSessionTimeline(timeline, "^", { regex: true }), []);
  assert.deepEqual(searchMod.searchSessionTimeline(timeline, "a*", { regex: true }).every((m) => m.length > 0), true);

  // Invalid regex reports error cleanly and returns no matches
  const compiledInvalid = highlightMod.compileSessionSearchMatcher("[unclosed", {
    regex: true,
  });
  assert.ok(compiledInvalid.error);
  assert.deepEqual(
    searchMod.searchSessionTimeline(timeline, "[unclosed", { regex: true }),
    [],
  );
});

test("rehype highlight and computeProseMatchOccurrence agree under case, whole-word, and regex options", async () => {
  const markdown = "SubagentType and `subagent` and Subagent end";
  const check = async (query, opts, expectedTexts) => {
    const matcher = highlightMod.compileSessionSearchMatcher(query, opts);
    const matches = highlightMod.findSessionSearchMatches(markdown, matcher);
    const ordinals = matches.map((m) =>
      searchMod.computeProseMatchOccurrence(markdown, query, m.start, opts),
    );
    assert.deepEqual(
      ordinals,
      expectedTexts.map((_, i) => i),
    );
    const processor = unified()
      .use(remarkParse)
      .use(remarkGfm, { singleTilde: false })
      .use(remarkMath)
      .use(remarkRepairAutolinks)
      .use(remarkRehype, { allowDangerousHtml: true })
      .use(rehypeRaw)
      .use(rehypeSanitize, defaultSchema)
      .use(rehypeKatex)
      .use(() =>
        highlightMod.rehypeHighlightSessionSearch({
          query,
          active: true,
          activeOccurrence: expectedTexts.length - 1,
          ...opts,
        }),
      );
    const tree = await processor.run(processor.parse(normalizeMarkdownMathDelimiters(markdown)));
    const summary = summarizeMarks(tree);
    assert.deepEqual(summary.texts, expectedTexts);
    assert.equal(summary.active, expectedTexts.length > 0 ? 1 : 0);
  };

  await check("Subagent", { caseSensitive: true }, ["Subagent", "Subagent"]);
  await check("subagent", { wholeWord: true }, ["subagent", "Subagent"]);
  await check("Subagent", { caseSensitive: true, wholeWord: true }, ["Subagent"]);
  await check("subagent\\w*", { regex: true }, ["SubagentType", "subagent", "Subagent"]);
});

test("repeated fields in one item get distinct fieldIndex and match keys", () => {
  const timeline = [
    {
      id: "td",
      type: "todo",
      todoUpdate: {
        items: [
          { content: "alpha first", status: "pending" },
          { content: "alpha second", status: "pending" },
        ],
      },
    },
  ];
  const matches = searchMod.searchSessionTimeline(timeline, "alpha");
  assert.equal(matches.length, 2);
  assert.equal(matches[0].fieldIndex, 0);
  assert.equal(matches[1].fieldIndex, 1);
  assert.notEqual(
    searchMod.sessionSearchMatchKey(matches[0]),
    searchMod.sessionSearchMatchKey(matches[1]),
  );
});

test("clusterSessionSearchScrollbarTicks clamps, sorts, clusters nearby ticks, and preserves active tick", () => {
  const clustered = searchMod.clusterSessionSearchScrollbarTicks(
    [
      { ratio: 0.8, active: false },
      { ratio: -0.2, active: false },
      { ratio: 0.5, active: false },
      { ratio: 0.502, active: true },
      { ratio: 1.5, active: false },
    ],
    400,
    2.5,
  );
  assert.equal(clustered.length, 4);
  assert.deepEqual(
    clustered.map((t) => [Number(t.ratio.toFixed(3)), t.active]),
    [
      [0, false],
      [0.502, true],
      [0.8, false],
      [1, false],
    ],
  );
  assert.deepEqual(searchMod.clusterSessionSearchScrollbarTicks([], 400), []);
});

test("resolveSessionSearchIndexFromAnchor resolves next and previous matches around clicked positions", () => {
  const matches = [
    { itemIndex: 1 },
    { itemIndex: 4 },
    { itemIndex: 4 },
    { itemIndex: 4 },
    { itemIndex: 8 },
  ];

  // Clicked in gap before item 4 -> next is first match in item 4 (idx 1), prev is item 1 (idx 0)
  assert.equal(
    searchMod.resolveSessionSearchIndexFromAnchor(
      matches,
      { itemIndex: 4, position: "before" },
      1,
    ),
    1,
  );
  assert.equal(
    searchMod.resolveSessionSearchIndexFromAnchor(
      matches,
      { itemIndex: 4, position: "before" },
      -1,
    ),
    0,
  );

  // Clicked in gap after item 8 -> next wraps to 0, prev lands on item 8 (idx 4)
  assert.equal(
    searchMod.resolveSessionSearchIndexFromAnchor(
      matches,
      { itemIndex: 8, position: "after" },
      1,
    ),
    0,
  );
  assert.equal(
    searchMod.resolveSessionSearchIndexFromAnchor(
      matches,
      { itemIndex: 8, position: "after" },
      -1,
    ),
    4,
  );

  // Clicked inside non-matching row 6 -> next lands on item 8 (idx 4), prev lands on last match in item 4 (idx 3)
  assert.equal(
    searchMod.resolveSessionSearchIndexFromAnchor(
      matches,
      { itemIndex: 6, position: "inside" },
      1,
    ),
    4,
  );
  assert.equal(
    searchMod.resolveSessionSearchIndexFromAnchor(
      matches,
      { itemIndex: 6, position: "inside" },
      -1,
    ),
    3,
  );

  // Clicked inside matching row 4 between occurrence 0 and occurrence 1 (containing none)
  assert.equal(
    searchMod.resolveSessionSearchIndexFromAnchor(
      matches,
      {
        itemIndex: 4,
        position: "inside",
        insideSplit: { lastBeforeOffset: 0, firstAfterOffset: 1 },
      },
      1,
    ),
    2,
  );
  assert.equal(
    searchMod.resolveSessionSearchIndexFromAnchor(
      matches,
      {
        itemIndex: 4,
        position: "inside",
        insideSplit: { lastBeforeOffset: 0, firstAfterOffset: 1 },
      },
      -1,
    ),
    1,
  );

  // Clicked directly on occurrence 1 of row 4 (lastBefore=0, firstAfter=2)
  assert.equal(
    searchMod.resolveSessionSearchIndexFromAnchor(
      matches,
      {
        itemIndex: 4,
        position: "inside",
        insideSplit: { lastBeforeOffset: 0, firstAfterOffset: 2 },
      },
      1,
    ),
    3,
  );
  assert.equal(
    searchMod.resolveSessionSearchIndexFromAnchor(
      matches,
      {
        itemIndex: 4,
        position: "inside",
        insideSplit: { lastBeforeOffset: 0, firstAfterOffset: 2 },
      },
      -1,
    ),
    1,
  );

  // Clicked after last match in row 4 -> next jumps to item 8 (idx 4), prev stays on last match of row 4 (idx 3)
  assert.equal(
    searchMod.resolveSessionSearchIndexFromAnchor(
      matches,
      {
        itemIndex: 4,
        position: "inside",
        insideSplit: { lastBeforeOffset: 2, firstAfterOffset: 3 },
      },
      1,
    ),
    4,
  );
  assert.equal(
    searchMod.resolveSessionSearchIndexFromAnchor(
      matches,
      {
        itemIndex: 4,
        position: "inside",
        insideSplit: { lastBeforeOffset: 2, firstAfterOffset: 3 },
      },
      -1,
    ),
    3,
  );

  // Clicked before first match in entire session -> prev wraps to last match
  assert.equal(
    searchMod.resolveSessionSearchIndexFromAnchor(
      matches,
      { itemIndex: 0, position: "before" },
      -1,
    ),
    4,
  );
  assert.equal(
    searchMod.resolveSessionSearchIndexFromAnchor(
      matches,
      { itemIndex: 0, position: "before" },
      1,
    ),
    0,
  );
});

test("searches compacted context blocks including label, error, instructions, files, and summary", () => {
  const timeline = [
    {
      id: "cmp-1",
      type: "compact",
      compactNotice: {
        status: "completed",
        trigger: "auto",
        error: "minor warning needle",
        instructions: "preserve needle context",
        fileReferences: ["src/needle.ts", "src/other.ts"],
        summary: "<summary>## Summary\nKept needle details here.</summary>",
      },
    },
    {
      id: "cmp-legacy",
      type: "compact",
      compactNotice: {
        status: "completed",
        summary: "trigger: auto\ntokens before compact: 120000",
      },
    },
  ];
  const matches = searchMod.searchSessionTimeline(timeline, "needle");
  assert.deepEqual(
    matches.map((m) => [m.itemIndex, m.itemType, m.field, m.fieldIndex, m.requiresExpand]),
    [
      [0, "compact", "error", 0, true],
      [0, "compact", "instructions", 0, true],
      [0, "compact", "file", 0, true],
      [0, "compact", "content", 0, true],
    ],
  );
  const labelMatches = searchMod.searchSessionTimeline(timeline, "compacted");
  assert.deepEqual(
    labelMatches.map((m) => [m.itemIndex, m.field, m.requiresExpand]),
    [
      [0, "label", false],
      [1, "label", false],
    ],
  );
  // Legacy-only metadata summary should not match as summary content.
  assert.deepEqual(searchMod.searchSessionTimeline(timeline, "tokens before compact"), []);
});
