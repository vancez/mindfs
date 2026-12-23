import type { TimelineItem } from "../hooks/useSessionStream";
import type { ToolCall } from "../services/session";
import {
  inlineTokenVisibleText,
  stripImageAttachmentTokens,
} from "./inlineTokenModel";

export type SessionSearchMatch = {
  itemIndex: number;
  itemType: TimelineItem["type"];
  field: string;
  start: number;
  length: number;
  snippet: string;
  requiresExpand: boolean;
};

type SearchableField = {
  field: string;
  text: string;
  requiresExpand: boolean;
};

const SNIPPET_BEFORE_CHARS = 24;
const SNIPPET_AFTER_CHARS = 36;

function addField(
  fields: SearchableField[],
  seen: Set<string>,
  field: string,
  text: unknown,
  requiresExpand: boolean,
) {
  if (typeof text !== "string" || !text.trim()) {
    return;
  }
  // Tool cards often mirror the same output in content and meta; keep one
  // copy so a single occurrence is not counted twice.
  if (seen.has(text)) {
    return;
  }
  seen.add(text);
  fields.push({ field, text, requiresExpand });
}

function collectToolFields(
  toolCall: ToolCall | undefined,
  fields: SearchableField[],
  seen: Set<string>,
) {
  if (!toolCall) {
    return;
  }
  const meta = toolCall.meta || {};
  const title =
    typeof toolCall.title === "string" && toolCall.title.trim()
      ? toolCall.title
      : typeof meta.title === "string"
        ? meta.title
        : "";
  addField(fields, seen, "title", title, false);

  const kind = `${toolCall.kind || ""}`.trim().toLowerCase();
  let hasStructuredContent = false;
  for (const entry of toolCall.content || []) {
    if (!entry) continue;
    if (entry.type === "diff") {
      if (typeof entry.oldText === "string" && entry.oldText.trim()) {
        hasStructuredContent = true;
        addField(fields, seen, "diff", entry.oldText, true);
      }
      if (typeof entry.newText === "string" && entry.newText.trim()) {
        hasStructuredContent = true;
        addField(fields, seen, "diff", entry.newText, true);
      }
      continue;
    }
    if (typeof entry.text === "string" && entry.text.trim()) {
      hasStructuredContent = true;
      addField(fields, seen, "content", entry.text, true);
    }
  }

  if (typeof meta.prompt === "string" && meta.prompt.trim()) {
    addField(fields, seen, "prompt", meta.prompt, true);
  }
  if (kind === "execute") {
    addField(fields, seen, "command", meta.command, true);
    if (!hasStructuredContent) {
      if (typeof meta.output === "string" && meta.output.trim()) {
        addField(fields, seen, "output", meta.output, true);
      } else {
        addField(fields, seen, "input", meta.input, true);
      }
    }
  } else if (!hasStructuredContent) {
    if (typeof meta.input === "string" && meta.input.trim()) {
      addField(fields, seen, "input", meta.input, true);
    } else if (typeof meta.output === "string" && meta.output.trim()) {
      addField(fields, seen, "output", meta.output, true);
    }
  }
  for (const location of toolCall.locations || []) {
    if (location?.path) {
      addField(fields, seen, "location", location.path, true);
    }
  }
}

