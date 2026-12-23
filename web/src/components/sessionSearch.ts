import type { TimelineItem } from "../hooks/useSessionStream";
import type { ToolCall } from "../services/session";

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

function maskRange(chars: string[], start: number, end: number) {
  const from = Math.max(0, start);
  const to = Math.min(chars.length, end);
  for (let i = from; i < to; i += 1) {
    if (chars[i] !== "\n") {
      chars[i] = MARKDOWN_MASK_CHAR;
    }
  }
}

// Blank out Markdown source regions that never become highlighted text nodes
// (code spans/blocks, math, link destinations, image alt text, raw HTML) while
// preserving string length, so source offsets and rendered occurrence order
// stay aligned.
function maskMarkdownSource(source: string): string {
  const chars = source.split("");
  let offset = 0;
  let inFence = false;
  let fenceChar = "";
  let fenceLength = 0;
  for (const line of source.split("\n")) {
    const lineStart = offset;
    const lineEnd = offset + line.length;
    offset = lineEnd + 1;
    if (!inFence) {
      const open = /^ {0,3}(`{3,}|~{3,})/.exec(line);
      if (open) {
        inFence = true;
        fenceChar = open[1][0];
        fenceLength = open[1].length;
        maskRange(chars, lineStart, lineEnd);
      }
      continue;
    }
    maskRange(chars, lineStart, lineEnd);
    const close = /^ {0,3}(`{3,}|~{3,})[ \t]*$/.exec(line);
    if (close && close[1][0] === fenceChar && close[1].length >= fenceLength) {
      inFence = false;
    }
  }

  let masked = chars.join("");
  for (let i = 0; i < masked.length; i += 1) {
    if (masked[i] !== "`") continue;
    let runEnd = i;
    while (masked[runEnd] === "`") runEnd += 1;
    const runLength = runEnd - i;
    let closeIndex = -1;
    let scan = runEnd;
    while (scan < masked.length) {
      if (masked[scan] !== "`") {
        scan += 1;
        continue;
      }
      let next = scan;
      while (masked[next] === "`") next += 1;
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
    i = closeIndex - 1;
  }

  masked = chars.join("");
  const maskRegex = (pattern: RegExp) => {
    pattern.lastIndex = 0;
    let match: RegExpExecArray | null;
    while ((match = pattern.exec(masked)) !== null) {
      if (!match[0]) {
        pattern.lastIndex += 1;
        continue;
      }
      maskRange(chars, match.index, match.index + match[0].length);
    }
    masked = chars.join("");
  };
  maskRegex(/\$\$[\s\S]*?\$\$/g);
  maskRegex(/\\\([\s\S]*?\\\)/g);
  maskRegex(/\\\[[\s\S]*?\\\]/g);
  maskRegex(/<!--[\s\S]*?-->/g);
  maskRegex(/!\[[^\]]*\]\([^)\n]*\)/g);
  maskRegex(/!\[[^\]]*\]\[[^\]]*\]/g);
  maskRegex(/^ {0,3}\[[^\]\n]+\]:[^\n]*$/gm);
  maskRegex(/<\/?[A-Za-z][^>\n]*>/g);

  for (let i = 0; i < masked.length; i += 1) {
    if (masked[i] !== "]" || masked[i + 1] !== "(") continue;
    let depth = 1;
    let scan = i + 2;
    while (scan < masked.length && depth > 0) {
      const ch = masked[scan];
      if (ch === "\n") break;
      if (ch === "(") depth += 1;
      else if (ch === ")") depth -= 1;
      scan += 1;
    }
    if (depth === 0) {
      maskRange(chars, i + 1, scan);
      masked = chars.join("");
      i = scan - 1;
    }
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
