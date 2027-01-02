import { characterEntities } from "character-entities";
import type { TimelineItem } from "../hooks/useSessionStream";
import type { ToolCall } from "../services/session";
import {
  inlineTokenVisibleText,
  stripImageAttachmentTokens,
} from "./inlineTokenModel";
import {
  compileSessionSearchMatcher,
  findSessionSearchMatches,
  type SessionSearchOptions,
} from "./SearchHighlight";

export type { SessionSearchOptions } from "./SearchHighlight";

export type SessionSearchMatch = {
  itemIndex: number;
  itemType: TimelineItem["type"];
  field: string;
  fieldIndex: number;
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
    if (entry.type === "image") {
      if (
        (typeof entry.path === "string" && entry.path.trim()) ||
        (typeof entry.text === "string" && entry.text.trim())
      ) {
        hasStructuredContent = true;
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
  } else if (!hasStructuredContent && kind !== "read") {
    if (typeof meta.output === "string" && meta.output.trim()) {
      addField(fields, seen, "output", meta.output, true);
    } else if (typeof meta.input === "string" && meta.input.trim()) {
      addField(fields, seen, "input", meta.input, true);
    }
  }
  for (const location of toolCall.locations || []) {
    if (location?.path) {
      addField(fields, seen, "location", location.path, true);
    }
  }
}

export function normalizeCompactSummary(summary?: string): string {
  const trimmed = `${summary || ""}`.trim();
  if (!trimmed) return "";
  return trimmed
    .replace(/^<summary>\s*/i, "")
    .replace(/\s*<\/summary>$/i, "")
    .trim();
}

export function parseLegacyCompactSummary(summary: string): {
  trigger?: string;
  preTokens?: number;
  isLegacyOnly: boolean;
} {
  const lines = summary
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter(Boolean);
  if (lines.length === 0 || lines.length > 2) {
    return { isLegacyOnly: false };
  }
  let trigger: string | undefined;
  let preTokens: number | undefined;
  for (const line of lines) {
    const triggerMatch = /^trigger:\s*(.+)$/i.exec(line);
    if (triggerMatch) {
      trigger = triggerMatch[1].trim().toLowerCase();
      continue;
    }
    const tokensMatch = /^tokens before compact:\s*(\d+)$/i.exec(line);
    if (tokensMatch) {
      const parsed = Number(tokensMatch[1]);
      if (Number.isFinite(parsed) && parsed > 0) {
        preTokens = parsed;
        continue;
      }
    }
    return { isLegacyOnly: false };
  }
  return {
    trigger,
    preTokens,
    isLegacyOnly: Boolean(trigger || preTokens),
  };
}

export function collectSessionSearchFields(
  item: TimelineItem,
): SearchableField[] {
  const fields: SearchableField[] = [];
  const seen = new Set<string>();
  switch (item.type) {
    case "user_text":
    case "steer_user":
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
    case "compact": {
      const notice = item.compactNotice;
      if (!notice) break;
      const rawStatus = `${notice.status || ""}`.trim().toLowerCase();
      const label =
        rawStatus === "running"
          ? "Compacting context"
          : rawStatus === "error" || rawStatus === "failed"
            ? "Context compaction failed"
            : "Context compacted";
      addField(fields, seen, "label", label, false);
      addField(fields, seen, "error", `${notice.error || ""}`.trim(), true);
      addField(fields, seen, "instructions", `${notice.instructions || ""}`.trim(), true);
      const fileReferences = Array.isArray(notice.fileReferences)
        ? notice.fileReferences
        : [];
      for (const filePath of fileReferences) {
        addField(fields, seen, "file", `${filePath || ""}`.trim(), true);
      }
      const rawSummary = normalizeCompactSummary(notice.summary);
      const legacy = parseLegacyCompactSummary(rawSummary);
      if (!legacy.isLegacyOnly && rawSummary) {
        addField(fields, seen, "content", rawSummary, true);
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
  return `${match.itemIndex}:${match.field}:${match.fieldIndex ?? 0}:${match.start}:${match.length}`;
}

// Raw HTML tags that remain in the sanitized tree (GitHub default schema) and
// are skipped by rehypeHighlightSessionSearch, plus script which sanitize
// strips together with its children. Inline `<code>` is highlighted like prose
// now, so its content must stay visible. Tags like mark/style/svg/textarea are
// unwrapped by the sanitizer, so their text stays visible and must not be masked.
const FULL_MASK_HTML_TAGS = ["pre", "kbd", "script"];
const AUTOLINK_RE =
  /<([A-Za-z][A-Za-z0-9+.-]{1,31}:[^\s<>]*|[A-Za-z0-9.!#$%&'*+/=?^_`{|}~-]+@[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?)*)>/g;
const HTML_ENTITY_RE =
  /&(?:#[xX][0-9a-fA-F]+|#\d+|[A-Za-z][A-Za-z0-9]+);/g;

const MARKDOWN_MASK_CACHE_LIMIT = 24;
const MARKDOWN_MASK_CACHE_CHAR_BUDGET = 4 * 1024 * 1024;

type MaskedMarkdown = { masked: string; lower: string };

const markdownMaskCache = new Map<
  string,
  { value: MaskedMarkdown; size: number }
>();
let markdownMaskCacheChars = 0;

export function clearMarkdownMaskCache() {
  markdownMaskCache.clear();
  markdownMaskCacheChars = 0;
}

function getMaskedMarkdownSource(source: string): MaskedMarkdown {
  const cached = markdownMaskCache.get(source);
  if (cached) {
    markdownMaskCache.delete(source);
    markdownMaskCache.set(source, cached);
    return cached.value;
  }
  const masked = maskMarkdownSource(source);
  const value = { masked, lower: masked.toLowerCase() };
  const size = source.length;
  if (size <= MARKDOWN_MASK_CACHE_CHAR_BUDGET) {
    while (
      markdownMaskCache.size > 0 &&
      (markdownMaskCache.size >= MARKDOWN_MASK_CACHE_LIMIT ||
        markdownMaskCacheChars + size > MARKDOWN_MASK_CACHE_CHAR_BUDGET)
    ) {
      const oldestKey = markdownMaskCache.keys().next().value;
      if (oldestKey === undefined) break;
      const oldest = markdownMaskCache.get(oldestKey);
      markdownMaskCache.delete(oldestKey);
      if (oldest) markdownMaskCacheChars -= oldest.size;
    }
    markdownMaskCache.set(source, { value, size });
    markdownMaskCacheChars += size;
  }
  return value;
}

function decodeHtmlEntity(raw: string): string {
  const body = raw.slice(1, -1);
  if (!body) return "";
  if (body[0] === "#") {
    const hex = body[1] === "x" || body[1] === "X";
    const digits = hex ? body.slice(2) : body.slice(1);
    if (!digits) return "";
    const codePoint = Number.parseInt(digits, hex ? 16 : 10);
    if (
      !Number.isFinite(codePoint) ||
      codePoint <= 0 ||
      codePoint > 0x10ffff ||
      (codePoint >= 0xd800 && codePoint <= 0xdfff)
    ) {
      return "�";
    }
    return String.fromCodePoint(codePoint);
  }
  return Object.prototype.hasOwnProperty.call(characterEntities, body)
    ? characterEntities[body]
    : "";
}

function isAsciiPunctuation(code: number): boolean {
  return (
    (code >= 33 && code <= 47) ||
    (code >= 58 && code <= 64) ||
    (code >= 91 && code <= 96) ||
    (code >= 123 && code <= 126)
  );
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

function stripQuotePrefixes(text: string, count: number): string | null {
  let cursor = 0;
  for (let k = 0; k < count; k += 1) {
    let probe = cursor;
    let spaces = 0;
    while (probe < text.length && text[probe] === " " && spaces < 3) {
      probe += 1;
      spaces += 1;
    }
    if (text[probe] !== ">") return null;
    cursor = probe + 1;
    if (text[cursor] === " " || text[cursor] === "\t") cursor += 1;
  }
  return text.slice(cursor);
}

function splitTableRowCells(text: string): string[] {
  let value = text.trim();
  if (!value) return [];
  if (value.startsWith("|")) value = value.slice(1);
  if (value.endsWith("|")) {
    let backslashes = 0;
    for (let i = value.length - 2; i >= 0 && value[i] === "\\"; i -= 1) {
      backslashes += 1;
    }
    if (backslashes % 2 === 0) value = value.slice(0, -1);
  }
  const cells: string[] = [];
  let current = "";
  for (let i = 0; i < value.length; i += 1) {
    const ch = value[i];
    if (ch === "\\" && i + 1 < value.length) {
      current += ch + value[i + 1];
      i += 1;
      continue;
    }
    if (ch === "|") {
      cells.push(current.trim());
      current = "";
      continue;
    }
    current += ch;
  }
  cells.push(current.trim());
  return cells;
}

const TABLE_LIST_MARKER_RE =
  /^ {0,3}(?:[-+*]|\d{1,9}[.)])(?:[ \t]+|$)/;

function isTableDelimiterRow(text: string): boolean {
  const trimmed = text.trim();
  if (!trimmed || !trimmed.includes("|")) return false;
  if (TABLE_LIST_MARKER_RE.test(text)) return false;
  const cells = splitTableRowCells(trimmed);
  return cells.length > 0 && cells.every((cell) => /^:?-+:?$/.test(cell));
}

const BLOCK_HTML_TAGS = new Set([
  "address",
  "article",
  "aside",
  "base",
  "basefont",
  "blockquote",
  "body",
  "caption",
  "center",
  "col",
  "colgroup",
  "dd",
  "details",
  "dialog",
  "dir",
  "div",
  "dl",
  "dt",
  "fieldset",
  "figcaption",
  "figure",
  "footer",
  "form",
  "frame",
  "frameset",
  "h1",
  "h2",
  "h3",
  "h4",
  "h5",
  "h6",
  "head",
  "header",
  "hr",
  "html",
  "iframe",
  "legend",
  "li",
  "link",
  "main",
  "menu",
  "menuitem",
  "nav",
  "noframes",
  "ol",
  "optgroup",
  "option",
  "p",
  "param",
  "search",
  "section",
  "summary",
  "table",
  "tbody",
  "td",
  "tfoot",
  "th",
  "thead",
  "title",
  "tr",
  "track",
  "ul",
]);

function isBracketMathBreakLine(raw: string, nextRaw: string | null): boolean {
  if (/^[ \t]*$/.test(raw)) return true;
  if (/^ {0,3}>/.test(raw)) return true;
  if (/^ {0,3}#{1,6}(?:[ \t]|$)/.test(raw)) return true;
  if (/^ {0,3}(`{3,}|~{3,})/.test(raw)) return true;
  const listMatch = /^ {0,3}([-+*]|\d{1,9}[.)])[ \t]+(.*)$/.exec(raw);
  if (listMatch) {
    const ordered = /\d/.test(listMatch[1]);
    const startNumber = ordered ? Number.parseInt(listMatch[1], 10) : 0;
    if (
      listMatch[2].trim().length > 0 &&
      (!ordered || startNumber === 1)
    ) {
      return true;
    }
  }
  if (/^ {0,3}(?:=+|-+)[ \t]*$/.test(raw)) return true;
  if (
    /^ {0,3}(?:(?:\*[ \t]*){3,}|(?:-[ \t]*){3,}|(?:_[ \t]*){3,})$/.test(raw)
  ) {
    return true;
  }
  if (/^ {0,3}<!--/.test(raw)) return true;
  if (/^ {0,3}<(?:pre|script|style|textarea)(?=[\s/>])/i.test(raw)) {
    return true;
  }
  const blockTagMatch = /^ {0,3}<\/?([A-Za-z][A-Za-z0-9-]*)(?=[\s/>])/.exec(
    raw,
  );
  if (
    blockTagMatch &&
    BLOCK_HTML_TAGS.has(blockTagMatch[1].toLowerCase())
  ) {
    return true;
  }
  if (/^ {0,3}<[!?]/.test(raw)) return true;
  if (nextRaw !== null && nextRaw.trim().includes("|")) {
    if (isTableDelimiterRow(nextRaw)) {
      const headerCells = splitTableRowCells(raw);
      const delimiterCells = splitTableRowCells(nextRaw);
      if (
        delimiterCells.length > 0 &&
        delimiterCells.length === headerCells.length
      ) {
        return true;
      }
    }
  }
  return false;
}

// Blank out Markdown source regions that never become rendered text (math,
// link destinations, image alt text, raw HTML tags, hidden block markers)
// while preserving string length, so source offsets and rendered occurrence
// order stay aligned. Code text stays visible because the search highlighter
// wraps code spans and fenced/indented code blocks too; only the fence lines
// and backtick delimiters are masked.
function maskMarkdownSource(source: string): string {
  const length = source.length;
  const hidden = new Uint8Array(length);
  const escaped = new Uint8Array(length);
  const verbatim = new Uint8Array(length);
  // Code text (inline code spans and code blocks) is rendered and highlighted
  // verbatim: it stays visible in the mask but is exempt from every Markdown
  // inline syntax pass (escapes, math, HTML, entities, link brackets).
  const codeText = new Uint8Array(length);
  const replacements: { start: number; end: number; value: string }[] = [];

  const hideRange = (start: number, end: number) => {
    const from = Math.max(0, start);
    const to = Math.min(length, end);
    for (let i = from; i < to; i += 1) hidden[i] = 1;
  };

  type LineInfo = {
    start: number;
    end: number;
    raw: string;
    quoteCount: number;
    restStart: number;
    rest: string;
  };
  const lines: LineInfo[] = [];
  let offset = 0;
  for (const text of source.split("\n")) {
    const start = offset;
    const end = start + text.length;
    offset = end + 1;
    const raw = text.endsWith("\r") ? text.slice(0, -1) : text;
    let cursor = 0;
    let quoteCount = 0;
    for (;;) {
      let probe = cursor;
      let spaces = 0;
      while (probe < raw.length && raw[probe] === " " && spaces < 3) {
        probe += 1;
        spaces += 1;
      }
      if (raw[probe] !== ">") break;
      quoteCount += 1;
      let quoteEnd = probe + 1;
      if (raw[quoteEnd] === " " || raw[quoteEnd] === "\t") quoteEnd += 1;
      cursor = quoteEnd;
    }
    if (cursor > 0) hideRange(start, start + cursor);
    lines.push({
      start,
      end,
      raw,
      quoteCount,
      restStart: start + cursor,
      rest: raw.slice(cursor),
    });
  }

  // Inline code spans: the backtick delimiters disappear while the code text
  // stays visible and is highlighted like prose. Mark the interior as code
  // text so later syntax passes (escapes, math, links, HTML, entities) skip it.
  // A backslash outside a code span escapes a backtick and cannot open one;
  // inside a code span a backslash is literal, so `` `\` `` closes normally.
  // Pair backticks per line: an unmatched backtick in one block (for example
  // a literal backtick in a table cell) must not swallow text in later blocks.
  for (const line of lines) {
    const lineEnd = line.start + line.raw.length;
    let i = line.start;
    while (i < lineEnd) {
      const code = source.charCodeAt(i);
      if (code === 92) {
        const next = i + 1;
        if (
          next < lineEnd &&
          isAsciiPunctuation(source.charCodeAt(next))
        ) {
          i = next + 1;
          continue;
        }
        i += 1;
        continue;
      }
      if (code !== 96) {
        i += 1;
        continue;
      }
      let runEnd = i + 1;
      while (runEnd < lineEnd && source.charCodeAt(runEnd) === 96) {
        runEnd += 1;
      }
      const runLength = runEnd - i;
      let closeStart = -1;
      let probe = runEnd;
      while (probe < lineEnd) {
        if (source.charCodeAt(probe) === 96) {
          let probeEnd = probe + 1;
          while (probeEnd < lineEnd && source.charCodeAt(probeEnd) === 96) {
            probeEnd += 1;
          }
          if (probeEnd - probe === runLength) {
            closeStart = probe;
            break;
          }
          probe = probeEnd;
        } else {
          probe += 1;
        }
      }
      if (closeStart < 0) {
        i = runEnd;
        continue;
      }
      hideRange(i, runEnd);
      hideRange(closeStart, closeStart + runLength);
      for (let k = runEnd; k < closeStart; k += 1) {
        if (!hidden[k]) codeText[k] = 1;
      }
      i = closeStart + runLength;
    }
  }

  // Mirror MarkdownViewer's math delimiter normalization: only standalone
  // \[ / \] lines convert to $, and they form math only when paired within the
  // same paragraph. Unpaired standalone lines render as literal $ text.
  const markVerbatimLine = (line: LineInfo) => {
    const end = line.start + line.raw.length;
    for (let i = line.start; i < end; i += 1) verbatim[i] = 1;
  };

  const skipLine = new Uint8Array(lines.length);
  let preFenced = false;
  let preFenceMarker = "";
  let pendingBracket: {
    lineIndex: number;
    start: number;
    end: number;
    lead: number;
  } | null = null;
  const flushBracketLiteral = (pending: {
    lineIndex: number;
    start: number;
    end: number;
    lead: number;
  }) => {
    hideRange(pending.start, pending.end);
    replacements.push({
      start: pending.start + pending.lead,
      end: pending.end,
      value: "$",
    });
  };
  for (let lineIndex = 0; lineIndex < lines.length; lineIndex += 1) {
    const line = lines[lineIndex];
    const raw = line.raw;
    const fenceMatch = /^(\s*)(`{3,}|~{3,})/.exec(raw);
    if (fenceMatch) {
      if (pendingBracket) {
        flushBracketLiteral(pendingBracket);
        pendingBracket = null;
      }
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
    const trimmed = raw.trim();
    if (trimmed === "\\[" || trimmed === "\\]") {
      const lead = raw.indexOf(trimmed);
      const entry = {
        lineIndex,
        start: line.start,
        end: line.end,
        lead,
      };
      if (codeText[line.start + lead]) {
        continue;
      }
      if (pendingBracket) {
        hideRange(pendingBracket.start, entry.end);
        for (
          let k = pendingBracket.lineIndex;
          k <= lineIndex;
          k += 1
        ) {
          skipLine[k] = 1;
        }
        pendingBracket = null;
      } else {
        pendingBracket = entry;
      }
      continue;
    }
    if (
      pendingBracket &&
      isBracketMathBreakLine(
        raw,
        lineIndex + 1 < lines.length ? lines[lineIndex + 1].raw : null,
      )
    ) {
      flushBracketLiteral(pendingBracket);
      pendingBracket = null;
    }
    const parenMathRe = /\\\((.+?)\\\)/g;
    let parenMatch: RegExpExecArray | null;
    while ((parenMatch = parenMathRe.exec(raw)) !== null) {
      const matchStart = line.start + parenMatch.index;
      const matchEnd = matchStart + parenMatch[0].length;
      let overlapsCode = false;
      for (let k = matchStart; k < matchEnd; k += 1) {
        if (codeText[k]) {
          overlapsCode = true;
          break;
        }
      }
      if (!overlapsCode) {
        hideRange(matchStart, matchEnd);
      }
    }
  }
  if (pendingBracket) flushBracketLiteral(pendingBracket);

  // Backslash escapes: the backslash disappears while the escaped punctuation
  // stays visible (and does not trigger later syntax).
  for (let i = 0; i < length; i += 1) {
    if (
      source.charCodeAt(i) !== 92 ||
      hidden[i] ||
      escaped[i] ||
      codeText[i]
    ) {
      continue;
    }
    const next = i + 1;
    if (next >= length) continue;
    const code = source.charCodeAt(next);
    if (code === 10 || code === 13) {
      hidden[i] = 1;
      continue;
    }
    if (!isAsciiPunctuation(code) || hidden[next] || codeText[next]) continue;
    escaped[next] = 1;
    hidden[i] = 1;
    i = next;
  }

  const listIndents: number[] = [];
  let inFence = false;
  let fenceChar = "";
  let fenceLength = 0;
  let fenceQuoteCount = 0;
  let fenceContainerIndent = 0;
  let fenceSkipContent = false;
  let inHtmlSkip = false;
  let htmlSkipCloseRe = /$^/;
  let rawHtmlBlockTag = "";
  let rawHtmlBlockCloseRe = /$^/;
  let htmlBlockQuoteCount = 0;
  let htmlBlockContainerIndent = 0;
  let inHtmlBlock = false;
  let inIndentedCode = false;
  let inParagraph = false;
  let inTable = false;
  let tableDelimiterIndex = -1;

  for (let lineIndex = 0; lineIndex < lines.length; lineIndex += 1) {
    const line = lines[lineIndex];
    if (skipLine[lineIndex]) continue;
    const { start: lineStart, end: lineEnd, raw, restStart, rest } = line;

    if (rawHtmlBlockTag || inHtmlBlock) {
      const quoteStripped =
        line.quoteCount >= htmlBlockQuoteCount
          ? stripQuotePrefixes(raw, htmlBlockQuoteCount)
          : null;
      const strippedBlank =
        quoteStripped !== null && /^[ \t]*$/.test(quoteStripped);
      const containerContinues =
        quoteStripped !== null &&
        (strippedBlank ||
          countLeadingSpaces(quoteStripped) >= htmlBlockContainerIndent);
      if (!containerContinues) {
        rawHtmlBlockTag = "";
        rawHtmlBlockCloseRe = /$^/;
        inHtmlBlock = false;
      } else if (rawHtmlBlockTag) {
        markVerbatimLine(line);
        if (rawHtmlBlockCloseRe.test(rest)) {
          rawHtmlBlockTag = "";
          rawHtmlBlockCloseRe = /$^/;
        }
        continue;
      } else if (strippedBlank) {
        inHtmlBlock = false;
      } else {
        markVerbatimLine(line);
        continue;
      }
    }

    if (inFence) {
      const quoteStripped =
        fenceQuoteCount === 0
          ? raw
          : stripQuotePrefixes(raw, fenceQuoteCount);
      const close =
        quoteStripped !== null
          ? /^ {0,3}(`{3,}|~{3,})[ \t]*$/.exec(
              stripIndent(quoteStripped, fenceContainerIndent),
            )
          : null;
      if (
        close &&
        close[1][0] === fenceChar &&
        close[1].length >= fenceLength
      ) {
        hideRange(lineStart, lineEnd);
        inFence = false;
        continue;
      }
      if (fenceSkipContent) {
        hideRange(lineStart, lineEnd);
      } else {
        const indentInRest = countLeadingSpaces(rest);
        const contentStart =
          restStart + Math.min(indentInRest, fenceContainerIndent);
        hideRange(lineStart, contentStart);
        for (let k = contentStart; k < lineEnd; k += 1) {
          if (!hidden[k]) codeText[k] = 1;
        }
      }
      continue;
    }
    if (inHtmlSkip) {
      hideRange(lineStart, lineEnd);
      if (htmlSkipCloseRe.test(rest)) {
        inHtmlSkip = false;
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
      hideRange(lineStart, lineEnd);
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
        const pipeStart = restStart + containerIndent;
        for (let i = pipeStart; i < lineEnd; i += 1) {
          if (source.charCodeAt(i) === 124 && !escaped[i] && !hidden[i]) {
            hidden[i] = 1;
          }
        }
        inParagraph = false;
        continue;
      }
    }

    if (inIndentedCode && relativeIndent >= 4) {
      const codeStart =
        restStart + Math.min(indent, containerIndent) + 4;
      hideRange(lineStart, codeStart);
      for (let k = codeStart; k < lineEnd; k += 1) {
        if (!hidden[k]) codeText[k] = 1;
      }
      continue;
    }
    inIndentedCode = false;
    const fenceOpen = /^ {0,3}(`{3,}|~{3,})[ \t]*([^ \t]*)/.exec(
      relativeRest,
    );
    if (fenceOpen) {
      inFence = true;
      fenceChar = fenceOpen[1][0];
      fenceLength = fenceOpen[1].length;
      fenceQuoteCount = line.quoteCount;
      fenceContainerIndent = containerIndent;
      const fenceLang = (fenceOpen[2] || "").trim().toLowerCase();
      fenceSkipContent = fenceLang === "diff" || fenceLang === "mermaid";
      hideRange(lineStart, lineEnd);
      inParagraph = false;
      continue;
    }
    if (relativeIndent >= 4 && !inParagraph) {
      const codeStart =
        restStart + Math.min(indent, containerIndent) + 4;
      hideRange(lineStart, codeStart);
      for (let k = codeStart; k < lineEnd; k += 1) {
        if (!hidden[k]) codeText[k] = 1;
      }
      inIndentedCode = true;
      continue;
    }

    const htmlSkipOpen = /^ {0,3}<([A-Za-z][A-Za-z0-9-]*)(?=[\s/>])/.exec(
      relativeRest,
    );
    if (
      htmlSkipOpen &&
      FULL_MASK_HTML_TAGS.includes(htmlSkipOpen[1].toLowerCase())
    ) {
      const closeRe = new RegExp(
        `</${htmlSkipOpen[1].toLowerCase()}\\s*>`,
        "i",
      );
      if (!closeRe.test(rest)) {
        inHtmlSkip = true;
        htmlSkipCloseRe = closeRe;
        hideRange(lineStart, lineEnd);
        inParagraph = false;
        continue;
      }
    }

    const rawHtmlOpen = /^ {0,3}<(style|textarea)(?=[\s/>])/i.exec(
      relativeRest,
    );
    if (rawHtmlOpen) {
      const tag = rawHtmlOpen[1].toLowerCase();
      const closeRe = new RegExp(`</${tag}\\s*>`, "i");
      markVerbatimLine(line);
      inParagraph = false;
      if (!closeRe.test(rest)) {
        rawHtmlBlockTag = tag;
        rawHtmlBlockCloseRe = closeRe;
        htmlBlockQuoteCount = line.quoteCount;
        htmlBlockContainerIndent = containerIndent;
      }
      continue;
    }
    const blockTagOpen = /^ {0,3}<\/?([A-Za-z][A-Za-z0-9-]*)(?=[\s/>])/.exec(
      relativeRest,
    );
    if (
      blockTagOpen &&
      BLOCK_HTML_TAGS.has(blockTagOpen[1].toLowerCase())
    ) {
      markVerbatimLine(line);
      inParagraph = false;
      inHtmlBlock = true;
      htmlBlockQuoteCount = line.quoteCount;
      htmlBlockContainerIndent = containerIndent;
      continue;
    }

    if (
      /^ {0,3}(?:(?:\*[ \t]*){3,}|(?:-[ \t]*){3,}|(?:_[ \t]*){3,})$/.test(
        relativeRest,
      ) ||
      (inParagraph && /^ {0,3}(?:=+|-+)[ \t]*$/.test(relativeRest))
    ) {
      hideRange(lineStart, lineEnd);
      inParagraph = false;
      continue;
    }

    const headingMatch = /^ {0,3}(#{1,6})(?:[ \t]+|$)/.exec(relativeRest);
    if (headingMatch) {
      const headingStart = restStart + containerIndent;
      hideRange(headingStart, headingStart + headingMatch[0].length);
      const closing = /[ \t]+#+[ \t]*$/.exec(relativeRest);
      if (closing && closing.index >= headingMatch[0].length) {
        hideRange(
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
        hideRange(markerStart, markerEnd);
        const checkbox = /^\[[ xX]\](?:[ \t]+|$)/.exec(
          relativeRest.slice(listMatch[0].length),
        );
        if (checkbox) {
          hideRange(markerEnd, markerEnd + checkbox[0].length);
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
      hideRange(lineStart, lineEnd);
      inParagraph = false;
      inTable = false;
      continue;
    }

    if (lineIndex + 1 < lines.length && !skipLine[lineIndex + 1]) {
      const nextLine = lines[lineIndex + 1];
      const nextIndent = countLeadingSpaces(nextLine.rest);
      const nextRelativeRest = nextLine.rest.slice(
        Math.min(nextIndent, containerIndent),
      );
      if (isTableDelimiterRow(nextRelativeRest)) {
        const headerCells = splitTableRowCells(relativeRest);
        const delimiterCells = splitTableRowCells(nextRelativeRest);
        if (
          delimiterCells.length > 0 &&
          delimiterCells.length === headerCells.length
        ) {
          const pipeStart = restStart + containerIndent;
          for (let i = pipeStart; i < lineEnd; i += 1) {
            if (source.charCodeAt(i) === 124 && !escaped[i] && !hidden[i]) {
              hidden[i] = 1;
            }
          }
          inTable = true;
          tableDelimiterIndex = lineIndex + 1;
          inParagraph = false;
          continue;
        }
      }
    }

    hideRange(restStart, restStart + indent);
    inParagraph = true;
  }

  const buildRuns = (charCode: number) => {
    const runs: { start: number; end: number; length: number }[] = [];
    for (let i = 0; i < length; ) {
      if (
        source.charCodeAt(i) === charCode &&
        !hidden[i] &&
        !escaped[i] &&
        !verbatim[i] &&
        !codeText[i]
      ) {
        let end = i + 1;
        while (
          end < length &&
          source.charCodeAt(end) === charCode &&
          !hidden[end] &&
          !escaped[end] &&
          !verbatim[end] &&
          !codeText[end]
        ) {
          end += 1;
        }
        runs.push({ start: i, end, length: end - i });
        i = end;
      } else {
        i += 1;
      }
    }
    return runs;
  };

  const hidePairedRuns = (runs: { start: number; end: number; length: number }[]) => {
    if (runs.length === 0) return;
    const nextSameLength = new Array<number>(runs.length).fill(-1);
    const lastByLength = new Map<number, number>();
    for (let r = runs.length - 1; r >= 0; r -= 1) {
      const runLength = runs[r].length;
      const found = lastByLength.get(runLength);
      if (found !== undefined) nextSameLength[r] = found;
      lastByLength.set(runLength, r);
    }
    for (let r = 0; r < runs.length; ) {
      const close = nextSameLength[r];
      if (close < 0) {
        r += 1;
        continue;
      }
      hideRange(runs[r].start, runs[close].end);
      r = close + 1;
    }
  };

  const autolinkAtRe = new RegExp(AUTOLINK_RE.source, "y");
  const tagNameAtRe = /<\/?([A-Za-z][A-Za-z0-9-]*)(?=[\s/>])/y;
  const closeTagRes = new Map(
    FULL_MASK_HTML_TAGS.map((tag) => [
      tag,
      new RegExp(`</${tag}\\s*>`, "gi"),
    ]),
  );
  const missingCloseTags = new Set<string>();
  let canSearchComments = true;
  let skipUntil = 0;
  for (const line of lines) {
    const lineEndLimit = line.start + line.raw.length;
    let i = Math.max(line.start, skipUntil);
    while (i < lineEndLimit) {
      if (
        hidden[i] ||
        escaped[i] ||
        codeText[i] ||
        source.charCodeAt(i) !== 60
      ) {
        i += 1;
        continue;
      }
      if (source.startsWith("<!--", i) && canSearchComments) {
        const close = source.indexOf("-->", i + 4);
        if (close >= 0) {
          const end = close + 3;
          hideRange(i, end);
          skipUntil = end;
          i = end <= lineEndLimit ? end : lineEndLimit;
          continue;
        }
        canSearchComments = false;
      }
      if (source.startsWith("<!", i) || source.startsWith("<?", i)) {
        const gt = source.indexOf(">", i + 2);
        if (gt >= 0 && gt < lineEndLimit) {
          hideRange(i, gt + 1);
          i = gt + 1;
        } else {
          i = lineEndLimit;
        }
        continue;
      }
      // Angle-bracket autolinks render their URL/address as visible link
      // text; only the angle brackets themselves disappear.
      autolinkAtRe.lastIndex = i;
      const auto = autolinkAtRe.exec(source);
      if (auto) {
        hideRange(i, i + 1);
        hideRange(i + auto[0].length - 1, i + auto[0].length);
        i += auto[0].length;
        continue;
      }
      tagNameAtRe.lastIndex = i;
      const tagMatch = tagNameAtRe.exec(source);
      if (!tagMatch) {
        i += 1;
        continue;
      }
      const gt = source.indexOf(">", i + tagMatch[0].length);
      if (gt < 0 || gt >= lineEndLimit) {
        i = lineEndLimit;
        continue;
      }
      const tag = tagMatch[1].toLowerCase();
      const isClosingTag = source.charCodeAt(i + 1) === 47;
      if (
        !isClosingTag &&
        FULL_MASK_HTML_TAGS.includes(tag) &&
        source.charCodeAt(gt - 1) !== 47 &&
        !missingCloseTags.has(tag)
      ) {
        const closeRe = closeTagRes.get(tag)!;
        closeRe.lastIndex = gt + 1;
        const closeMatch = closeRe.exec(source);
        if (closeMatch) {
          const end = closeMatch.index + closeMatch[0].length;
          hideRange(i, end);
          skipUntil = end;
          i = end <= lineEndLimit ? end : lineEndLimit;
          continue;
        }
        missingCloseTags.add(tag);
      }
      hideRange(i, gt + 1);
      i = gt + 1;
    }
  }

  // Inline math: matching dollar runs (`$x$`, `$$x$$`, including line breaks).
  hidePairedRuns(buildRuns(36));

  // Precompute bracket/parenthesis matching for images and links. Closing
  // brackets may cross soft line breaks inside alt/link text, but not block
  // boundaries (blank lines, container/indent changes, fence/heading/list/
  // table/HTML block starts). Unmatched syntax stays linear.
  const nextBracketClose = new Int32Array(length).fill(-1);
  {
    let nextClose = -1;
    const isSingleLineBlock = (rest: string): boolean =>
      /^ {0,3}#{1,6}(?:[ \t]|$)/.test(rest) ||
      /^ {0,3}(`{3,}|~{3,})/.test(rest) ||
      /^ {0,3}(?:=+|-+)[ \t]*$/.test(rest) ||
      /^ {0,3}(?:(?:\*[ \t]*){3,}|(?:-[ \t]*){3,}|(?:_[ \t]*){3,})$/.test(
        rest,
      );
    for (let lineIndex = lines.length - 1; lineIndex >= 0; lineIndex -= 1) {
      const line = lines[lineIndex];
      const nextLine =
        lineIndex + 1 < lines.length ? lines[lineIndex + 1] : null;
      if (isSingleLineBlock(line.rest)) nextClose = -1;
      if (/^[ \t]*$/.test(line.rest)) {
        nextClose = -1;
        continue;
      }
      const to = line.start + line.raw.length;
      for (let i = to - 1; i >= line.start; i -= 1) {
        nextBracketClose[i] = nextClose;
        if (
          source.charCodeAt(i) === 93 &&
          !hidden[i] &&
          !escaped[i] &&
          !verbatim[i] &&
          !codeText[i]
        ) {
          nextClose = i;
        }
      }
      const prevLine = lineIndex > 0 ? lines[lineIndex - 1] : null;
      if (prevLine) {
        const lazyListMarker =
          line.quoteCount < prevLine.quoteCount &&
          /^ {0,3}(?:(?:[-+*]|\d{1,9}[.)])(?:[ \t]+|$))/.test(line.rest);
        if (
          line.quoteCount > prevLine.quoteCount ||
          lazyListMarker ||
          isBracketMathBreakLine(
            line.rest,
            nextLine ? nextLine.rest : null,
          )
        ) {
          nextClose = -1;
        }
      }
    }
  }
  const parenClose = new Int32Array(length).fill(-1);
  {
    const stack: number[] = [];
    for (let i = 0; i < length; i += 1) {
      const code = source.charCodeAt(i);
      if (code === 10 || code === 13) {
        stack.length = 0;
        continue;
      }
      if (hidden[i] || escaped[i] || verbatim[i] || codeText[i]) continue;
      if (code === 40) {
        stack.push(i);
      } else if (code === 41 && stack.length > 0) {
        const open = stack.pop()!;
        parenClose[open] = i + 1;
      }
    }
  }

  // Inline images hide their alt text and destination.
  for (let i = 0; i + 1 < length; i += 1) {
    if (
      source.charCodeAt(i) !== 33 ||
      source.charCodeAt(i + 1) !== 91 ||
      hidden[i] ||
      escaped[i] ||
      hidden[i + 1] ||
      verbatim[i] ||
      verbatim[i + 1] ||
      codeText[i] ||
      codeText[i + 1]
    ) {
      continue;
    }
    const altClose = nextBracketClose[i + 1];
    if (altClose < i + 2) continue;
    const openParen = altClose + 1;
    if (
      openParen < length &&
      source.charCodeAt(openParen) === 40 &&
      !hidden[openParen] &&
      !escaped[openParen] &&
      !codeText[openParen]
    ) {
      const close = parenClose[openParen];
      if (close < 0) continue;
      hideRange(i, close);
      i = close - 1;
      continue;
    }
    if (
      openParen < length &&
      source.charCodeAt(openParen) === 91 &&
      !hidden[openParen] &&
      !escaped[openParen] &&
      !codeText[openParen]
    ) {
      const refClose = nextBracketClose[openParen];
      if (refClose < 0) continue;
      hideRange(i, refClose + 1);
      i = refClose;
    }
  }

  // Inline links keep their text but hide the brackets/destination.
  const bracketStack: number[] = [];
  for (let i = 0; i < length; i += 1) {
    if (hidden[i] || escaped[i] || verbatim[i] || codeText[i]) continue;
    const ch = source.charCodeAt(i);
    if (ch === 91) {
      bracketStack.push(i);
      continue;
    }
    if (ch !== 93) continue;
    let open = -1;
    while (bracketStack.length > 0) {
      const candidate = bracketStack.pop()!;
      if (!hidden[candidate] && !verbatim[candidate] && !codeText[candidate]) {
        open = candidate;
        break;
      }
    }
    if (open < 0) continue;
    const next = i + 1;
    if (
      next >= length ||
      hidden[next] ||
      escaped[next] ||
      verbatim[next] ||
      codeText[next]
    ) {
      continue;
    }
    const nextCh = source.charCodeAt(next);
    if (nextCh === 40) {
      const close = parenClose[next];
      if (close > 0) {
        hideRange(open, open + 1);
        hideRange(i, close);
        i = close - 1;
      }
      continue;
    }
    if (nextCh === 91) {
      const refClose = nextBracketClose[next];
      if (refClose > 0) {
        hideRange(open, open + 1);
        hideRange(i, refClose + 1);
        i = refClose;
      }
    }
  }

  // HTML entities use the full HTML5 named table; unknown names stay visible.
  const entityPattern = new RegExp(HTML_ENTITY_RE.source, "g");
  let entityMatch: RegExpExecArray | null;
  while ((entityMatch = entityPattern.exec(source)) !== null) {
    const start = entityMatch.index;
    const raw = entityMatch[0];
    const end = start + raw.length;
    if (hidden[start] || escaped[start] || codeText[start]) continue;
    let overlapsHidden = false;
    for (let i = start; i < end; i += 1) {
      if (hidden[i] || codeText[i]) {
        overlapsHidden = true;
        break;
      }
    }
    if (overlapsHidden) continue;
    const decoded = decodeHtmlEntity(raw);
    if (!decoded || decoded.length > raw.length) continue;
    replacements.push({ start, end, value: decoded });
  }

  const units = new Uint16Array(length);
  for (let i = 0; i < length; i += 1) {
    units[i] = source.charCodeAt(i);
  }
  for (const replacement of replacements) {
    const spanStart = Math.max(0, replacement.start);
    const spanEnd = Math.min(length, replacement.end);
    const value = replacement.value;
    for (let k = 0; k < value.length && spanStart + k < spanEnd; k += 1) {
      units[spanStart + k] = value.charCodeAt(k);
      hidden[spanStart + k] = 0;
    }
    for (let pos = spanStart + value.length; pos < spanEnd; pos += 1) {
      hidden[pos] = 1;
    }
  }
  let masked = "";
  const chunkSize = 0x8000;
  for (let start = 0; start < length; start += chunkSize) {
    const end = Math.min(length, start + chunkSize);
    const chunk: number[] = new Array(end - start);
    for (let i = start; i < end; i += 1) {
      const code = units[i];
      chunk[i - start] =
        hidden[i] && code !== 10 && code !== 13 ? 0 : code;
    }
    masked += String.fromCharCode.apply(null, chunk);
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
  options?: SessionSearchOptions,
): number {
  const text = `${source || ""}`;
  const matcher = compileSessionSearchMatcher(query, options);
  if (
    !text ||
    matcher.empty ||
    matcher.error ||
    matchStart < 0 ||
    matchStart >= text.length
  ) {
    return -1;
  }
  const { masked, lower } = getMaskedMarkdownSource(text);
  // Fast path for default case-insensitive plain substring search (reuses the
  // cached lower-cased mask without allocating an array of matches).
  if (
    !matcher.options.regex &&
    !matcher.options.caseSensitive &&
    !matcher.options.wholeWord
  ) {
    const needle = matcher.lowerNeedle || "";
    if (
      !needle ||
      lower.slice(matchStart, matchStart + needle.length) !== needle
    ) {
      return -1;
    }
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
  const matches = findSessionSearchMatches(masked, matcher, {
    splitOnNul: matcher.options.regex,
  });
  for (let i = 0; i < matches.length; i += 1) {
    if (matches[i].start === matchStart) {
      return i;
    }
    if (matches[i].start > matchStart) {
      break;
    }
  }
  return -1;
}

export function searchSessionTimeline(
  timeline: TimelineItem[],
  query: string,
  options?: SessionSearchOptions,
): SessionSearchMatch[] {
  const matcher = compileSessionSearchMatcher(query, options);
  if (
    matcher.empty ||
    matcher.error ||
    !Array.isArray(timeline) ||
    timeline.length === 0
  ) {
    return [];
  }
  const matches: SessionSearchMatch[] = [];
  for (let itemIndex = 0; itemIndex < timeline.length; itemIndex += 1) {
    const item = timeline[itemIndex];
    if (!item) continue;
    const fields = collectSessionSearchFields(item);
    const fieldIndexByName = new Map<string, number>();
    for (const field of fields) {
      const fieldIndex = fieldIndexByName.get(field.field) ?? 0;
      fieldIndexByName.set(field.field, fieldIndex + 1);
      const fieldMatches = findSessionSearchMatches(field.text, matcher);
      for (const found of fieldMatches) {
        matches.push({
          itemIndex,
          itemType: item.type,
          field: field.field,
          fieldIndex,
          start: found.start,
          length: found.length,
          snippet: buildSessionSearchSnippet(
            field.text,
            found.start,
            found.length,
          ),
          requiresExpand: field.requiresExpand,
        });
      }
    }
  }
  return matches;
}

export type SessionSearchScrollbarTick = {
  ratio: number;
  active: boolean;
};

export function clusterSessionSearchScrollbarTicks(
  rawTicks: ReadonlyArray<SessionSearchScrollbarTick>,
  trackHeight: number,
  minSpacingPx = 2.5,
): SessionSearchScrollbarTick[] {
  if (!Array.isArray(rawTicks) || rawTicks.length === 0) {
    return [];
  }
  const height = Math.max(1, Number.isFinite(trackHeight) ? trackHeight : 1);
  const bucketRatio = Math.max(0, minSpacingPx) / height;
  const sorted = rawTicks
    .map((tick) => ({
      ratio: Math.max(0, Math.min(1, Number.isFinite(tick.ratio) ? tick.ratio : 0)),
      active: Boolean(tick.active),
    }))
    .sort((a, b) => a.ratio - b.ratio);

  const clustered: SessionSearchScrollbarTick[] = [];
  for (const tick of sorted) {
    const prev = clustered[clustered.length - 1];
    if (prev && tick.ratio - prev.ratio < bucketRatio) {
      if (tick.active && !prev.active) {
        prev.active = true;
        prev.ratio = tick.ratio;
      }
      continue;
    }
    clustered.push({ ratio: tick.ratio, active: tick.active });
  }
  return clustered;
}

export type SessionSearchAnchorPosition = {
  itemIndex: number;
  position: "before" | "inside" | "after";
  insideSplit?: {
    lastBeforeOffset: number;
    firstAfterOffset: number;
  };
};

export function resolveSessionSearchIndexFromAnchor(
  matches: ReadonlyArray<Pick<SessionSearchMatch, "itemIndex">>,
  anchor: SessionSearchAnchorPosition,
  direction: 1 | -1,
): number {
  const total = matches.length;
  if (total === 0) {
    return -1;
  }
  let firstItemIdx = total;
  let afterItemIdx = total;
  for (let i = 0; i < total; i += 1) {
    const itemIndex = matches[i].itemIndex;
    if (firstItemIdx === total && itemIndex >= anchor.itemIndex) {
      firstItemIdx = i;
    }
    if (itemIndex > anchor.itemIndex) {
      afterItemIdx = i;
      break;
    }
  }

  if (anchor.position === "before") {
    if (direction > 0) {
      return firstItemIdx < total ? firstItemIdx : 0;
    }
    return firstItemIdx > 0 ? firstItemIdx - 1 : total - 1;
  }

  if (anchor.position === "after") {
    if (direction > 0) {
      return afterItemIdx < total ? afterItemIdx : 0;
    }
    return afterItemIdx > 0 ? afterItemIdx - 1 : total - 1;
  }

  // anchor.position === "inside"
  const itemMatchCount = afterItemIdx - firstItemIdx;
  if (itemMatchCount <= 0) {
    if (direction > 0) {
      return afterItemIdx < total ? afterItemIdx : 0;
    }
    return firstItemIdx > 0 ? firstItemIdx - 1 : total - 1;
  }

  if (anchor.insideSplit) {
    const { lastBeforeOffset, firstAfterOffset } = anchor.insideSplit;
    if (direction > 0) {
      if (firstAfterOffset >= 0 && firstAfterOffset < itemMatchCount) {
        return firstItemIdx + firstAfterOffset;
      }
      return afterItemIdx < total ? afterItemIdx : 0;
    }
    if (lastBeforeOffset >= 0 && lastBeforeOffset < itemMatchCount) {
      return firstItemIdx + lastBeforeOffset;
    }
    return firstItemIdx > 0 ? firstItemIdx - 1 : total - 1;
  }

  if (direction > 0) {
    return firstItemIdx;
  }
  return firstItemIdx > 0 ? firstItemIdx - 1 : total - 1;
}