export function collectSessionSearchFields(
  item: TimelineItem,
): SearchableField[] {
  const fields: SearchableField[] = [];
  const seen = new Set<string>();
  switch (item.type) {
    case "user_text":
      // User messages render token chips (basename for files, stripped image
      // tokens), so count and highlight that same visible text.
      addField(
        fields,
        seen,
        "content",
        inlineTokenVisibleText(stripImageAttachmentTokens(item.content)),
        false,
      );
      break;
    case "assistant_text":
    case "thought":
      addField(
        fields,
        seen,
        "content",
        item.content,
        item.type === "thought",
      );
      break;
    case "tool":
      collectToolFields(item.toolCall, fields, seen);
      break;
    case "plan":
      addField(fields, seen, "content", item.planUpdate?.content, false);
      break;
    case "todo": {
      const items = Array.isArray(item.todoUpdate?.items)
        ? item.todoUpdate.items
        : [];
      for (const todo of items) {
        const status = `${todo?.status || ""}`.trim().toLowerCase();
        const content = `${todo?.content || ""}`.trim();
        const activeForm = `${todo?.activeForm || ""}`.trim();
        const label =
          status === "in_progress" && activeForm
            ? activeForm
            : content || activeForm;
        addField(fields, seen, "todo", label, false);
      }
      break;
    }
    case "tasks": {
      const items = Array.isArray(item.tasksUpdate?.items)
        ? item.tasksUpdate.items
        : [];
      for (const task of items) {
        const status = `${task?.status || ""}`.trim().toLowerCase();
        const running =
          status === "running" ||
          status === "in_progress" ||
          status === "inprogress";
        const subject = `${task?.subject || ""}`.trim();
        const activeForm = `${task?.activeForm || ""}`.trim();
        const label = running && activeForm ? activeForm : subject || activeForm;
        addField(fields, seen, "task", label, false);
      }
      break;
    }
    default:
      break;
  }
  return fields;
}

export function buildSessionSearchSnippet(
  text: string,
  start: number,
  length: number,
): string {
  const source = text || "";
  const matchStart = Math.max(0, Math.min(source.length, start));
  const matchEnd = Math.max(matchStart, Math.min(source.length, start + length));
  const sliceStart = Math.max(0, matchStart - SNIPPET_BEFORE_CHARS);
  const sliceEnd = Math.min(source.length, matchEnd + SNIPPET_AFTER_CHARS);
  const body = source.slice(sliceStart, sliceEnd).replace(/\s+/g, " ").trim();
  if (!body) {
    return "";
  }
  return `${sliceStart > 0 ? "…" : ""}${body}${sliceEnd < source.length ? "…" : ""}`;
}

export function sessionSearchMatchKey(match: SessionSearchMatch): string {
  return `${match.itemIndex}:${match.field}:${match.start}:${match.length}`;
}

const MARKDOWN_MASK_CHAR = "\u0000";

