import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import {
  buildMatchedProjectFiles,
  fuzzyMatch,
  isCurrentProjectSearchResult,
  splitFuzzyHighlightSegments,
} from "../src/services/fuzzyMatch.ts";
import {
  applyLineRangeOperation,
  computeCodeVisibleWindow,
  extractLineRangesText,
  formatLineRanges,
  isLineSelected,
  lineNumberFromGutterClientY,
  mergeLineRanges,
} from "../src/services/codeLineSelection.ts";

test("fzf fuzzyMatch matches subsequences like ab -> acb and returns exact indices", () => {
  const res = fuzzyMatch("acb", "ab");
  assert.ok(res, "ab should match acb");
  assert.deepEqual(res.indices, [0, 2]);
  assert.deepEqual(splitFuzzyHighlightSegments("acb", res.indices), [
    { text: "a", matched: true },
    { text: "c", matched: false },
    { text: "b", matched: true },
  ]);

  assert.equal(fuzzyMatch("acb", "ba"), null, "subsequence order must be preserved");
});

test("fzf fuzzyMatch prefers exact/boundary/basename matches over scattered matches", () => {
  const exact = fuzzyMatch("ab.txt", "ab");
  const gap = fuzzyMatch("acb.txt", "ab");
  const camelBasename = fuzzyMatch("web/src/components/ActionBar.tsx", "ab");
  const scattered = fuzzyMatch("server/internal/alpha_misc/zbeta.go", "ab");

  assert.ok(exact && gap && camelBasename && scattered);
  assert.ok(exact.score > camelBasename.score, "top-level exact prefix should beat gapped basename CamelCase match");
  assert.ok(camelBasename.score > gap.score, "basename CamelCase boundary match should beat gapped match");
  assert.ok(exact.score > gap.score, "consecutive match should beat gapped match");
  assert.ok(
    camelBasename.score > scattered.score,
    "basename CamelCase boundary match should beat scattered path match",
  );
  // ActionBar.tsx highlights A and B inside basename.
  assert.deepEqual(
    camelBasename.indices.map((idx) => "web/src/components/ActionBar.tsx"[idx]),
    ["A", "B"],
  );
});

test("fzf fuzzyMatch supports space-separated multi-term queries and Unicode", () => {
  const multi = fuzzyMatch("web/src/components/FileViewer.tsx", "src fv");
  assert.ok(multi, "multi-term query should match");
  assert.equal(fuzzyMatch("web/src/components/FileViewer.tsx", "src xyz"), null);

  const zh = fuzzyMatch("项目列表搜索", "项搜");
  assert.ok(zh, "Unicode subsequence should match");
  assert.deepEqual(zh.indices, [0, 4]);
});

test("codeLineSelection supports non-contiguous multi-range add, remove, split, and formatting", () => {
  // Adding non-contiguous lines keeps previous selections.
  let ranges = applyLineRangeOperation([], 3, 5, "add", 30);
  ranges = applyLineRangeOperation(ranges, 12, 12, "add", 30);
  ranges = applyLineRangeOperation(ranges, 20, 22, "add", 30);
  assert.deepEqual(ranges, [
    { startLine: 3, endLine: 5 },
    { startLine: 12, endLine: 12 },
    { startLine: 20, endLine: 22 },
  ]);
  assert.equal(formatLineRanges(ranges), "L3-5, L12, L20-22");
  assert.equal(isLineSelected(ranges, 4), true);
  assert.equal(isLineSelected(ranges, 12), true);
  assert.equal(isLineSelected(ranges, 13), false);

  // Adjacent range merges cleanly.
  ranges = applyLineRangeOperation(ranges, 6, 8, "add", 30);
  assert.deepEqual(ranges, [
    { startLine: 3, endLine: 8 },
    { startLine: 12, endLine: 12 },
    { startLine: 20, endLine: 22 },
  ]);

  // Removing inside an existing range splits it cleanly without disturbing other ranges.
  ranges = applyLineRangeOperation(ranges, 5, 6, "remove", 30);
  assert.deepEqual(ranges, [
    { startLine: 3, endLine: 4 },
    { startLine: 7, endLine: 8 },
    { startLine: 12, endLine: 12 },
    { startLine: 20, endLine: 22 },
  ]);

  // Clicking an already-selected single line removes it.
  ranges = applyLineRangeOperation(ranges, 12, 12, "remove", 30);
  assert.deepEqual(ranges, [
    { startLine: 3, endLine: 4 },
    { startLine: 7, endLine: 8 },
    { startLine: 20, endLine: 22 },
  ]);

  // Dragging in reverse order removes the covered range.
  ranges = applyLineRangeOperation(ranges, 22, 20, "remove", 30);
  assert.deepEqual(ranges, [
    { startLine: 3, endLine: 4 },
    { startLine: 7, endLine: 8 },
  ]);

  assert.deepEqual(
    mergeLineRanges([
      { startLine: 10, endLine: 12 },
      { startLine: 1, endLine: 3 },
      { startLine: 4, endLine: 5 },
    ]),
    [
      { startLine: 1, endLine: 5 },
      { startLine: 10, endLine: 12 },
    ],
  );

  const sample = "a\nb\nc\nd\ne\nf\ng\nh";
  assert.equal(
    extractLineRangesText(sample, [{ startLine: 2, endLine: 3 }]),
    "b\nc",
  );
  assert.equal(
    extractLineRangesText(sample, [
      { startLine: 2, endLine: 3 },
      { startLine: 6, endLine: 6 },
    ]),
    "[L2-3]\nb\nc\n\n[L6]\nf",
  );
  assert.equal(lineNumberFromGutterClientY(100, 100, 24, 20, 1000), 1);
  assert.equal(lineNumberFromGutterClientY(124, 100, 24, 20, 1000), 1);
  assert.equal(lineNumberFromGutterClientY(143.9, 100, 24, 20, 1000), 1);
  assert.equal(lineNumberFromGutterClientY(144, 100, 24, 20, 1000), 2);
  assert.equal(lineNumberFromGutterClientY(999999, 100, 24, 20, 1000), 1000);

  assert.deepEqual(
    computeCodeVisibleWindow({
      scrollTop: 0,
      viewportHeight: 800,
      paddingTop: 24,
      lineHeight: 20,
      lineCount: 17469,
      overscanLines: 80,
      chunkLines: 40,
    }),
    { startLine: 1, endLine: 160 },
  );
  assert.deepEqual(
    computeCodeVisibleWindow({
      scrollTop: 160000,
      viewportHeight: 800,
      paddingTop: 24,
      lineHeight: 20,
      lineCount: 17469,
      overscanLines: 80,
      chunkLines: 40,
    }),
    { startLine: 7881, endLine: 8120 },
  );
});

