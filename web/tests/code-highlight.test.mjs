import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import {
  canHighlightCodeWholeFile,
  canHighlightCodeWindow,
  escapeCodeHtml,
  sliceEscapedCodeWindow,
  splitHighlightedHtmlLines,
  WHOLE_FILE_HIGHLIGHT_MAX_CHARS,
  WHOLE_FILE_HIGHLIGHT_MAX_LINES,
} from "../src/components/codeHighlightLines.ts";

{
  const smallLines = Array.from(
    { length: 1000 },
    (_, index) => `const value${index} = ${index};`,
  );
  const smallContent = smallLines.join("\n");
  assert.equal(canHighlightCodeWholeFile(smallContent, smallLines.length), true);
  assert.equal(
    canHighlightCodeWholeFile(
      smallContent,
      WHOLE_FILE_HIGHLIGHT_MAX_LINES + 1,
    ),
    false,
    "virtualized files above the line limit must fall back to plain text windows",
  );
  assert.equal(
    canHighlightCodeWholeFile(
      "x".repeat(WHOLE_FILE_HIGHLIGHT_MAX_CHARS + 1),
      1000,
    ),
    false,
    "virtualized files above the byte limit must fall back to plain text windows",
  );
  const hugeLines = 20000;
  const hugeContent = "x".repeat(2.6 * 1024 * 1024);
  assert.equal(
    canHighlightCodeWholeFile(hugeContent, hugeLines),
    false,
    "20k-line multi-MB files must not trigger a whole-file Prism pass",
  );
  assert.equal(canHighlightCodeWindow("const value = 1;"), true);
  assert.equal(
    canHighlightCodeWindow("x".repeat(WHOLE_FILE_HIGHLIGHT_MAX_CHARS + 1)),
    false,
    "a window containing a giant line must fall back to escaped plain text",
  );
  assert.equal(
    sliceEscapedCodeWindow(["a < b", "c & d", "e"], 2, 3),
    "c &amp; d\ne",
    "plain fallback must use exactly the same line slice and escape HTML",
  );
  assert.equal(
    sliceEscapedCodeWindow(["a < b", "c & d", "e"], 1, 2),
    "a &lt; b\nc &amp; d",
  );
  assert.equal(sliceEscapedCodeWindow(["a"], 2, 3), "");
  assert.equal(escapeCodeHtml(`<&>"'`), "&lt;&amp;&gt;&quot;&#39;");

  const content = Array.from({ length: 120 }, (_, index) => `line ${index + 1}`);
  const lines = content;
  const start = 41;
  const end = 60;
  const plainWindow = sliceEscapedCodeWindow(lines, start, end);
  assert.deepEqual(
    plainWindow.split("\n"),
    lines.slice(start - 1, end),
    "fallback window must align with the requested 1-based line range",
  );
  const highlightedLines = splitHighlightedHtmlLines(
    '<span class="token comment">/* start\nmiddle\nend */</span> tail',
  );
  assert.equal(highlightedLines.length, 3);
  assert.deepEqual(
    highlightedLines.slice(1, 3).join("\n"),
    [
      '<span class="token comment">middle</span>',
      '<span class="token comment">end */</span> tail',
    ].join("\n"),
    "highlighted windows must slice the same line range without losing token state",
  );
}

assert.deepEqual(splitHighlightedHtmlLines("a\nb\n"), ["a", "b", ""]);
assert.deepEqual(
  splitHighlightedHtmlLines(
    '<span class="token comment">/* a\nb */</span> tail',
  ),
  [
    '<span class="token comment">/* a</span>',
    '<span class="token comment">b */</span> tail',
  ],
  "multi-line token spans must close and reopen across line breaks",
);
assert.deepEqual(
  splitHighlightedHtmlLines(
    '<span class="token a"><span class="token b">x\ny</span> z</span>',
  ),
  [
    '<span class="token a"><span class="token b">x</span></span>',
    '<span class="token a"><span class="token b">y</span> z</span>',
  ],
  "nested token spans must keep their nesting on every line",
);

const highlight = readFileSync(new URL("../src/components/codeHighlight.tsx", import.meta.url), "utf8");
const highlightCss = readFileSync(new URL("../src/components/codeHighlight.css", import.meta.url), "utf8");
const codeViewer = readFileSync(new URL("../src/components/CodeViewer.tsx", import.meta.url), "utf8");
const markdownViewer = readFileSync(new URL("../src/components/MarkdownViewer.tsx", import.meta.url), "utf8");
const diffViewer = readFileSync(new URL("../src/components/GitDiffViewer.tsx", import.meta.url), "utf8");
const editorState = readFileSync(new URL("../src/components/editor/codeEditorState.ts", import.meta.url), "utf8");
const fileEditorCss = readFileSync(new URL("../src/components/FileEditor.css", import.meta.url), "utf8");

