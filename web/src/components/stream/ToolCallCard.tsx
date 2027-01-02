import React, { memo, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { bootstrapService } from "../../services/bootstrap";
import { fetchProofProtectedBlob } from "../../services/file";
import { sessionService, type ToolCall, type ToolCallContentItem, type ToolCallLocation } from "../../services/session";
import { MarkdownViewer } from "../MarkdownViewer";
import { ImagePreview } from "../ImagePreview";
import { isExternalHref, isSafeDataImageUrl } from "../markdownLinks";
import { openExternalURL } from "../../services/platformNavigation";
import {
  countHighlightOccurrences,
  SearchHighlightedText,
  type ActiveSearchHighlightMatch,
  type SessionSearchOptions,
} from "../SearchHighlight";
import { computeProseMatchOccurrence } from "../sessionSearch";
import { languageForPath } from "../codeHighlight";
import { useI18n } from "../../i18n";
import { useLiveBlockDuration } from "../../hooks/useLiveBlockDuration";

type ToolCallCardProps = {
  kind?: string;
  title?: string;
  callId: string;
  status: string;
  content?: ToolCallContentItem[];
  result?: string;
  locations?: ToolCallLocation[];
  meta?: Record<string, unknown>;
  startedAt?: number;
  durationMs?: number;
  updateSeq?: number;
  rootPath?: string;
  rootId?: string | null;
  sessionKey?: string | null;
  defaultExpanded?: boolean;
  // Bumping this token forces an already-mounted card to expand (used when
  // jumping from a background task row to its tool card).
  revealToken?: number;
  highlightQuery?: string;
  highlightOptions?: SessionSearchOptions;
  highlightActive?: boolean;
  highlightActiveMatch?: ActiveSearchHighlightMatch;
  viewCache?: ToolCallViewCache;
  viewCacheKey?: string;
  getFallbackResult?: (toolCall: Partial<ToolCall>) => string;
  onExpand?: () => void;
  onCollapse?: () => void;
  onLayoutAdjust?: () => void;
  onFileClick?: (path: string) => void;
  // Remote details are stripped from compacted session history; report them
  // back so in-session search can match text inside expanded tool output.
  onToolCallLoaded?: (toolCall: ToolCall) => void;
};

export type ToolCallViewCache = {
  expanded: Map<string, boolean>;
  details: Map<string, { source: unknown; content: unknown; status: string; updateSeq?: number; tool: ToolCall }>;
};

type ToolDetailSourceSignature = {
  meta?: Record<string, unknown>;
  content?: ToolCallContentItem[];
  status: string;
  updateSeq?: number;
};

export type DetailSection =
  | { type: "diff"; path: string; markdown: string }
  | {
      type: "text";
      markdown: string;
      isVerbatimCode: boolean;
      contentFieldIndex: number;
      displayPath?: string;
    }
  | {
      type: "image";
      src: string;
      alt: string;
      isDirectUrl: boolean;
      displayPath?: string;
    };

export const MAX_TOOL_DETAIL_CHARS = 128 * 1024;
const MAX_VERBATIM_HIGHLIGHT_CHARS = 64 * 1024;
const MARKDOWN_IMAGE_SEGMENT =
  "!\\[(?:\\\\.|[^\\]\\\\\\r\\n])*\\]\\((?:<[^>\\r\\n]+>|[^\\s()\\r\\n]+(?:\\([^\\s()\\r\\n]*\\)[^\\s()\\r\\n]*)*)(?:\\s+(?:\"[^\"\\r\\n]*\"|'[^'\\r\\n]*'))?\\)";
const MARKDOWN_IMAGE_LINE_RE = new RegExp(
  `^${MARKDOWN_IMAGE_SEGMENT}(?:\\s+${MARKDOWN_IMAGE_SEGMENT})*$`,
);

function isDirectImageUrl(path: string): boolean {
  const trimmed = (path || "").trim();
  return /^(https?:|blob:)/i.test(trimmed) || isSafeDataImageUrl(trimmed);
}

export function isMarkdownImageOnlyText(text: string): boolean {
  const trimmed = (text || "").trim();
  if (!trimmed || !trimmed.startsWith("![")) {
    return false;
  }
  const lines = trimmed
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter(Boolean);
  return lines.length > 0 && lines.every((line) => MARKDOWN_IMAGE_LINE_RE.test(line));
}

export function truncateToolDetailText(
  text: string,
  maxChars = MAX_TOOL_DETAIL_CHARS,
): string {
  if (!text || text.length <= maxChars) {
    return text;
  }
  let cut = maxChars;
  const lastNewline = text.lastIndexOf("\n", maxChars);
  if (lastNewline >= Math.max(0, maxChars - 256)) {
    cut = lastNewline;
  }
  const omitted = text.length - cut;
  return `${text.slice(0, cut)}\n… [truncated ${omitted} chars]`;
}

function basename(path: string): string {
  const normalized = (path || "").replace(/\\/g, "/");
  const parts = normalized.split("/");
  return parts[parts.length - 1] || path;
}

function shouldPreserveDisplayStatus(current?: string, incoming?: string): boolean {
  const currentStatus = (current || "").toLowerCase();
  const incomingStatus = (incoming || "").toLowerCase();
  const currentIsTerminal =
    currentStatus === "complete" ||
    currentStatus === "success" ||
    currentStatus === "failed" ||
    currentStatus === "error" ||
    currentStatus === "cancelled";
  const incomingIsRunning =
    incomingStatus === "running" ||
    incomingStatus === "pending" ||
    incomingStatus === "in_progress";
  return currentIsTerminal && incomingIsRunning;
}

function isRunningStatus(status?: string): boolean {
  const normalized = (status || "").toLowerCase();
  return normalized === "running" || normalized === "pending" || normalized === "in_progress";
}

function hasRemoteToolDetails(toolCall: ToolCall | null | undefined): boolean {
  if (!toolCall || isRunningStatus(toolCall.status)) return false;
  if (
    (toolCall.content || []).some(
      (item) =>
        item.type === "diff" ||
        (item.type === "image" && Boolean(item.path?.trim() || item.text?.trim())) ||
        Boolean(item.text?.trim()),
    )
  ) {
    return true;
  }
  return typeof toolCall.meta?.output === "string" && toolCall.meta.output.trim().length > 0;
}

function stringMeta(meta: Record<string, unknown> | undefined, key: string): string {
  const value = meta?.[key];
  return typeof value === "string" ? value.trim() : "";
}

function toolProgressText(meta: Record<string, unknown> | undefined): string {
  const progress = stringMeta(meta, "progress");
  if (progress) return progress;
  const lastToolName = stringMeta(meta, "lastToolName");
  return lastToolName ? `Using ${lastToolName}` : "";
}

const toolIcons: Record<string, string> = {
  delete: "🗑️",
  move: "📦",
  think: "💭",
  fetch: "🌐",
  ask_user: "❓",
  todo: "✅",
  switch_mode: "🔁",
  other: "🔧",
};

export function renderToolIcon(kind: string): React.ReactNode {
  if (kind === "read") {
    return (
      <svg xmlns="http://www.w3.org/2000/svg" width="16" height="16" viewBox="0 0 32 32" aria-hidden="true" style={{ color: "#2f80ed" }}>
        <path fill="currentColor" d="M5 6C3.346 6 2 7.346 2 9v12c0 1.654 1.346 3 3 3l6.184-.02c.99 0 1.949.31 2.773.86L16 26.2l2.043-1.361a5 5 0 0 1 2.773-.84H27c1.654 0 3-1.346 3-3V9c0-1.654-1.346-3-3-3h-6.184c-1.386 0-2.73.408-3.882 1.176L16 7.799l-.934-.623A7 7 0 0 0 11.184 6zm0 2h6.184c.99 0 1.949.29 2.773.84L16 10.2l2.043-1.361A5 5 0 0 1 20.816 8H27c.552 0 1 .449 1 1v12c0 .551-.448 1-1 1h-6.184c-1.386 0-2.73.408-3.882 1.176l-.934.623l-.934-.623A7 7 0 0 0 11.184 22H5c-.552 0-1-.449-1-1V9c0-.551.448-1 1-1m1 4v2h8v-2zm12 0v2h8v-2zM6 16v2h8v-2zm12 0v2h8v-2z"/>
      </svg>
    );
  }
  if (kind === "task") {
    return (
      <svg xmlns="http://www.w3.org/2000/svg" width="16" height="16" viewBox="0 0 16 16" aria-hidden="true">
        <path
          fill="none"
          stroke="#7dc4e4"
          strokeLinecap="round"
          strokeLinejoin="round"
          d="M14.5 11.752L8 15.5l-6.5-3.752l.002-7.5L8 .5l6.5 3.752zM1.5 4.25L8 8m6.5-3.75L8 8m.003 0v7.5"
          strokeWidth="1"
        />
      </svg>
    );
  }
  if (kind === "todo") {
    return (
      <svg xmlns="http://www.w3.org/2000/svg" width="16" height="16" viewBox="0 0 48 48" aria-hidden="true">
        <path fill="#3f51b5" d="m17.8 18.1l-7.4 7.3l-4.2-4.1L4 23.5l6.4 6.4l9.6-9.6zm0-13l-7.4 7.3l-4.2-4.1L4 10.5l6.4 6.4L20 7.3zm0 26l-7.4 7.3l-4.2-4.1L4 36.5l6.4 6.4l9.6-9.6z" />
        <path fill="#90caf9" d="M24 22h20v4H24zm0-13h20v4H24zm0 26h20v4H24z" />
      </svg>
    );
  }
  if (kind === "ask_user") {
    return (
      <svg xmlns="http://www.w3.org/2000/svg" width="16" height="16" viewBox="0 0 16 16" aria-hidden="true" style={{ color: "#ef4444" }}>
        <g fill="currentColor">
          <path d="M8 11a.75.75 0 1 1 0 1.5a.75.75 0 0 1 0-1.5m0-7c1.262 0 2.25.988 2.25 2.25c0 1.083-.566 1.648-1.021 2.104c-.408.407-.729.728-.729 1.396a.5.5 0 0 1-1 0c0-1.083.566-1.648 1.021-2.104c.408-.407.729-.728.729-1.396C9.25 5.538 8.712 5 8 5s-1.25.538-1.25 1.25a.5.5 0 0 1-1 0C5.75 4.988 6.738 4 8 4" />
          <path fillRule="evenodd" d="M8 1a7 7 0 0 1 6.999 7.001a7 7 0 0 1-10.504 6.06l-2.728.91a.582.582 0 0 1-.744-.714l.83-2.906A7 7 0 0 1 8 1m.001 1.001c-3.308 0-6 2.692-6 6c0 1.003.252 1.996.73 2.871l.196.36l-.726 2.54l1.978-.659l.428-.143l.39.226A6 6 0 0 0 8 14l.001.001c3.308 0 6-2.692 6-6s-2.692-6-6-6" clipRule="evenodd" />
        </g>
      </svg>
    );
  }
  if (kind === "search" || kind === "web_search") {
    return (
      <svg xmlns="http://www.w3.org/2000/svg" width="16" height="16" viewBox="0 0 50 50" aria-hidden="true">
        <g fill="none" strokeLinecap="round" strokeLinejoin="round">
          <path stroke="#344054" strokeWidth="2" d="M41.667 41.667L31.146 31.146" />
          <path stroke="#344054" strokeWidth="3" d="m42.708 42.708l-7.291-7.291" />
          <path stroke="#306cfe" strokeWidth="2" d="M20.833 35.417c8.055 0 14.584-6.53 14.584-14.584S28.887 6.25 20.833 6.25S6.25 12.78 6.25 20.833c0 8.055 6.53 14.584 14.583 14.584" />
        </g>
      </svg>
    );
  }
  if (kind === "edit") {
    return (
      <svg xmlns="http://www.w3.org/2000/svg" width="16" height="16" viewBox="0 0 80 80" aria-hidden="true">
        <g fill="none">
          <path fill="#2f80ed" stroke="#2f80ed" strokeLinejoin="round" strokeWidth="1.6" d="M38.4 22.742a2 2 0 1 0 0-4zm23.6 19.6a2 2 0 1 0-4 0zm-52-19.6v44h4v-44zm4 48h44v-4H14zm24.4-52H14v4h24.4zm23.6 48v-24.4h-4v24.4zm-4 4a4 4 0 0 0 4-4h-4zm-48-4a4 4 0 0 0 4 4v-4zm4-44v-4a4 4 0 0 0-4 4z" />
          <path fill="#9b51e0" stroke="#9b51e0" strokeLinejoin="round" strokeWidth="1.4" fillRule="evenodd" d="M68.015 21.897c.78-.78.78-2.044 0-2.824l-5.657-5.657a2.003 2.003 0 0 0-2.833 0L30.7 42.242a16 16 0 0 0-4.555 9.267l-.308 2.384l-.125.974a.758.758 0 0 0 .848.849l.975-.126l2.384-.307a16 16 0 0 0 9.266-4.555z" clipRule="evenodd" />
          <path stroke="#f2c94c" strokeLinejoin="round" strokeWidth="5.2" d="m52.147 20.804l8.48 8.48" />
        </g>
      </svg>
    );
  }
  if (kind === "execute") {
    return (
      <svg xmlns="http://www.w3.org/2000/svg" width="16" height="16" viewBox="0 0 80 80" aria-hidden="true">
        <g fill="none" strokeLinecap="round" strokeLinejoin="round" strokeWidth="5.4">
          <path stroke="#9b51e0" d="m15 24l17.16 15.253a1 1 0 0 1 0 1.494L15 56" />
          <path stroke="#2f80ed" d="M65 56H41" />
        </g>
      </svg>
    );
  }
  return toolIcons[kind] || toolIcons.other;
}

function stripAnsi(text: string): string {
  return text
    .replace(/\x1b\][^\x07\x1b]*(?:\x07|\x1b\\|$)/g, "")
    .replace(/\x1b\[[0-?]*[ -/]*[@-~]/g, "")
    .replace(/\x1b[ -/]*[@-~]/g, "");
}

function normalizeTerminalText(text: string): string {
  return (text || "").replace(/\r\n/g, "\n").replace(/\r/g, "\n");
}

function extractExecuteCommand(meta: Record<string, unknown> | undefined, fallbackTitle: string): string {
  const command = stringMeta(meta, "command");
  if (command) return command;

  const rawInput = stringMeta(meta, "input");
  if (rawInput) {
    try {
      const parsed = JSON.parse(rawInput) as {
        command?: unknown;
        CommandLine?: unknown;
        commandLine?: unknown;
      };
      const cmd = [parsed.command, parsed.CommandLine, parsed.commandLine].find(
        (candidate): candidate is string => typeof candidate === "string" && candidate.trim().length > 0,
      );
      if (cmd) {
        return cmd;
      }
    } catch {
      return rawInput;
    }
    return rawInput;
  }

  return fallbackTitle;
}

type AnsiStyle = {
  color?: string;
  backgroundColor?: string;
  fontWeight?: React.CSSProperties["fontWeight"];
  fontStyle?: React.CSSProperties["fontStyle"];
  opacity?: number;
  textDecorationLine?: React.CSSProperties["textDecorationLine"];
};

type AnsiSegment = {
  text: string;
  style?: AnsiStyle;
};

const ansiBaseColors = [
  "#0f172a",
  "#ef4444",
  "#22c55e",
  "#eab308",
  "#3b82f6",
  "#a855f7",
  "#06b6d4",
  "#e5e7eb",
];

const ansiBrightColors = [
  "#475569",
  "#f87171",
  "#4ade80",
  "#facc15",
  "#60a5fa",
  "#c084fc",
  "#22d3ee",
  "#ffffff",
];

function ansi256Color(index: number): string | undefined {
  if (index >= 0 && index < 8) return ansiBaseColors[index];
  if (index >= 8 && index < 16) return ansiBrightColors[index - 8];
  if (index >= 16 && index <= 231) {
    const value = index - 16;
    const r = Math.floor(value / 36);
    const g = Math.floor((value % 36) / 6);
    const b = value % 6;
    const scale = (channel: number) => (channel === 0 ? 0 : 55 + channel * 40);
    return `rgb(${scale(r)}, ${scale(g)}, ${scale(b)})`;
  }
  if (index >= 232 && index <= 255) {
    const level = 8 + (index - 232) * 10;
    return `rgb(${level}, ${level}, ${level})`;
  }
  return undefined;
}

function cloneAnsiStyle(style: AnsiStyle): AnsiStyle | undefined {
  return Object.keys(style).length > 0 ? { ...style } : undefined;
}

function pushAnsiSegment(segments: AnsiSegment[], text: string, style: AnsiStyle) {
  if (!text) return;
  const currentStyle = cloneAnsiStyle(style);
  const previous = segments[segments.length - 1];
  if (previous && JSON.stringify(previous.style || {}) === JSON.stringify(currentStyle || {})) {
    previous.text += text;
    return;
  }
  segments.push({ text, style: currentStyle });
}

function applyAnsiCodes(style: AnsiStyle, rawCodes: string) {
  const codes = rawCodes === "" ? [0] : rawCodes.split(";").map((value) => Number.parseInt(value, 10)).map((value) => (Number.isFinite(value) ? value : 0));
  for (let i = 0; i < codes.length; i += 1) {
    const code = codes[i];
    if (code === 0) {
      delete style.color;
      delete style.backgroundColor;
      delete style.fontWeight;
      delete style.fontStyle;
      delete style.opacity;
      delete style.textDecorationLine;
    } else if (code === 1) {
      style.fontWeight = 700;
    } else if (code === 2) {
      style.opacity = 0.72;
    } else if (code === 3) {
      style.fontStyle = "italic";
    } else if (code === 4) {
      style.textDecorationLine = mergeTextDecoration(style.textDecorationLine, "underline");
    } else if (code === 9) {
      style.textDecorationLine = mergeTextDecoration(style.textDecorationLine, "line-through");
    } else if (code === 22) {
      delete style.fontWeight;
      delete style.opacity;
    } else if (code === 23) {
      delete style.fontStyle;
    } else if (code === 24) {
      style.textDecorationLine = removeTextDecoration(style.textDecorationLine, "underline");
    } else if (code === 29) {
      style.textDecorationLine = removeTextDecoration(style.textDecorationLine, "line-through");
    } else if (code === 39) {
      delete style.color;
    } else if (code === 49) {
      delete style.backgroundColor;
    } else if (code >= 30 && code <= 37) {
      style.color = ansiBaseColors[code - 30];
    } else if (code >= 90 && code <= 97) {
      style.color = ansiBrightColors[code - 90];
    } else if (code >= 40 && code <= 47) {
      style.backgroundColor = ansiBaseColors[code - 40];
    } else if (code >= 100 && code <= 107) {
      style.backgroundColor = ansiBrightColors[code - 100];
    } else if ((code === 38 || code === 48) && codes[i + 1] === 5) {
      const color = ansi256Color(codes[i + 2]);
      if (color) {
        if (code === 38) style.color = color;
        else style.backgroundColor = color;
      }
      i += 2;
    } else if ((code === 38 || code === 48) && codes[i + 1] === 2) {
      const [r, g, b] = [codes[i + 2], codes[i + 3], codes[i + 4]];
      if ([r, g, b].every((value) => Number.isFinite(value) && value >= 0 && value <= 255)) {
        const color = `rgb(${r}, ${g}, ${b})`;
        if (code === 38) style.color = color;
        else style.backgroundColor = color;
      }
      i += 4;
    }
  }
}

function mergeTextDecoration(value: React.CSSProperties["textDecorationLine"], next: string): React.CSSProperties["textDecorationLine"] {
  const parts = new Set(String(value || "").split(/\s+/).filter(Boolean));
  parts.add(next);
  return Array.from(parts).join(" ") as React.CSSProperties["textDecorationLine"];
}

function removeTextDecoration(value: React.CSSProperties["textDecorationLine"], target: string): React.CSSProperties["textDecorationLine"] | undefined {
  const parts = String(value || "").split(/\s+/).filter(Boolean).filter((part) => part !== target);
  return parts.length > 0 ? (parts.join(" ") as React.CSSProperties["textDecorationLine"]) : undefined;
}

function parseAnsiSegments(text: string): AnsiSegment[] {
  const normalized = normalizeTerminalText(text);
  const segments: AnsiSegment[] = [];
  const style: AnsiStyle = {};
  let lastIndex = 0;
  const pattern = /\x1b\[([0-9;?]*)([ -/]*)?([@-~])|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\|$)|\x1b[ -/]*[@-~]/g;
  for (const match of normalized.matchAll(pattern)) {
    const index = match.index ?? 0;
    pushAnsiSegment(segments, normalized.slice(lastIndex, index), style);
    if (match[3] === "m") {
      applyAnsiCodes(style, match[1]);
    }
    lastIndex = index + match[0].length;
  }
  pushAnsiSegment(segments, normalized.slice(lastIndex), style);
  return segments;
}

const statusColors: Record<string, string> = {
  running: "#f59e0b",
  in_progress: "#f59e0b",
  complete: "#22c55e",
  success: "#22c55e",
  failed: "#ef4444",
  error: "#ef4444",
};

const terminalFontFamily =
  '"Cascadia Mono", "Cascadia Code", Consolas, "Microsoft YaHei Mono", "Microsoft YaHei", "Noto Sans Mono CJK SC", monospace';

function computeJoinedContentActiveOccurrence(
  content: ToolCallContentItem[] | undefined,
  title: string,
  activeMatch: ActiveSearchHighlightMatch,
  query?: string,
  options?: SessionSearchOptions,
): number {
  if (activeMatch.field !== "content") {
    return activeMatch.occurrence;
  }
  const seen = new Set<string>();
  if (title.trim()) {
    seen.add(title);
  }
  let nextContentFieldIndex = 0;
  let precedingOccurrences = 0;
  for (const item of content || []) {
    if (!item) continue;
    if (item.type === "diff") {
      if (typeof item.oldText === "string" && item.oldText.trim()) {
        seen.add(item.oldText);
      }
      if (typeof item.newText === "string" && item.newText.trim()) {
        seen.add(item.newText);
      }
      continue;
    }
    if (item.type === "image") {
      continue;
    }
    if (typeof item.text === "string" && item.text.trim()) {
      const isIndexed = !seen.has(item.text);
      const fieldIdx = isIndexed ? nextContentFieldIndex++ : -1;
      if (isIndexed) {
        seen.add(item.text);
      }
      if (fieldIdx === activeMatch.fieldIndex) {
        return precedingOccurrences + activeMatch.occurrence;
      }
      precedingOccurrences += countHighlightOccurrences(item.text, query, options);
    }
  }
  return activeMatch.occurrence;
}

function AnsiOutput({
  text,
  onRendered,
  highlightQuery,
  highlightOptions,
  highlightActive = false,
  highlightActiveOccurrence,
}: {
  text: string;
  onRendered?: () => void;
  highlightQuery?: string;
  highlightOptions?: SessionSearchOptions;
  highlightActive?: boolean;
  highlightActiveOccurrence?: number;
}) {
  const segments = useMemo(() => parseAnsiSegments(text), [text]);

  useLayoutEffect(() => {
    onRendered?.();
  }, [onRendered, segments]);

  let remainingActive = highlightActive ? highlightActiveOccurrence : undefined;

  return (
    <div
      className="mindfs-ansi-output"
      style={{
        marginTop: "10px",
        padding: "8px",
        borderRadius: "8px",
        background: "rgba(148, 163, 184, 0.07)",
        border: "1px solid rgba(148, 163, 184, 0.28)",
        overflowX: "auto",
        overflowY: "hidden",
        width: "100%",
        boxSizing: "border-box",
      }}
    >
      <pre
        style={{
          margin: 0,
          minWidth: "max-content",
          color: "var(--mindfs-code-text, var(--text-primary))",
          fontFamily: terminalFontFamily,
          fontSize: "12px",
          lineHeight: "19px",
          tabSize: 8,
          whiteSpace: "pre",
        }}
      >
        {segments.map((segment, index) => {
          const localActiveOccurrence = remainingActive;
          if (remainingActive !== undefined) {
            remainingActive -= countHighlightOccurrences(
              segment.text,
              highlightQuery,
              highlightOptions,
            );
          }
          return (
            <span key={index} style={segment.style}>
              <SearchHighlightedText
                text={segment.text}
                query={highlightQuery}
                options={highlightOptions}
                active={highlightActive}
                activeOccurrence={localActiveOccurrence}
              />
            </span>
          );
        })}
      </pre>
    </div>
  );
}

function ExecuteToolDetails({
  command,
  output,
  onOutputRendered,
  highlightQuery,
  highlightOptions,
  highlightActive = false,
  commandActive = false,
  commandActiveOccurrence,
  outputActive = false,
  outputActiveOccurrence,
}: {
  command: string;
  output: string;
  onOutputRendered?: () => void;
  highlightQuery?: string;
  highlightOptions?: SessionSearchOptions;
  highlightActive?: boolean;
  commandActive?: boolean;
  commandActiveOccurrence?: number;
  outputActive?: boolean;
  outputActiveOccurrence?: number;
}) {
  const hasCommand = command.length > 0;
  const hasOutput = output.trim().length > 0;
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: "10px", marginTop: "10px", minWidth: 0 }}>
      {hasCommand ? (
        <div
          style={{
            padding: "8px",
            borderRadius: "8px",
            background: "rgba(47, 128, 237, 0.10)",
            border: "1px solid rgba(47, 128, 237, 0.24)",
            minWidth: 0,
          }}
        >
          <pre
            style={{
              margin: 0,
              color: "var(--mindfs-code-text, var(--text-primary))",
              fontFamily: terminalFontFamily,
              fontSize: "12px",
              lineHeight: "19px",
              whiteSpace: "pre-wrap",
              overflowWrap: "anywhere",
              wordBreak: "break-word",
            }}
          >
            <SearchHighlightedText
              text={command}
              query={highlightQuery}
              options={highlightOptions}
              active={highlightActive && commandActive}
              activeOccurrence={commandActiveOccurrence}
            />
          </pre>
        </div>
      ) : null}
      {hasOutput ? (
        <AnsiOutput
          text={output}
          onRendered={onOutputRendered}
          highlightQuery={highlightQuery}
          highlightOptions={highlightOptions}
          highlightActive={highlightActive && outputActive}
          highlightActiveOccurrence={outputActiveOccurrence}
        />
      ) : null}
    </div>
  );
}