const SKIPPED_HTML_TAGS = [
  "pre",
  "code",
  "script",
  "style",
  "svg",
  "textarea",
  "kbd",
  "mark",
];
const AUTOLINK_RE =
  /<([A-Za-z][A-Za-z0-9+.-]{1,31}:[^\s<>]*|[A-Za-z0-9.!#$%&'*+/=?^_`{|}~-]+@[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?)*)>/g;
const HTML_ENTITY_RE =
  /&(?:#[xX][0-9a-fA-F]+|#\d+|[A-Za-z][A-Za-z0-9]+);/g;
const NAMED_ENTITIES: Record<string, string> = {
  amp: "&",
  lt: "<",
  gt: ">",
  quot: '"',
  apos: "'",
  nbsp: " ",
  copy: "©",
  reg: "®",
  trade: "™",
  hellip: "…",
  mdash: "—",
  ndash: "–",
  lsquo: "‘",
  rsquo: "’",
  ldquo: "“",
  rdquo: "”",
  times: "×",
  divide: "÷",
  plusmn: "±",
  deg: "°",
  middot: "·",
  bull: "•",
};

function maskRange(chars: string[], start: number, end: number) {
  const from = Math.max(0, start);
  const to = Math.min(chars.length, end);
  for (let i = from; i < to; i += 1) {
    if (chars[i] !== "\n") {
      chars[i] = MARKDOWN_MASK_CHAR;
    }
  }
}

function countLeadingSpaces(text: string): number {
  let i = 0;
  while (i < text.length && text[i] === " ") i += 1;
  return i;
}

function stripIndent(text: string, indent: number): string {
  let i = 0;
  while (i < text.length && i < indent && text[i] === " ") i += 1;
  return text.slice(i);
}

function isTableDelimiterRow(text: string): boolean {
  const trimmed = text.trim();
  if (!trimmed || !trimmed.includes("-")) return false;
  const cells = trimmed.replace(/^\|/, "").replace(/\|$/, "").split("|");
  if (cells.length === 0) return false;
  return cells.every((cell) => /^:?-+:?$/.test(cell.trim()));
}

function maskUnescapedPipes(
  chars: string[],
  escaped: boolean[],
  start: number,
  end: number,
) {
  for (let i = start; i < end; i += 1) {
    if (chars[i] === "|" && !escaped[i]) {
      chars[i] = MARKDOWN_MASK_CHAR;
    }
  }
}

function findClosingParenthesis(masked: string, from: number): number {
  let depth = 1;
  let scan = from;
  while (scan < masked.length && depth > 0) {
    const ch = masked[scan];
    if (ch === "\n") break;
    if (ch === "(") depth += 1;
    else if (ch === ")") depth -= 1;
    scan += 1;
  }
  return depth === 0 ? scan : -1;
}

function findOpeningBracket(masked: string, closingIndex: number): number {
  let depth = 0;
  for (let i = closingIndex - 1; i >= 0; i -= 1) {
    if (masked[i] === "]") depth += 1;
    else if (masked[i] === "[") {
      if (depth === 0) return i;
      depth -= 1;
    }
  }
  return -1;
}

// Blank out Markdown source regions that never become highlighted text nodes
// (block/inline code, math, link destinations, image alt text, raw HTML,
// hidden block markers) while preserving string length, so source offsets and
// rendered occurrence order stay aligned.
function maskMarkdownSource(source: string): string {
  const chars = source.split("");

  // MarkdownViewer normalizes these LaTeX delimiters to dollar math before
  // rendering, which KaTeX then lays out without highlightable text nodes.
  let bracketMath = false;
  let preFenced = false;
  let preFenceMarker = "";
  let preOffset = 0;
  for (const line of source.split("\n")) {
    const lineStart = preOffset;
    const lineEnd = lineStart + line.length;
    preOffset = lineEnd + 1;
    const fenceMatch = /^(\s*)(`{3,}|~{3,})/.exec(line);
    if (fenceMatch) {
      const marker = fenceMatch[2][0];
      if (!preFenced) {
        preFenced = true;
        preFenceMarker = marker;
      } else if (marker === preFenceMarker) {
        preFenced = false;
        preFenceMarker = "";
      }
      continue;
    }
    if (preFenced) continue;
    const trimmed = line.trim();
    if (bracketMath) {
      maskRange(chars, lineStart, lineEnd);
      if (trimmed === "\\]") bracketMath = false;
      continue;
    }
    if (trimmed === "\\[") {
      bracketMath = true;
      maskRange(chars, lineStart, lineEnd);
    }
  }
  const inlineParenMath = /\\\([^\n]*?\\\)/g;
  let parenMathMatch: RegExpExecArray | null;
  while ((parenMathMatch = inlineParenMath.exec(source)) !== null) {
    maskRange(
      chars,
      parenMathMatch.index,
      parenMathMatch.index + parenMathMatch[0].length,
    );
  }

  const escaped = new Array<boolean>(chars.length).fill(false);
  // A backslash escape is not rendered, but the escaped punctuation is.
  for (let i = 0; i < chars.length - 1; i += 1) {
    if (chars[i] !== "\\" || escaped[i]) continue;
    if (!/[!"#$%&'()*+,\-./:;<=>?@[\\\]^_`{|}~]/.test(chars[i + 1])) {
      continue;
    }
    escaped[i + 1] = true;
    chars[i] = MARKDOWN_MASK_CHAR;
    i += 1;
  }

  type LineInfo = {
    start: number;
    end: number;
    restStart: number;
    rest: string;
  };
  const lines: LineInfo[] = [];
  let offset = 0;
  for (const text of source.split("\n")) {
    const start = offset;
    const end = start + text.length;
    offset = end + 1;
    let cursor = 0;
    for (;;) {
      let probe = cursor;
      let spaces = 0;
      while (probe < text.length && text[probe] === " " && spaces < 3) {
        probe += 1;
        spaces += 1;
      }
      if (text[probe] !== ">") break;
      let quoteEnd = probe + 1;
      if (text[quoteEnd] === " " || text[quoteEnd] === "\t") {
        quoteEnd += 1;
      }
      maskRange(chars, start + cursor, start + quoteEnd);
      cursor = quoteEnd;
    }
    lines.push({
      start,
      end,
      restStart: start + cursor,
      rest: text.slice(cursor),
    });
  }

  const listIndents: number[] = [];
  const skippedTags = [...SKIPPED_HTML_TAGS].sort((a, b) => b.length - a.length);
  let inFence = false;
  let fenceChar = "";
  let fenceLength = 0;
  let inHtmlSkip = "";
  let htmlSkipCloseRe = /$^/;
  let inIndentedCode = false;
  let inParagraph = false;
  let inTable = false;
  let tableDelimiterIndex = -1;

  for (let lineIndex = 0; lineIndex < lines.length; lineIndex += 1) {
    const line = lines[lineIndex];
    const { end: lineEnd, restStart, rest } = line;

    if (inFence) {
      maskRange(chars, restStart, lineEnd);
      const containerIndent = listIndents.length
        ? listIndents[listIndents.length - 1]
        : 0;
      const close = /^ {0,3}(`{3,}|~{3,})[ \t]*$/.exec(
        stripIndent(rest, containerIndent),
      );
      if (close && close[1][0] === fenceChar && close[1].length >= fenceLength) {
        inFence = false;
      }
      continue;
    }
    if (inHtmlSkip) {
      maskRange(chars, restStart, lineEnd);
      if (htmlSkipCloseRe.test(rest)) {
        inHtmlSkip = "";
        htmlSkipCloseRe = /$^/;
        inParagraph = false;
      }
      continue;
    }
    if (/^[ \t]*$/.test(rest)) {
      inParagraph = false;
      inIndentedCode = false;
      if (inTable) {
        inTable = false;
        tableDelimiterIndex = -1;
      }
      continue;
    }
    if (inTable && lineIndex === tableDelimiterIndex) {
      maskRange(chars, restStart, lineEnd);
      continue;
    }

    const indent = countLeadingSpaces(rest);
    let exitedList = false;
    while (
      listIndents.length > 0 &&
      indent < listIndents[listIndents.length - 1]
    ) {
      listIndents.pop();
      exitedList = true;
    }
    if (exitedList) {
      inParagraph = false;
    }
    const containerIndent = listIndents.length
      ? listIndents[listIndents.length - 1]
      : 0;
    const relativeIndent = indent - containerIndent;
    const relativeRest = rest.slice(Math.min(indent, containerIndent));
    if (inTable) {
      if (!relativeRest.includes("|")) {
        inTable = false;
        tableDelimiterIndex = -1;
      } else {
        maskUnescapedPipes(chars, escaped, restStart + containerIndent, lineEnd);
        inParagraph = false;
        continue;
      }
    }

    if (inIndentedCode && relativeIndent >= 4) {
      maskRange(chars, restStart, lineEnd);
      continue;
    }
    inIndentedCode = false;
    const fenceOpen = /^ {0,3}(`{3,}|~{3,})/.exec(relativeRest);
    if (fenceOpen) {
      inFence = true;
      fenceChar = fenceOpen[1][0];
      fenceLength = fenceOpen[1].length;
      maskRange(chars, restStart, lineEnd);
      inParagraph = false;
      continue;
    }
    if (relativeIndent >= 4 && !inParagraph) {
      maskRange(chars, restStart, lineEnd);
      inIndentedCode = true;
      continue;
    }

    const htmlSkipOpen = /^ {0,3}<([A-Za-z][A-Za-z0-9-]*)(?=[\s/>])/.exec(
      relativeRest,
    );
    if (htmlSkipOpen && skippedTags.includes(htmlSkipOpen[1].toLowerCase())) {
      const tag = htmlSkipOpen[1].toLowerCase();
      const closeRe = new RegExp(`</${tag}\\s*>`, "i");
      if (!closeRe.test(rest)) {
        inHtmlSkip = tag;
        htmlSkipCloseRe = closeRe;
        maskRange(chars, restStart, lineEnd);
        inParagraph = false;
        continue;
      }
    }

    if (
      /^ {0,3}(?:(?:\*[ \t]*){3,}|(?:-[ \t]*){3,}|(?:_[ \t]*){3,})$/.test(
        relativeRest,
      ) ||
      (inParagraph && /^ {0,3}(?:=+|-+)[ \t]*$/.test(relativeRest))
    ) {
      maskRange(chars, restStart, lineEnd);
      inParagraph = false;
      continue;
    }

    const headingMatch = /^ {0,3}(#{1,6})(?:[ \t]+|$)/.exec(relativeRest);
    if (headingMatch) {
      const headingStart = restStart + containerIndent;
      maskRange(chars, headingStart, headingStart + headingMatch[0].length);
      const closing = /[ \t]+#+[ \t]*$/.exec(relativeRest);
      if (closing && closing.index >= headingMatch[0].length) {
        maskRange(
          chars,
          headingStart + closing.index,
          headingStart + closing.index + closing[0].length,
        );
      }
      inParagraph = false;
      continue;
    }

    const listMatch = /^ {0,3}([-+*]|\d{1,9}[.)])([ \t]+|$)/.exec(
      relativeRest,
    );
    if (listMatch) {
      const ordered = /\d/.test(listMatch[1]);
      const startNumber = ordered ? Number.parseInt(listMatch[1], 10) : 0;
      // Ordered lists can interrupt a paragraph only when starting at 1.
      if (!ordered || !inParagraph || startNumber === 1) {
        const markerStart = restStart + containerIndent;
        let markerEnd = markerStart + listMatch[0].length;
        maskRange(chars, markerStart, markerEnd);
        const checkbox = /^\[[ xX]\](?:[ \t]+|$)/.exec(
          relativeRest.slice(listMatch[0].length),
        );
        if (checkbox) {
          maskRange(chars, markerEnd, markerEnd + checkbox[0].length);
          markerEnd += checkbox[0].length;
        }
        const contentIndent =
          containerIndent +
          listMatch[0].length +
          (listMatch[2].length > 0 ? 0 : 1);
        listIndents.push(contentIndent);
        inParagraph = rest.slice(contentIndent).trim().length > 0;
        continue;
      }
    }

    if (/^ {0,3}\[[^\]\n]+\]:[^\n]*$/.test(relativeRest)) {
      maskRange(chars, restStart, lineEnd);
      inParagraph = false;
      inTable = false;
      continue;
    }

    if (
      relativeRest.includes("|") &&
      lineIndex + 1 < lines.length &&
      isTableDelimiterRow(
        lines[lineIndex + 1].rest.slice(
          Math.min(
            countLeadingSpaces(lines[lineIndex + 1].rest),
            containerIndent,
          ),
        ),
      )
    ) {
      maskUnescapedPipes(chars, escaped, restStart + containerIndent, lineEnd);
      inTable = true;
      tableDelimiterIndex = lineIndex + 1;
      inParagraph = false;
      continue;
    }

    maskRange(chars, restStart, restStart + indent);
    inParagraph = true;
  }

  let masked = chars.join("");
  // Inline code spans.
  for (let i = 0; i < masked.length; i += 1) {
    if (masked[i] !== "`" || escaped[i]) continue;
    let runEnd = i;
    while (
      runEnd < masked.length &&
      masked[runEnd] === "`" &&
      !escaped[runEnd]
    ) {
      runEnd += 1;
    }
    const runLength = runEnd - i;
    let closeIndex = -1;
    let scan = runEnd;
    while (scan < masked.length) {
      if (masked[scan] !== "`" || escaped[scan]) {
        scan += 1;
        continue;
      }
      let next = scan;
      while (next < masked.length && masked[next] === "`" && !escaped[next]) {
        next += 1;
      }
      if (next - scan === runLength) {
        closeIndex = next;
        break;
      }
      scan = next;
    }
    if (closeIndex < 0) {
      i = runEnd - 1;
      continue;
    }
    maskRange(chars, i, closeIndex);
    masked = chars.join("");
    i = closeIndex - 1;
  }

  const applyMaskRegex = (
    pattern: RegExp,
    sampler?: (match: RegExpExecArray) => { start: number; end: number }[],
  ) => {
    pattern.lastIndex = 0;
    let changed = false;
    let match: RegExpExecArray | null;
    while ((match = pattern.exec(masked)) !== null) {
      if (!match[0]) {
        pattern.lastIndex += 1;
        continue;
      }
      const ranges = sampler
        ? sampler(match)
        : [{ start: match.index, end: match.index + match[0].length }];
      for (const range of ranges) {
        maskRange(chars, range.start, range.end);
      }
      changed = true;
    }
    if (changed) {
      masked = chars.join("");
    }
  };

  applyMaskRegex(/<!--[\s\S]*?-->/g);
  // Angle-bracket autolinks render their URL/address as visible link text;
  // only the angle brackets themselves disappear.
  applyMaskRegex(AUTOLINK_RE, (match) => [
    { start: match.index, end: match.index + 1 },
    {
      start: match.index + match[0].length - 1,
      end: match.index + match[0].length,
    },
  ]);
  for (const tag of skippedTags) {
    applyMaskRegex(
      new RegExp(`<${tag}\\b[^>]*>[\\s\\S]*?<\\/${tag}\\s*>`, "gi"),
    );
  }
  applyMaskRegex(/<\?[^>\n]*\?>|<!\[?[^>\n]*>/g);
  applyMaskRegex(/<\/?[A-Za-z][^>\n]*>/g);

  // Inline math: matching dollar runs (`$x$`, `$$x$$`, including line breaks).
  for (let i = 0; i < masked.length; i += 1) {
    if (masked[i] !== "$" || escaped[i]) continue;
    let runEnd = i;
    while (
      runEnd < masked.length &&
      masked[runEnd] === "$" &&
      !escaped[runEnd]
    ) {
      runEnd += 1;
    }
    const runLength = runEnd - i;
    let closeEnd = -1;
    let scan = runEnd;
    while (scan < masked.length) {
      if (masked[scan] !== "$" || escaped[scan]) {
        scan += 1;
        continue;
      }
      let next = scan;
      while (next < masked.length && masked[next] === "$" && !escaped[next]) {
        next += 1;
      }
      if (next - scan === runLength) {
        closeEnd = next;
        break;
      }
      scan = next;
    }
    if (closeEnd < 0) {
      i = runEnd - 1;
      continue;
    }
    maskRange(chars, i, closeEnd);
    masked = chars.join("");
    i = closeEnd - 1;
  }

  // Inline images hide their alt text and destination.
  for (let i = 0; i < masked.length; i += 1) {
    if (masked[i] !== "!" || masked[i + 1] !== "[" || escaped[i]) continue;
    const altClose = masked.indexOf("]", i + 2);
    if (altClose < 0 || masked[altClose + 1] !== "(") continue;
    const close = findClosingParenthesis(masked, altClose + 2);
    if (close < 0) continue;
    maskRange(chars, i, close);
    masked = chars.join("");
    i = close - 1;
  }
  applyMaskRegex(/!\[[^\]]*\]\[[^\]\n]*\]/g);
  // Inline links keep their text but hide the brackets/destination.
  for (let i = 0; i < masked.length; i += 1) {
    if (masked[i] !== "]" || escaped[i]) continue;
    if (masked[i + 1] === "(") {
      const close = findClosingParenthesis(masked, i + 2);
      if (close > 0) {
        const open = findOpeningBracket(masked, i);
        if (open >= 0) maskRange(chars, open, open + 1);
        maskRange(chars, i, close);
        masked = chars.join("");
        i = close - 1;
      }
      continue;
    }
    if (masked[i + 1] === "[") {
      const close = masked.indexOf("]", i + 2);
      if (close > 0) {
        const open = findOpeningBracket(masked, i);
        if (open >= 0) maskRange(chars, open, open + 1);
        maskRange(chars, i, close + 1);
        masked = chars.join("");
        i = close;
      }
    }
  }

  HTML_ENTITY_RE.lastIndex = 0;
  let entityMatch: RegExpExecArray | null;
  while ((entityMatch = HTML_ENTITY_RE.exec(masked)) !== null) {
    const raw = entityMatch[0];
    const body = raw.slice(1, -1);
    let decoded = "";
    if (body[0] === "#") {
      const hex = body[1] === "x" || body[1] === "X";
      const codePoint = Number.parseInt(
        hex ? body.slice(2) : body.slice(1),
        hex ? 16 : 10,
      );
      if (
        Number.isFinite(codePoint) &&
        codePoint > 0 &&
        codePoint <= 0x10ffff &&
        !(codePoint >= 0xd800 && codePoint <= 0xdfff)
      ) {
        decoded = String.fromCodePoint(codePoint);
      }
    } else {
      decoded = NAMED_ENTITIES[body.toLowerCase()] || "";
    }
    if (!decoded || decoded.length > raw.length) continue;
    const start = entityMatch.index;
    for (let i = 0; i < decoded.length; i += 1) {
      chars[start + i] = decoded[i];
    }
    maskRange(chars, start + decoded.length, start + raw.length);
    masked = chars.join("");
    HTML_ENTITY_RE.lastIndex = start + raw.length;
  }
  return masked;
}

// Translate a raw Markdown source match offset into the ordinal of the
// matching rendered text occurrence highlighted by the rehype plugin. Returns
// -1 when the match lives in a region that renders without highlightable text
// (for example an inline code span or link URL).
export function computeProseMatchOccurrence(
  source: string,
  query: string,
  matchStart: number,
): number {
  const text = `${source || ""}`;
  const needle = `${query || ""}`.trim().toLowerCase();
  if (!text || !needle || matchStart < 0 || matchStart >= text.length) {
    return -1;
  }
  const masked = maskMarkdownSource(text);
  if (
    masked.slice(matchStart, matchStart + needle.length).toLowerCase() !==
    needle
  ) {
    return -1;
  }
  const lower = masked.toLowerCase();
  let ordinal = 0;
  let cursor = 0;
  for (;;) {
    const at = lower.indexOf(needle, cursor);
    if (at < 0 || at >= matchStart) {
      break;
    }
    ordinal += 1;
    cursor = at + needle.length;
  }
  return ordinal;
}

export function searchSessionTimeline(
  timeline: TimelineItem[],
  query: string,
): SessionSearchMatch[] {
  const needle = String(query || "").trim().toLowerCase();
  if (!needle || !Array.isArray(timeline) || timeline.length === 0) {
    return [];
  }
  const matches: SessionSearchMatch[] = [];
  for (let itemIndex = 0; itemIndex < timeline.length; itemIndex += 1) {
    const item = timeline[itemIndex];
    if (!item) continue;
    const fields = collectSessionSearchFields(item);
    for (const field of fields) {
      const lower = field.text.toLowerCase();
      let cursor = 0;
      for (;;) {
        const index = lower.indexOf(needle, cursor);
        if (index < 0) {
          break;
        }
        matches.push({
          itemIndex,
          itemType: item.type,
          field: field.field,
          start: index,
          length: needle.length,
          snippet: buildSessionSearchSnippet(
            field.text,
            index,
            needle.length,
          ),
          requiresExpand: field.requiresExpand,
        });
        cursor = index + needle.length;
      }
    }
  }
  return matches;
}
