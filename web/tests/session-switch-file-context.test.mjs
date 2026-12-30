import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { buildClientContext } from "../src/services/context.ts";

const app = readFileSync(new URL("../src/App.tsx", import.meta.url), "utf8");

assert.match(
  app,
  /const lastActionBarSessionKeyRef = useRef\(""\);/,
  "the app should track the previous input session",
);
assert.match(
  app,
  /lastActionBarSessionKeyRef\.current = key;[\s\S]*?if \(!key \|\| key === previous\) return;[\s\S]*?handleClearFileContext\(\);/,
  "returning to a session from a diff or another session should clear the chip",
);
assert.match(
  app,
  /lastActionBarSessionKeyRef\.current = key;[\s\S]*?if \(!key \|\| key === previous\) return;/,
  "an empty input session must still advance the tracked key so returning to the same session clears",
);
assert.match(
  app,
  /key\.startsWith\("pending-"\) \|\| previous\.startsWith\("pending-"\)/,
  "draft promotion should keep the file context that was just sent",
);
assert.match(
  app,
  /const handleClearFileContext = useCallback\(\(\) => \{[\s\S]*?setAttachedFileContexts\(\[\]\);/,
  "clearing the file context should drop all chip state",
);
assert.match(
  app,
  /if \(attachedFileContextsRef\.current\.some\(\(item\) => item\.pinned\)\) return;[\s\S]*?handleClearFileContext\(\);/,
  "pinned gutter line selections must survive session switches",
);
assert.match(
  app,
  /const handleLineSelectionChange = useCallback\([\s\S]*?pinned: true,[\s\S]*?existingPinned[\s\S]*?setAttachedFileContexts\(nextList\);/,
  "gutter line selection should preserve pinned selections across files and populate attachedFileContexts immediately",
);
assert.match(
  app,
  /flushStaleCompletionSounds[\s\S]*?failsafeTimer = window\.setTimeout\(cleanup, 600\);/,
  "completion sound should cancel stale oscillators so background-throttled audio cannot chime late",
);

const singleCtx = buildClientContext({
  currentRoot: "mindfs",
  selections: [
    {
      filePath: "src/App.tsx",
      startLine: 10,
      endLine: 15,
      lineRanges: [{ startLine: 10, endLine: 15 }],
      text: "line10",
    },
  ],
});
assert.deepEqual(
  singleCtx.selection?.items.map((item) => item.file_path),
  ["src/App.tsx"],
);
assert.deepEqual(singleCtx.selection?.items[0]?.line_ranges, [
  { start_line: 10, end_line: 15 },
]);

const multiCtx = buildClientContext({
  currentRoot: "mindfs",
  selections: [
    {
      filePath: "src/App.tsx",
      startLine: 10,
      endLine: 15,
      lineRanges: [{ startLine: 10, endLine: 15 }],
      text: "app",
    },
    {
      filePath: "src/components/GitDiffViewer.tsx",
      startLine: 20,
      endLine: 45,
      lineRanges: [
        { startLine: 20, endLine: 25 },
        { startLine: 40, endLine: 45 },
      ],
      text: "diff",
    },
  ],
});
assert.equal(multiCtx.selection?.items.length, 2);
assert.deepEqual(
  multiCtx.selection?.items.map((item) => item.file_path),
  ["src/App.tsx", "src/components/GitDiffViewer.tsx"],
);
assert.deepEqual(multiCtx.selection?.items[1]?.line_ranges, [
  { start_line: 20, end_line: 25 },
  { start_line: 40, end_line: 45 },
]);

console.log("session switch file context passed");
