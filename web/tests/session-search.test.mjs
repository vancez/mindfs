import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { after, before, test } from "node:test";
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { createServer } from "vite";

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

test("rehype highlight wraps markdown text but skips code and katex subtrees", () => {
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
  assert.deepEqual(tree.children[1].children[0].children, [
    { type: "text", value: "find inside code" },
  ]);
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

test("prose occurrence ignores code, math, raw HTML and link destinations", () => {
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
    [0, -1, -1, 1, -1, 2],
  );
});

test("prose occurrence ignores hidden structural Markdown and keeps rendered autolink text", () => {
  const cases = [
    { markdown: "1. alpha\n2. beta\nvalue 2 here", query: "2", expected: [-1, 0] },
    { markdown: "see <https://example.com/a?x=2> end", query: "2", expected: [0] },
    { markdown: "see <https://example.com/a?x=2> end", query: "example", expected: [0] },
    { markdown: "math $x 2$ end 2", query: "2", expected: [-1, 0] },
    { markdown: "para\n\n    code 2\n\nend 2", query: "2", expected: [-1, 0] },
    { markdown: "> ```\n> code 2\n> ```\nend 2", query: "2", expected: [-1, 0] },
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