assert.match(highlight, /const LANGUAGE_BY_EXTENSION: Record<string, string>/, "preview and diff should share one extension table");
assert.match(highlight, /export function languageForPath/, "diff language detection should live in the shared module");
assert.match(highlight, /export function highlightCodeToHtml/, "preview should use the shared highlighter");
assert.match(highlight, /export function renderHighlightedCode/, "diff should use the shared token renderer");
assert.match(highlight, /prismjs\/components\/prism-typescript/, "shared module should own grammar imports");
assert.match(highlight, /prismjs\/components\/prism-lua/, "Lua grammar should be loaded for preview, Markdown fences, and diff");
assert.match(highlight, /"\.lua": "lua"/, "Lua files should resolve to the Lua grammar");

assert.match(codeViewer, /from "\.\/codeHighlight"/, "CodeViewer should use the shared highlighting module");
assert.match(
  codeViewer,
  /splitHighlightedHtmlLines\(highlightCodeToHtml\(content, language\)\)/,
  "virtualized CodeViewer should slice lines from a whole-file tokenization",
);
assert.match(
  codeViewer,
  /canHighlightCodeWholeFile\(content, lineCount\)/,
  "CodeViewer should gate whole-file highlighting by line/byte limits",
);
assert.match(
  codeViewer,
  /sliceEscapedCodeWindow\(lines, windowStartLine, windowEndLine\)/,
  "oversized files should fall back to an aligned escaped plain-text window",
);
assert.match(
  codeViewer,
  /canHighlightCodeWindow\(windowText\)/,
  "oversized files should keep syntax highlighting per visible window when possible",
);
assert.match(
  codeViewer,
  /highlightCodeToHtml\(windowText, language\)/,
);
assert.doesNotMatch(
  codeViewer,
  /highlightCodeToHtml\(sliceText/,
  "virtualized windows must not retokenize each slice independently",
);
assert.match(
  codeViewer,
  /useEffect\(\(\) => \{\s*isDraggingRef\.current = false;\s*dragAnchorRef\.current = null;/,
  "content/file switches must clear the shift-click drag anchor",
);
assert.match(
  codeViewer,
  /clampedSelectedRanges\.length === 0 &&\s*!isDraggingRef\.current &&\s*draftRangesRef\.current === null[\s\S]*?dragAnchorRef\.current = null;/,
  "an externally cleared selection must clear the drag anchor",
);
assert.doesNotMatch(codeViewer, /prismjs\/themes/, "CodeViewer should not import a separate Prism theme");
assert.match(markdownViewer, /highlightCodeToHtml/, "Markdown code fences should use the shared highlighter");
assert.doesNotMatch(markdownViewer, /from "prismjs"/, "Markdown should not own a separate Prism setup");

assert.match(diffViewer, /languageForPath/, "diff viewer should resolve the language from the file path");
assert.match(diffViewer, /renderHighlightedCode/, "diff lines should be syntax highlighted");
assert.match(diffViewer, /renderDiffLineContent\([^)]*diffLanguage\)/, "diff highlighting should be passed through line rendering");

assert.match(highlightCss, /--code-token-keyword:/, "shared token colors should be CSS variables");
assert.match(highlightCss, /:root\[data-theme="dark"\][\s\S]*?--code-token-keyword:/, "dark theme should override the shared token colors");
assert.match(highlightCss, /\.token\.keyword[\s\S]*?var\(--code-token-keyword\)/, "Prism tokens should use the shared colors");
assert.match(editorState, /var\(--code-token-keyword\)/, "CodeMirror should use the same token colors");
assert.doesNotMatch(editorState, /--file-code-/, "CodeMirror should not use a separate token color palette");
assert.doesNotMatch(fileEditorCss, /--file-code-/, "FileEditor.css should not duplicate the token color palette");
assert.match(highlight, /MAX_HIGHLIGHT_LINE_LENGTH/, "very long diff lines should skip tokenization");
assert.match(highlight, /LINE_CACHE_BYTE_BUDGET/, "the per-line cache should be bounded by bytes, not only entries");
assert.match(highlight, /languageForPath[\s\S]*?\|\| ""/, "unknown extensions should stay unhighlighted");
assert.match(diffViewer, /React\.memo\(function GitDiffViewer/, "the diff viewer should be memoized");