function ToolCallImage({
  src,
  alt,
  displayPath,
  isDirectUrl,
  rootId,
  onFileClick,
  onImageLoad,
}: {
  src: string;
  alt: string;
  displayPath?: string;
  isDirectUrl: boolean;
  rootId?: string | null;
  onFileClick?: (path: string) => void;
  onImageLoad?: () => void;
}) {
  const [resolvedSrc, setResolvedSrc] = useState(() => (isDirectUrl ? src : ""));
  const [loadFailed, setLoadFailed] = useState(false);
  const [previewOpen, setPreviewOpen] = useState(false);

  useEffect(() => {
    setPreviewOpen(false);
  }, [isDirectUrl, rootId, src]);

  useEffect(() => {
    let cancelled = false;
    let objectURL = "";
    setLoadFailed(false);

    if (!src) {
      setResolvedSrc("");
      return;
    }
    if (isDirectUrl) {
      setResolvedSrc(src);
      return;
    }
    if (!rootId || /^(?:javascript|vbscript|data):/i.test(src)) {
      setResolvedSrc("");
      return;
    }

    setResolvedSrc("");
    fetchProofProtectedBlob({ rootId, path: src })
      .then((blob) => {
        if (cancelled) return;
        objectURL = URL.createObjectURL(blob);
        setResolvedSrc(objectURL);
      })
      .catch(() => {
        if (!cancelled) {
          setResolvedSrc("");
          setLoadFailed(true);
        }
      });

    return () => {
      cancelled = true;
      if (objectURL) {
        URL.revokeObjectURL(objectURL);
      }
    };
  }, [isDirectUrl, rootId, src]);

  const fallbackLabel =
    alt || displayPath || (/^data:/i.test(src) ? "image" : src);

  if (!resolvedSrc || loadFailed) {
    return (
      <div
        style={{
          fontSize: "12px",
          color: "var(--text-secondary)",
          wordBreak: "break-all",
        }}
      >
        {fallbackLabel}
      </div>
    );
  }

  const canOpenLocalFile = !isDirectUrl && Boolean(onFileClick && src);
  const canOpenExternal = isDirectUrl && isExternalHref(src);
  const canPreviewInline = !canOpenLocalFile && !canOpenExternal && Boolean(resolvedSrc);
  const isInteractive = canOpenLocalFile || canOpenExternal || canPreviewInline;

  const handleOpen = (event: React.SyntheticEvent<HTMLImageElement>) => {
    if (!isInteractive) return;
    event.preventDefault();
    event.stopPropagation();
    if (canOpenLocalFile) {
      onFileClick?.(src);
    } else if (canOpenExternal) {
      openExternalURL(src);
    } else if (canPreviewInline) {
      setPreviewOpen(true);
    }
  };

  const handleKeyDown = (event: React.KeyboardEvent<HTMLImageElement>) => {
    if (event.key !== "Enter" && event.key !== " ") return;
    handleOpen(event);
  };

  return (
    <>
      <img
        src={resolvedSrc}
        alt={alt || displayPath || ""}
        title={isInteractive ? alt || displayPath || (canOpenExternal ? src : undefined) : undefined}
        onError={() => setLoadFailed(true)}
        onLoad={onImageLoad}
        onClick={isInteractive ? handleOpen : undefined}
        onKeyDown={isInteractive ? handleKeyDown : undefined}
        role={isInteractive ? "button" : undefined}
        tabIndex={isInteractive ? 0 : undefined}
        style={{
          display: "block",
          maxWidth: "100%",
          height: "auto",
          borderRadius: "8px",
          cursor: isInteractive ? "pointer" : undefined,
        }}
      />
      {previewOpen ? (
        <ImagePreview
          src={resolvedSrc}
          alt={alt || displayPath || ""}
          title={alt || displayPath || undefined}
          onClose={() => setPreviewOpen(false)}
        />
      ) : null}
    </>
  );
}

