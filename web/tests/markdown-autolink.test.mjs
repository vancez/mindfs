import assert from "node:assert/strict";
import test from "node:test";
import { unified } from "unified";
import remarkParse from "remark-parse";
import remarkGfm from "remark-gfm";
import { remarkRepairAutolinks } from "../src/components/markdownAutolinks.ts";

function simplifyNode(node) {
  if (node.type === "link") {
    return {
      type: "link",
      url: node.url,
      text: node.children.map((child) => child.value || "").join(""),
    };
  }
  if (Array.isArray(node.children) && node.children.length > 0) {
    return { type: node.type, children: node.children.map(simplifyNode) };
  }
  return { type: node.type, text: node.value || "" };
}

function renderParagraph(markdown) {
  const processor = unified()
    .use(remarkParse)
    .use(remarkGfm, { singleTilde: false })
    .use(remarkRepairAutolinks);
  const tree = processor.parse(markdown);
  processor.runSync(tree);
  return tree.children[0].children.map(simplifyNode);
}

test("autolinks inside inline JSON stop at the closing quote", () => {
  const json = '{"url":"https://raw.githubusercontent.com/blackmatrix7/ios_rule_script/master/rewrite/Loon/Advertising/Advertising.plugin","prompt":"Show the first 40 lines including metadata, [Script], and [Mitm]/[MITM] sections verbatim. Does the MitM hostname line use %APPEND%?"}';
  const nodes = renderParagraph(json);
  const link = nodes.find((node) => node.type === "link");

  assert.equal(
    link.url,
    "https://raw.githubusercontent.com/blackmatrix7/ios_rule_script/master/rewrite/Loon/Advertising/Advertising.plugin",
    "the href should end where the JSON string ends",
  );
  assert.equal(link.text, link.url, "the link label should not include the following JSON fields");
  assert.ok(
    nodes.some((node) => node.type === "text" && node.text.startsWith('","prompt":"')),
    "the rest of the JSON should remain plain text",
  );
});

test("ordinary prose autolinks are unchanged", () => {
  const nodes = renderParagraph("See https://example.com/path?q=1 for details.");
  assert.deepEqual(nodes, [
    { type: "text", text: "See " },
    { type: "link", url: "https://example.com/path?q=1", text: "https://example.com/path?q=1" },
    { type: "text", text: " for details." },
  ]);
});

test("labeled links that contain a quote keep their label", () => {
  const nodes = renderParagraph('[docs](https://example.com/a"b)');
  assert.deepEqual(nodes, [
    { type: "link", url: 'https://example.com/a"b', text: "docs" },
  ]);
});

test("bold autolink followed by full-width punctuation keeps its emphasis", () => {
  const nodes = renderParagraph(
    "服务已重启：**https://pc.192-168-0-50.nip.io:8791/**（证书仍用 MindFS 的），页面正常",
  );
  assert.deepEqual(nodes, [
    { type: "text", text: "服务已重启：" },
    {
      type: "strong",
      children: [
        {
          type: "link",
          url: "https://pc.192-168-0-50.nip.io:8791/",
          text: "https://pc.192-168-0-50.nip.io:8791/",
        },
      ],
    },
    { type: "text", text: "（证书仍用 MindFS 的），页面正常" },
  ]);
});

test("bold span with text before an autolink keeps the text inside the span", () => {
  const nodes = renderParagraph("**请看 https://example.com/**（注）");
  assert.deepEqual(nodes, [
    {
      type: "strong",
      children: [
        { type: "text", text: "请看 " },
        { type: "link", url: "https://example.com/", text: "https://example.com/" },
      ],
    },
    { type: "text", text: "（注）" },
  ]);
});

test("bold autolink followed by CJK text without punctuation keeps its emphasis", () => {
  const nodes = renderParagraph("**https://example.com/**中文");
  assert.deepEqual(nodes, [
    {
      type: "strong",
      children: [{ type: "link", url: "https://example.com/", text: "https://example.com/" }],
    },
    { type: "text", text: "中文" },
  ]);
});

test("strikethrough autolink followed by full-width punctuation keeps the struck link", () => {
  const nodes = renderParagraph("~~https://example.com/~~（旧）");
  assert.deepEqual(nodes, [
    {
      type: "delete",
      children: [{ type: "link", url: "https://example.com/", text: "https://example.com/" }],
    },
    { type: "text", text: "（旧）" },
  ]);
});

test("bare autolinks stop at full-width punctuation in CJK prose", () => {
  const nodes = renderParagraph("见（https://example.com）即可，或者 https://example.com/a/b，然后继续。");
  assert.deepEqual(nodes, [
    { type: "text", text: "见（" },
    { type: "link", url: "https://example.com", text: "https://example.com" },
    { type: "text", text: "）即可，或者 " },
    { type: "link", url: "https://example.com/a/b", text: "https://example.com/a/b" },
    { type: "text", text: "，然后继续。" },
  ]);
});

test("www autolinks also stop at full-width punctuation", () => {
  const nodes = renderParagraph("打开 www.example.com，然后继续。");
  assert.deepEqual(nodes, [
    { type: "text", text: "打开 " },
    { type: "link", url: "http://www.example.com", text: "www.example.com" },
    { type: "text", text: "，然后继续。" },
  ]);
});

test("underscores inside URLs are not treated as emphasis boundaries", () => {
  const nodes = renderParagraph("（https://example.com/a_b_c）以及 https://example.com/path_(foo)_bar");
  assert.deepEqual(nodes, [
    { type: "text", text: "（" },
    { type: "link", url: "https://example.com/a_b_c", text: "https://example.com/a_b_c" },
    { type: "text", text: "）以及 " },
    {
      type: "link",
      url: "https://example.com/path_(foo)_bar",
      text: "https://example.com/path_(foo)_bar",
    },
  ]);
});

test("unmatched asterisks inside a URL stay part of the link", () => {
  const nodes = renderParagraph("见 https://example.com/a**b 后文");
  assert.deepEqual(nodes, [
    { type: "text", text: "见 " },
    { type: "link", url: "https://example.com/a**b", text: "https://example.com/a**b" },
    { type: "text", text: " 后文" },
  ]);
});

test("trailing ASCII punctuation before the cut stays plain text", () => {
  const nodes = renderParagraph("（https://example.com/a）");
  assert.deepEqual(nodes, [
    { type: "text", text: "（" },
    { type: "link", url: "https://example.com/a", text: "https://example.com/a" },
    { type: "text", text: "）" },
  ]);

  const trailing = renderParagraph("见 https://example.com/a.，（注）");
  assert.deepEqual(trailing, [
    { type: "text", text: "见 " },
    { type: "link", url: "https://example.com/a", text: "https://example.com/a" },
    { type: "text", text: ".，（注）" },
  ]);
});
