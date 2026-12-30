import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import {
  buildDiffCodeRows,
  buildDiffLines,
  buildDiffNewLineMap,
  buildSideBySideRows,
  buildUnifiedRows,
  getInlineDiffSegments,
  isWorkspaceDiffLineSelectionAllowed,
} from "../src/components/gitDiffModel.ts";
import {
  applySparseLineRangeOperation,
  extractLineRangesFromMap,
} from "../src/services/codeLineSelection.ts";

const insertedFieldDiff = [
  "@@ -1,5 +1,6 @@",
  " err := uc.SendMessage(msgCtx, usecase.SendMessageInput{",
  "-  Content:   job.User.Content,",
  "-  ClientCtx: job.ClientCtx,",
  "+  Content:       job.User.Content,",
  "+  UserTimestamp: job.User.Timestamp,",
  "+  ClientCtx:     job.ClientCtx,",
  " })",
].join("\n");

const rows = buildSideBySideRows(buildDiffLines(insertedFieldDiff));
const changedRows = rows.filter((row) => row.kind === "change");
const sideBySideContextRows = rows.filter((row) => row.kind === "ctx");

assert.equal(changedRows.length, 1);
assert.equal(changedRows[0].left, undefined);
assert.equal(changedRows[0].right?.text.trimStart().startsWith("UserTimestamp:"), true);
assert.equal(
  sideBySideContextRows.some((row) => row.right?.text.trimStart().startsWith("Content:")),
  true,
);
assert.equal(
  sideBySideContextRows.some((row) => row.right?.text.trimStart().startsWith("ClientCtx:")),
  true,
);

const unifiedRows = buildUnifiedRows(buildDiffLines(insertedFieldDiff));
const contentRows = unifiedRows.filter((row) => row.kind !== "hunk" && row.line.kind !== "ctx");

assert.deepEqual(
  contentRows.map((row) => row.line.text.trimStart().split(/\s+/)[0]),
  ["UserTimestamp:"],
);
assert.deepEqual(
  contentRows.map((row) => row.counterpart?.text.trimStart().split(/\s+/)[0] || ""),
  [""],
);

const agentReplyDiff = [
  "--- a/session.go",
  "+++ b/session.go",
  "-  Content:   job.User.Content,",
  "-  ClientCtx: job.ClientCtx,",
  "+  Content:       job.User.Content,",
  "+  UserTimestamp: job.User.Timestamp,",
  "+  ClientCtx:     job.ClientCtx,",
].join("\n");

const agentReplyRows = buildDiffCodeRows(agentReplyDiff);
const agentReplyChangedRows = agentReplyRows.filter((row) => row.kind === "add" || row.kind === "del");

assert.deepEqual(
  agentReplyChangedRows.map((row) => row.text.trimStart().split(/\s+/)[0]),
  ["UserTimestamp:"],
);

const markdownMarkerDiff = [
  "diff --git a/README.md b/README.md",
  "--- a/README.md",
  "+++ b/README.md",
  "@@ -1,4 +1,4 @@",
  "-- old list item",
  "+- new list item",
  "-+ old positive item",
  "++ new positive item",
  "--- old separator",
  "+-- new separator",
  "-++ old operator",
  "+++ new operator",
].join("\n");

const markdownMarkerLines = buildDiffLines(markdownMarkerDiff);

assert.deepEqual(
  markdownMarkerLines.filter((line) => line.kind !== "hunk").map(({ kind, text }) => ({ kind, text })),
  [
    { kind: "del", text: "- old list item" },
    { kind: "add", text: "- new list item" },
    { kind: "del", text: "+ old positive item" },
    { kind: "add", text: "+ new positive item" },
    { kind: "del", text: "-- old separator" },
    { kind: "add", text: "-- new separator" },
    { kind: "del", text: "++ old operator" },
    { kind: "add", text: "++ new operator" },
  ],
);

assert.deepEqual(
  buildDiffCodeRows(markdownMarkerDiff)
    .filter((row) => row.kind === "add" || row.kind === "del")
    .map(({ kind, text }) => ({ kind, text })),
  [
    { kind: "del", text: "- old list item" },
    { kind: "add", text: "- new list item" },
    { kind: "del", text: "+ old positive item" },
    { kind: "add", text: "+ new positive item" },
    { kind: "del", text: "-- old separator" },
    { kind: "add", text: "-- new separator" },
    { kind: "del", text: "++ old operator" },
    { kind: "add", text: "++ new operator" },
  ],
);

assert.deepEqual(
  buildDiffCodeRows(markdownMarkerDiff)
    .filter((row) => row.kind === "meta")
    .map((row) => row.text),
  [
    "diff --git a/README.md b/README.md",
    "--- a/README.md",
    "+++ b/README.md",
  ],
);