const TOOL_BODY_BASE_PADDING_BOTTOM = 22;

function snapBodyHeightToInteger(el: HTMLElement | null, basePaddingBottom: number) {
  if (!el) return;
  el.style.paddingBottom = `${basePaddingBottom}px`;
  const rectHeight = el.getBoundingClientRect().height;
  if (!Number.isFinite(rectHeight) || rectHeight <= 0) return;
  const fractional = rectHeight - Math.floor(rectHeight);
  if (fractional <= 0.01 || fractional >= 0.99) return;
  if (el.scrollHeight > el.clientHeight + 1) return;
  const adjust = Math.round((1 - fractional) * 1000) / 1000;
  el.style.paddingBottom = `${basePaddingBottom + adjust}px`;
}

export const ToolCallCard = memo(function ToolCallCard({
  kind,
  title,
  callId: _callId,
  status,
  content,
  result: suppliedResult,
  locations,
  meta,
  startedAt,
  durationMs,
  updateSeq,
  rootPath,
  rootId,
  sessionKey,
  defaultExpanded = false,
  revealToken,
  highlightQuery,
  highlightOptions,
  highlightActive = false,
  highlightActiveMatch,
  viewCache,
  viewCacheKey,
  getFallbackResult,
  onExpand,
  onCollapse,
  onLayoutAdjust,
  onFileClick,
  onToolCallLoaded,
}: ToolCallCardProps) {
  const { t } = useI18n();
  const expansionKey = viewCacheKey || _callId;
  const [expanded, setExpandedState] = useState(() => viewCache?.expanded.get(expansionKey) ?? defaultExpanded);
  const setExpanded = (value: boolean) => {
    viewCache?.expanded.set(expansionKey, value);
    setExpandedState(value);
  };
  const [apiReady, setApiReady] = useState(() => bootstrapService.canUseProtectedAPI());
  const [loadedToolCall, setLoadedToolCall] = useState<ToolCall | null>(null);
  const [loadingDetails, setLoadingDetails] = useState(false);
  const [awaitingApiReady, setAwaitingApiReady] = useState(false);
  const [detailLoadFailed, setDetailLoadFailed] = useState(false);
  const layoutAdjustRef = useRef(onLayoutAdjust);
  layoutAdjustRef.current = onLayoutAdjust;
  const onToolCallLoadedRef = useRef(onToolCallLoaded);
  onToolCallLoadedRef.current = onToolCallLoaded;
  useEffect(() => {
    if (!loadedToolCall) return;
    onToolCallLoadedRef.current?.({
      ...loadedToolCall,
      callId: loadedToolCall.callId || _callId,
    });
  }, [loadedToolCall, _callId]);
  const didMountLayoutRef = useRef(false);
  const prevExpandedLayoutRef = useRef(expanded);
  const detailScrollRef = useRef<HTMLDivElement | null>(null);
  const loadingDetailKeyRef = useRef("");
  const loadedDetailKeyRef = useRef("");
  // Props signature the loaded payload was fetched for. Streaming updates
  // replace meta/content objects without changing the call they describe, so
  // the payload stays valid for the same call until its source changes.
  const loadedSourceRef = useRef<ToolDetailSourceSignature | null>(null);
  const inFlightSourceRef = useRef<ToolDetailSourceSignature | null>(null);
  const hasLoadedPayloadRef = useRef(false);
  const abortControllerRef = useRef<AbortController | null>(null);
  const detailGenerationRef = useRef(0);
  const shouldStickDetailsToBottomRef = useRef(true);
  const effectiveKind = loadedToolCall?.kind || kind;
  const effectiveTitle = loadedToolCall?.title || title;
  const effectiveStatus = isRunningStatus(status)
    ? status
    : shouldPreserveDisplayStatus(status, loadedToolCall?.status)
    ? status
    : loadedToolCall?.status || status;
  const effectiveContent = loadedToolCall?.content || content;
  const effectiveLocations = loadedToolCall?.locations || locations;
  const effectiveMeta = useMemo(
    () =>
      loadedToolCall?.meta || meta
        ? { ...(loadedToolCall?.meta || {}), ...(meta || {}) }
        : undefined,
    [loadedToolCall?.meta, meta],
  );
  const sourceFallbackResult = useMemo(
    () => (expanded ? (getFallbackResult?.({ kind, meta }) ?? suppliedResult) : undefined),
    [expanded, getFallbackResult, kind, meta, suppliedResult],
  );
  const result = useMemo(
    () => (expanded ? (getFallbackResult?.({ kind: effectiveKind, meta: effectiveMeta }) ?? suppliedResult) : undefined),
    [expanded, getFallbackResult, effectiveKind, effectiveMeta, suppliedResult],
  );
  const labelKind = (effectiveKind || "").trim();
  const labelTitle = (effectiveTitle || "").trim();
  const normalizedKind = labelKind.toLowerCase();
  const isCollabTool = effectiveMeta?.rawType === "collabToolCall" || effectiveMeta?.type === "collabAgentToolCall";
  const collabToolName = typeof effectiveMeta?.tool === "string" ? effectiveMeta.tool.trim() : "";
  const isCollabWait = isCollabTool && collabToolName === "wait";
  const isExecute = normalizedKind === "execute";
  const isUserShell = isExecute && effectiveMeta?.source === "userShell";
  const executeCommand = isExecute ? extractExecuteCommand(effectiveMeta, labelTitle) : "";
  const userShellText = useMemo(
    () =>
      expanded
        ? (effectiveContent || [])
            .map((item) => (item.type === "text" ? item.text || "" : ""))
            .join("") ||
          result ||
          ""
        : "",
    [expanded, effectiveContent, result],
  );
  const executeOutputText = useMemo(
    () => {
      if (!expanded) return "";
      const contentText = (effectiveContent || [])
        .map((item) => (item.type === "text" ? item.text || "" : ""))
        .join("");
      if (contentText) return truncateToolDetailText(contentText);
      const metaOutput = typeof effectiveMeta?.output === "string" ? effectiveMeta.output : "";
      if (metaOutput.trim()) return truncateToolDetailText(metaOutput);
      if (!result) return "";
      const rawInput = stringMeta(effectiveMeta, "input");
      if (result === rawInput || result === executeCommand) return "";
      return truncateToolDetailText(result);
    },
    [expanded, effectiveContent, effectiveMeta, executeCommand, result],
  );
  const hasContent = !!(effectiveContent && effectiveContent.length > 0);
  const hasLocations = !!(effectiveLocations && effectiveLocations.length > 0);
  const hasResultText = Boolean((result || "").trim());
  const hasResult =
    !!suppliedResult ||
    hasResultText ||
    (!!getFallbackResult && Boolean(effectiveMeta?.input || effectiveMeta?.output));
  const hasExecuteCommand = executeCommand.length > 0;
  const hasExecuteOutput = executeOutputText.trim().length > 0;
  const hasUserShellOutput = userShellText.trim().length > 0;
  const hasCollabDetails = isCollabTool && !isCollabWait && Boolean(effectiveMeta?.prompt);
  const canLoadDetails = Boolean(rootId && sessionKey && _callId);
  // Whether the remote details are the source of truth for this card. Derive
  // this from the incoming props rather than the loaded snapshot: otherwise a
  // successful load sets hasContent and the card stops refreshing, while the
  // old reset-on-every-update code blanked it back to the loading row instead.
  const sourceText = useMemo(
    () =>
      expanded
        ? (content || [])
            .map((item) => (item.type === "text" ? item.text || "" : ""))
            .join("")
        : "",
    [expanded, content],
  );
  // `sourceFallbackResult` is the fallback text the card can render on its own
  // and is only computed while expanded, which is when remote details matter.
  const sourceFallback = sourceFallbackResult || "";
  const sourceMetaOutput = typeof meta?.output === "string" ? meta.output : "";
  const sourceIsRunning = isRunningStatus(status);
  const sourceIsEmptyFinalUserShell =
    isUserShell &&
    !sourceIsRunning &&
    meta?.phase === "final" &&
    typeof meta?.outputBytes === "number" &&
    meta.outputBytes === 0;
  const sourceHasDetails = isUserShell
    ? sourceIsEmptyFinalUserShell ||
      sourceText.trim().length > 0 ||
      sourceMetaOutput.trim().length > 0 ||
      sourceFallback.trim().length > 0
    : isExecute
    ? sourceText.trim().length > 0 ||
      sourceMetaOutput.trim().length > 0 ||
      (sourceFallback.trim().length > 0 &&
        sourceFallback !== stringMeta(meta, "input") &&
        sourceFallback !== extractExecuteCommand(meta, labelTitle))
    : !!(content && content.length > 0);
  const needsRemoteDetails = canLoadDetails && !sourceHasDetails && !(isUserShell && sourceIsRunning);
  const hasDetails =
    (isUserShell
      ? hasUserShellOutput || hasContent
      : isExecute
      ? hasExecuteCommand || hasExecuteOutput || hasContent
      : hasContent || hasLocations || hasResult || hasCollabDetails) || canLoadDetails;
  const lastRevealTokenRef = useRef(0);
  useEffect(() => {
    if (!revealToken || revealToken === lastRevealTokenRef.current) {
      return;
    }
    lastRevealTokenRef.current = revealToken;
    if (hasDetails && !expanded) {
      setExpanded(true);
    }
    // setExpanded only writes the view cache and local state.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [revealToken, hasDetails, expanded]);
  const icon = renderToolIcon(normalizedKind);
  const normalizedStatus = (effectiveStatus || "").toLowerCase();
  const detailSections = useMemo(() => {
    if (!expanded) return [];
    const sections = buildDetailSections(
      effectiveContent,
      effectiveLocations,
      rootPath,
      normalizedKind,
      effectiveTitle,
    );
    if (sections.length > 0 || !result || !isDiffLikeText(result)) {
      return sections;
    }
    const fallbackPath = normalizeDisplayPath(effectiveLocations?.[0]?.path || "(unknown)", rootPath);
    return [
      {
        type: "diff" as const,
        path: normalizeDisplayPath(extractDiffPath(result, fallbackPath), rootPath),
        markdown: `~~~diff\n${truncateToolDetailText(result.trim())}\n~~~`,
      },
    ];
  }, [expanded, effectiveContent, effectiveLocations, effectiveTitle, result, rootPath, normalizedKind]);
  const displayFallbackResult = useMemo(() => {
    if (!result) return "";
    return isMarkdownImageOnlyText(result) ? result : truncateToolDetailText(result);
  }, [result]);
  // Command output may contain a unified diff (e.g. `git diff`), but it is
  // rendered as terminal output rather than a file-change section. Keep those
  // cards on the normal background so highlighting stays consistent.
  const isFileChange =
    normalizedKind === "edit" ||
    normalizedKind === "delete" ||
    normalizedKind === "move" ||
    (!isExecute && detailSections.some((section) => section.type === "diff"));
  const fileNames = useMemo(() => {
    const diffNames = (effectiveContent || [])
      .filter((item) => item.path && !isDirectImageUrl(item.path))
      .map((item) => basename(normalizeDisplayPath(item.path || "", rootPath)))
      .filter(Boolean);
    const locationNames = (effectiveLocations || [])
      .map((loc) => basename(normalizeDisplayPath(loc.path, rootPath)))
      .filter(Boolean);
    return Array.from(new Set([...diffNames, ...locationNames]));
  }, [effectiveContent, effectiveLocations, rootPath]);
  const displayTitle = isFileChange && labelTitle.toLowerCase() === "file_change" ? "" : labelTitle;
  const displayFileNames = fileNames.filter((name) => name !== displayTitle && name !== basename(displayTitle));
  const label = isUserShell
    ? String(effectiveMeta?.command || displayTitle || "command")
    : isCollabTool
    ? displayTitle || collabToolName || "subagent"
    : isFileChange
    ? displayTitle
    : displayTitle || "tool";
  const isRunning = normalizedStatus === "running" || normalizedStatus === "in_progress";
  const isActive = isRunningStatus(effectiveStatus);
  const isAskUserKind = `${effectiveKind || ""}`.toLowerCase() === "ask_user";
  const resolvedStartedAt =
    typeof startedAt === "number" && startedAt > 0
      ? startedAt
      : typeof loadedToolCall?.startedAt === "number" && loadedToolCall.startedAt > 0
        ? loadedToolCall.startedAt
        : undefined;
  const resolvedDurationMs =
    typeof durationMs === "number" && durationMs > 0
      ? durationMs
      : typeof loadedToolCall?.durationMs === "number" && loadedToolCall.durationMs > 0
        ? loadedToolCall.durationMs
        : typeof effectiveMeta?.durationMs === "number" && effectiveMeta.durationMs > 0
          ? effectiveMeta.durationMs
          : undefined;
  const durationText = useLiveBlockDuration({
    active: isActive && !isAskUserKind,
    startedAt: resolvedStartedAt,
    durationMs: resolvedDurationMs,
    disabled: isAskUserKind,
  });
  const isComplete = normalizedStatus === "complete" || normalizedStatus === "success";
  const isFailed = normalizedStatus === "failed" || normalizedStatus === "error";
  const progressText = toolProgressText(effectiveMeta);
  const showProgress = Boolean(progressText);
  const hasStructuredDetails = detailSections.length > 0;
  useEffect(() => {
    if (!hasDetails) {
      setExpanded(false);
      return;
    }
    if (defaultExpanded && !viewCache?.expanded.has(expansionKey)) {
      setExpanded(true);
    }
  }, [defaultExpanded, hasDetails]);

  useEffect(() => {
    return bootstrapService.subscribe(() => {
      setApiReady(bootstrapService.canUseProtectedAPI());
    });
  }, []);

  // Details belong to a tool call, not to one snapshot of its props. Only a
  // different call (or session) invalidates the loaded payload; an update to
  // the same call keeps it on screen while the refresh below replaces it.
  // Clearing it on every update collapsed the expanded card to its loading
  // row, so the transcript box grew and shrank on each chunk and bounced.
  useEffect(() => {
    const detailKey = `${rootId || ""}::${sessionKey || ""}::${_callId}`;
    const cached = viewCache?.details.get(_callId);
    const valid =
      !!cached &&
      !isRunningStatus(status) &&
      hasRemoteToolDetails(cached.tool) &&
      cached.source === meta &&
      cached.content === content &&
      cached.status === status &&
      (cached.updateSeq === updateSeq || updateSeq === undefined);
    abortControllerRef.current?.abort();
    abortControllerRef.current = null;
    detailGenerationRef.current += 1;
    setLoadedToolCall(valid ? cached.tool : null);
    hasLoadedPayloadRef.current = valid;
    setDetailLoadFailed(false);
    setAwaitingApiReady(false);
    setLoadingDetails(false);
    loadingDetailKeyRef.current = "";
    inFlightSourceRef.current = null;
    loadedDetailKeyRef.current = valid ? detailKey : "";
    loadedSourceRef.current = valid ? { meta, content, status, updateSeq } : null;
    return () => {
      abortControllerRef.current?.abort();
      abortControllerRef.current = null;
      detailGenerationRef.current += 1;
    };
    // Keyed by the call identity on purpose: streaming replaces meta/content
    // objects without changing which call the loaded details describe.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [_callId, rootId, sessionKey, viewCache]);

  useEffect(() => {
    if (!expanded || !needsRemoteDetails) {
      if (abortControllerRef.current) {
        abortControllerRef.current.abort();
        abortControllerRef.current = null;
      }
      if (loadingDetailKeyRef.current) {
        detailGenerationRef.current += 1;
        loadingDetailKeyRef.current = "";
        inFlightSourceRef.current = null;
        setLoadingDetails(false);
      }
      setAwaitingApiReady(false);
      return;
    }
    const detailKey = `${rootId || ""}::${sessionKey || ""}::${_callId}`;
    const sameSource = (source: ToolDetailSourceSignature | null) =>
      !!source &&
      source.meta === meta &&
      source.content === content &&
      source.status === status &&
      source.updateSeq === updateSeq;

    if (loadingDetailKeyRef.current === detailKey) {
      if (sameSource(inFlightSourceRef.current)) return;
      // A newer tool update arrived while an older fetch is still in flight
      // (for example, running -> complete while an earlier fetch is slow or
      // timing out with 504). Supersede the stale request immediately.
      abortControllerRef.current?.abort();
      abortControllerRef.current = null;
      detailGenerationRef.current += 1;
      loadingDetailKeyRef.current = "";
      inFlightSourceRef.current = null;
    }

    const loaded = loadedDetailKeyRef.current === detailKey;
    const stale = !loaded || !sameSource(loadedSourceRef.current);
    if (!stale) return;

    const controller = typeof AbortController !== "undefined" ? new AbortController() : null;
    abortControllerRef.current = controller;
    loadingDetailKeyRef.current = detailKey;
    const requestSource: ToolDetailSourceSignature = { meta, content, status, updateSeq };
    inFlightSourceRef.current = requestSource;
    const generation = detailGenerationRef.current;
    // Only surface the loading row when there is nothing to show yet. A
    // refresh of already-visible details must not shrink the card.
    if (!loaded || !hasLoadedPayloadRef.current) {
      setLoadingDetails(true);
    }
    setAwaitingApiReady(false);
    setDetailLoadFailed(false);
    sessionService
      .getToolCall(
        String(rootId || ""),
        String(sessionKey || ""),
        _callId,
        controller ? { signal: controller.signal } : undefined,
      )
      .then((toolCall) => {
        if (generation !== detailGenerationRef.current || loadingDetailKeyRef.current !== detailKey) return;
        if (toolCall) {
          const payloadReady = hasRemoteToolDetails(toolCall);
          if (viewCache && !isRunningStatus(status) && payloadReady) {
            viewCache.details.delete(_callId);
            // Bound retained detail payloads; oversized results stay local to the mounted card.
            if (JSON.stringify(toolCall).length < 128 * 1024) {
              viewCache.details.set(_callId, { source: meta, content, status, updateSeq, tool: toolCall });
              while (viewCache.details.size > 32) {
                viewCache.details.delete(viewCache.details.keys().next().value!);
              }
            }
          }
          setLoadedToolCall(toolCall);
          hasLoadedPayloadRef.current = payloadReady;
          if (!isRunningStatus(status) && isRunningStatus(toolCall.status)) {
            // The server snapshot was still running while the card is already
            // terminal; keep it displayable without locking out a retry.
            loadedDetailKeyRef.current = "";
            loadedSourceRef.current = null;
          } else {
            loadedDetailKeyRef.current = detailKey;
            loadedSourceRef.current = requestSource;
          }
        } else if (!loaded || !hasLoadedPayloadRef.current) {
          setDetailLoadFailed(true);
        }
      })
      .catch((err) => {
        if (
          generation !== detailGenerationRef.current ||
          loadingDetailKeyRef.current !== detailKey
        ) {
          return;
        }
        if (err instanceof Error && err.name === "AbortError") {
          return;
        }
        if (err instanceof Error && err.message === "api_not_ready") {
          if (!loaded || !hasLoadedPayloadRef.current) {
            setAwaitingApiReady(true);
          }
          return;
        }
        if (!loaded || !hasLoadedPayloadRef.current) {
          setDetailLoadFailed(true);
        }
      })
      .finally(() => {
        if (generation !== detailGenerationRef.current || loadingDetailKeyRef.current !== detailKey) return;
        if (abortControllerRef.current === controller) {
          abortControllerRef.current = null;
        }
        loadingDetailKeyRef.current = "";
        inFlightSourceRef.current = null;
        setLoadingDetails(false);
      });
  }, [_callId, expanded, needsRemoteDetails, rootId, sessionKey, meta, content, status, updateSeq, viewCache, apiReady]);

  useEffect(() => {
    const container = detailScrollRef.current;
    if (!container || !isUserShell || !expanded) return;
    const updateStickiness = () => {
      const distanceFromBottom = container.scrollHeight - container.scrollTop - container.clientHeight;
      shouldStickDetailsToBottomRef.current = distanceFromBottom < 48;
    };
    updateStickiness();
    container.addEventListener("scroll", updateStickiness, { passive: true });
    return () => container.removeEventListener("scroll", updateStickiness);
  }, [expanded, isUserShell]);

  const scrollUserShellDetailsToBottom = React.useCallback(() => {
    const container = detailScrollRef.current;
    if (!container || !shouldStickDetailsToBottomRef.current) return;
    container.scrollTop = container.scrollHeight;
  }, []);

  useLayoutEffect(() => {
    const wasExpanded = prevExpandedLayoutRef.current;
    prevExpandedLayoutRef.current = expanded;
    if (expanded && hasDetails) {
      snapBodyHeightToInteger(detailScrollRef.current, TOOL_BODY_BASE_PADDING_BOTTOM);
    }
    if (!didMountLayoutRef.current) {
      didMountLayoutRef.current = true;
      return;
    }
    if (expanded || wasExpanded) {
      layoutAdjustRef.current?.();
    }
  }, [
    expanded,
    hasDetails,
    loadedToolCall,
    loadingDetails,
    awaitingApiReady,
    detailLoadFailed,
    effectiveContent,
    effectiveLocations,
    result,
  ]);
  
  const statusColor = statusColors[normalizedStatus] || "#9ca3af";
  const headerHighlightActive =
    highlightActive &&
    (!highlightActiveMatch ||
      highlightActiveMatch.field === "title" ||
      (isUserShell && highlightActiveMatch.field === "command"));
  const headerHighlightOccurrence =
    headerHighlightActive && highlightActiveMatch
      ? highlightActiveMatch.occurrence
      : undefined;
  const executeCommandActive =
    !highlightActiveMatch || highlightActiveMatch.field === "command";
  const executeCommandActiveOccurrence =
    highlightActive && executeCommandActive && highlightActiveMatch
      ? highlightActiveMatch.occurrence
      : undefined;
  const outputFieldActive =
    !highlightActiveMatch ||
    highlightActiveMatch.field === "content" ||
    highlightActiveMatch.field === "output" ||
    highlightActiveMatch.field === "input";
  const outputActiveOccurrence =
    highlightActive && outputFieldActive && highlightActiveMatch
      ? computeJoinedContentActiveOccurrence(
          effectiveContent,
          effectiveTitle || "",
          highlightActiveMatch,
          highlightQuery,
          highlightOptions,
        )
      : undefined;
  const fallbackResultActive =
    highlightActive &&
    (!highlightActiveMatch ||
      highlightActiveMatch.field === "input" ||
      highlightActiveMatch.field === "output");
  const fallbackResultOccurrence =
    fallbackResultActive && highlightActiveMatch
      ? computeProseMatchOccurrence(
          result || "",
          highlightQuery || "",
          highlightActiveMatch.start,
          highlightOptions,
        )
      : undefined;

  return (
    <>
    <div
      className="mindfs-thinking-card"
      style={{
        width: "100%",
        minWidth: 0,
        borderRadius: "11px",
        border: isFileChange
          ? "1px solid color-mix(in srgb, var(--accent-color) 24%, var(--border-color))"
          : "1px solid var(--border-color)",
        background: isFileChange
          ? "color-mix(in srgb, var(--accent-color) 3.5%, var(--panel-bg))"
          : "var(--surface-subtle, var(--content-bg))",
        overflow: "hidden",
      }}
    >
      <button
        type="button"
        onClick={
          hasDetails
            ? () => {
                const next = !expanded;
                if (next && (detailLoadFailed || !hasRemoteToolDetails(loadedToolCall))) {
                  loadedDetailKeyRef.current = "";
                  loadedSourceRef.current = null;
                  setAwaitingApiReady(false);
                  setDetailLoadFailed(false);
                }
                setExpanded(next);
                if (next) onExpand?.();
                else onCollapse?.();
              }
            : undefined
        }
        style={{
          width: "100%",
          display: "flex",
          alignItems: "center",
          justifyContent: "flex-start",
          padding: "7px 10px",
          background: "transparent",
          border: "none",
          cursor: hasDetails ? "pointer" : "default",
          fontSize: "12px",
          gap: "7px",
          minWidth: 0,
        }}
      >
        <span style={{ display: "flex", alignItems: "center", gap: "6px", minWidth: 0, flex: 1 }}>
          <span>{icon}</span>
          {label ? (
            <span style={{ fontWeight: 500, color: "var(--text-primary)", whiteSpace: "nowrap", overflow: "hidden", textOverflow: "ellipsis", maxWidth: "100%", minWidth: 0 }}>
              <SearchHighlightedText
                text={label}
                query={highlightQuery}
                options={highlightOptions}
                active={headerHighlightActive}
                activeOccurrence={headerHighlightOccurrence}
              />
            </span>
          ) : null}
          {isFileChange && displayFileNames.length > 0 ? (
            <span
              style={{
                minWidth: 0,
                padding: "1px 6px",
                borderRadius: "999px",
                background: "rgba(37, 99, 235, 0.10)",
                color: "#1d4ed8",
                fontSize: "10px",
                fontWeight: 600,
                letterSpacing: "0.02em",
                whiteSpace: "nowrap",
                overflow: "hidden",
                textOverflow: "ellipsis",
              }}
            >
              {displayFileNames.join(" ")}
            </span>
          ) : null}
        </span>
        {durationText ? (
          <span
            data-mindfs-block-duration="1"
            style={{
              flexShrink: 0,
              fontSize: "11px",
              fontWeight: 500,
              color: "var(--text-secondary)",
              fontVariantNumeric: "tabular-nums",
              whiteSpace: "nowrap",
            }}
          >
            {durationText}
          </span>
        ) : null}
        <span
          style={{
            display: "flex",
            alignItems: "center",
            gap: "3px",
            flexShrink: 0,
            whiteSpace: "nowrap",
          }}
        >
          {isRunning && (
            <span
              style={{
                width: "6px",
                height: "6px",
                borderRadius: "50%",
                background: "#f59e0b",
                animation: "pulse 1s infinite",
              }}
            />
          )}
          {isFailed && (
            <span style={{ color: statusColor, fontSize: "12px", lineHeight: 1 }}>
              ✕
            </span>
          )}
        </span>
        {hasDetails && (
          <span
            style={{
              flexShrink: 0,
              transform: expanded ? "rotate(90deg)" : "rotate(0deg)",
              transition: "transform 0.2s",
              color: "var(--text-secondary)",
              display: "inline-flex",
              alignItems: "center",
            }}
          >
            <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.25" strokeLinecap="round" strokeLinejoin="round">
              <polyline points="9 18 15 12 9 6" />
            </svg>
          </span>
        )}
      </button>

      {expanded && hasDetails && (
        <div
          ref={detailScrollRef}
          className="mindfs-tool-card-body"
          style={{
            borderTop: "1px solid var(--border-color)",
            overflowY: "auto",
            overscrollBehavior: isUserShell ? "auto" : undefined,
          }}
        >
          {isUserShell ? (
            hasUserShellOutput ? (
              <AnsiOutput
                text={userShellText}
                onRendered={scrollUserShellDetailsToBottom}
                highlightQuery={highlightQuery}
                highlightOptions={highlightOptions}
                highlightActive={highlightActive && outputFieldActive}
                highlightActiveOccurrence={outputActiveOccurrence}
              />
            ) : isActive ? (
              <AnsiOutput
                text={userShellText}
                onRendered={scrollUserShellDetailsToBottom}
                highlightQuery={highlightQuery}
                highlightOptions={highlightOptions}
                highlightActive={highlightActive && outputFieldActive}
                highlightActiveOccurrence={outputActiveOccurrence}
              />
            ) : loadingDetails || awaitingApiReady ? (
              <div style={{ marginTop: "10px", fontSize: "12px", color: "var(--text-secondary)" }}>{t("common.loading")}</div>
            ) : detailLoadFailed ? (
              <div style={{ marginTop: "10px", fontSize: "12px", color: "var(--text-secondary)" }}>{t("common.loadingFailed")}</div>
            ) : (
              <div style={{ marginTop: "10px", fontSize: "12px", color: "var(--text-secondary)" }}>{t("common.noOutput")}</div>
            )
          ) : isExecute ? (
            <>
              <ExecuteToolDetails
                command={executeCommand}
                output={executeOutputText}
                highlightQuery={highlightQuery}
                highlightOptions={highlightOptions}
                highlightActive={highlightActive}
                commandActive={executeCommandActive}
                commandActiveOccurrence={executeCommandActiveOccurrence}
                outputActive={outputFieldActive}
                outputActiveOccurrence={outputActiveOccurrence}
              />
              {!hasExecuteOutput && (loadingDetails || awaitingApiReady) ? (
                <div style={{ marginTop: "10px", fontSize: "12px", color: "var(--text-secondary)" }}>{t("common.loading")}</div>
              ) : !hasExecuteOutput && detailLoadFailed && !isActive ? (
                <div style={{ marginTop: "10px", fontSize: "12px", color: "var(--text-secondary)" }}>{t("common.loadingFailed")}</div>
              ) : null}
            </>
          ) : loadingDetails || awaitingApiReady ? (
            <div style={{ marginTop: "10px", fontSize: "12px", color: "var(--text-secondary)" }}>{t("common.loading")}</div>
          ) : detailLoadFailed && !isActive && !hasContent && !hasLocations && !hasResult && !hasCollabDetails ? (
            <div style={{ marginTop: "10px", fontSize: "12px", color: "var(--text-secondary)" }}>{t("common.loadingFailed")}</div>
          ) : isCollabTool ? (
            <CollabToolDetails
              meta={effectiveMeta}
              rootId={rootId}
              onFileClick={onFileClick}
              highlightQuery={highlightQuery}
              highlightOptions={highlightOptions}
              highlightActive={highlightActive}
              highlightActiveMatch={highlightActiveMatch}
            />
          ) : hasStructuredDetails ? (
            <div style={{ display: "flex", flexDirection: "column", gap: "14px", marginTop: "10px" }}>
              {detailSections.map((section, index) => {
                if (section.type === "diff") {
                  return (
                    <div key={`${section.type}-${index}`} style={{ minWidth: 0 }}>
                      <div
                        style={{
                          marginBottom: "6px",
                          fontSize: "12px",
                          fontWeight: 600,
                          color: "var(--text-primary)",
                          wordBreak: "break-all",
                        }}
                      >
                        {section.path}
                      </div>
                      <MarkdownViewer
                        content={section.markdown}
                        root={rootId || undefined}
                        onFileClick={onFileClick}
                        highlightQuery={highlightQuery}
                        highlightOptions={highlightOptions}
                        highlightActive={false}
                      />
                    </div>
                  );
                }
                if (section.type === "image") {
                  return (
                    <div key={`${section.type}-${index}`} style={{ minWidth: 0 }}>
                      <ToolCallImage
                        src={section.src}
                        alt={section.alt}
                        displayPath={section.displayPath}
                        isDirectUrl={section.isDirectUrl}
                        rootId={rootId}
                        onFileClick={onFileClick}
                        onImageLoad={() => layoutAdjustRef.current?.()}
                      />
                    </div>
                  );
                }
                const isSectionActive =
                  highlightActive &&
                  (!highlightActiveMatch ||
                    (highlightActiveMatch.field === "content" &&
                      section.contentFieldIndex === highlightActiveMatch.fieldIndex));
                const sectionActiveOccurrence =
                  !isSectionActive || !highlightActiveMatch
                    ? undefined
                    : section.isVerbatimCode
                      ? highlightActiveMatch.occurrence
                      : computeProseMatchOccurrence(
                          section.markdown,
                          highlightQuery || "",
                          highlightActiveMatch.start,
                          highlightOptions,
                        );
                return (
                  <div key={`${section.type}-${index}`} style={{ minWidth: 0 }}>
                    {section.displayPath ? (
                      <div
                        style={{
                          marginBottom: "6px",
                          fontSize: "12px",
                          fontWeight: 600,
                          color: "var(--text-primary)",
                          wordBreak: "break-all",
                        }}
                      >
                        {section.displayPath}
                      </div>
                    ) : null}
                    <MarkdownViewer
                      content={section.markdown}
                      root={rootId || undefined}
                      onFileClick={onFileClick}
                      highlightQuery={highlightQuery}
                      highlightOptions={highlightOptions}
                      highlightActive={isSectionActive}
                      highlightActiveOccurrence={sectionActiveOccurrence}
                    />
                  </div>
                );
              })}
            </div>
          ) : hasLocations ? (
            <div
              style={{
                marginTop: "10px",
                fontSize: "11px",
                color: "var(--text-secondary)",
                display: "flex",
                flexDirection: "column",
                gap: "2px",
                minWidth: 0,
              }}
            >
              {(() => {
                const seenPaths = new Set<string>();
                if (effectiveTitle?.trim()) seenPaths.add(effectiveTitle);
                let nextLocationFieldIndex = 0;
                return effectiveLocations!.slice(0, 3).map((loc, idx) => {
                  const isIndexed = Boolean(loc.path?.trim()) && !seenPaths.has(loc.path);
                  const locationFieldIndex = isIndexed ? nextLocationFieldIndex++ : -1;
                  if (isIndexed) seenPaths.add(loc.path);
                  const displayPath = normalizeDisplayPath(loc.path, rootPath);
                  const isLocationActive =
                    highlightActive &&
                    (!highlightActiveMatch ||
                      (highlightActiveMatch.field === "location" &&
                        locationFieldIndex === highlightActiveMatch.fieldIndex));
                  let locationOccurrence: number | undefined;
                  if (isLocationActive && highlightActiveMatch) {
                    if (displayPath === loc.path) {
                      locationOccurrence = highlightActiveMatch.occurrence;
                    } else {
                      const strippedPrefix = loc.path.slice(
                        0,
                        Math.max(0, loc.path.length - displayPath.length),
                      );
                      locationOccurrence =
                        highlightActiveMatch.occurrence -
                        countHighlightOccurrences(
                          strippedPrefix,
                          highlightQuery,
                          highlightOptions,
                        );
                    }
                  }
                  return (
                    <div
                      key={`${loc.path}-${loc.line ?? 0}-${idx}`}
                      style={{ wordBreak: "break-all", whiteSpace: "normal" }}
                    >
                      <SearchHighlightedText
                        text={displayPath}
                        query={highlightQuery}
                        options={highlightOptions}
                        active={isLocationActive}
                        activeOccurrence={locationOccurrence}
                      />
                      {typeof loc.line === "number" ? `:${loc.line}` : ""}
                    </div>
                  );
                });
              })()}
              {effectiveLocations!.length > 3 && <div>{t("common.moreLocations", { count: effectiveLocations!.length - 3 })}</div>}
            </div>
          ) : !hasResultText ? (
            <div style={{ marginTop: "10px", fontSize: "12px", color: "var(--text-secondary)" }}>
              {isActive ? t("common.loading") : t("common.noOutput")}
            </div>
          ) : null}
          {!isUserShell && !isExecute && !(loadingDetails || awaitingApiReady) && !isCollabTool && !hasStructuredDetails && hasResultText && (
            <div style={{ marginTop: "10px" }}>
              <MarkdownViewer
                content={displayFallbackResult}
                root={rootId || undefined}
                onFileClick={onFileClick}
                highlightQuery={highlightQuery}
                highlightOptions={highlightOptions}
                highlightActive={fallbackResultActive}
                highlightActiveOccurrence={fallbackResultOccurrence}
              />
            </div>
          )}
        </div>
      )}
    </div>
      {showProgress ? (
        <div
          style={{
            display: "flex",
            alignItems: "center",
            gap: "5px",
            marginTop: "3px",
            paddingLeft: "8px",
            paddingRight: "4px",
            color: "var(--text-secondary)",
            fontSize: "11px",
            lineHeight: 1.25,
            minWidth: 0,
          }}
        >
          <svg
            xmlns="http://www.w3.org/2000/svg"
            width="13"
            height="13"
            viewBox="0 0 36 36"
            aria-hidden="true"
            style={{
              flexShrink: 0,
              opacity: isRunning ? 1 : 0.72,
            }}
          >
            <path d="M0 0h36v36H0z" fill="none" />
            <path fill="#ffe8b6" d="M21 18c0-2.001 3.246-3.369 5-6c2-3 2-10 2-10H8s0 7 2 10c1.754 2.631 5 3.999 5 6s-3.246 3.369-5 6c-2 3-2 10-2 10h20s0-7-2-10c-1.754-2.631-5-3.999-5-6" />
            <path fill="#ffac33" d="M18 2h-8s0 4 1 7c1.304 3.912 6 4.999 6 9s0 13 1 13s1-9 1-13s4.697-5.088 6-9c1-3 1-7 1-7z" />
            <path fill="#3b88c3" d="M30 34a2 2 0 0 1-2 2H8a2 2 0 0 1 0-4h20a2 2 0 0 1 2 2m0-32a2 2 0 0 1-2 2H8a2 2 0 0 1 0-4h20a2 2 0 0 1 2 2" />
          </svg>
          <span
            style={{
              minWidth: 0,
              overflow: "hidden",
              textOverflow: "ellipsis",
              whiteSpace: "nowrap",
            }}
          >
            {progressText}
          </span>
        </div>
      ) : null}
    </>
  );
});

function CollabToolDetails({
  meta,
  rootId,
  onFileClick,
  highlightQuery,
  highlightOptions,
  highlightActive,
  highlightActiveMatch,
}: {
  meta?: Record<string, unknown>;
  rootId?: string | null;
  onFileClick?: (path: string) => void;
  highlightQuery?: string;
  highlightOptions?: SessionSearchOptions;
  highlightActive?: boolean;
  highlightActiveMatch?: ActiveSearchHighlightMatch;
}) {
  const rawPrompt = typeof meta?.prompt === "string" ? meta.prompt : "";
  const prompt = rawPrompt.trim();
  const trimOffset = prompt ? rawPrompt.indexOf(prompt) : 0;
  const isPromptActive =
    Boolean(highlightActive) &&
    (!highlightActiveMatch || highlightActiveMatch.field === "prompt");
  const promptActiveOccurrence =
    isPromptActive && highlightActiveMatch
      ? computeProseMatchOccurrence(
          prompt,
          highlightQuery || "",
          highlightActiveMatch.start - trimOffset,
          highlightOptions,
        )
      : undefined;
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: "10px", marginTop: "10px", minWidth: 0 }}>
      {prompt ? (
        <MarkdownViewer
          content={prompt}
          root={rootId || undefined}
          onFileClick={onFileClick}
          highlightQuery={highlightQuery}
          highlightOptions={highlightOptions}
          highlightActive={isPromptActive}
          highlightActiveOccurrence={promptActiveOccurrence}
        />
      ) : null}
    </div>
  );
}

function prefixDiffLines(text: string, prefix: "+" | "-"): string[] {
  return text.split("\n").map((line) => `${prefix}${line}`);
}

function renderStructuredDiff(path: string, oldText?: string, newText?: string): string {
  const lines: string[] = [`--- a/${path}`, `+++ b/${path}`];
  const oldLen = typeof oldText === "string" ? oldText.length : 0;
  const newLen = typeof newText === "string" ? newText.length : 0;
  const needsCap = oldLen + newLen > MAX_TOOL_DETAIL_CHARS;
  const oldLimit = needsCap
    ? newLen === 0
      ? MAX_TOOL_DETAIL_CHARS
      : Math.floor(MAX_TOOL_DETAIL_CHARS / 2)
    : MAX_TOOL_DETAIL_CHARS;
  const newLimit = needsCap
    ? oldLen === 0
      ? MAX_TOOL_DETAIL_CHARS
      : Math.floor(MAX_TOOL_DETAIL_CHARS / 2)
    : MAX_TOOL_DETAIL_CHARS;
  if (typeof oldText === "string" && oldText !== "") {
    const displayOld = needsCap ? truncateToolDetailText(oldText, oldLimit) : oldText;
    lines.push(...prefixDiffLines(displayOld, "-"));
  }
  if (typeof newText === "string" && newText !== "") {
    const displayNew = needsCap ? truncateToolDetailText(newText, newLimit) : newText;
    lines.push(...prefixDiffLines(displayNew, "+"));
  }
  return `~~~diff\n${lines.join("\n")}\n~~~`;
}

function renderAddedText(path: string, text: string): string {
  return renderStructuredDiff(path, undefined, text);
}

function renderDeletedText(path: string, text: string): string {
  return renderStructuredDiff(path, text, undefined);
}

function isDiffLikeText(text: string): boolean {
  const trimmed = stripAnsi(text).trim();
  if (!trimmed) return false;
  if (/^(```|~~~)/.test(trimmed)) return false;
  return /^(diff --git|index |--- |\+\+\+ |@@ )/m.test(trimmed);
}

function extractDiffPath(text: string, fallbackPath = "(unknown)"): string {
  const lines = stripAnsi(text).split("\n");
  for (const line of lines) {
    const match = line.match(/^\+\+\+\s+(?:b\/)?(.+)$/);
    if (match?.[1]) return match[1].trim();
  }
  for (const line of lines) {
    const match = line.match(/^diff --git a\/.+ b\/(.+)$/);
    if (match?.[1]) return match[1].trim();
  }
  return fallbackPath;
}

function normalizeDisplayPath(path: string, rootPath?: string): string {
  const normalizedPath = (path || "").replace(/\\/g, "/").trim();
  const normalizedRoot = (rootPath || "").replace(/\\/g, "/").replace(/\/+$/g, "").trim();
  if (!normalizedPath || !normalizedRoot) {
    return path;
  }
  if (normalizedPath === normalizedRoot) {
    return ".";
  }
  if (normalizedPath.startsWith(`${normalizedRoot}/`)) {
    return normalizedPath.slice(normalizedRoot.length + 1);
  }
  return path;
}

function normalizeWorkspaceImagePath(path: string, rootPath?: string): string {
  const display = normalizeDisplayPath(path, rootPath).replace(/\\/g, "/").trim();
  return display.replace(/^\.\//, "");
}

export function buildDetailSections(
  content?: ToolCallContentItem[],
  locations?: ToolCallLocation[],
  rootPath?: string,
  kind?: string,
  title?: string,
): DetailSection[] {
  if (!content || content.length === 0) return [];
  const sections: DetailSection[] = [];
  const seen = new Set<string>();
  if (typeof title === "string" && title.trim()) {
    seen.add(title);
  }
  let nextContentFieldIndex = 0;
  let locationIndex = 0;
  for (const item of content) {
    if (item.type === "diff") {
      if (typeof item.oldText === "string" && item.oldText.trim()) {
        seen.add(item.oldText);
      }
      if (typeof item.newText === "string" && item.newText.trim()) {
        seen.add(item.newText);
      }
      const path = normalizeDisplayPath(item.path || locations?.[locationIndex]?.path || "(unknown)", rootPath);
      sections.push({ type: "diff", path, markdown: renderStructuredDiff(path, item.oldText, item.newText) });
      locationIndex += 1;
      continue;
    }
    if (item.type === "image") {
      const trimmedPath = (item.path || "").trim();
      const altText = (item.text || "").trim();
      if (!trimmedPath && !altText) {
        continue;
      }
      if (trimmedPath && isDirectImageUrl(trimmedPath)) {
        sections.push({
          type: "image",
          src: trimmedPath,
          alt: altText,
          isDirectUrl: true,
        });
      } else {
        const normalizedPath = trimmedPath
          ? normalizeWorkspaceImagePath(trimmedPath, rootPath)
          : "";
        sections.push({
          type: "image",
          src: normalizedPath,
          alt: altText,
          displayPath: normalizedPath || trimmedPath,
          isDirectUrl: false,
        });
      }
      locationIndex += 1;
      continue;
    }
    if (item.type === "text" && item.text?.trim()) {
      const isIndexed = !seen.has(item.text);
      const contentFieldIndex = isIndexed ? nextContentFieldIndex++ : -1;
      if (isIndexed) {
        seen.add(item.text);
      }
      const fallbackPath = normalizeDisplayPath(locations?.[locationIndex]?.path || "(unknown)", rootPath);
      const path = normalizeDisplayPath(item.path || fallbackPath, rootPath);
      if (kind === "read" || kind === "search") {
        if (isMarkdownImageOnlyText(item.text)) {
          sections.push({
            type: "text",
            markdown: item.text,
            isVerbatimCode: false,
            contentFieldIndex,
          });
          locationIndex += 1;
          continue;
        }
        // Read returns raw file text and search returns raw grep/glob output.
        // Rendering either as Markdown mangles it: tabs become indented code
        // blocks, and grep's "--" chunk separators parse as setext heading
        // underlines. Show it verbatim in a fenced code block (highlighted by
        // file extension for read).
        const sourcePath = kind === "read" ? item.path || locations?.[locationIndex]?.path : undefined;
        const displayPath =
          kind === "read" && sourcePath ? normalizeDisplayPath(sourcePath, rootPath) : "";
        sections.push({
          type: "text",
          markdown: renderVerbatimCode(item.text, sourcePath),
          isVerbatimCode: true,
          contentFieldIndex,
          ...(displayPath && displayPath !== "(unknown)" ? { displayPath } : {}),
        });
        locationIndex += 1;
        continue;
      }
      if (item.changeKind === "add") {
        sections.push({ type: "diff", path, markdown: renderAddedText(path, item.text) });
        locationIndex += 1;
        continue;
      }
      if (item.changeKind === "delete") {
        sections.push({ type: "diff", path, markdown: renderDeletedText(path, item.text) });
        locationIndex += 1;
        continue;
      }
      if (isDiffLikeText(item.text)) {
        sections.push({
          type: "diff",
          path: normalizeDisplayPath(extractDiffPath(item.text, fallbackPath), rootPath),
          markdown: `~~~diff\n${truncateToolDetailText(item.text.trim())}\n~~~`,
        });
        locationIndex += 1;
      } else {
        sections.push({
          type: "text",
          markdown: isMarkdownImageOnlyText(item.text)
            ? item.text
            : truncateToolDetailText(item.text),
          isVerbatimCode: false,
          contentFieldIndex,
        });
      }
    }
  }
  return sections;
}

function renderVerbatimCode(text: string, path?: string): string {
  const displayText = truncateToolDetailText(text);
  const language =
    displayText.length > MAX_VERBATIM_HIGHLIGHT_CHARS
      ? ""
      : languageForPath(path || "");
  const longestFence = (displayText.match(/`+/g) || []).reduce(
    (longest, run) => Math.max(longest, run.length),
    0,
  );
  const fence = "`".repeat(Math.max(3, longestFence + 1));
  return `${fence}${language}\n${displayText}\n${fence}`;
}