test("project search result gating rejects stale root/query and drops non-matching files", () => {
  assert.equal(isCurrentProjectSearchResult(null, "root", "abc"), false);
  assert.equal(isCurrentProjectSearchResult(undefined, "root", "abc"), false);
  assert.equal(
    isCurrentProjectSearchResult(
      { rootId: "root", query: "abc", files: ["src/abc.ts"] },
      "root",
      "abc",
    ),
    true,
  );
  assert.equal(
    isCurrentProjectSearchResult(
      { rootId: "root", query: "abc", files: ["src/abc.ts"] },
      "other-root",
      "abc",
    ),
    false,
    "results fetched for another root must not be opened",
  );
  assert.equal(
    isCurrentProjectSearchResult(
      { rootId: "root", query: "abc", files: ["src/abc.ts"] },
      "root",
      "abcd",
    ),
    false,
    "results from an older query must not survive a keystroke",
  );
  assert.equal(
    isCurrentProjectSearchResult(
      { rootId: "root", query: "abc", files: ["src/abc.ts"] },
      "root",
      "",
    ),
    false,
  );

  const matched = buildMatchedProjectFiles(
    ["src/abc.ts", "src/other.ts", "src/Abc.md"],
    "abc",
  );
  assert.deepEqual(
    matched.map((item) => [item.filePath, item.fileName, item.dirPath]),
    [
      ["src/abc.ts", "abc.ts", "src"],
      ["src/Abc.md", "Abc.md", "src"],
    ],
  );
  assert.deepEqual(matched[0].nameIndices, [0, 1, 2]);
  assert.deepEqual(matched[0].dirIndices, []);
  assert.deepEqual(buildMatchedProjectFiles(["src/abc.ts"], "zzz"), []);
});

test("FileTree searches current project files via fzf and CodeViewer virtualizes large files with O(1) gutter delegation", () => {
  const fileTree = readFileSync(new URL("../src/components/FileTree.tsx", import.meta.url), "utf8");
  const codeViewer = readFileSync(new URL("../src/components/CodeViewer.tsx", import.meta.url), "utf8");

  assert.match(fileTree, /data-project-search-toggle/);
  assert.match(fileTree, /fetchCandidates\(\{[\s\S]*?rootId,[\s\S]*?type:\s*"file",[\s\S]*?query:\s*trimmedProjectSearch,[\s\S]*?limit:\s*50/);
  assert.match(fileTree, /isCurrentProjectSearchResult\(/);
  assert.match(fileTree, /buildMatchedProjectFiles\(/);
  assert.match(
    fileTree,
    /onKeyDown=\{\(event\) => \{\s*if \(event\.nativeEvent\.isComposing \|\| event\.nativeEvent\.keyCode === 229\) \{\s*return;/,
    "project file search must ignore IME composition Enter/Escape/arrows",
  );
  assert.match(
    fileTree,
    /projectSearchAbortRef\.current\?\.abort\(\);\s*setProjectSearchResult\(null\);\s*setProjectSearchActiveIndex\(0\);/,
    "query/root changes must clear stale project search results before refetching",
  );
  assert.match(codeViewer, /const mode: "add" \| "remove" = alreadySelected \? "remove" : "add";/);
  assert.match(codeViewer, /onMouseDown=\{handleGutterMouseDown\}/);
  assert.match(codeViewer, /onContextMenu=\{handleGutterContextMenu\}/);
  assert.match(codeViewer, /const GutterLineNumbers = memo\(/);
  assert.match(codeViewer, /const HighlightedCodeBlock = memo\(/);
  assert.match(codeViewer, /computeCodeVisibleWindow\(/);
  assert.match(codeViewer, /window\.addEventListener\("mousemove", handleWindowMouseMove\)/);
});