const insertedArgument = getInlineDiffSegments(
  "streamHub.BroadcastSessionUserMessage(rootID, key, job.User.Content, job.ExcludeClientID)",
  "streamHub.BroadcastSessionUserMessageAt(rootID, key, job.User.Content, job.User.Timestamp, job.ExcludeClientID)",
);

assert.equal(
  insertedArgument.some((segment) => segment.kind === "add" && segment.text.includes("job.User.Timestamp")),
  true,
);
assert.equal(
  insertedArgument.some((segment) => segment.kind === "ctx" && segment.text.includes("job.User.Content")),
  true,
);

// Workspace diff line selection gating: allowed for worktree/SVN working-copy diffs,
// disallowed for commit history, commit range, binary, and property-only diffs.
assert.equal(
  isWorkspaceDiffLineSelectionAllowed({ path: "src/app.ts", source: "worktree" }),
  true,
);
assert.equal(
  isWorkspaceDiffLineSelectionAllowed({ path: "src/app.ts", svn_status: "M" }),
  true,
);
assert.equal(
  isWorkspaceDiffLineSelectionAllowed({ path: "src/app.ts", source: "commit", commit: "abc123" }),
  false,
);
assert.equal(
  isWorkspaceDiffLineSelectionAllowed({ path: "src/app.ts", source: "commit_range" }),
  false,
);
assert.equal(
  isWorkspaceDiffLineSelectionAllowed({ path: "src/app.ts", commit: "deadbeef" }),
  false,
);
assert.equal(
  isWorkspaceDiffLineSelectionAllowed({ path: "img.png", source: "worktree", binary: true }),
  false,
);
assert.equal(
  isWorkspaceDiffLineSelectionAllowed({ path: "dir", property_only: true }),
  false,
);

// Right-side (new file) line map & sparse range selection across deleted lines and multiple hunks.
const multiHunkDiff = [
  "@@ -10,4 +10,4 @@",
  " keep10",
  "-old11",
  "-old12",
  "+new11",
  " keep12",
  "@@ -50,2 +50,3 @@",
  " keep50",
  "+new51",
  " keep52",
].join("\n");
const multiHunkLines = buildDiffLines(multiHunkDiff);
const newLineMap = buildDiffNewLineMap(multiHunkLines);
assert.deepEqual(Array.from(newLineMap.keys()), [10, 11, 12, 50, 51, 52]);
assert.equal(newLineMap.get(11), "new11");
assert.equal(newLineMap.get(51), "new51");

const available = Array.from(newLineMap.keys());
const crossHunkAdded = applySparseLineRangeOperation([], 11, 51, "add", available);
assert.deepEqual(crossHunkAdded, [
  { startLine: 11, endLine: 12 },
  { startLine: 50, endLine: 51 },
]);
assert.equal(
  extractLineRangesFromMap(newLineMap, crossHunkAdded),
  "[L11-12]\nnew11\nkeep12\n\n[L50-51]\nkeep50\nnew51",
);
const afterRemove = applySparseLineRangeOperation(crossHunkAdded, 12, 50, "remove", available);
assert.deepEqual(afterRemove, [
  { startLine: 11, endLine: 11 },
  { startLine: 51, endLine: 51 },
]);
assert.equal(
  extractLineRangesFromMap(newLineMap, afterRemove),
  "[L11]\nnew11\n\n[L51]\nnew51",
);

const diffViewerSource = readFileSync(
  new URL("../src/components/GitDiffViewer.tsx", import.meta.url),
  "utf8",
);
const appSource = readFileSync(new URL("../src/App.tsx", import.meta.url), "utf8");
assert.match(
  diffViewerSource,
  /const lineSelectionEnabled = Boolean\(\s*onLineSelectionChange && isWorkspaceDiffLineSelectionAllowed\(diff\),\s*\);/,
  "GitDiffViewer should enforce workspace-only diff line selection",
);
assert.doesNotMatch(
  diffViewerSource,
  /data-diff-new-line=[\s\S]*?displayOldLineNumber/,
  "left-side old line numbers must never be selectable",
);
assert.match(
  diffViewerSource,
  /data-diff-new-line=\{canSelectRightLine \? rightNewLine : undefined\}[\s\S]*?displayNewLineNumber\(row\.right\)/,
  "side-by-side mode should only allow selecting right-side new line numbers",
);
assert.match(
  appSource,
  /const canSelectDiffLines = isWorkspaceDiffLineSelectionAllowed\(gitDiff\);[\s\S]*?<GitDiffViewer[\s\S]*?onLineSelectionChange=\{\s*canSelectDiffLines \? handleLineSelectionChange : undefined\s*\}/,
  "App should only wire line selection for workspace diffs",
);
