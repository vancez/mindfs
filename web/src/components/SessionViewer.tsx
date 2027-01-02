import React, { memo, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import {
  buildTurnTimeline,
  computeEarlierWindowStart,
  computeJumpWindow,
  computeNewerWindowEnd,
  computeTailWindow,
  normalizeTranscriptWindow,
  type TranscriptWindow,
} from "./sessionTurns";
import {
  findAnchoredTimelineIndex,
  resolveRestoredTranscriptWindow,
  type PendingSessionViewportRestore,
  type SessionViewportController,
} from "../services/sessionReturn";
import { useSessionStream, type ExchangeSelectionLike, type TimelineItem } from "../hooks/useSessionStream";
import { sessionService, isSubagentBackgroundTask, isSubagentOwnedBackgroundTask, type BackgroundTask, type CompactNotice, type TaskItem, type TaskListUpdate, type TodoUpdate } from "../services/session";
import { formatLineRanges } from "../services/codeLineSelection";
import { ThinkingBlock } from "./stream/ThinkingBlock";
import { ToolCallCard, renderToolIcon, type ToolCallViewCache } from "./stream/ToolCallCard";
import { AgentIcon } from "./AgentIcon";
import { InlineTokenText } from "./InlineTokenText";
import {
  basename,
  extractUploadAttachments,
  stripImageAttachmentTokens,
  stripUploadAttachmentTokens,
  type UploadAttachment,
} from "./inlineTokenModel";
import { MarkdownViewer } from "./MarkdownViewer";
import { fetchProofProtectedBlob } from "../services/file";
import type { ExchangeAux, RelatedFile, RelatedWorktree, TokenUsage, ToolCall } from "../services/session";
import { savePrompt } from "../services/prompts";
import { reportError } from "../services/error";
import { copyText } from "../services/clipboard";
import type { AgentStatus } from "../services/agents";
import { ContextBreakdownModal } from "./ContextBreakdownModal";
import { formatTurnTokens, type ContextBreakdown } from "../services/sessionMetrics";
import { useI18n, type Locale } from "../i18n";
import { formatSessionDuration } from "../services/sessionDuration";
import { DEFAULT_REPLY_INFO_PREFERENCES, useReplyInfoPreferences } from "../services/replyInfoPreferences";
import { ReplyInfoMenu } from "./ReplyInfoMenu";
import { ForkSessionButton } from "./ForkSessionButton";
import { SessionHeader, type SessionHeaderActions } from "./SessionHeader";
import { SessionContentSearchBar } from "./SessionContentSearchBar";
import {
  SESSION_SEARCH_HIT_ACTIVE_CLASS,
  SESSION_SEARCH_HIT_CLASS,
  SearchHighlightedText,
  compileSessionSearchMatcher,
  type ActiveSearchHighlightMatch,
  type SessionSearchOptions,
} from "./SearchHighlight";
import {
  clusterSessionSearchScrollbarTicks,
  computeProseMatchOccurrence,
  normalizeCompactSummary,
  parseLegacyCompactSummary,
  resolveSessionSearchIndexFromAnchor,
  searchSessionTimeline,
  sessionSearchMatchKey,
  type SessionSearchAnchorPosition,
  type SessionSearchMatch,
  type SessionSearchScrollbarTick,
} from "./sessionSearch";
import { resolveSessionWorktreeBadge, type WorktreeLookupItem } from "../services/sessionWorktree";
import {
  getLastFocusRegion,
  isFocusRegionTrackingInstalled,
} from "../services/focusRegion";
import { groupBTWItemsByAnchor, type BTWSessionListItem } from "../services/btw";
import { BTWInlineCard } from "./BTWInlineCard";

type SessionItem = {
  key?: string;
  session_key?: string;
  type?: string;
  name?: string;
  agent?: string;
  context_window?: {
    totalTokens: number;
    modelContextWindow: number;
    breakdown?: ContextBreakdown;
  };
  search_seq?: number;
  scope?: string;
  purpose?: string;
  exchanges?: Array<{
    seq?: number;
    role?: string;
    agent?: string;
    model?: string;
    model_display_name?: string;
    effort?: string;
    fast_service?: string;
    content?: string;
    selection?: ExchangeSelectionLike;
    timestamp?: string;
    context_window?: {
      totalTokens: number;
      modelContextWindow: number;
      breakdown?: ContextBreakdown;
    };
    token_usage?: TokenUsage;
  }>;
  closed_at?: string;
  source?: string;
  source_type?: string;
  supports_steer?: boolean;
  parent_session_key?: string;
  related_files?: RelatedFile[];
  related_worktree?: RelatedWorktree | null;
  exchange_aux?: Record<string, ExchangeAux[]>;
};

type SessionViewerProps = SessionHeaderActions & {
  session: SessionItem | null;
  loading?: boolean;
  slashCommandResult?: {
    sessionKey?: string;
    command: string;
    content: string;
    status: "running" | "complete" | "failed";
    error?: string;
    loginNotice?: {
      status?: string;
      loginId?: string;
      verificationUrl?: string;
      userCode?: string;
      error?: string;
      authMode?: string;
      planType?: string;
    };
  } | null;
  rootId?: string | null;
  rootPath?: string | null;
  worktreeItems?: ReadonlyArray<WorktreeLookupItem>;
  interactionMode?: "main" | "drawer";
  targetSeq?: number;
  onFileClick?: (file: RelatedFile & { name?: string }) => void;
  onFileLinkClick?: (path: string) => void;
  onRootClick?: (rootId: string) => void;
  onWorktreeClick?: (worktreePath: string) => void;
  onRemoveRelatedFile?: (path: string, head?: string, repoPath?: string, repoKind?: string) => void;
  onAskUserAnswer?: (input: {
    rootId: string;
    sessionKey: string;
    agent?: string;
    toolUseId: string;
    answers: Record<string, string>;
  }) => boolean | void | Promise<boolean | void>;
  onEditUserMessage?: (content: string) => void;
  onForkAgentMessage?: (seq: number, independent: boolean) => void | Promise<void>;
  onCancelCurrentTurn?: (sessionKey: string, rootId?: string | null) => void | Promise<void>;
  onCancelPendingSteer?: (steer: {
    id?: string;
    requestId?: string;
    queueId?: string;
  }) => void;
  supportsBTW?: boolean;
  btwItems?: BTWSessionListItem[];
  onStartBTWFromMessage?: (seq: number, quote?: string) => void;
  onOpenBTWDrawer?: (sessionKey: string) => void;
  onOpenBTWSession?: (sessionKey: string) => void;
  onMergeBTWToMain?: (sessionKey: string) => void;
  onDeleteBTW?: (sessionKey: string) => void;
  targetSeqRequestKey?: string | number;
  agents?: AgentStatus[];
  composerOverlayInset?: number;
  viewportControllerRef?: React.MutableRefObject<SessionViewportController | null>;
  pendingViewportRestore?: PendingSessionViewportRestore | null;
  onViewportRestoreApplied?: (nonce: number) => void;
  locateToolCallRequest?: {
    sessionKey?: string;
    callId?: string;
    taskId?: string;
    token: number;
  } | null;
  onLocateToolCallHandled?: (token: number) => void;
  onOpenSubagentBackgroundTask?: (task: Partial<BackgroundTask>) => void;
};

type AskUserQuestionOption = {
  label?: string;
  description?: string;
};

type AskUserQuestionItem = {
  question?: string;
  header?: string;
  options?: AskUserQuestionOption[];
  multiSelect?: boolean;
};

type AskUserQuestionDraft = {
  selected: string[];
  custom: string;
};

type SessionSearchClickAnchor = {
  itemIndex: number;
  position: "before" | "inside" | "after";
  rowTextOffset: number | null;
  rowOffsetX: number;
  rowOffsetY: number;
  clickedMarkIndexInRow: number | null;
  querySignature: string;
  pendingStep: boolean;
};

function isScrollableOverflow(value: string): boolean {
  return value === "auto" || value === "scroll" || value === "overlay";
}

function getSearchMatchRect(mark: HTMLElement): DOMRect {
  const rects = mark.getClientRects();
  if (rects.length > 0 && (rects[0].width > 0 || rects[0].height > 0)) {
    return rects[0];
  }
  return mark.getBoundingClientRect();
}

function isSearchMatchVisibleInContainer(
  mark: HTMLElement,
  container: HTMLElement,
): boolean {
  const markRect = getSearchMatchRect(mark);
  const containerRect = container.getBoundingClientRect();
  const fitsContainerY =
    markRect.height <= containerRect.height
      ? markRect.top >= containerRect.top - 1 &&
        markRect.bottom <= containerRect.bottom + 1
      : markRect.top <= containerRect.top + 1 &&
        markRect.bottom >= containerRect.bottom - 1;
  if (!fitsContainerY) {
    return false;
  }
  for (
    let node = mark.parentElement;
    node && node !== container;
    node = node.parentElement
  ) {
    const canScrollY = node.scrollHeight > node.clientHeight + 1;
    const canScrollX = node.scrollWidth > node.clientWidth + 1;
    if (!canScrollY && !canScrollX) continue;
    const style = window.getComputedStyle(node);
    const scrollY = canScrollY && isScrollableOverflow(style.overflowY);
    const scrollX = canScrollX && isScrollableOverflow(style.overflowX);
    if (!scrollY && !scrollX) continue;
    const nodeRect = node.getBoundingClientRect();
    if (scrollY) {
      const fitsY =
        markRect.height <= nodeRect.height
          ? markRect.top >= nodeRect.top - 1 &&
            markRect.bottom <= nodeRect.bottom + 1
          : markRect.top <= nodeRect.top + 1 &&
            markRect.bottom >= nodeRect.bottom - 1;
      if (!fitsY) {
        return false;
      }
    }
    if (scrollX) {
      const fitsX =
        markRect.width <= nodeRect.width
          ? markRect.left >= nodeRect.left - 1 &&
            markRect.right <= nodeRect.right + 1
          : markRect.left <= nodeRect.left + 1 &&
            markRect.right >= nodeRect.right - 1;
      if (!fitsX) {
        return false;
      }
    }
  }
  return true;
}

function getCaretPointInRow(
  clientX: number,
  clientY: number,
  row: HTMLElement,
): { node: Node; offset: number } | null {
  const doc = document as Document & {
    caretPositionFromPoint?: (
      x: number,
      y: number,
    ) => { offsetNode: Node; offset: number } | null;
    caretRangeFromPoint?: (x: number, y: number) => Range | null;
  };
  if (clientX !== 0 || clientY !== 0) {
    if (typeof doc.caretPositionFromPoint === "function") {
      const pos = doc.caretPositionFromPoint(clientX, clientY);
      if (pos?.offsetNode && row.contains(pos.offsetNode)) {
        return { node: pos.offsetNode, offset: pos.offset };
      }
    }
    if (typeof doc.caretRangeFromPoint === "function") {
      const range = doc.caretRangeFromPoint(clientX, clientY);
      if (range?.startContainer && row.contains(range.startContainer)) {
        return { node: range.startContainer, offset: range.startOffset };
      }
    }
  }
  const sel = window.getSelection?.();
  if (sel && sel.rangeCount > 0) {
    const range = sel.getRangeAt(0);
    if (range.startContainer && row.contains(range.startContainer)) {
      return { node: range.startContainer, offset: range.startOffset };
    }
  }
  return null;
}

function computeTextOffsetInRow(
  row: HTMLElement,
  targetNode: Node,
  targetOffset: number,
): number | null {
  if (!row.contains(targetNode)) {
    return null;
  }
  if (targetNode.nodeType === Node.TEXT_NODE) {
    const walker = document.createTreeWalker(row, NodeFilter.SHOW_TEXT);
    let offset = 0;
    let current = walker.nextNode();
    while (current) {
      if (current === targetNode) {
        const textLen = current.nodeValue?.length ?? 0;
        return offset + Math.max(0, Math.min(textLen, targetOffset));
      }
      offset += current.nodeValue?.length ?? 0;
      current = walker.nextNode();
    }
    return null;
  }
  try {
    const range = document.createRange();
    range.setStart(row, 0);
    range.setEnd(targetNode, targetOffset);
    return range.toString().length;
  } catch {
    return null;
  }
}

function collectRowMarkTextRanges(
  row: HTMLElement,
  marks: ReadonlyArray<HTMLElement>,
): Map<HTMLElement, { start: number; end: number }> {
  const markSet = new Set(marks);
  const ranges = new Map<HTMLElement, { start: number; end: number }>();
  const walker = document.createTreeWalker(row, NodeFilter.SHOW_TEXT);
  let offset = 0;
  let current = walker.nextNode();
  while (current) {
    const textLen = current.nodeValue?.length ?? 0;
    const mark = current.parentElement?.closest<HTMLElement>(
      `mark.${SESSION_SEARCH_HIT_CLASS}`,
    );
    if (mark && markSet.has(mark)) {
      const existing = ranges.get(mark);
      if (existing) {
        existing.end = offset + textLen;
      } else {
        ranges.set(mark, { start: offset, end: offset + textLen });
      }
    }
    offset += textLen;
    current = walker.nextNode();
  }
  return ranges;
}

function computeInsideRowSearchSplit(params: {
  row: HTMLElement | null;
  item: TimelineItem | undefined;
  itemMatches: ReadonlyArray<SessionSearchMatch>;
  anchor: SessionSearchClickAnchor;
  query: string;
  querySignature: string;
  options: SessionSearchOptions;
  includeContaining: boolean;
}): { lastBeforeOffset: number; firstAfterOffset: number } | undefined {
  const {
    row,
    item,
    itemMatches,
    anchor,
    query,
    querySignature,
    options,
    includeContaining,
  } = params;
  if (!row || itemMatches.length === 0) {
    return undefined;
  }
  const marks = Array.from(
    row.querySelectorAll<HTMLElement>(`mark.${SESSION_SEARCH_HIT_CLASS}`),
  );
  if (marks.length === 0) {
    return undefined;
  }

  type MarkRelation = "before" | "containing" | "after";
  const markRelations: MarkRelation[] = new Array(marks.length);
  if (
    anchor.clickedMarkIndexInRow !== null &&
    anchor.querySignature === querySignature &&
    anchor.clickedMarkIndexInRow >= 0 &&
    anchor.clickedMarkIndexInRow < marks.length
  ) {
    for (let k = 0; k < marks.length; k += 1) {
      if (k < anchor.clickedMarkIndexInRow) markRelations[k] = "before";
      else if (k === anchor.clickedMarkIndexInRow) markRelations[k] = "containing";
      else markRelations[k] = "after";
    }
  } else if (anchor.rowTextOffset !== null) {
    const ranges = collectRowMarkTextRanges(row, marks);
    for (let k = 0; k < marks.length; k += 1) {
      const range = ranges.get(marks[k]);
      if (!range) {
        markRelations[k] = "after";
      } else if (range.end <= anchor.rowTextOffset) {
        markRelations[k] = "before";
      } else if (range.start >= anchor.rowTextOffset) {
        markRelations[k] = "after";
      } else {
        markRelations[k] = "containing";
      }
    }
  } else {
    const rowRect = row.getBoundingClientRect();
    for (let k = 0; k < marks.length; k += 1) {
      const markRect = getSearchMatchRect(marks[k]);
      const relY = markRect.top + markRect.height / 2 - rowRect.top;
      const relX = markRect.left + markRect.width / 2 - rowRect.left;
      const lineTol = Math.max(markRect.height * 0.6, 8);
      if (relY < anchor.rowOffsetY - lineTol) {
        markRelations[k] = "before";
      } else if (relY > anchor.rowOffsetY + lineTol) {
        markRelations[k] = "after";
      } else if (relX < anchor.rowOffsetX) {
        markRelations[k] = "before";
      } else {
        markRelations[k] = "after";
      }
    }
  }

  let lastBeforeOffset = -1;
  let firstAfterOffset = itemMatches.length;
  const isAfterCandidate = (rel: MarkRelation) =>
    rel === "after" || (includeContaining && rel === "containing");

  if (marks.length === itemMatches.length) {
    for (let i = 0; i < itemMatches.length; i += 1) {
      if (markRelations[i] === "before") {
        lastBeforeOffset = i;
      } else if (
        firstAfterOffset === itemMatches.length &&
        isAfterCandidate(markRelations[i])
      ) {
        firstAfterOffset = i;
      }
    }
    return { lastBeforeOffset, firstAfterOffset };
  }

  if (item && (item.type === "assistant_text" || item.type === "plan")) {
    const sourceText =
      item.type === "plan" ? item.planUpdate?.content || "" : item.content || "";
    for (let i = 0; i < itemMatches.length; i += 1) {
      const match = itemMatches[i];
      const occ =
        match.field === "content"
          ? computeProseMatchOccurrence(sourceText, query, match.start, options)
          : -1;
      if (occ < 0 || occ >= markRelations.length) {
        continue;
      }
      if (markRelations[occ] === "before") {
        lastBeforeOffset = i;
      } else if (
        firstAfterOffset === itemMatches.length &&
        isAfterCandidate(markRelations[occ])
      ) {
        firstAfterOffset = i;
      }
    }
    return { lastBeforeOffset, firstAfterOffset };
  }

  const limit = Math.min(marks.length, itemMatches.length);
  for (let i = 0; i < limit; i += 1) {
    if (markRelations[i] === "before") {
      lastBeforeOffset = i;
    } else if (
      firstAfterOffset === itemMatches.length &&
      isAfterCandidate(markRelations[i])
    ) {
      firstAfterOffset = i;
    }
  }
  if (marks.length < itemMatches.length && firstAfterOffset === itemMatches.length) {
    firstAfterOffset = marks.length;
  }
  return { lastBeforeOffset, firstAfterOffset };
}

function AttachmentImage({
  rootId,
  path,
  name,
}: {
  rootId: string;
  path: string;
  name: string;
}) {
  const [url, setURL] = useState("");

  useEffect(() => {
    let cancelled = false;
    let objectURL = "";
    async function run() {
      try {
        const blob = await fetchProofProtectedBlob({ rootId, path });
        if (cancelled) return;
        objectURL = URL.createObjectURL(blob);
        setURL(objectURL);
      } catch {
        if (!cancelled) {
          setURL("");
        }
      }
    }
    if (rootId && path) {
      void run();
    }
    return () => {
      cancelled = true;
      if (objectURL) {
        URL.revokeObjectURL(objectURL);
      }
    };
  }, [rootId, path]);

  return (
    <img
      src={url}
      alt={name}
      style={{
        display: "block",
        width: "100%",
        maxHeight: "220px",
        objectFit: "cover",
        background: "rgba(15,23,42,0.06)",
      }}
    />
  );
}

function formatContextWindowPercent(contextWindow?: {
  totalTokens: number;
  modelContextWindow: number;
}) {
  const usedTokens = Math.max(0, Number(contextWindow?.totalTokens || 0));
  const modelContextWindow = Math.max(
    0,
    Number(contextWindow?.modelContextWindow || 0),
  );
  if (!usedTokens || !modelContextWindow) {
    return null;
  }
  const usedRatio = Math.max(0, Math.min(1, usedTokens / modelContextWindow));
  return {
    usedTokens,
    usedRatio,
    percent: Math.round(usedRatio * 100),
  };
}

function formatCompactTokenCount(value: number) {
  if (!Number.isFinite(value) || value <= 0) {
    return "0";
  }
  if (value >= 1_000_000) {
    return `${Math.round(value / 1_000_000)}M`;
  }
  if (value >= 1_000) {
    return `${Math.round(value / 1_000)}K`;
  }
  return String(Math.round(value));
}

function formatTurnTokenCount(value: number) {
  const tokens = Math.max(0, Number(value || 0));
  const compact = (amount: number, suffix: string) => {
    const digits = amount >= 100 ? 0 : amount >= 10 ? 1 : 2;
    return `${Number(amount.toFixed(digits))}${suffix}`;
  };
  if (tokens >= 1_000_000) {
    return compact(tokens / 1_000_000, "m");
  }
  if (tokens >= 1_000) {
    return compact(tokens / 1_000, "k");
  }
  return String(Math.round(tokens));
}

function TurnTokenUsage({ usage, totalUsage }: { usage?: TokenUsage; totalUsage: TokenUsage }) {
  if (!usage) {
    return null;
  }
  const inputTokens = Math.max(0, Number(usage.inputTokens || 0));
  const outputTokens = Math.max(0, Number(usage.outputTokens || 0));
  if (!inputTokens && !outputTokens) {
    return null;
  }
  const cacheReadReported = Number.isFinite(usage.cacheReadTokens);
  const cacheReadTokens = Math.max(0, Number(usage.cacheReadTokens || 0));
  const hitPercent = inputTokens > 0 && cacheReadReported
    ? Math.round(Math.min(1, cacheReadTokens / inputTokens) * 100)
    : null;
  const cacheLabel = hitPercent === null ? "—" : `${hitPercent}%`;
  return (
    <span
      title={`${inputTokens}(♻${cacheLabel}·Σ${totalUsage.inputTokens})→${outputTokens}(Σ${totalUsage.outputTokens})`}
      style={{
        display: "inline-flex",
        alignItems: "baseline",
        flexWrap: "wrap",
        minWidth: 0,
        fontVariantNumeric: "tabular-nums",
      }}
    >
      <span>{formatTurnTokenCount(inputTokens)}</span>
      <span>
        {`(♻${cacheLabel}·Σ${formatTurnTokenCount(totalUsage.inputTokens)})`}
      </span>
      <span>→</span>
      <span>{formatTurnTokenCount(outputTokens)}</span>
      <span>{`(Σ${formatTurnTokenCount(totalUsage.outputTokens)})`}</span>
    </span>
  );
}

function modelDisplayName(
  agents: AgentStatus[] | undefined,
  agentName?: string,
  modelID?: string,
): string {
  const model = `${modelID || ""}`.trim();
  if (!model) {
    return "";
  }
  const agent = (agents || []).find(
    (item) => item.name === `${agentName || ""}`.trim(),
  );
  const match = (agent?.models || []).find((item) => item.id === model);
  return `${match?.name || ""}`.trim() || model;
}

function formatAssistantExchangeMeta(
  item: TimelineItem,
  agents?: AgentStatus[],
): string {
  if (item.type !== "assistant_text") {
    return "";
  }
  const parts = [
    `${item.modelDisplayName || ""}`.trim() ||
      modelDisplayName(agents, item.agent, item.model),
    item.effort,
  ]
    .map((value) => `${value || ""}`.trim())
    .filter(Boolean);
  if (`${item.fastService || ""}`.trim().toLowerCase() === "on") {
    parts.push("fast");
  }
  return parts.join("·").replace(/\s+/g, "");
}

function ContextWindowBadge({
  contextWindow,
  modelLabel,
}: {
  contextWindow?: {
    totalTokens: number;
    modelContextWindow: number;
    breakdown?: ContextBreakdown;
  };
  modelLabel?: string;
}) {
  const [open, setOpen] = useState(false);
  const metrics = formatContextWindowPercent(contextWindow);
  const usedTokens = Math.max(0, Number(contextWindow?.totalTokens || 0));
  const breakdown =
    contextWindow?.breakdown && contextWindow.breakdown.categories.length > 0
      ? contextWindow.breakdown
      : undefined;
  if (!metrics && !usedTokens) {
    return null;
  }
  const hue = !metrics
    ? "var(--text-secondary)"
    : metrics.percent >= 90
      ? "#dc2626"
      : metrics.percent >= 75
        ? "#ea580c"
        : "#0f766e";
  const label = metrics
    ? `Context Window ${metrics.percent}% used (${metrics.usedTokens}/${contextWindow?.modelContextWindow} used)`
    : `Context used ${formatCompactTokenCount(usedTokens)} (model window not reported yet)`;
  const content = metrics ? (
    <>
      <span>{metrics.percent}%</span>
      <span>&middot;used</span>
      <span>
        {`(${formatCompactTokenCount(metrics.usedTokens)}/${formatCompactTokenCount(
          contextWindow?.modelContextWindow || 0,
        )})`}
      </span>
    </>
  ) : (
    <span>{formatCompactTokenCount(usedTokens)}</span>
  );
  const baseStyle: React.CSSProperties = {
    display: "inline-flex",
    alignItems: "center",
    justifyContent: "center",
    flexWrap: "wrap",
    minWidth: 0,
    color: hue,
    lineHeight: 1.1,
    fontSize: "10px",
    fontWeight: 700,
    letterSpacing: "0.01em",
    fontVariantNumeric: "tabular-nums",
    overflowWrap: "anywhere",
  };
  if (breakdown) {
    return (
      <>
        <button
          type="button"
          title={label}
          aria-haspopup="dialog"
          aria-expanded={open}
          onClick={() => setOpen(true)}
          style={{
            ...baseStyle,
            border: "none",
            background: "transparent",
            padding: 0,
            cursor: "pointer",
            textDecoration: "underline dotted",
            textUnderlineOffset: "2px",
          }}
        >
          {content}
        </button>
        <ContextBreakdownModal
          open={open}
          onClose={() => setOpen(false)}
          breakdown={breakdown}
          totalTokens={contextWindow?.totalTokens}
          modelContextWindow={contextWindow?.modelContextWindow}
          modelLabel={modelLabel}
        />
      </>
    );
  }
  return (
    <span title={label} style={baseStyle}>
      {content}
    </span>
  );
}

const formatTime = (isoString: string | undefined, locale: Locale) => {
  if (!isoString) return "";
  try {
    const date = new Date(isoString);
    const now = new Date();
    const isToday = date.toDateString() === now.toDateString();
    const isThisYear = date.getFullYear() === now.getFullYear();
    const timeStr = date.toLocaleTimeString(locale, {
      hour: "2-digit",
      minute: "2-digit",
      hour12: false,
    });
    if (isToday) return timeStr;
    const month = (date.getMonth() + 1).toString().padStart(2, "0");
    const day = date.getDate().toString().padStart(2, "0");
    if (isThisYear) return `${month}-${day} ${timeStr}`;
    return `${date.getFullYear()}-${month}-${day} ${timeStr}`;
  } catch {
    return "";
  }
};

export const formatToolCallFallbackResult = (toolCall: Partial<ToolCall>): string => {
  const kind = (toolCall.kind || "").toLowerCase();
  if (kind === "read") return "";
  const rawOutput = toolCall.meta?.output;
  if (typeof rawOutput === "string" && rawOutput.trim() !== "")
    return rawOutput;
  const rawInput = toolCall.meta?.input;
  if (typeof rawInput === "string" && rawInput.trim() !== "") {
    const todoMarkdown = formatTodoToolCallInput(rawInput);
    if (todoMarkdown) return todoMarkdown;
    return rawInput;
  }
  return "";
};

const formatTodoToolCallInput = (rawInput: string): string => {
  try {
    const parsed = JSON.parse(rawInput) as {
      todos?: Array<{
        content?: string;
        status?: string;
        activeForm?: string;
      }>;
    };
    if (!Array.isArray(parsed?.todos) || parsed.todos.length === 0) {
      return "";
    }
    const lines = parsed.todos
      .map((todo) => {
        const content = `${todo?.content || ""}`.trim();
        const activeForm = `${todo?.activeForm || ""}`.trim();
        const status = `${todo?.status || ""}`.trim().toLowerCase();
        if (status === "completed") {
          const label = content || activeForm;
          return label ? `- [x] ${label}` : "";
        }
        if (status === "in_progress") {
          const label = activeForm || content;
          return label ? `- [ ] ${label} _(in progress)_` : "";
        }
        const label = content || activeForm;
        return label ? `- [ ] ${label}` : "";
      })
      .filter(Boolean);
    return lines.join("\n");
  } catch {
    return "";
  }
};

function isAuxiliaryTimelineItem(item: TimelineItem | null): boolean {
  return (
    item?.type === "tool" ||
    item?.type === "thought" ||
    item?.type === "todo" ||
    item?.type === "tasks" ||
    item?.type === "plan" ||
    item?.type === "compact"
  );
}

function PlanUpdateCard({
  content,
  rootId,
  onFileClick,
  highlightQuery,
  highlightOptions,
  highlightActive,
  highlightActiveOccurrence,
}: {
  content: string;
  rootId?: string | null;
  onFileClick?: (path: string) => void;
  highlightQuery?: string;
  highlightOptions?: SessionSearchOptions;
  highlightActive?: boolean;
  highlightActiveOccurrence?: number;
}) {
  return (
    <div
      style={{
        width: "100%",
        minWidth: 0,
        borderRadius: "10px",
        border: "1px solid rgba(59, 130, 246, 0.24)",
        background: "linear-gradient(180deg, rgba(59, 130, 246, 0.08), rgba(59, 130, 246, 0.03))",
        overflow: "hidden",
      }}
    >
      <div
        style={{
          padding: "6px 8px",
          fontSize: "12px",
          fontWeight: 600,
          color: "var(--text-primary)",
          borderBottom: "1px solid var(--border-color)",
        }}
      >
        Plan
      </div>
      <div style={{ padding: "10px" }}>
        <MarkdownViewer
          content={content || ""}
          root={rootId || undefined}
          onFileClick={onFileClick}
          highlightQuery={highlightQuery}
          highlightOptions={highlightOptions}
          highlightActive={highlightActive}
          highlightActiveOccurrence={highlightActiveOccurrence}
        />
      </div>
    </div>
  );
}

function formatCompactDurationMs(durationMs?: number): string {
  const ms = Math.max(0, Number(durationMs) || 0);
  if (ms <= 0) return "";
  if (ms < 1000) return `${Math.round(ms)}ms`;
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)}s`;
  const mins = Math.floor(ms / 60_000);
  const secs = Math.round((ms % 60_000) / 1000);
  return secs > 0 ? `${mins}m ${secs}s` : `${mins}m`;
}

function formatCompactPercentReduction(preTokens: number, postTokens: number): string {
  if (preTokens <= 0 || postTokens <= 0 || postTokens >= preTokens) return "";
  const pct = ((preTokens - postTokens) / preTokens) * 100;
  const rounded = pct >= 99.95 ? 99.9 : Number(pct.toFixed(1));
  return `-${rounded}%`;
}

function CompactNoticeCard({
  notice,
  status,
  summary,
  rootId,
  onFileClick,
  revealToken,
  highlightQuery,
  highlightOptions,
  highlightActive,
  highlightActiveMatch,
}: {
  notice?: CompactNotice;
  status?: string;
  summary?: string;
  rootId?: string | null;
  onFileClick?: (path: string) => void;
  revealToken?: number;
  highlightQuery?: string;
  highlightOptions?: SessionSearchOptions;
  highlightActive?: boolean;
  highlightActiveMatch?: ActiveSearchHighlightMatch;
}) {
  const [expanded, setExpanded] = useState(false);
  const lastRevealTokenRef = useRef<number>(0);
  const resolved = useMemo(() => {
    const rawStatus = `${notice?.status || status || ""}`.trim().toLowerCase();
    const rawSummary = normalizeCompactSummary(notice?.summary ?? summary);
    const legacy = parseLegacyCompactSummary(rawSummary);
    let trigger = `${notice?.trigger || ""}`.trim().toLowerCase();
    if (!trigger && (rawStatus === "manual" || rawStatus === "auto")) {
      trigger = rawStatus;
    }
    if (!trigger && legacy.trigger) {
      trigger = legacy.trigger;
    }
    const preTokens = Math.max(0, Number(notice?.preTokens || legacy.preTokens || 0));
    const postTokens = Math.max(0, Number(notice?.postTokens || 0));
    const durationMs = Math.max(0, Number(notice?.durationMs || 0));
    const cumulativeDroppedTokens = Math.max(0, Number(notice?.cumulativeDroppedTokens || 0));
    const preservedMessages = Math.max(0, Number(notice?.preservedMessages || 0));
    const fileReferences = Array.isArray(notice?.fileReferences)
      ? notice.fileReferences.map((item) => `${item || ""}`.trim()).filter(Boolean)
      : [];
    const instructions = `${notice?.instructions || ""}`.trim();
    const error = `${notice?.error || ""}`.trim();
    const cleanedSummary = legacy.isLegacyOnly ? "" : rawSummary;

    const label =
      rawStatus === "running"
        ? "Compacting context"
        : rawStatus === "error" || rawStatus === "failed"
          ? "Context compaction failed"
          : "Context compacted";
    const isError = rawStatus === "error" || rawStatus === "failed";

    const reductionPct = formatCompactPercentReduction(preTokens, postTokens);
    const headerTokenText =
      preTokens > 0 && postTokens > 0
        ? `${formatTurnTokens(preTokens)} → ${formatTurnTokens(postTokens)}${reductionPct ? ` (${reductionPct})` : ""}`
        : preTokens > 0
          ? formatTurnTokens(preTokens)
          : postTokens > 0
            ? `→ ${formatTurnTokens(postTokens)}`
            : "";
    const durationText = formatCompactDurationMs(durationMs);

    const hasMetadata = Boolean(
      trigger ||
        preTokens > 0 ||
        postTokens > 0 ||
        durationMs > 0 ||
        cumulativeDroppedTokens > 0 ||
        preservedMessages > 0 ||
        instructions,
    );
    const hasDetails = Boolean(
      cleanedSummary || error || fileReferences.length > 0 || hasMetadata,
    );

    return {
      label,
      isError,
      trigger,
      preTokens,
      postTokens,
      durationMs,
      durationText,
      reductionPct,
      headerTokenText,
      cumulativeDroppedTokens,
      preservedMessages,
      fileReferences,
      instructions,
      error,
      cleanedSummary,
      hasMetadata,
      hasDetails,
    };
  }, [notice, status, summary]);

  useEffect(() => {
    if (!revealToken || revealToken === lastRevealTokenRef.current) {
      return;
    }
    lastRevealTokenRef.current = revealToken;
    if (resolved.hasDetails && !expanded) {
      setExpanded(true);
    }
  }, [revealToken, resolved.hasDetails, expanded]);

  const summaryProseOccurrence = useMemo(() => {
    if (
      !highlightActive ||
      !highlightQuery ||
      !resolved.cleanedSummary ||
      highlightActiveMatch?.field !== "content"
    ) {
      return undefined;
    }
    return computeProseMatchOccurrence(
      resolved.cleanedSummary,
      highlightQuery,
      highlightActiveMatch.start,
      highlightOptions,
    );
  }, [
    highlightActive,
    highlightActiveMatch,
    highlightOptions,
    highlightQuery,
    resolved.cleanedSummary,
  ]);

  const savedTokens =
    resolved.preTokens > 0 && resolved.postTokens > 0 && resolved.preTokens > resolved.postTokens
      ? resolved.preTokens - resolved.postTokens
      : 0;

  const compactFileFieldIndices = useMemo(() => {
    const seenTexts = new Set<string>();
    if (resolved.label) seenTexts.add(resolved.label);
    if (resolved.error) seenTexts.add(resolved.error);
    if (resolved.instructions) seenTexts.add(resolved.instructions);
    let nextFileFieldIndex = 0;
    return resolved.fileReferences.map((filePath) => {
      if (!filePath || seenTexts.has(filePath)) {
        return -1;
      }
      seenTexts.add(filePath);
      const current = nextFileFieldIndex;
      nextFileFieldIndex += 1;
      return current;
    });
  }, [resolved.error, resolved.fileReferences, resolved.instructions, resolved.label]);

  return (
    <div
      style={{
        width: "100%",
        minWidth: 0,
        borderRadius: "10px",
        border: resolved.isError
          ? "1px solid rgba(239, 68, 68, 0.35)"
          : "1px solid rgba(148, 163, 184, 0.28)",
        background: resolved.isError
          ? "rgba(239, 68, 68, 0.06)"
          : "rgba(148, 163, 184, 0.08)",
        color: "var(--text-secondary)",
        fontSize: "12px",
        overflow: "hidden",
      }}
    >
      <button
        type="button"
        disabled={!resolved.hasDetails}
        aria-expanded={resolved.hasDetails ? expanded : undefined}
        onClick={resolved.hasDetails ? () => setExpanded((prev) => !prev) : undefined}
        style={{
          width: "100%",
          display: "flex",
          alignItems: "center",
          justifyContent: "space-between",
          gap: "8px",
          padding: "7px 10px",
          background: "transparent",
          border: "none",
          cursor: resolved.hasDetails ? "pointer" : "default",
          textAlign: "left",
          color: "var(--text-primary)",
          fontSize: "12px",
          fontWeight: 600,
        }}
      >
        <span
          style={{
            display: "inline-flex",
            alignItems: "center",
            gap: "6px",
            minWidth: 0,
            flexWrap: "wrap",
          }}
        >
          <span>🗜️</span>
          <span>
            <SearchHighlightedText
              text={resolved.label}
              query={highlightQuery}
              options={highlightOptions}
              active={Boolean(highlightActive && highlightActiveMatch?.field === "label")}
              activeOccurrence={
                highlightActive && highlightActiveMatch?.field === "label"
                  ? highlightActiveMatch.occurrence
                  : undefined
              }
            />
          </span>
          {resolved.trigger ? (
            <span
              style={{
                fontSize: "10px",
                fontWeight: 600,
                lineHeight: 1.4,
                padding: "1px 6px",
                borderRadius: "999px",
                background: "rgba(148, 163, 184, 0.18)",
                color: "var(--text-secondary)",
                textTransform: "lowercase",
              }}
            >
              {resolved.trigger}
            </span>
          ) : null}
        </span>
        <span
          style={{
            flexShrink: 0,
            display: "inline-flex",
            alignItems: "center",
            gap: "8px",
            color: "var(--text-secondary)",
            fontSize: "11px",
            fontWeight: 500,
          }}
        >
          {resolved.headerTokenText ? (
            <span style={{ fontVariantNumeric: "tabular-nums" }}>{resolved.headerTokenText}</span>
          ) : null}
          {resolved.headerTokenText && resolved.durationText ? (
            <span style={{ opacity: 0.55 }}>·</span>
          ) : null}
          {resolved.durationText ? (
            <span style={{ fontVariantNumeric: "tabular-nums" }}>{resolved.durationText}</span>
          ) : null}
          {resolved.hasDetails ? (
            <span
              style={{
                display: "inline-flex",
                alignItems: "center",
                transform: expanded ? "rotate(90deg)" : "rotate(0deg)",
                transition: "transform 0.2s",
              }}
            >
              <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.25" strokeLinecap="round" strokeLinejoin="round">
                <polyline points="9 18 15 12 9 6" />
              </svg>
            </span>
          ) : null}
        </span>
      </button>
      {resolved.hasDetails && expanded ? (
        <div
          style={{
            borderTop: "1px solid rgba(148, 163, 184, 0.22)",
            padding: "10px",
            maxHeight: "420px",
            overflowY: "auto",
            fontSize: "13px",
            display: "flex",
            flexDirection: "column",
            gap: "10px",
          }}
        >
              {resolved.error ? (
            <div
              style={{
                padding: "6px 8px",
                borderRadius: "6px",
                background: "rgba(239, 68, 68, 0.1)",
                color: "var(--text-primary)",
                fontSize: "12px",
                whiteSpace: "pre-wrap",
                wordBreak: "break-word",
              }}
            >
              <SearchHighlightedText
                text={resolved.error}
                query={highlightQuery}
                options={highlightOptions}
                active={Boolean(highlightActive && highlightActiveMatch?.field === "error")}
                activeOccurrence={
                  highlightActive && highlightActiveMatch?.field === "error"
                    ? highlightActiveMatch.occurrence
                    : undefined
                }
              />
            </div>
          ) : null}
          {resolved.hasMetadata ? (
            <div
              style={{
                display: "flex",
                flexWrap: "wrap",
                gap: "6px 14px",
                fontSize: "12px",
                color: "var(--text-secondary)",
                fontVariantNumeric: "tabular-nums",
              }}
            >
              {resolved.trigger ? (
                <span>
                  <strong style={{ color: "var(--text-primary)", fontWeight: 600 }}>Trigger:</strong>{" "}
                  {resolved.trigger}
                </span>
              ) : null}
              {resolved.preTokens > 0 || resolved.postTokens > 0 ? (
                <span>
                  <strong style={{ color: "var(--text-primary)", fontWeight: 600 }}>Tokens:</strong>{" "}
                  {resolved.preTokens > 0 && resolved.postTokens > 0
                    ? `${resolved.preTokens.toLocaleString()} → ${resolved.postTokens.toLocaleString()}${
                        savedTokens > 0
                          ? ` (-${savedTokens.toLocaleString()}${resolved.reductionPct ? `, ${resolved.reductionPct}` : ""})`
                          : ""
                      }`
                    : resolved.preTokens > 0
                      ? `${resolved.preTokens.toLocaleString()} (before)`
                      : `${resolved.postTokens.toLocaleString()} (after)`}
                </span>
              ) : null}
              {resolved.durationText ? (
                <span>
                  <strong style={{ color: "var(--text-primary)", fontWeight: 600 }}>Duration:</strong>{" "}
                  {resolved.durationText}
                </span>
              ) : null}
              {resolved.cumulativeDroppedTokens > 0 ? (
                <span>
                  <strong style={{ color: "var(--text-primary)", fontWeight: 600 }}>Cumulative dropped:</strong>{" "}
                  {resolved.cumulativeDroppedTokens.toLocaleString()}
                </span>
              ) : null}
              {resolved.preservedMessages > 0 ? (
                <span>
                  <strong style={{ color: "var(--text-primary)", fontWeight: 600 }}>Preserved messages:</strong>{" "}
                  {resolved.preservedMessages}
                </span>
              ) : null}
            </div>
          ) : null}
          {resolved.instructions ? (
            <div
              style={{
                fontSize: "12px",
                color: "var(--text-secondary)",
                padding: "6px 8px",
                borderRadius: "6px",
                background: "rgba(148, 163, 184, 0.1)",
                whiteSpace: "pre-wrap",
                wordBreak: "break-word",
              }}
            >
              <strong style={{ color: "var(--text-primary)", fontWeight: 600 }}>Instructions:</strong>{" "}
              <SearchHighlightedText
                text={resolved.instructions}
                query={highlightQuery}
                options={highlightOptions}
                active={Boolean(highlightActive && highlightActiveMatch?.field === "instructions")}
                activeOccurrence={
                  highlightActive && highlightActiveMatch?.field === "instructions"
                    ? highlightActiveMatch.occurrence
                    : undefined
                }
              />
            </div>
          ) : null}
          {resolved.fileReferences.length > 0 ? (
            <div style={{ display: "flex", flexDirection: "column", gap: "4px" }}>
              <div style={{ fontSize: "11px", fontWeight: 600, color: "var(--text-secondary)" }}>
                Re-attached files ({resolved.fileReferences.length})
              </div>
              <div style={{ display: "flex", flexWrap: "wrap", gap: "4px" }}>
                {resolved.fileReferences.map((filePath, fileIdx) => {
                  const fileFieldIdx = compactFileFieldIndices[fileIdx];
                  const isFileActive = Boolean(
                    highlightActive &&
                      highlightActiveMatch?.field === "file" &&
                      fileFieldIdx >= 0 &&
                      highlightActiveMatch.fieldIndex === fileFieldIdx,
                  );
                  return (
                    <button
                      key={filePath}
                      type="button"
                      onClick={() => onFileClick?.(filePath)}
                      disabled={!onFileClick}
                      title={filePath}
                      style={{
                        fontSize: "11px",
                        lineHeight: 1.4,
                        padding: "2px 7px",
                        borderRadius: "6px",
                        border: "1px solid rgba(148, 163, 184, 0.28)",
                        background: "rgba(148, 163, 184, 0.1)",
                        color: "var(--text-primary)",
                        cursor: onFileClick ? "pointer" : "default",
                        maxWidth: "100%",
                        overflow: "hidden",
                        textOverflow: "ellipsis",
                        whiteSpace: "nowrap",
                      }}
                    >
                      <SearchHighlightedText
                        text={filePath}
                        query={highlightQuery}
                        options={highlightOptions}
                        active={isFileActive}
                        activeOccurrence={isFileActive ? highlightActiveMatch?.occurrence : undefined}
                      />
                    </button>
                  );
                })}
              </div>
            </div>
          ) : null}
          {resolved.cleanedSummary ? (
            <div
              style={{
                borderTop:
                  resolved.hasMetadata || resolved.fileReferences.length > 0 || resolved.error
                    ? "1px solid rgba(148, 163, 184, 0.18)"
                    : "none",
                paddingTop:
                  resolved.hasMetadata || resolved.fileReferences.length > 0 || resolved.error
                    ? "8px"
                    : "0",
              }}
            >
              <MarkdownViewer
                content={resolved.cleanedSummary}
                root={rootId || undefined}
                onFileClick={onFileClick}
                highlightQuery={highlightQuery}
                highlightOptions={highlightOptions}
                highlightActive={Boolean(highlightActive && highlightActiveMatch?.field === "content")}
                highlightActiveOccurrence={summaryProseOccurrence}
              />
            </div>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}

function TodoUpdateCard({
  todoUpdate,
  highlightQuery,
  highlightOptions,
  highlightActive,
  highlightActiveMatch,
}: {
  todoUpdate: TodoUpdate;
  highlightQuery?: string;
  highlightOptions?: SessionSearchOptions;
  highlightActive?: boolean;
  highlightActiveMatch?: ActiveSearchHighlightMatch;
}) {
  const items = Array.isArray(todoUpdate?.items) ? todoUpdate.items : [];
  const seenLabels = new Set<string>();
  let nextFieldIndex = 0;
  return (
    <div
      style={{
        width: "100%",
        minWidth: 0,
        borderRadius: "10px",
        border: "1px solid rgba(16, 185, 129, 0.22)",
        background:
          "linear-gradient(180deg, rgba(16, 185, 129, 0.08), rgba(16, 185, 129, 0.03))",
        overflow: "hidden",
      }}
    >
      <div
        style={{
          padding: "6px 8px",
          fontSize: "12px",
          fontWeight: 600,
          color: "var(--text-primary)",
          borderBottom: "1px solid var(--border-color)",
        }}
      >
        ✅ todos
      </div>
      <div
        style={{
          padding: "10px",
          display: "flex",
          flexDirection: "column",
          gap: "6px",
        }}
      >
        {items.map((item, index) => {
          const status = `${item?.status || ""}`.trim().toLowerCase();
          const content = `${item?.content || ""}`.trim();
          const activeForm = `${item?.activeForm || ""}`.trim();
          const label =
            status === "in_progress" && activeForm
              ? activeForm
              : content || activeForm;
          const isIndexed = Boolean(label) && !seenLabels.has(label);
          const fieldIndex = isIndexed ? nextFieldIndex++ : -1;
          if (isIndexed) {
            seenLabels.add(label);
          }
          const isRowActive =
            Boolean(highlightActive) &&
            (!highlightActiveMatch ||
              (highlightActiveMatch.field === "todo" &&
                fieldIndex === highlightActiveMatch.fieldIndex));
          const checked = status === "completed";
          const skipped = status === "skipped";
          const failed = status === "failed";
          const marker = checked ? "☑" : failed ? "✕" : "☐";
          const suffix =
            status === "in_progress"
              ? " (in progress)"
              : skipped
                ? " (skipped)"
                : failed
                  ? " (failed)"
                  : "";
          return (
            <div
              key={`${index}-${label}`}
              style={{
                fontSize: "13px",
                color: failed ? "#ef4444" : "var(--text-primary)",
                opacity: checked ? 0.78 : skipped ? 0.65 : 1,
                textDecoration: checked || skipped ? "line-through" : "none",
              }}
            >
              {marker}{" "}
              <SearchHighlightedText
                text={label}
                query={highlightQuery}
                options={highlightOptions}
                active={isRowActive}
                activeOccurrence={
                  isRowActive && highlightActiveMatch
                    ? highlightActiveMatch.occurrence
                    : undefined
                }
              />
              {suffix}
            </div>
          );
        })}
      </div>
    </div>
  );
}

function TaskListCard({
  tasksUpdate,
  highlightQuery,
  highlightOptions,
  highlightActive,
  highlightActiveMatch,
}: {
  tasksUpdate: TaskListUpdate;
  highlightQuery?: string;
  highlightOptions?: SessionSearchOptions;
  highlightActive?: boolean;
  highlightActiveMatch?: ActiveSearchHighlightMatch;
}) {
  const { t } = useI18n();
  const items = Array.isArray(tasksUpdate?.items) ? tasksUpdate.items : [];
  if (!items.length) {
    return null;
  }
  return (
    <div
      style={{
        width: "100%",
        minWidth: 0,
        borderRadius: "10px",
        border: "1px solid rgba(14, 165, 233, 0.24)",
        background:
          "linear-gradient(180deg, rgba(14, 165, 233, 0.08), rgba(14, 165, 233, 0.03))",
        overflow: "hidden",
      }}
    >
      <div
        style={{
          display: "flex",
          alignItems: "center",
          gap: "6px",
          padding: "6px 8px",
          fontSize: "12px",
          fontWeight: 600,
          color: "var(--text-primary)",
          borderBottom: "1px solid var(--border-color)",
        }}
      >
        {renderToolIcon("task")}
        {t("taskList.title")}
      </div>
      <div style={{ padding: "10px" }}>
        <TaskListRows
          items={items}
          highlightQuery={highlightQuery}
          highlightOptions={highlightOptions}
          highlightActive={highlightActive}
          highlightActiveMatch={highlightActiveMatch}
        />
      </div>
    </div>
  );
}

function TaskListRows({
  items,
  highlightQuery,
  highlightOptions,
  highlightActive,
  highlightActiveMatch,
}: {
  items: TaskItem[];
  highlightQuery?: string;
  highlightOptions?: SessionSearchOptions;
  highlightActive?: boolean;
  highlightActiveMatch?: ActiveSearchHighlightMatch;
}) {
  const { t } = useI18n();
  const seenLabels = new Set<string>();
  let nextFieldIndex = 0;
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: "10px" }}>
      {items.map((item, index) => {
        const status = `${item?.status || ""}`.trim().toLowerCase();
        const completed = status === "complete" || status === "completed" || status === "done";
        const running =
          status === "running" ||
          status === "in_progress" ||
          status === "inprogress";
        const skipped = status === "skipped";
        const failed =
          status === "failed" ||
          status === "cancelled" ||
          status === "canceled";
        const subject = `${item?.subject || ""}`.trim();
        const activeForm = `${item?.activeForm || ""}`.trim();
        const indexedLabel = running && activeForm ? activeForm : subject || activeForm;
        const isIndexed = Boolean(indexedLabel) && !seenLabels.has(indexedLabel);
        const fieldIndex = isIndexed ? nextFieldIndex++ : -1;
        if (isIndexed) {
          seenLabels.add(indexedLabel);
        }
        const isRowActive =
          Boolean(highlightActive) &&
          (!highlightActiveMatch ||
            (highlightActiveMatch.field === "task" &&
              fieldIndex === highlightActiveMatch.fieldIndex));
        const label = indexedLabel || `#${item?.id || index + 1}`;
        const statusSuffix = running
          ? t("taskList.inProgress")
          : skipped
            ? t("taskList.skipped")
            : failed
              ? t("taskList.failed")
              : "";
        return (
          <div
            key={`${item?.id || index}-${label}`}
            title={item?.description || undefined}
            style={{
              display: "flex",
              alignItems: "flex-start",
              gap: "6px",
              fontSize: "13px",
              lineHeight: 1.55,
              color: failed ? "#ef4444" : "var(--text-primary)",
              opacity: completed ? 0.75 : skipped ? 0.65 : 1,
              textDecoration: completed || skipped ? "line-through" : "none",
            }}
          >
            <span
              style={{
                flexShrink: 0,
                width: "1em",
                textAlign: "center",
                color: failed
                  ? "#b91c1c"
                  : running
                    ? "#0369a1"
                    : completed
                      ? "#15803d"
                      : "var(--text-secondary)",
              }}
            >
              {completed ? "☑" : failed ? "✕" : skipped ? "–" : running ? "◐" : "☐"}
            </span>
            <span style={{ minWidth: 0, overflowWrap: "anywhere", wordBreak: "break-word" }}>
              <SearchHighlightedText
                text={label}
                query={highlightQuery}
                options={highlightOptions}
                active={isRowActive}
                activeOccurrence={
                  isRowActive && highlightActiveMatch
                    ? highlightActiveMatch.occurrence
                    : undefined
                }
              />
              {statusSuffix ? (
                <span
                  style={{ color: failed ? "#ef4444" : "var(--text-secondary)", fontSize: "11px" }}
                >
                  {" "}
                  ({statusSuffix})
                </span>
              ) : null}
            </span>
          </div>
        );
      })}
    </div>
  );
}

function parseAskUserInput(raw: unknown): unknown {
  if (typeof raw !== "string") {
    return raw;
  }
  let text = raw.trim();
  if (!text) {
    return null;
  }
  // ACP raw inputs are persisted as fenced JSON blocks.
  const fenced = text.match(/^(?:```|~~~)[^\n]*\n([\s\S]*?)\n(?:```|~~~)\s*$/);
  if (fenced) {
    text = fenced[1].trim();
  }
  try {
    return JSON.parse(text);
  } catch {
    return null;
  }
}

function normalizeAskUserOptions(raw: unknown): AskUserQuestionOption[] {
  if (!Array.isArray(raw)) {
    return [];
  }
  const options: AskUserQuestionOption[] = [];
  for (const entry of raw) {
    if (typeof entry === "string") {
      const label = entry.trim();
      if (label) options.push({ label });
      continue;
    }
    if (!entry || typeof entry !== "object") continue;
    const record = entry as Record<string, unknown>;
    const label = String(record.label ?? record.value ?? record.name ?? "").trim();
    if (!label) continue;
    const description = String(record.description ?? "").trim();
    options.push({ label, ...(description ? { description } : {}) });
  }
  return options;
}

// Agents shape ask payloads differently: options may be plain strings, the
// multi-select flag may be snake_case. Normalize before rendering the card.
function normalizeAskUserQuestions(raw: unknown): AskUserQuestionItem[] {
  if (!Array.isArray(raw)) {
    return [];
  }
  const questions: AskUserQuestionItem[] = [];
  for (const entry of raw) {
    if (!entry || typeof entry !== "object") continue;
    const record = entry as Record<string, unknown>;
    const question = String(record.question ?? "").trim();
    const header = String(record.header ?? record.title ?? "").trim();
    if (!question && !header) continue;
    questions.push({
      ...(question ? { question } : {}),
      ...(header ? { header } : {}),
      options: normalizeAskUserOptions(record.options),
      multiSelect:
        record.multiSelect === true ||
        record.multi_select === true ||
        record.is_multi_select === true,
    });
  }
  return questions;
}

function getAskUserQuestions(toolCall: Partial<ToolCall>): AskUserQuestionItem[] {
  const direct = normalizeAskUserQuestions(toolCall.meta?.questions);
  if (direct.length > 0) {
    return direct;
  }
  const parsed = parseAskUserInput(toolCall.meta?.input);
  if (parsed && typeof parsed === "object") {
    const record = parsed as Record<string, unknown>;
    if (Array.isArray(record.questions)) {
      return normalizeAskUserQuestions(record.questions);
    }
  }
  return [];
}

function isAskUserToolCall(toolCall: Partial<ToolCall>): boolean {
  if (`${toolCall.kind || ""}`.toLowerCase() === "ask_user") {
    return getAskUserQuestions(toolCall).length > 0;
  }
  // Older ACP sessions recorded these calls as kind "other"; recover them by
  // their title so replayed transcripts still get the interactive card. The
  // title check runs first because parsing meta.input JSON for every tool
  // card on each render would be expensive.
  const title = `${toolCall.title || String(toolCall.meta?.title ?? "")}`.toLowerCase();
  if (!/(^|\b|_)(ask[_\s-]?(user|question)|request[_\s-]?user[_\s-]?input)(\b|_|$)/.test(title)) {
    return false;
  }
  return getAskUserQuestions(toolCall).length > 0;
}

function askQuestionEchoes(text: string, questions: AskUserQuestionItem[]): boolean {
  if (!text || questions.length === 0) {
    return false;
  }
  let rest = text;
  for (const question of questions) {
    const prompt = `${question.question || question.header || ""}`.trim();
    if (!prompt || !rest.includes(prompt)) {
      return false;
    }
    rest = rest.split(prompt).join(" ");
    for (const option of question.options || []) {
      const label = `${option.label || ""}`.trim();
      if (label) {
        rest = rest.split(label).join(" ");
      }
    }
  }
  // Only list markers, numbering and punctuation may remain.
  return rest.replace(/[\s\-–—•*#>()[\]{}:：，,。.；;！!？?、…"“”'‘’`~|\\/_+=\d]+/g, "") === "";
}

// ACP agents repeat the ask card content as plain assistant text, and they
// re-emit the same ask tool call on later turns. Collapse duplicate cards by
// call id (preferring a recorded answer) and drop text that only echoes a
// neighbouring card's questions.
function sanitizeAskUserTimeline(items: TimelineItem[]): TimelineItem[] {
  if (items.length === 0) {
    return items;
  }
  const kept = new Map<string, number>();
  items.forEach((item, index) => {
    if (item.type !== "tool" || !isAskUserToolCall(item.toolCall)) return;
    const callId = item.toolCall.callId || "";
    if (!callId) return;
    const answered = Object.keys(getAskUserAnswers(item.toolCall)).length > 0;
    const existing = kept.get(callId);
    if (existing === undefined) {
      kept.set(callId, index);
      return;
    }
    const existingItem = items[existing];
    const existingAnswered =
      existingItem.type === "tool" &&
      Object.keys(getAskUserAnswers(existingItem.toolCall)).length > 0;
    if (answered || !existingAnswered) {
      kept.set(callId, index);
    }
  });
  const removed = new Set<number>();
  items.forEach((item, index) => {
    if (item.type !== "tool" || !isAskUserToolCall(item.toolCall)) return;
    const callId = item.toolCall.callId || "";
    if (callId && kept.get(callId) !== index) {
      removed.add(index);
    }
  });
  const askQuestionsAt = (index: number): AskUserQuestionItem[] | null => {
    const item = items[index];
    // Duplicate cards are removed below, but their questions still identify
    // the assistant text that repeats them.
    if (!item || item.type !== "tool") return null;
    if (!isAskUserToolCall(item.toolCall)) return null;
    return getAskUserQuestions(item.toolCall);
  };
  items.forEach((item, index) => {
    if (removed.has(index) || item.type !== "assistant_text" || !item.content) return;
    for (let step = 1; step <= 3; step += 1) {
      const before = index - step;
      if (before < 0) break;
      if (items[before].type === "user_text") break;
      const questions = askQuestionsAt(before);
      if (questions && askQuestionEchoes(item.content, questions)) {
        removed.add(index);
        return;
      }
    }
    for (let step = 1; step <= 3; step += 1) {
      const after = index + step;
      if (after >= items.length) break;
      if (items[after].type === "user_text") break;
      const questions = askQuestionsAt(after);
      if (questions && askQuestionEchoes(item.content, questions)) {
        removed.add(index);
        return;
      }
    }
  });
  if (removed.size === 0) {
    return items;
  }
  return items.filter((_, index) => !removed.has(index));
}

function getAskUserAnswers(toolCall: Partial<ToolCall>): Record<string, string> {
  const raw = toolCall.meta?.answers;
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) {
    return {};
  }
  const answers: Record<string, string> = {};
  for (const [key, value] of Object.entries(raw as Record<string, unknown>)) {
    const cleanKey = `${key || ""}`.trim();
    const cleanValue = `${value || ""}`.trim();
    if (cleanKey && cleanValue) {
      answers[cleanKey] = cleanValue;
    }
  }
  return answers;
}

function askUserQuestionOptionLabels(question?: AskUserQuestionItem): string[] {
  if (!Array.isArray(question?.options)) {
    return [];
  }
  return question.options
    .map((option) => `${option.label || ""}`.trim())
    .filter(Boolean);
}

// Answers travel as one comma-separated string per question. Entries matching an
// option label are selections; everything else is the custom answer text.
function parseAskUserAnswer(
  value: string,
  optionLabels: string[],
  multiSelect: boolean,
): AskUserQuestionDraft {
  const parts = `${value || ""}`
    .split(",")
    .map((item) => item.trim())
    .filter(Boolean);
  if (multiSelect) {
    return {
      selected: optionLabels.filter((label) => parts.includes(label)),
      custom: parts.filter((part) => !optionLabels.includes(part)).join(", "),
    };
  }
  const selected = parts.find((part) => optionLabels.includes(part));
  return {
    selected: selected ? [selected] : [],
    custom: parts.filter((part) => part !== selected).join(", "),
  };
}

function askUserAnswerFromDraft(
  draft: AskUserQuestionDraft,
  optionLabels: string[],
): string {
  const selected = optionLabels.filter((label) => draft.selected.includes(label));
  const custom = draft.custom.trim();
  return [...selected, custom].filter(Boolean).join(", ");
}

function askUserQuestionDrafts(
  questions: AskUserQuestionItem[],
  answers: Record<string, string>,
): Record<string, AskUserQuestionDraft> {
  const drafts: Record<string, AskUserQuestionDraft> = {};
  questions.forEach((question, index) => {
    drafts[`q_${index}`] = parseAskUserAnswer(
      answers[`q_${index}`] || "",
      askUserQuestionOptionLabels(question),
      question.multiSelect === true,
    );
  });
  return drafts;
}

function askUserQuestionTitle(question?: AskUserQuestionItem): string {
  const questionText = `${question?.question || ""}`.trim();
  const header = `${question?.header || ""}`.trim();
  if (header && questionText) {
    return `${header}：${questionText}`;
  }
  return questionText || header;
}

function AskUserIcon() {
  return (
    <svg
      xmlns="http://www.w3.org/2000/svg"
      width="16"
      height="16"
      viewBox="0 0 16 16"
      aria-hidden="true"
      style={{ color: "#ef4444", flexShrink: 0 }}
    >
      <g fill="currentColor">
        <path d="M8 11a.75.75 0 1 1 0 1.5a.75.75 0 0 1 0-1.5m0-7c1.262 0 2.25.988 2.25 2.25c0 1.083-.566 1.648-1.021 2.104c-.408.407-.729.728-.729 1.396a.5.5 0 0 1-1 0c0-1.083.566-1.648 1.021-2.104c.408-.407.729-.728.729-1.396C9.25 5.538 8.712 5 8 5s-1.25.538-1.25 1.25a.5.5 0 0 1-1 0C5.75 4.988 6.738 4 8 4" />
        <path
          fillRule="evenodd"
          d="M8 1a7 7 0 0 1 6.999 7.001a7 7 0 0 1-10.504 6.06l-2.728.91a.582.582 0 0 1-.744-.714l.83-2.906A7 7 0 0 1 8 1m.001 1.001c-3.308 0-6 2.692-6 6c0 1.003.252 1.996.73 2.871l.196.36l-.726 2.54l1.978-.659l.428-.143l.39.226A6 6 0 0 0 8 14l.001.001c3.308 0 6-2.692 6-6s-2.692-6-6-6"
          clipRule="evenodd"
        />
      </g>
    </svg>
  );
}

function ForkIcon() {
  return (
    <svg
      width="14"
      height="14"
      viewBox="0 0 24 24"
      xmlns="http://www.w3.org/2000/svg"
      aria-hidden="true"
      style={{ transform: "rotate(180deg) scaleX(-1)" }}
    >
      <path d="M0 0h24v24H0z" fill="none" />
      <path
        fill="none"
        stroke="currentColor"
        strokeLinecap="round"
        strokeLinejoin="round"
        strokeWidth="1.5"
        d="M17 7a2 2 0 1 0 0-4a2 2 0 0 0 0 4M7 7a2 2 0 1 0 0-4a2 2 0 0 0 0 4m0 14a2 2 0 1 0 0-4a2 2 0 0 0 0 4M7 7v10M17 7v1c0 2.5-2 3-2 3l-6 2s-2 .5-2 3v1"
      />
      <circle cx="17" cy="5" r="2" fill="currentColor" />
    </svg>
  );
}

// Ask-user cards can unmount when the transcript window shifts away while the
// server is still persisting an accepted answer or while a user is editing a
// draft. Keep submitted answers and in-progress drafts for the lifetime of the
// page so a remount preserves them.
const submittedAskUserAnswers = new Map<string, Record<string, string>>();
const draftAskUserAnswers = new Map<string, Record<string, AskUserQuestionDraft>>();
const submittedAskUserAnswersLimit = 200;

function submittedAskUserAnswersFor(key: string): Record<string, string> | undefined {
  return key ? submittedAskUserAnswers.get(key) : undefined;
}

function draftAskUserAnswersFor(
  key: string,
): Record<string, AskUserQuestionDraft> | undefined {
  return key ? draftAskUserAnswers.get(key) : undefined;
}

function rememberDraftAskUserAnswers(
  key: string,
  drafts: Record<string, AskUserQuestionDraft>,
) {
  if (!key) {
    return;
  }
  draftAskUserAnswers.set(key, drafts);
  if (draftAskUserAnswers.size > submittedAskUserAnswersLimit) {
    const oldest = draftAskUserAnswers.keys().next().value;
    if (oldest) {
      draftAskUserAnswers.delete(oldest);
    }
  }
}

function rememberSubmittedAskUserAnswers(key: string, answers: Record<string, string>) {
  if (!key) {
    return;
  }
  draftAskUserAnswers.delete(key);
  submittedAskUserAnswers.set(key, { ...answers });
  if (submittedAskUserAnswers.size > submittedAskUserAnswersLimit) {
    const oldest = submittedAskUserAnswers.keys().next().value;
    if (oldest) {
      submittedAskUserAnswers.delete(oldest);
    }
  }
}

function AskUserQuestionCard({
  toolCall,
  rootId,
  sessionKey,
  agent,
  active,
  onAnswer,
}: {
  toolCall: ToolCall;
  rootId?: string | null;
  sessionKey?: string | null;
  agent?: string;
  active: boolean;
  onAnswer?: SessionViewerProps["onAskUserAnswer"];
}) {
  const { t } = useI18n();
  const questions = getAskUserQuestions(toolCall);
  const [focusedCustomAnswerKey, setFocusedCustomAnswerKey] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const [submitError, setSubmitError] = useState("");
  const status = `${toolCall.status || ""}`.toLowerCase();
  // ACP agents close their ask tool as soon as it is reported, so an
  // unanswered question stays actionable regardless of the reported status.
  const isCurrent =
    status === "running" ||
    status === "pending" ||
    status === "in_progress" ||
    questions.length > 0;
  const [expanded, setExpanded] = useState(active && isCurrent);
  const toolUseId =
    toolCall.callId ||
    (typeof toolCall.meta?.toolUseId === "string" ? toolCall.meta.toolUseId : "");
  const persistedAnswers = getAskUserAnswers(toolCall);
  const persistedAnswersKey = JSON.stringify(persistedAnswers);
  const hasPersistedAnswers = Object.keys(persistedAnswers).length > 0;
  const answerStateKey =
    rootId && sessionKey && toolUseId
      ? `${rootId}::${sessionKey}::${toolUseId}`
      : "";
  const cachedAnswers = submittedAskUserAnswersFor(answerStateKey);
  const [drafts, setDrafts] = useState<Record<string, AskUserQuestionDraft>>(() => {
    if (cachedAnswers || hasPersistedAnswers) {
      return askUserQuestionDrafts(questions, cachedAnswers || persistedAnswers);
    }
    return draftAskUserAnswersFor(answerStateKey) || askUserQuestionDrafts(questions, {});
  });
  const [submitted, setSubmitted] = useState(hasPersistedAnswers || !!cachedAnswers);
  const answerStateKeyRef = useRef(answerStateKey);
  const answers: Record<string, string> = {};
  questions.forEach((question, index) => {
    const key = `q_${index}`;
    const value = askUserAnswerFromDraft(
      drafts[key] || { selected: [], custom: "" },
      askUserQuestionOptionLabels(question),
    ).trim();
    if (value) {
      answers[key] = value;
    }
  });
  const firstQuestionTitle = askUserQuestionTitle(questions[0]);
  const title =
    firstQuestionTitle ||
    `${toolCall.title || ""}`.trim() ||
    (typeof toolCall.meta?.title === "string" ? toolCall.meta.title : "") ||
    "ask user";
  const canSubmit =
    !!rootId &&
    !!sessionKey &&
    !!toolUseId &&
    !!onAnswer &&
    questions.length > 0 &&
    questions.every((_, index) => (answers[`q_${index}`] || "").trim() !== "") &&
    !submitting &&
    !submitted;

  useEffect(() => {
    const keyChanged = answerStateKeyRef.current !== answerStateKey;
    answerStateKeyRef.current = answerStateKey;
    if (hasPersistedAnswers) {
      rememberSubmittedAskUserAnswers(answerStateKey, persistedAnswers);
      setDrafts(askUserQuestionDrafts(questions, persistedAnswers));
      setSubmitted(true);
      setExpanded(false);
      return;
    }
    const cached = submittedAskUserAnswersFor(answerStateKey);
    if (cached) {
      setDrafts(askUserQuestionDrafts(questions, cached));
      setSubmitted(true);
      setExpanded(false);
      return;
    }
    if (keyChanged) {
      setDrafts(draftAskUserAnswersFor(answerStateKey) || {});
      setSubmitted(false);
      setSubmitError("");
    }
  }, [answerStateKey, persistedAnswersKey, hasPersistedAnswers]);

  useEffect(() => {
    if (submitted) {
      setExpanded(false);
      return;
    }
    setExpanded(active && isCurrent);
  }, [active, isCurrent, submitted, toolUseId]);

  const updateDraft = (
    index: number,
    update: (draft: AskUserQuestionDraft) => AskUserQuestionDraft,
  ) => {
    const key = `q_${index}`;
    setDrafts((prev) => {
      const next = {
        ...prev,
        [key]: update(prev[key] || { selected: [], custom: "" }),
      };
      rememberDraftAskUserAnswers(answerStateKey, next);
      return next;
    });
  };
  const toggleAnswer = (
    index: number,
    label: string,
    optionLabels: string[],
    multiSelect: boolean,
  ) => {
    updateDraft(index, (draft) => {
      const selected = optionLabels.filter((item) => draft.selected.includes(item));
      if (selected.includes(label)) {
        return { ...draft, selected: selected.filter((item) => item !== label) };
      }
      // Single-select options stay mutually exclusive; the custom text is kept.
      return { ...draft, selected: multiSelect ? [...selected, label] : [label] };
    });
  };
  const setCustomAnswer = (index: number, value: string) => {
    updateDraft(index, (draft) => ({ ...draft, custom: value }));
  };

  return (
    <div
      style={{
        width: "100%",
        minWidth: 0,
        borderRadius: "10px",
        border: "1px solid rgba(239, 68, 68, 0.28)",
        background:
          "linear-gradient(180deg, rgba(239, 68, 68, 0.08), rgba(239, 68, 68, 0.03))",
        overflow: "hidden",
      }}
    >
      <button
        type="button"
        onClick={() => setExpanded((value) => !value)}
        style={{
          width: "100%",
          display: "flex",
          alignItems: "center",
          justifyContent: "flex-start",
          padding: "6px 8px",
          background: "rgba(239, 68, 68, 0.04)",
          border: "none",
          borderBottom: expanded ? "1px solid var(--border-color)" : "none",
          cursor: "pointer",
          fontSize: "12px",
          gap: "6px",
          minWidth: 0,
        }}
        title={title}
      >
        <AskUserIcon />
        <span
          style={{
            minWidth: 0,
            flex: 1,
            fontWeight: 500,
            color: "var(--text-primary)",
            whiteSpace: expanded ? "normal" : "nowrap",
            overflow: expanded ? "visible" : "hidden",
            textOverflow: expanded ? "clip" : "ellipsis",
            textAlign: "left",
            overflowWrap: "anywhere",
            lineHeight: 1.35,
          }}
        >
          {title}
        </span>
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
          <svg
            width="12"
            height="12"
            viewBox="0 0 24 24"
            fill="none"
            stroke="currentColor"
            strokeWidth="2.25"
            strokeLinecap="round"
            strokeLinejoin="round"
          >
            <polyline points="9 18 15 12 9 6" />
          </svg>
        </span>
      </button>
      {expanded ? (
        <div style={{ padding: "10px", display: "flex", flexDirection: "column", gap: "12px" }}>
          {questions.map((question, index) => {
            const key = `q_${index}`;
            const options = Array.isArray(question.options) ? question.options : [];
            const optionLabels = askUserQuestionOptionLabels(question);
            const draft = drafts[key] || { selected: [], custom: "" };
            const selectedSet = new Set(draft.selected);
            const customAnswer = draft.custom;
            const customAnswerActive =
              customAnswer.trim() !== "" || focusedCustomAnswerKey === key;
            const itemTitle = askUserQuestionTitle(question);
            return (
              <div key={key} style={{ display: "flex", flexDirection: "column", gap: "8px" }}>
                {itemTitle ? (
                  <div
                    style={{
                      fontSize: "13px",
                      fontWeight: 700,
                      color: "var(--text-primary)",
                      lineHeight: 1.45,
                      overflowWrap: "anywhere",
                    }}
                  >
                    {itemTitle}
                  </div>
                ) : null}
                {options.length > 0 ? (
                  <div style={{ display: "flex", flexDirection: "column", gap: "6px" }}>
                    {options.map((option) => {
                      const label = `${option.label || ""}`.trim();
                      if (!label) return null;
                      const checked = selectedSet.has(label);
                      return (
                        <label
                          key={label}
                          style={{
                            display: "flex",
                            gap: "8px",
                            alignItems: "flex-start",
                            padding: "7px 8px",
                            borderRadius: "8px",
                            border: checked
                              ? "1px solid rgba(239, 68, 68, 0.42)"
                              : "1px solid var(--border-color)",
                            background: checked ? "rgba(239, 68, 68, 0.10)" : "var(--content-bg)",
                            cursor: submitted ? "default" : "pointer",
                          }}
                        >
                          <input
                            type="checkbox"
                            name={`${toolUseId}-${key}`}
                            checked={checked}
                            disabled={submitted}
                            onChange={() =>
                              toggleAnswer(
                                index,
                                label,
                                optionLabels,
                                question.multiSelect === true,
                              )
                            }
                            style={{ marginTop: "2px" }}
                          />
                          <span style={{ display: "flex", flexDirection: "column", gap: "2px" }}>
                            <span style={{ fontSize: "13px", color: "var(--text-primary)" }}>{label}</span>
                            {option.description ? (
                              <span style={{ fontSize: "12px", color: "var(--text-secondary)" }}>
                                {option.description}
                              </span>
                            ) : null}
                          </span>
                        </label>
                      );
                    })}
                    <textarea
                      value={customAnswer}
                      disabled={submitted}
                      onFocus={() => setFocusedCustomAnswerKey(key)}
                      onBlur={() => setFocusedCustomAnswerKey((current) => (current === key ? "" : current))}
                      onChange={(event) => setCustomAnswer(index, event.target.value)}
                      placeholder={t("session.askCustomAnswer")}
                      rows={2}
                      style={{
                        width: "100%",
                        resize: "vertical",
                        borderRadius: "8px",
                        border: customAnswerActive
                          ? "1px solid rgba(239, 68, 68, 0.42)"
                          : "1px solid var(--border-color)",
                        outline: "none",
                        background: "var(--content-bg)",
                        color: "var(--text-primary)",
                        padding: "8px",
                        fontSize: "13px",
                        boxSizing: "border-box",
                      }}
                    />
                  </div>
                ) : (
                  <textarea
                    value={customAnswer}
                    disabled={submitted}
                    onChange={(event) => setCustomAnswer(index, event.target.value)}
                    placeholder={t("session.askAnswer")}
                    rows={3}
                    style={{
                      width: "100%",
                      resize: "vertical",
                      borderRadius: "8px",
                      border: "1px solid var(--border-color)",
                      background: "var(--content-bg)",
                      color: "var(--text-primary)",
                      padding: "8px",
                      fontSize: "13px",
                      boxSizing: "border-box",
                    }}
                  />
              )}
            </div>
          );
        })}
        <button
          type="button"
          disabled={!canSubmit}
          onClick={async () => {
            if (!canSubmit || !rootId || !sessionKey || !toolUseId || !onAnswer) return;
            setSubmitting(true);
            setSubmitError("");
            try {
              const accepted = await onAnswer({
                rootId,
                sessionKey,
                agent,
                toolUseId,
                answers,
              });
              if (accepted === false) {
                setSubmitError(t("session.askSubmitFailed"));
                return;
              }
              rememberSubmittedAskUserAnswers(answerStateKey, answers);
              setSubmitted(true);
              setExpanded(false);
            } catch (err) {
              setSubmitError(
                String((err as Error)?.message || "") || t("session.askSubmitFailed"),
              );
            } finally {
              setSubmitting(false);
            }
          }}
          style={{
            alignSelf: "flex-start",
            border: "none",
            borderRadius: "999px",
            padding: "6px 12px",
            background: canSubmit ? "#ef4444" : "var(--border-color)",
            color: canSubmit ? "#fff" : "var(--text-secondary)",
            fontSize: "12px",
            fontWeight: 700,
            cursor: canSubmit ? "pointer" : "default",
          }}
        >
          {submitted ? t("session.askSubmitted") : submitting ? t("session.askSubmitting") : t("session.askSubmit")}
        </button>
        {submitError ? (
          <span style={{ fontSize: "12px", color: "#dc2626" }}>{submitError}</span>
        ) : null}
        </div>
      ) : null}
    </div>
  );
}

function timelineItemSpacing(
  previous: TimelineItem | null,
  current: TimelineItem,
): string {
  if (!previous) {
    return "0";
  }
  if (isAuxiliaryTimelineItem(previous) && isAuxiliaryTimelineItem(current)) {
    return "6px";
  }
  return "16px";
}

function shouldDefaultCollapseRelatedFiles(
  isMobile: boolean,
  relatedFileCount: number,
): boolean {
  if (isMobile) {
    return relatedFileCount > 0;
  }
  return relatedFileCount > 5;
}

const USER_MESSAGE_SUMMARY_LENGTH = 48;

function normalizeUserMessageSummary(content: string, emptyLabel: string): string {
  const text = stripUploadAttachmentTokens(content || "")
    .replace(/\s+/g, " ")
    .trim();
  if (!text) {
    return emptyLabel;
  }
  return text.length > USER_MESSAGE_SUMMARY_LENGTH
    ? `${text.slice(0, USER_MESSAGE_SUMMARY_LENGTH)}...`
    : text;
}

function UserMessageListIcon() {
  return (
    <svg xmlns="http://www.w3.org/2000/svg" width="1em" height="1em" viewBox="0 0 32 32" aria-hidden="true">
      <path d="M0 0h32v32H0z" fill="none" />
      <path fill="currentColor" d="M4.082 4.083v3h22.835v-3zm0 16.223h22.835v-3H4.082zm0-6.612h22.835v-3H4.082zm0 13.223h22.835v-3H4.082z" />
    </svg>
  );
}

// The summary/jump controls float over the lower-right corner of the
// transcript. Reserve enough tail padding for the last message to clear them
// when the view is scrolled to the bottom; while scrolling, content stays
// visible around the controls.
const SESSION_TAIL_CONTROLS_OFFSET = 16;
const SESSION_TAIL_CONTROLS_SIZE = 34;
const SESSION_TAIL_CONTROLS_BADGE_OVERHANG = 7;
const SESSION_TAIL_CONTROLS_GAP = 8;
const SESSION_CONTENT_PADDING_TOP = 22;
const SESSION_USER_SCROLL_SETTLE_MS = 160;
const SESSION_EDGE_LOAD_SETTLE_MS = 180;
const SESSION_EDGE_LOAD_MIN_PX = 720;
const SESSION_EDGE_LOAD_COOLDOWN_MS = 200;
const SESSION_TAIL_KEEP_MAX_ITEMS = 480;
const MAX_DEFAULT_EXPANDED_USER_SHELL_CARDS = 3;
const TOOL_RECONCILE_RETRY_BASE_MS = 500;
const TOOL_RECONCILE_RETRY_MAX_MS = 15000;

// Coordinate helpers for the flex-direction: column-reverse transcript:
//   scrollTop = 0                              -> bottom (newest messages)
//   scrollTop = -(scrollHeight - clientHeight) -> top (oldest messages)
// Prepending older messages at the visual top extends the negative range
// without changing scrollTop or interrupting iOS 120fps native momentum.
function getMaxScroll(el: HTMLElement): number {
  return Math.max(0, el.scrollHeight - el.clientHeight);
}

function getDistanceFromBottom(el: HTMLElement): number {
  return Math.max(0, -el.scrollTop);
}

function getDistanceFromTop(el: HTMLElement): number {
  return Math.max(0, getMaxScroll(el) + el.scrollTop);
}

function clampReverseScrollTop(el: HTMLElement, top: number): number {
  return Math.max(-getMaxScroll(el), Math.min(0, top));
}

// iOS rubber-band overscroll temporarily pushes scrollTop outside the
// column-reverse [-maxScroll, 0] range. Automatic scrollTop writes (tail pins
// while streaming, reading-anchor reconciliation on layout changes, history
// prepends) issued during the bounce fight UIKit's bounce animation and make
// the transcript shake, so they wait until the bounce settles. Chromium's
// column-reverse scroll origin can rest 1px past 0 at a fractional layout
// edge (scrollTop = 1), so allow 2px before calling it a bounce.
const OVERSCROLL_BOUNCE_TOLERANCE_PX = 2;
function isTopOverscrollBounce(el: HTMLElement): boolean {
  return el.scrollTop < -getMaxScroll(el) - OVERSCROLL_BOUNCE_TOLERANCE_PX;
}
function isOverscrollBounce(el: HTMLElement): boolean {
  return el.scrollTop > OVERSCROLL_BOUNCE_TOLERANCE_PX || isTopOverscrollBounce(el);
}

type DomReadingAnchor = {
  sessionId: string;
  renderKey: string;
  index: number;
  callId: string;
  thoughtId: string;
  itemType: string;
  contentHint: string;
  top: number;
  scrollTop: number;
  clientHeight: number;
  clamped: boolean;
};

type ScrollWriteRecord = {
  at: number;
  offset: number;
  rawOffset: number;
};

type BottomAppendAnchor = {
  anchorKey: string;
  beforeTop: number;
};

type WindowState = {
  sessionId: string;
  initialized: boolean;
  start: number;
  end: number;
  attachedToTail: boolean;
};

const EMPTY_EXCHANGES: NonNullable<SessionItem["exchanges"]> = [];
const EMPTY_EXCHANGE_AUX: Record<string, ExchangeAux[]> = {};
const EMPTY_SESSION_SEARCH_MATCHES: SessionSearchMatch[] = [];

function SessionViewerInner({
  session,
  loading = false,
  slashCommandResult = null,
  rootId,
  rootPath,
  worktreeItems,
  interactionMode = "main",
  targetSeq = 0,
  targetSeqRequestKey = "",
  onFileClick,
  onFileLinkClick,
  onRootClick,
  onWorktreeClick,
  onRemoveRelatedFile,
  onAskUserAnswer,
  onEditUserMessage,
  onForkAgentMessage,
  onCancelCurrentTurn,
  onCancelPendingSteer,
  supportsBTW = false,
  btwItems,
  onStartBTWFromMessage,
  onOpenBTWDrawer,
  onOpenBTWSession,
  onMergeBTWToMain,
  onDeleteBTW,
  agents,
  composerOverlayInset = 0,
  onRenameSession,
  onDeleteSession,
  onDetachSession,
  onHandoffPack,
  onScheduledTask,
  viewportControllerRef,
  pendingViewportRestore = null,
  onViewportRestoreApplied,
  locateToolCallRequest = null,
  onLocateToolCallHandled,
  onOpenSubagentBackgroundTask,
}: SessionViewerProps) {
  const { locale, t } = useI18n();
  const sessionTailPaddingBottom =
    SESSION_TAIL_CONTROLS_OFFSET +
    composerOverlayInset +
    SESSION_TAIL_CONTROLS_SIZE +
    SESSION_TAIL_CONTROLS_BADGE_OVERHANG +
    SESSION_TAIL_CONTROLS_GAP;
  const [relatedFilesCollapsed, setRelatedFilesCollapsed] = useState(false);
  const [stoppingTurn, setStoppingTurn] = useState(false);
  const [isMobile, setIsMobile] = useState(() => {
    if (typeof window === "undefined") {
      return false;
    }
    return window.matchMedia("(max-width: 767px)").matches;
  });
  const replyInfoPreferences = useReplyInfoPreferences();
  const visibleReplyInfo = isMobile ? replyInfoPreferences : DEFAULT_REPLY_INFO_PREFERENCES;
  const [savedPromptKeys, setSavedPromptKeys] = useState<Record<string, true>>({});
  const [copiedMessageKeys, setCopiedMessageKeys] = useState<Record<string, true>>({});
  const topSubpixelRef = useRef<HTMLDivElement>(null);
  const topSubpixelHeightRef = useRef(2);
  const scrollEndRef = useRef<HTMLDivElement>(null);
  const contentShellRef = useRef<HTMLDivElement>(null);
  const tailSubpixelHeightRef = useRef(2);
  const scrollRef = useRef<HTMLDivElement>(null);
  const tailPaddingBottomRef = useRef(sessionTailPaddingBottom);
  tailPaddingBottomRef.current = sessionTailPaddingBottom;
  const onFileClickRef = useRef(onFileClick);
  const onFileLinkClickRef = useRef(onFileLinkClick);
  const handleMarkdownFileClick = useCallback((path: string) => {
    if (onFileLinkClickRef.current) {
      onFileLinkClickRef.current(path);
      return;
    }
    onFileClickRef.current?.({ path });
  }, []);
  const copyResetTimersRef = useRef<Record<string, number>>({});
  const relatedFilesDefaultStateRef = useRef<string>("");
  const userSummaryRootRef = useRef<HTMLDivElement | null>(null);
  const userSummaryListRef = useRef<HTMLDivElement | null>(null);

  const sessionKey = session?.key || session?.session_key || null;
  const currentSessionId = `${rootId || ""}:${sessionKey || ""}`;
  const currentSessionIdRef = useRef(currentSessionId);
  currentSessionIdRef.current = currentSessionId;

  const [editingMessage, setEditingMessage] = useState<{
    seq: number;
    original: string;
    timestamp: string;
    content: string;
  } | null>(null);
  const [savingEdit, setSavingEdit] = useState(false);
  const [editError, setEditError] = useState("");
  const editSubmitting = useRef(false);
  const editVersion = useRef(0);
  const editComposing = useRef(false);
  useEffect(() => {
    ++editVersion.current;
    editSubmitting.current = false;
    editComposing.current = false;
    setSavingEdit(false);
    return () => {
      ++editVersion.current;
    };
  }, [rootId, sessionKey]);
  useEffect(() => {
    setEditingMessage(null);
    setEditError("");
  }, [rootId, sessionKey]);

  const [backgroundTasksExpanded, setBackgroundTasksExpanded] = useState(false);
  const [locatedToolCall, setLocatedToolCall] = useState<{
    callId: string;
    token: number;
  } | null>(null);
  const locateTokenRef = useRef(0);
  const locateTimerRef = useRef<number | null>(null);
  const [reconciledToolCalls, setReconciledToolCalls] = useState<
    Record<string, ToolCall>
  >({});
  // Compacted session history strips tool output content; keep details loaded
  // lazily by expanded tool cards so in-session search can match them.
  const [loadedToolCalls, setLoadedToolCalls] = useState<
    Record<string, ToolCall>
  >({});
  const mergeLoadedToolCalls = useCallback((incoming: ToolCall[]) => {
    setLoadedToolCalls((prev) => {
      let next = prev;
      for (const toolCall of incoming) {
        const callId = toolCall?.callId || "";
        if (!callId) continue;
        if (next[callId] === toolCall) continue;
        if (next === prev) {
          next = { ...prev };
        }
        next[callId] = toolCall;
      }
      return next;
    });
  }, []);
  const handleToolCallLoaded = useCallback(
    (toolCall: ToolCall) => mergeLoadedToolCalls([toolCall]),
    [mergeLoadedToolCalls],
  );
  const [reconcileRetryToken, setReconcileRetryToken] = useState(0);
  const reconciledCheckRef = useRef<Set<string>>(new Set());
  const reconcilingCheckRef = useRef<Set<string>>(new Set());
  const reconcileRetryTimerRef = useRef<number | null>(null);
  const reconcileRetryAttemptRef = useRef(0);
  const reconcileSessionTokenRef = useRef(0);
  const [sessionSearchOpen, setSessionSearchOpen] = useState(false);
  const [sessionSearchQuery, setSessionSearchQuery] = useState("");
  const [debouncedSessionSearchQuery, setDebouncedSessionSearchQuery] = useState("");
  const sessionSearchDebounceTimerRef = useRef<number | null>(null);
  const [sessionSearchCaseSensitive, setSessionSearchCaseSensitive] = useState(false);
  const [sessionSearchWholeWord, setSessionSearchWholeWord] = useState(false);
  const [sessionSearchRegex, setSessionSearchRegex] = useState(false);
  const [sessionSearchActive, setSessionSearchActive] = useState(0);
  const [sessionSearchRevealToken, setSessionSearchRevealToken] = useState(0);
  const [sessionSearchJumpNonce, setSessionSearchJumpNonce] = useState(0);
  const [sessionSearchScrollbarTicks, setSessionSearchScrollbarTicks] = useState<
    SessionSearchScrollbarTick[]
  >([]);
  const [sessionSearchScrollbarWidth, setSessionSearchScrollbarWidth] = useState(0);
  const sessionSearchInputRef = useRef<HTMLInputElement | null>(null);
  const sessionSearchRootRef = useRef<HTMLDivElement | null>(null);
  const lastSessionSearchJumpKeyRef = useRef("");
  const sessionSearchClickAnchorRef = useRef<SessionSearchClickAnchor | null>(null);
  const pendingSessionSearchAnchorSyncRef = useRef(false);
  useEffect(() => {
    setBackgroundTasksExpanded(false);
    setLocatedToolCall(null);
    setReconciledToolCalls({});
    setLoadedToolCalls({});
    reconciledCheckRef.current = new Set();
    reconcilingCheckRef.current = new Set();
    reconcileRetryAttemptRef.current = 0;
    setSessionSearchOpen(false);
    setSessionSearchQuery("");
    setSessionSearchActive(0);
    setSessionSearchScrollbarTicks([]);
    lastSessionSearchJumpKeyRef.current = "";
    sessionSearchClickAnchorRef.current = null;
    pendingSessionSearchAnchorSyncRef.current = false;
    return () => {
      reconcileSessionTokenRef.current += 1;
      reconciledCheckRef.current = new Set();
      reconcilingCheckRef.current = new Set();
      reconcileRetryAttemptRef.current = 0;
      if (reconcileRetryTimerRef.current !== null) {
        window.clearTimeout(reconcileRetryTimerRef.current);
        reconcileRetryTimerRef.current = null;
      }
    };
  }, [rootId, sessionKey]);
  useEffect(
    () => () => {
      if (locateTimerRef.current !== null) {
        window.clearTimeout(locateTimerRef.current);
        locateTimerRef.current = null;
      }
    },
    [],
  );

  const exchanges = Array.isArray(session?.exchanges) ? session.exchanges : EMPTY_EXCHANGES;
  const isAwaiting = !!(session as any)?.pending;
  const showStopButton =
    isAwaiting &&
    !!onCancelCurrentTurn &&
    !!sessionKey &&
    !sessionKey.startsWith("pending-");

  useEffect(() => {
    if (!isAwaiting) {
      setStoppingTurn(false);
    }
  }, [isAwaiting, sessionKey]);

  const handleStopCurrentTurn = useCallback(async () => {
    if (!sessionKey || !onCancelCurrentTurn || stoppingTurn) return;
    setStoppingTurn(true);
    try {
      await onCancelCurrentTurn(sessionKey, rootId);
    } finally {
      setStoppingTurn(false);
    }
  }, [onCancelCurrentTurn, rootId, sessionKey, stoppingTurn]);
  const backgroundTasks = Array.isArray((session as any)?.background_tasks)
    ? ((session as any).background_tasks as Array<{
        taskId: string;
        toolUseId?: string;
        taskType?: string;
        description?: string;
        parentToolUseId?: string;
        subagentTaskId?: string;
        subagentDescription?: string;
      }>).filter((item) => !isSubagentBackgroundTask(item))
    : [];
  const { timeline: rawTimeline, isStreaming, streamVersion, streamStatusText, latestTaskList } =
    useSessionStream(
      sessionKey,
      exchanges,
      session?.exchange_aux || EMPTY_EXCHANGE_AUX,
      session?.context_window,
      isAwaiting,
    );
  const timeline = useMemo(() => sanitizeAskUserTimeline(rawTimeline), [rawTimeline]);
  // A session cached before an out-of-band tool update arrived (or loaded from
  // a stale IndexedDB copy) can show a settled task card as still running.
  // Once the session is idle, verify any running tool cards against the server
  // and apply the terminal state locally.
  useEffect(() => {
    if (!rootId || !sessionKey || isAwaiting) return;
    const requestSessionId = currentSessionIdRef.current;
    const requestSessionToken = reconcileSessionTokenRef.current;
    const isCurrentSession = () =>
      reconcileSessionTokenRef.current === requestSessionToken &&
      currentSessionIdRef.current === requestSessionId;
    const checks: string[] = [];
    let hasUnreconciledRunning = false;
    for (const item of timeline) {
      if (item.type !== "tool") continue;
      const tc = item.toolCall;
      if (!tc?.callId) continue;
      const status = `${tc.status || ""}`.toLowerCase();
      if (!(status === "running" || status === "in_progress" || status === "pending")) {
        continue;
      }
      if (`${tc.kind || ""}`.toLowerCase() === "ask_user") continue;
      if (reconciledCheckRef.current.has(tc.callId)) continue;
      hasUnreconciledRunning = true;
      if (reconcilingCheckRef.current.has(tc.callId)) continue;
      reconcilingCheckRef.current.add(tc.callId);
      checks.push(tc.callId);
    }
    if (!hasUnreconciledRunning) {
      reconcileRetryAttemptRef.current = 0;
      if (reconcileRetryTimerRef.current !== null) {
        window.clearTimeout(reconcileRetryTimerRef.current);
        reconcileRetryTimerRef.current = null;
      }
    }
    if (checks.length === 0) return;
    if (reconcileRetryTimerRef.current !== null) {
      window.clearTimeout(reconcileRetryTimerRef.current);
      reconcileRetryTimerRef.current = null;
    }
    let needsRetry = false;
    void Promise.all(
      checks.map(async (callId) => {
        try {
          const full = await sessionService.getToolCall(
            String(rootId),
            sessionKey,
            callId,
          );
          if (!isCurrentSession()) return;
          reconcilingCheckRef.current.delete(callId);
          const nextStatus = `${full?.status || ""}`.toLowerCase();
          if (
            !full ||
            nextStatus === "" ||
            nextStatus === "running" ||
            nextStatus === "in_progress" ||
            nextStatus === "pending"
          ) {
            // A transient miss or a still-running server card must stay
            // retryable instead of leaving the cached card stuck forever.
            needsRetry = true;
            return;
          }
          reconcileRetryAttemptRef.current = 0;
          reconciledCheckRef.current.add(callId);
          const normalized: ToolCall = { ...full, callId };
          setReconciledToolCalls((prev) => {
            const existing = prev[callId];
            if (
              existing &&
              existing.status === normalized.status &&
              existing.title === normalized.title
            ) {
              return prev;
            }
            return { ...prev, [callId]: normalized };
          });
        } catch {
          // Best-effort reconciliation; keep the cached card on failure and
          // retry with backoff while the session stays idle.
          if (!isCurrentSession()) return;
          reconcilingCheckRef.current.delete(callId);
          needsRetry = true;
        }
      }),
    ).then(() => {
      if (!needsRetry || !isCurrentSession()) return;
      if (reconcileRetryTimerRef.current !== null) return;
      const delay = Math.min(
        TOOL_RECONCILE_RETRY_MAX_MS,
        TOOL_RECONCILE_RETRY_BASE_MS * 2 ** reconcileRetryAttemptRef.current,
      );
      reconcileRetryAttemptRef.current += 1;
      reconcileRetryTimerRef.current = window.setTimeout(() => {
        reconcileRetryTimerRef.current = null;
        setReconcileRetryToken((token) => token + 1);
      }, delay);
    });
  }, [rootId, sessionKey, isAwaiting, timeline, reconcileRetryToken]);
  const defaultExpandedUserShellIndices = useMemo(() => {
    const expanded = new Set<number>();
    let recentCount = 0;
    for (let i = timeline.length - 1; i >= 0; i -= 1) {
      const item = timeline[i];
      if (item.type !== "tool") continue;
      const tc = item.toolCall || {};
      const isUserShell =
        `${tc.kind || ""}`.toLowerCase() === "execute" &&
        tc.meta?.source === "userShell";
      if (!isUserShell) continue;
      const status = (tc.status || "").toLowerCase();
      const isRunning =
        status === "running" || status === "in_progress" || status === "pending";
      if (isRunning || recentCount < MAX_DEFAULT_EXPANDED_USER_SHELL_CARDS) {
        expanded.add(i);
        if (!isRunning) {
          recentCount += 1;
        }
      }
    }
    return expanded;
  }, [timeline]);
  const turnModel = useMemo(() => buildTurnTimeline(timeline), [timeline]);
  const turnModelRef = useRef(turnModel);
  turnModelRef.current = turnModel;
  const timelineRef = useRef(timeline);
  timelineRef.current = timeline;

  const SESSION_SEARCH_DEBOUNCE_MS = 220;

  useEffect(() => {
    if (sessionSearchDebounceTimerRef.current !== null) {
      window.clearTimeout(sessionSearchDebounceTimerRef.current);
      sessionSearchDebounceTimerRef.current = null;
    }
    if (!sessionSearchOpen || !sessionSearchQuery.trim()) {
      setDebouncedSessionSearchQuery("");
      return;
    }
    sessionSearchDebounceTimerRef.current = window.setTimeout(() => {
      sessionSearchDebounceTimerRef.current = null;
      React.startTransition(() => {
        setDebouncedSessionSearchQuery(sessionSearchQuery);
      });
    }, SESSION_SEARCH_DEBOUNCE_MS);
    return () => {
      if (sessionSearchDebounceTimerRef.current !== null) {
        window.clearTimeout(sessionSearchDebounceTimerRef.current);
        sessionSearchDebounceTimerRef.current = null;
      }
    };
  }, [sessionSearchOpen, sessionSearchQuery]);

  const sessionSearchOptions = useMemo<SessionSearchOptions>(
    () => ({
      caseSensitive: sessionSearchCaseSensitive,
      wholeWord: sessionSearchWholeWord,
      regex: sessionSearchRegex,
    }),
    [sessionSearchCaseSensitive, sessionSearchWholeWord, sessionSearchRegex],
  );
  const sessionSearchRegexError = useMemo(
    () =>
      sessionSearchRegex
        ? compileSessionSearchMatcher(sessionSearchQuery, sessionSearchOptions).error
        : null,
    [sessionSearchQuery, sessionSearchRegex, sessionSearchOptions],
  );
  const sessionSearchCompiled = useMemo(
    () => compileSessionSearchMatcher(debouncedSessionSearchQuery, sessionSearchOptions),
    [debouncedSessionSearchQuery, sessionSearchOptions],
  );

  // In-session search should also see tool output that compacted session
  // history stripped away. Ask the server for tool calls whose full content
  // matches the query, so text inside unexpanded cards is searchable too.
  useEffect(() => {
    const query = sessionSearchRegex
      ? debouncedSessionSearchQuery
      : debouncedSessionSearchQuery.trim();
    const root = String(rootId || "");
    const key = String(sessionKey || "");
    if (
      !sessionSearchOpen ||
      !query.trim() ||
      sessionSearchCompiled.error ||
      !root ||
      !key
    ) {
      return;
    }
    const controller =
      typeof AbortController !== "undefined" ? new AbortController() : null;
    void sessionService
      .searchToolCalls(root, key, query, {
        signal: controller?.signal,
        caseSensitive: sessionSearchCaseSensitive,
        wholeWord: sessionSearchWholeWord,
        regex: sessionSearchRegex,
      })
      .then((toolCalls) => {
        if (controller?.signal.aborted) return;
        if (toolCalls.length > 0) {
          mergeLoadedToolCalls(toolCalls);
        }
      });
    return () => {
      controller?.abort();
    };
  }, [
    sessionSearchOpen,
    debouncedSessionSearchQuery,
    sessionSearchCaseSensitive,
    sessionSearchWholeWord,
    sessionSearchRegex,
    sessionSearchCompiled.error,
    rootId,
    sessionKey,
    mergeLoadedToolCalls,
  ]);

  // In-session content search over the loaded transcript timeline, merging in
  // tool details that were lazily fetched from the server (session history
  // compacts tool output content away).
  const sessionSearchTimeline = useMemo(() => {
    if (!sessionSearchOpen || Object.keys(loadedToolCalls).length === 0) {
      return timeline;
    }
    return timeline.map((item) => {
      if (item.type !== "tool") return item;
      const callId = item.toolCall?.callId || "";
      const full = callId ? loadedToolCalls[callId] : undefined;
      if (!full) return item;
      return {
        ...item,
        toolCall: { ...item.toolCall, ...full, callId },
      };
    });
  }, [timeline, sessionSearchOpen, loadedToolCalls]);
  const sessionSearchMatches: SessionSearchMatch[] = useMemo(
    () =>
      sessionSearchOpen
        ? searchSessionTimeline(
            sessionSearchTimeline,
            debouncedSessionSearchQuery,
            sessionSearchOptions,
          )
        : [],
    [
      sessionSearchOpen,
      sessionSearchTimeline,
      debouncedSessionSearchQuery,
      sessionSearchOptions,
    ],
  );
  const sessionSearchMatchCount = sessionSearchMatches.length;
  const activeSessionSearchIndex =
    sessionSearchMatchCount > 0
      ? Math.min(Math.max(sessionSearchActive, 0), sessionSearchMatchCount - 1)
      : -1;
  const activeSessionSearchMatch =
    activeSessionSearchIndex >= 0
      ? sessionSearchMatches[activeSessionSearchIndex]
      : null;
  const sessionSearchHighlightQuery = sessionSearchCompiled.empty || sessionSearchCompiled.error
    ? ""
    : sessionSearchCompiled.query;
  const sessionSearchQuerySignature = `${sessionSearchHighlightQuery}\0${sessionSearchCaseSensitive ? 1 : 0}${sessionSearchWholeWord ? 1 : 0}${sessionSearchRegex ? 1 : 0}`;
  const sessionSearchMatchesByItem = useMemo(() => {
    const byItem = new Map<number, SessionSearchMatch[]>();
    for (const match of sessionSearchMatches) {
      const list = byItem.get(match.itemIndex);
      if (list) list.push(match);
      else byItem.set(match.itemIndex, [match]);
    }
    return byItem;
  }, [sessionSearchMatches]);
  const resolveSessionSearchMatchFromClickAnchor = useCallback(
    (
      anchor: SessionSearchClickAnchor,
      direction: 1 | -1,
      includeContaining: boolean,
    ): number => {
      if (sessionSearchMatches.length === 0) {
        return -1;
      }
      let anchorPosition: SessionSearchAnchorPosition = {
        itemIndex: anchor.itemIndex,
        position: anchor.position,
      };
      if (anchor.position === "inside") {
        const itemMatches = sessionSearchMatchesByItem.get(anchor.itemIndex);
        if (itemMatches && itemMatches.length > 0) {
          const row =
            scrollRef.current?.querySelector<HTMLElement>(
              `[data-timeline-index="${anchor.itemIndex}"]`,
            ) || null;
          const insideSplit = computeInsideRowSearchSplit({
            row,
            item: sessionSearchTimeline[anchor.itemIndex],
            itemMatches,
            anchor,
            query: sessionSearchHighlightQuery,
            querySignature: sessionSearchQuerySignature,
            options: sessionSearchOptions,
            includeContaining,
          });
          if (insideSplit) {
            anchorPosition = {
              itemIndex: anchor.itemIndex,
              position: "inside",
              insideSplit,
            };
          }
        }
      }
      return resolveSessionSearchIndexFromAnchor(
        sessionSearchMatches,
        anchorPosition,
        direction,
      );
    },
    [
      sessionSearchHighlightQuery,
      sessionSearchMatches,
      sessionSearchMatchesByItem,
      sessionSearchOptions,
      sessionSearchQuerySignature,
      sessionSearchTimeline,
    ],
  );
  const handleTranscriptClickForSearchAnchor = useCallback(
    (event: React.MouseEvent<HTMLDivElement>) => {
      if (event.button !== 0) return;
      const container = scrollRef.current;
      if (!container) return;
      const target = event.target as HTMLElement | null;
      if (
        target?.closest(
          "[data-mindfs-load-earlier], [data-mindfs-load-newer], input, textarea, select",
        )
      ) {
        return;
      }
      const clickedMark = target?.closest<HTMLElement>(
        `mark.${SESSION_SEARCH_HIT_CLASS}`,
      );
      let row = target?.closest<HTMLElement>("[data-timeline-index]") || null;
      let position: "before" | "inside" | "after" = "inside";
      let itemIndex = -1;
      if (row) {
        itemIndex = Number(row.dataset.timelineIndex ?? -1);
      } else {
        const rows = Array.from(
          container.querySelectorAll<HTMLElement>("[data-timeline-index]"),
        );
        if (rows.length === 0) return;
        const clickY = event.clientY;
        let matched = false;
        for (const candidate of rows) {
          const rect = candidate.getBoundingClientRect();
          const idx = Number(candidate.dataset.timelineIndex ?? -1);
          if (!Number.isInteger(idx) || idx < 0) continue;
          if (clickY < rect.top) {
            itemIndex = idx;
            position = "before";
            matched = true;
            break;
          }
          if (clickY <= rect.bottom) {
            row = candidate;
            itemIndex = idx;
            position = "inside";
            matched = true;
            break;
          }
        }
        if (!matched) {
          const last = rows[rows.length - 1];
          const lastIdx = Number(last.dataset.timelineIndex ?? -1);
          if (!Number.isInteger(lastIdx) || lastIdx < 0) return;
          itemIndex = lastIdx;
          position = "after";
        }
      }
      if (!Number.isInteger(itemIndex) || itemIndex < 0) return;

      let rowTextOffset: number | null = null;
      let rowOffsetX = 0;
      let rowOffsetY = 0;
      let clickedMarkIndexInRow: number | null = null;
      if (position === "inside" && row) {
        const rowRect = row.getBoundingClientRect();
        rowOffsetX =
          event.clientX !== 0 || event.clientY !== 0
            ? event.clientX - rowRect.left
            : 0;
        rowOffsetY =
          event.clientX !== 0 || event.clientY !== 0
            ? event.clientY - rowRect.top
            : 0;
        if (clickedMark && row.contains(clickedMark)) {
          const marks = Array.from(
            row.querySelectorAll<HTMLElement>(`mark.${SESSION_SEARCH_HIT_CLASS}`),
          );
          const idxInRow = marks.indexOf(clickedMark);
          if (idxInRow >= 0) {
            clickedMarkIndexInRow = idxInRow;
          }
        }
        const caret = getCaretPointInRow(event.clientX, event.clientY, row);
        if (caret) {
          rowTextOffset = computeTextOffsetInRow(row, caret.node, caret.offset);
        } else if (target && target !== row && row.contains(target)) {
          rowTextOffset = computeTextOffsetInRow(row, target, 0);
        }
      }

      sessionSearchClickAnchorRef.current = {
        itemIndex,
        position,
        rowTextOffset,
        rowOffsetX,
        rowOffsetY,
        clickedMarkIndexInRow,
        querySignature: sessionSearchQuerySignature,
        pendingStep: true,
      };
    },
    [sessionSearchQuerySignature],
  );
  const openSessionSearch = useCallback(() => {
    if (sessionSearchClickAnchorRef.current && sessionSearchQuery.trim()) {
      pendingSessionSearchAnchorSyncRef.current = true;
    }
    setDebouncedSessionSearchQuery(sessionSearchQuery.trim() ? sessionSearchQuery : "");
    setSessionSearchOpen(true);
  }, [sessionSearchQuery]);
  const closeSessionSearch = useCallback(() => {
    // Keep the query so reopening the bar (or pressing F3) continues from the
    // previous search; matches/highlights are only computed while open.
    setSessionSearchOpen(false);
    setSessionSearchActive(0);
    setSessionSearchScrollbarTicks([]);
    pendingSessionSearchAnchorSyncRef.current = false;
  }, []);
  const toggleSessionSearch = useCallback(() => {
    if (sessionSearchOpen) closeSessionSearch();
    else openSessionSearch();
  }, [closeSessionSearch, openSessionSearch, sessionSearchOpen]);
  const handleSessionSearchQueryChange = useCallback((value: string) => {
    if (sessionSearchClickAnchorRef.current && value.trim()) {
      pendingSessionSearchAnchorSyncRef.current = true;
    } else {
      pendingSessionSearchAnchorSyncRef.current = false;
      setSessionSearchActive(0);
    }
    setSessionSearchQuery(value);
  }, []);
  const toggleSessionSearchCaseSensitive = useCallback(() => {
    if (sessionSearchClickAnchorRef.current) {
      pendingSessionSearchAnchorSyncRef.current = true;
    } else {
      setSessionSearchActive(0);
    }
    setSessionSearchCaseSensitive((prev) => !prev);
    lastSessionSearchJumpKeyRef.current = "";
  }, []);
  const toggleSessionSearchWholeWord = useCallback(() => {
    if (sessionSearchClickAnchorRef.current) {
      pendingSessionSearchAnchorSyncRef.current = true;
    } else {
      setSessionSearchActive(0);
    }
    setSessionSearchWholeWord((prev) => !prev);
    lastSessionSearchJumpKeyRef.current = "";
  }, []);
  const toggleSessionSearchRegex = useCallback(() => {
    if (sessionSearchClickAnchorRef.current) {
      pendingSessionSearchAnchorSyncRef.current = true;
    } else {
      setSessionSearchActive(0);
    }
    setSessionSearchRegex((prev) => !prev);
    lastSessionSearchJumpKeyRef.current = "";
  }, []);
  const stepSessionSearch = useCallback(
    (delta: number) => {
      if (debouncedSessionSearchQuery !== sessionSearchQuery) {
        if (sessionSearchDebounceTimerRef.current !== null) {
          window.clearTimeout(sessionSearchDebounceTimerRef.current);
          sessionSearchDebounceTimerRef.current = null;
        }
        setDebouncedSessionSearchQuery(sessionSearchQuery.trim() ? sessionSearchQuery : "");
        return;
      }
      if (sessionSearchMatchCount === 0) return;
      const anchor = sessionSearchClickAnchorRef.current;
      pendingSessionSearchAnchorSyncRef.current = false;
      lastSessionSearchJumpKeyRef.current = "";
      setSessionSearchJumpNonce((nonce) => nonce + 1);
      if (anchor && anchor.pendingStep) {
        const direction: 1 | -1 = delta < 0 ? -1 : 1;
        const resolved = resolveSessionSearchMatchFromClickAnchor(
          anchor,
          direction,
          false,
        );
        sessionSearchClickAnchorRef.current = null;
        if (resolved >= 0) {
          setSessionSearchActive(resolved);
          return;
        }
      } else if (anchor) {
        sessionSearchClickAnchorRef.current = null;
      }
      setSessionSearchActive((prev) => {
        const current = Math.min(Math.max(prev, 0), sessionSearchMatchCount - 1);
        return (current + delta + sessionSearchMatchCount) % sessionSearchMatchCount;
      });
    },
    [
      debouncedSessionSearchQuery,
      resolveSessionSearchMatchFromClickAnchor,
      sessionSearchMatchCount,
      sessionSearchQuery,
    ],
  );
  useLayoutEffect(() => {
    if (!sessionSearchOpen || !pendingSessionSearchAnchorSyncRef.current) {
      return;
    }
    pendingSessionSearchAnchorSyncRef.current = false;
    const anchor = sessionSearchClickAnchorRef.current;
    if (!anchor || sessionSearchMatchCount === 0) {
      setSessionSearchActive(0);
      return;
    }
    const resolved = resolveSessionSearchMatchFromClickAnchor(anchor, 1, true);
    anchor.pendingStep = false;
    lastSessionSearchJumpKeyRef.current = "";
    setSessionSearchJumpNonce((nonce) => nonce + 1);
    setSessionSearchActive(resolved >= 0 ? resolved : 0);
  }, [
    resolveSessionSearchMatchFromClickAnchor,
    sessionSearchMatchCount,
    sessionSearchOpen,
    sessionSearchQuerySignature,
  ]);

  const appliedRestoreNonceRef = useRef<number>(0);
  const appliedRestoreWindowNonceRef = useRef<number>(0);
  const activeRestore =
    pendingViewportRestore &&
    pendingViewportRestore.nonce !== appliedRestoreNonceRef.current &&
    pendingViewportRestore.snapshot.sessionId === currentSessionId
      ? pendingViewportRestore
      : null;

  // Bounded turn-aligned normal-flow window. Long sessions mount only the
  // active slice of turns in regular DOM flow so iOS momentum scrolling never
  // fights dynamic row measurement or deferred scrollTop writes.
  const [windowState, setWindowState] = useState<WindowState>(() => {
    if (timeline.length > 0 && activeRestore) {
      appliedRestoreWindowNonceRef.current = activeRestore.nonce;
      return {
        sessionId: currentSessionId,
        initialized: true,
        ...resolveRestoredTranscriptWindow(
          activeRestore.snapshot,
          turnModel,
          timeline.length,
        ),
      };
    }
    return {
      sessionId: currentSessionId,
      initialized: timeline.length > 0,
      ...computeTailWindow(turnModel.turns, timeline.length),
    };
  });
  const isWindowInitialized =
    windowState.sessionId === currentSessionId && windowState.initialized;
  const effectiveWindow: TranscriptWindow = isWindowInitialized
    ? normalizeTranscriptWindow(
        {
          start: windowState.start,
          end: windowState.end,
          attachedToTail: windowState.attachedToTail,
        },
        turnModel.turns,
        timeline.length,
      )
    : activeRestore && timeline.length > 0
      ? resolveRestoredTranscriptWindow(
          activeRestore.snapshot,
          turnModel,
          timeline.length,
        )
      : computeTailWindow(turnModel.turns, timeline.length);
  const effectiveWindowRef = useRef(effectiveWindow);
  effectiveWindowRef.current = effectiveWindow;

  useLayoutEffect(() => {
    if (timeline.length === 0) {
      if (windowState.sessionId !== currentSessionId) {
        setWindowState({
          sessionId: currentSessionId,
          initialized: false,
          start: 0,
          end: 0,
          attachedToTail: true,
        });
      }
      return;
    }
    if (
      activeRestore &&
      appliedRestoreWindowNonceRef.current !== activeRestore.nonce
    ) {
      appliedRestoreWindowNonceRef.current = activeRestore.nonce;
      const restored = resolveRestoredTranscriptWindow(
        activeRestore.snapshot,
        turnModel,
        timeline.length,
      );
      setWindowState({
        sessionId: currentSessionId,
        initialized: true,
        ...restored,
      });
      return;
    }
    if (windowState.sessionId === currentSessionId && windowState.initialized) {
      const normalized = normalizeTranscriptWindow(
        {
          start: windowState.start,
          end: windowState.end,
          attachedToTail: windowState.attachedToTail,
        },
        turnModel.turns,
        timeline.length,
      );
      if (
        normalized.start !== windowState.start ||
        normalized.end !== windowState.end ||
        normalized.attachedToTail !== windowState.attachedToTail
      ) {
        setWindowState({
          sessionId: currentSessionId,
          initialized: true,
          ...normalized,
        });
      }
      return;
    }
    const initial = computeTailWindow(turnModel.turns, timeline.length);
    setWindowState({
      sessionId: currentSessionId,
      initialized: true,
      ...initial,
    });
  }, [
    activeRestore,
    currentSessionId,
    timeline.length,
    turnModel,
    windowState.sessionId,
    windowState.initialized,
    windowState.start,
    windowState.end,
    windowState.attachedToTail,
  ]);

  // Minimal scroll & tail-following state machine for normal DOM flow.
  const isFollowingRef = useRef(true);
  const holdAboveBottomRef = useRef(false);
  const intentionalPauseRef = useRef(false);
  const touchActiveRef = useRef(false);
  const touchPauseRef = useRef(false);
  const pauseOriginTopRef = useRef(0);
  const pendingStreamPinAfterTouchRef = useRef(false);
  const lastUserScrollAtRef = useRef(0);
  const lastWheelScrollAtRef = useRef(0);
  const lastTouchAtRef = useRef(0);
  const lastAutoEdgeLoadAtRef = useRef(0);
  const edgeLoadArmedRef = useRef(true);
  const lastDownwardIntentAtRef = useRef(0);
  const lastDownwardScrollAtRef = useRef(0);
  const ownScrollWritesRef = useRef<ScrollWriteRecord[]>([]);
  const readingAnchorRef = useRef<DomReadingAnchor | null>(null);
  const bottomAppendAnchorRef = useRef<BottomAppendAnchor | null>(null);
  const pendingTopPrependRef = useRef<{
    cancelSmoothScroll: boolean;
    wasUnscrollable: boolean;
    beforeMaxScroll: number;
    beforeScrollTop: number;
    phaseAnchorKey: string;
    beforeOffsetInContent: number | null;
  } | null>(null);
  const topPrependGuardRef = useRef<{
    until: number;
    beforeScrollTop: number;
    deltaHeight: number;
    userScrollDelta: number;
  } | null>(null);
  const momentumStopRef = useRef<{
    cancel: () => void;
    done: () => void;
  } | null>(null);
  // While a paused reader bounces at the top, streamed growth would move the
  // bounce boundary (maxScroll) in column-reverse and shake the bounce.
  // Absorbing the height delta into the content shell paddings keeps
  // scrollHeight constant for the duration of the bounce; the paddings are
  // restored (with a matching scrollTop shift) once the bounce returns into
  // range.
  const topBounceRef = useRef(false);
  const bounceAbsorbRef = useRef<{
    appliedPaddingBottom: number;
    appliedPaddingTop: number;
  } | null>(null);
  const pendingJumpIndexRef = useRef<number | null>(null);
  const pendingTailScrollRef = useRef(false);
  const prevTimelineForAnchorRef = useRef<TimelineItem[] | null>(null);
  const followStreamVersionRef = useRef(0);
  const lastSessionIdRef = useRef<string | null>(null);
  const previousLoadingRef = useRef(loading);
  const lastPendingUserKeyRef = useRef("");
  const targetSeqScrollKeyRef = useRef("");
  const viewportStickFrameRef = useRef<number | null>(null);

  const [showJumpToLatest, setShowJumpToLatest] = useState(false);
  const [userSummaryHoverOpen, setUserSummaryHoverOpen] = useState(false);
  const [userSummaryPinnedOpen, setUserSummaryPinnedOpen] = useState(false);
  const [taskPanelHoverOpen, setTaskPanelHoverOpen] = useState(false);
  const [taskPanelPinnedOpen, setTaskPanelPinnedOpen] = useState(false);
  const taskPanelOpen = taskPanelHoverOpen || taskPanelPinnedOpen;
  const taskItems = latestTaskList?.items || [];
  const completedTaskCount = taskItems.filter((item) => {
    const status = `${item?.status || ""}`.trim().toLowerCase();
    return status === "complete" || status === "completed" || status === "done";
  }).length;
  const [currentUserMessageIndex, setCurrentUserMessageIndex] = useState(0);

  const latestUserIndex = timeline.reduce(
    (last, item, index) => (item.type === "user_text" ? index : last),
    -1,
  );
  const latestCompletedReplyIndex = useMemo(() => {
    for (let index = timeline.length - 1; index >= 0; index -= 1) {
      if (
        timeline[index].type === "assistant_text" &&
        (timeline[index + 1]?.type === "user_text" ||
          (index === timeline.length - 1 && !isStreaming))
      ) {
        return index;
      }
    }
    return -1;
  }, [timeline, isStreaming]);

  const toolViewCache = useMemo<ToolCallViewCache>(
    () => ({ expanded: new Map(), details: new Map() }),
    [rootId, sessionKey],
  );
  const duplicatedToolCallIds = useMemo(() => {
    const counts = new Map<string, number>();
    for (const item of timeline) {
      if (item.type !== "tool") continue;
      const callId = item.toolCall?.callId || "";
      if (!callId) continue;
      counts.set(callId, (counts.get(callId) || 0) + 1);
    }
    return new Set(
      Array.from(counts)
        .filter(([, count]) => count > 1)
        .map(([callId]) => callId),
    );
  }, [timeline]);
  const duplicatedThoughtIds = useMemo(() => {
    const counts = new Map<string, number>();
    for (const item of timeline) {
      if (item.type !== "thought" || !item.thoughtId) continue;
      counts.set(item.thoughtId, (counts.get(item.thoughtId) || 0) + 1);
    }
    return new Set(
      Array.from(counts)
        .filter(([, count]) => count > 1)
        .map(([thoughtId]) => thoughtId),
    );
  }, [timeline]);

  const writeScrollTop = useCallback(
    (container: HTMLDivElement, top: number, behavior: ScrollBehavior = "auto") => {
      const now = performance.now();
      const clamped = clampReverseScrollTop(container, top);
      const recent = ownScrollWritesRef.current.filter((entry) => now - entry.at < 350);
      recent.push({ at: now, offset: clamped, rawOffset: top });
      if (recent.length > 16) {
        recent.splice(0, recent.length - 16);
      }
      ownScrollWritesRef.current = recent;
      if (behavior === "auto" || behavior === "instant") {
        container.scrollTop = clamped;
      } else {
        container.scrollTo({ top: clamped, behavior });
      }
    },
    [],
  );

  const cancelMomentumStop = useCallback(() => {
    const active = momentumStopRef.current;
    if (!active) {
      return;
    }
    momentumStopRef.current = null;
    active.cancel();
  }, []);

  // On iOS WebKit / PWA, writing scrollTop during an active momentum fling
  // leaves UIKit's deceleration animation running so the transcript either
  // overwrites our write or keeps gliding after tapping "Jump to bottom".
  // Briefly toggling overflow-y: hidden across two frames tears down the
  // native momentum animation; the clientWidth guard skips non-overlay desktop
  // scrollbars so desktop layouts never shift.
  const stopScrollMomentum = useCallback(
    (container: HTMLDivElement | null, onRestored?: () => void) => {
      if (!container || typeof window === "undefined") {
        onRestored?.();
        return;
      }
      if (momentumStopRef.current) {
        momentumStopRef.current.done = () => onRestored?.();
        onRestored?.();
        return;
      }
      const { style } = container;
      const prevValue = style.getPropertyValue("overflow-y");
      const prevPriority = style.getPropertyPriority("overflow-y");
      const widthBefore = container.clientWidth;
      style.setProperty("overflow-y", "hidden", "important");
      if (container.clientWidth !== widthBefore) {
        style.setProperty("overflow-y", prevValue, prevPriority);
        onRestored?.();
        return;
      }
      onRestored?.();
      let frame1: number | null = null;
      let frame2: number | null = null;
      const restore = () => {
        if (
          style.getPropertyValue("overflow-y") === "hidden" &&
          style.getPropertyPriority("overflow-y") === "important"
        ) {
          style.setProperty("overflow-y", prevValue, prevPriority);
        }
      };
      const entry = {
        cancel: () => {
          if (frame1 !== null) window.cancelAnimationFrame(frame1);
          if (frame2 !== null) window.cancelAnimationFrame(frame2);
          restore();
        },
        done: () => onRestored?.(),
      };
      momentumStopRef.current = entry;
      frame1 = window.requestAnimationFrame(() => {
        frame1 = null;
        frame2 = window.requestAnimationFrame(() => {
          frame2 = null;
          if (momentumStopRef.current !== entry) {
            return;
          }
          momentumStopRef.current = null;
          restore();
          entry.done();
        });
      });
    },
    [],
  );

  const stickSessionToBottom = useCallback(
    (behavior: ScrollBehavior = "auto") => {
      const container = scrollRef.current;
      if (!container) {
        return;
      }
      holdAboveBottomRef.current = false;
      pendingStreamPinAfterTouchRef.current = false;
      writeScrollTop(container, 0, behavior);
    },
    [writeScrollTop],
  );

  const isViewportHeldByUser = useCallback(
    () =>
      touchActiveRef.current ||
      performance.now() - lastUserScrollAtRef.current < SESSION_USER_SCROLL_SETTLE_MS,
    [],
  );

  const shouldHoldTailPin = useCallback(() => {
    if (!holdAboveBottomRef.current) {
      return isViewportHeldByUser();
    }
    const container = scrollRef.current;
    if (container && getDistanceFromBottom(container) <= 8) {
      holdAboveBottomRef.current = false;
      return isViewportHeldByUser();
    }
    return true;
  }, [isViewportHeldByUser]);

  const isNearSessionTail = useCallback(() => {
    if (!effectiveWindowRef.current.attachedToTail) {
      return false;
    }
    const container = scrollRef.current;
    if (!container) {
      return false;
    }
    const end = scrollEndRef.current;
    if (
      end &&
      end.getBoundingClientRect().top <= container.getBoundingClientRect().bottom + 8
    ) {
      return true;
    }
    return getDistanceFromBottom(container) <= sessionTailPaddingBottom + 40;
  }, [sessionTailPaddingBottom]);

  const captureReadingAnchor = useCallback((): DomReadingAnchor | null => {
    const container = scrollRef.current;
    if (!container) {
      return null;
    }
    const containerTop = container.getBoundingClientRect().top;
    const nodes = Array.from(
      container.querySelectorAll<HTMLElement>("[data-timeline-index]"),
    );
    const node =
      nodes.find((candidate) => candidate.getBoundingClientRect().bottom > containerTop + 1) ||
      nodes[0];
    if (!node) {
      return null;
    }
    const index = Number(node.dataset.timelineIndex || "");
    if (!Number.isInteger(index) || index < 0) {
      return null;
    }
    const entry = turnModelRef.current.entries[index];
    if (!entry) {
      return null;
    }
    const item = entry.item;
    return {
      sessionId: currentSessionIdRef.current,
      renderKey: entry.renderKey,
      index,
      callId: item.type === "tool" ? item.toolCall?.callId || "" : "",
      thoughtId: item.type === "thought" ? item.thoughtId || "" : "",
      itemType: item.type,
      contentHint: "content" in item ? (item.content || "").slice(0, 80) : "",
      top: node.getBoundingClientRect().top - containerTop,
      scrollTop: container.scrollTop,
      clientHeight: container.clientHeight,
      clamped: false,
    };
  }, []);

  // Restore the paddings that absorbed content growth during a top-edge
  // bounce and shift scrollTop by the same amount so the reader's rows stay
  // fixed once the bounce has returned into range.
  const endTopBounceAbsorb = useCallback(() => {
    topBounceRef.current = false;
    const absorb = bounceAbsorbRef.current;
    bounceAbsorbRef.current = null;
    if (!absorb) {
      return;
    }
    const shell = contentShellRef.current;
    if (shell) {
      shell.style.paddingBottom = `${tailPaddingBottomRef.current}px`;
      shell.style.paddingTop = `${SESSION_CONTENT_PADDING_TOP}px`;
    }
    const container = scrollRef.current;
    if (!container) {
      return;
    }
    const absorbed =
      tailPaddingBottomRef.current +
      SESSION_CONTENT_PADDING_TOP -
      absorb.appliedPaddingBottom -
      absorb.appliedPaddingTop;
    if (Math.abs(absorbed) > 0.02) {
      const target = clampReverseScrollTop(
        container,
        container.scrollTop - absorbed,
      );
      if (Math.abs(container.scrollTop - target) > 0.02) {
        writeScrollTop(container, target, "auto");
      }
    }
    readingAnchorRef.current = captureReadingAnchor();
  }, [captureReadingAnchor, writeScrollTop]);

  const absorbTopBounceGrowth = useCallback((delta: number) => {
    const shell = contentShellRef.current;
    if (!shell || Math.abs(delta) <= 0.05) {
      return;
    }
    const baseBottom = tailPaddingBottomRef.current;
    const baseTop = SESSION_CONTENT_PADDING_TOP;
    const absorb = bounceAbsorbRef.current;
    const prevBottom = absorb ? absorb.appliedPaddingBottom : baseBottom;
    const prevTop = absorb ? absorb.appliedPaddingTop : baseTop;
    const baseTotal = baseBottom + baseTop;
    const desiredTotal = Math.max(
      0,
      Math.min(baseTotal + 2400, prevBottom + prevTop - delta),
    );
    // Growth (desiredTotal < baseTotal) shrinks the bottom padding first so
    // the visible rows stay put; only then the top padding, which keeps
    // scrollHeight constant (protecting the bounce boundary) at the cost of
    // shifting the rows by the excess. Collapse grows the bottom padding.
    const shrink = Math.max(0, baseTotal - desiredTotal);
    const bottomShrink = Math.min(baseBottom, shrink);
    const topShrink = shrink - bottomShrink;
    const expandedBottom =
      desiredTotal > baseTotal ? desiredTotal - baseTotal : 0;
    const nextBottom = baseBottom - bottomShrink + expandedBottom;
    const nextTop = baseTop - topShrink;
    bounceAbsorbRef.current = {
      appliedPaddingBottom: nextBottom,
      appliedPaddingTop: nextTop,
    };
    if (Math.abs(nextBottom - prevBottom) > 0.02) {
      shell.style.paddingBottom = `${nextBottom}px`;
    }
    if (Math.abs(nextTop - prevTop) > 0.02) {
      shell.style.paddingTop = `${nextTop}px`;
    }
  }, []);

  const isTranscriptBouncing = useCallback(
    (el: HTMLElement | null) =>
      !!el && (isOverscrollBounce(el) || topBounceRef.current),
    [],
  );

  // A re-render can rewrite the content shell's inline shorthand padding
  // while a top bounce is being absorbed; re-assert the absorbed values.
  useLayoutEffect(() => {
    const absorb = bounceAbsorbRef.current;
    const shell = contentShellRef.current;
    if (!absorb || !shell) {
      return;
    }
    const appliedBottom = `${absorb.appliedPaddingBottom}px`;
    if (shell.style.paddingBottom !== appliedBottom) {
      shell.style.paddingBottom = appliedBottom;
    }
    const appliedTop = `${absorb.appliedPaddingTop}px`;
    if (shell.style.paddingTop !== appliedTop) {
      shell.style.paddingTop = appliedTop;
    }
  });

  const resumeFollowing = useCallback((options?: { holdAboveBottom?: boolean }) => {
    intentionalPauseRef.current = false;
    touchPauseRef.current = false;
    isFollowingRef.current = true;
    const container = scrollRef.current;
    holdAboveBottomRef.current =
      !!options?.holdAboveBottom &&
      !!container &&
      getDistanceFromBottom(container) > 8;
    readingAnchorRef.current = null;
    if (topSubpixelHeightRef.current !== 2) {
      topSubpixelHeightRef.current = 2;
      if (topSubpixelRef.current) {
        topSubpixelRef.current.style.height = "2px";
      }
    }
    if (tailSubpixelHeightRef.current !== 2) {
      tailSubpixelHeightRef.current = 2;
      if (scrollEndRef.current) {
        scrollEndRef.current.style.height = "2px";
      }
    }
    setShowJumpToLatest(false);
  }, []);

  const jumpToLatest = useCallback(
    (behavior: ScrollBehavior = "auto") => {
      endTopBounceAbsorb();
      pendingJumpIndexRef.current = null;
      bottomAppendAnchorRef.current = null;
      resumeFollowing();
      const win = effectiveWindowRef.current;
      const total = timelineRef.current.length;
      const needsWindowReset =
        !win.attachedToTail ||
        win.end <= win.start ||
        win.end - win.start > SESSION_TAIL_KEEP_MAX_ITEMS;
      if (needsWindowReset) {
        const tail = computeTailWindow(turnModelRef.current.turns, total);
        pendingTailScrollRef.current = true;
        setWindowState({
          sessionId: currentSessionIdRef.current,
          initialized: total > 0,
          ...tail,
        });
        stopScrollMomentum(scrollRef.current, () => {
          if (isFollowingRef.current && !touchActiveRef.current) {
            stickSessionToBottom("auto");
          }
        });
        return;
      }
      stopScrollMomentum(scrollRef.current, () => {
        if (isFollowingRef.current && !touchActiveRef.current) {
          stickSessionToBottom(behavior);
        }
      });
    },
    [endTopBounceAbsorb, resumeFollowing, stickSessionToBottom, stopScrollMomentum],
  );

  const pauseSessionFollowing = useCallback(() => {
    readingAnchorRef.current = captureReadingAnchor();
    if (isFollowingRef.current) {
      pauseOriginTopRef.current = scrollRef.current?.scrollTop ?? 0;
    }
    lastUserScrollAtRef.current = 0;
    intentionalPauseRef.current = true;
    touchPauseRef.current = false;
    isFollowingRef.current = false;
    holdAboveBottomRef.current = false;
    pendingStreamPinAfterTouchRef.current = false;
    pendingJumpIndexRef.current = null;
    if (viewportStickFrameRef.current !== null) {
      window.cancelAnimationFrame(viewportStickFrameRef.current);
      viewportStickFrameRef.current = null;
    }
    window.requestAnimationFrame(() => {
      const container = scrollRef.current;
      if (!container || isFollowingRef.current) {
        return;
      }
      const distanceFromBottom = getDistanceFromBottom(container);
      if (!effectiveWindowRef.current.attachedToTail || distanceFromBottom > 40) {
        setShowJumpToLatest(true);
      }
    });
  }, [captureReadingAnchor]);

  const prepareCollapseAnchor = useCallback(() => {
    if (isFollowingRef.current) {
      return;
    }
    readingAnchorRef.current = captureReadingAnchor();
    lastUserScrollAtRef.current = 0;
  }, [captureReadingAnchor]);

  // Synchronously restore the paused reader's anchored row after content grows
  // or shrinks below them in column-reverse coordinates, before the browser
  // paints. Separating user scroll deltas from pure layout shifts lets us cancel
  // newly appended streaming blocks immediately without a dead zone and without
  // fighting active user scrolling or top prepends.
  const reconcileReadingAnchor = useCallback(() => {
    const container = scrollRef.current;
    const anchor = readingAnchorRef.current;
    if (
      !container ||
      isFollowingRef.current ||
      !anchor ||
      anchor.sessionId !== currentSessionIdRef.current
    ) {
      return;
    }
    if (isTranscriptBouncing(container)) {
      return;
    }
    const nodes = Array.from(
      container.querySelectorAll<HTMLElement>("[data-timeline-index]"),
    );
    if (nodes.length === 0) {
      return;
    }
    const entries = turnModelRef.current.entries;
    const pickNearest = (candidates: HTMLElement[]) =>
      candidates.reduce((best, candidate) => {
        const bestDist = Math.abs(Number(best.dataset.timelineIndex || 0) - anchor.index);
        const candDist = Math.abs(Number(candidate.dataset.timelineIndex || 0) - anchor.index);
        return candDist < bestDist ? candidate : best;
      });

    let matchedNode: HTMLElement | null = null;
    if (anchor.callId) {
      const matches = nodes.filter((node) => node.dataset.callId === anchor.callId);
      if (matches.length > 0) {
        matchedNode = pickNearest(matches);
      }
    }
    if (!matchedNode && anchor.thoughtId) {
      const matches = nodes.filter((node) => node.dataset.thoughtId === anchor.thoughtId);
      if (matches.length > 0) {
        matchedNode = pickNearest(matches);
      }
    }
    if (!matchedNode && anchor.renderKey) {
      const exact = nodes.find((node) => node.dataset.anchorKey === anchor.renderKey);
      if (exact) {
        const exactIdx = Number(exact.dataset.timelineIndex || -1);
        const exactItem = entries[exactIdx]?.item;
        const assistantMatches =
          anchor.itemType !== "assistant_text" ||
          !anchor.contentHint ||
          (!!exactItem &&
            "content" in exactItem &&
            (exactItem.content || "").startsWith(anchor.contentHint));
        if (assistantMatches) {
          matchedNode = exact;
        }
      }
    }
    if (!matchedNode && anchor.contentHint) {
      const matches = nodes.filter((node) => {
        const idx = Number(node.dataset.timelineIndex || -1);
        const entryItem = entries[idx]?.item;
        return (
          entryItem?.type === anchor.itemType &&
          "content" in entryItem &&
          (entryItem.content || "").startsWith(anchor.contentHint)
        );
      });
      if (matches.length > 0) {
        matchedNode = pickNearest(matches);
      }
    }
    if (!matchedNode) {
      return;
    }

    const containerTop = container.getBoundingClientRect().top;
    const afterTop = matchedNode.getBoundingClientRect().top - containerTop;
    const maxScroll = getMaxScroll(container);
    // The browser clamps a column-reverse scrollTop into the shrunken
    // [-maxScroll, 0] range as soon as content below the reader collapses,
    // before this layout effect runs. That clamp is a layout consequence, not
    // the reader scrolling; feeding it into targetTop as a scroll delta pulled
    // the target above the viewport and scrolled the anchor row away.
    const anchorScrollTop = Math.max(-maxScroll, Math.min(0, anchor.scrollTop));
    const targetTop = anchor.clamped
      ? anchor.top
      : anchor.top -
        (container.scrollTop - anchorScrollTop) +
        (container.clientHeight - anchor.clientHeight);
    const layoutDelta = afterTop - targetTop;
    if (Math.abs(layoutDelta) <= 0.02) {
      // A browser scrollTop clamp after content below the reader shrank keeps
      // the anchor row at the same screen offset while its recorded scrollTop
      // falls out of the new scroll range. Refresh the anchor from the clamped
      // viewport so the next layout change measures only real layout deltas
      // instead of treating that earlier clamp as a reader scroll.
      if (
        Math.abs(anchor.scrollTop - anchorScrollTop) > 0.02 ||
        Math.abs(anchor.scrollTop - container.scrollTop) > 0.02 ||
        Math.abs(anchor.clientHeight - container.clientHeight) > 0.02
      ) {
        readingAnchorRef.current = {
          ...anchor,
          top: afterTop,
          scrollTop: container.scrollTop,
          clientHeight: container.clientHeight,
        };
      }
      return;
    }
    const initialScrollTop = container.scrollTop;
    const desired = initialScrollTop + layoutDelta;
    // In column-reverse coordinates [-maxScroll, 0], desired > 1 means content
    // below the reader shrank so the anchor cannot sit at its old offset yet;
    // clamp toward the anchor so it stays in view, but keep the original
    // anchor intact (marked clamped) until room returns.
    //
    // Try writing the exact desired offset first so engines that support
    // fractional scrollTop (iOS WebKit / high-DPR compositors) keep native
    // sub-pixel alignment without touching the bottom spacer.
    const exactTarget = clampReverseScrollTop(container, desired);
    if (Math.abs(container.scrollTop - exactTarget) > 0.02) {
      writeScrollTop(container, exactTarget, "auto");
    }
    const withinRange = desired <= 1.5 && desired >= -maxScroll - 1.5;
    if (withinRange) {
      let postTop = matchedNode.getBoundingClientRect().top - containerTop;
      let residual = postTop - targetTop;
      // On engines that truncate scrollTop toward 0 (e.g. Blink at 1x DPR
      // where -320.7 truncates to -320, leaving residual = -0.7), step to the
      // nearest integer so the residual stays within [-0.5, +0.5].
      if (Math.abs(residual) > 0.5) {
        const roundedTarget = clampReverseScrollTop(
          container,
          Math.round(container.scrollTop + residual),
        );
        if (Math.abs(container.scrollTop - roundedTarget) >= 0.5) {
          writeScrollTop(container, roundedTarget, "auto");
          postTop = matchedNode.getBoundingClientRect().top - containerTop;
          residual = postTop - targetTop;
        }
      }

      if (
        scrollEndRef.current &&
        Math.abs(residual) > 0.02 &&
        Math.abs(residual) <= 1.5
      ) {
        // Blink quantizes scrollTop to integer CSS pixels, while column-reverse
        // aligns flex children to the fractional bottom height. Absorb the
        // remaining sub-pixel residual into the bottom spacer, then re-measure
        // immediately so any WebKit integer scrollOrigin snap (±1px) is
        // corrected synchronously before paint.
        const prevHeight = tailSubpixelHeightRef.current;
        const prevScrollTop = container.scrollTop;
        const prevAbsResidual = Math.abs(residual);

        let nextHeight = prevHeight + residual;
        let scrollAdjust = 0;
        // Growing the bottom spacer by +1px increases maxScroll by +1px too,
        // so wrapping nextHeight up from < 1 remains valid even when the
        // reader is already resting at the top edge (scrollTop === -maxScroll).
        while (nextHeight < 1 && maxScroll > 0) {
          nextHeight += 1;
          scrollAdjust -= 1;
        }
        while (nextHeight > 3 && container.scrollTop + scrollAdjust + 1 <= 0) {
          nextHeight -= 1;
          scrollAdjust += 1;
        }
        nextHeight = Math.max(0.5, Math.min(4, nextHeight));
        // Preserve 1/64px LayoutUnit precision (6 decimals): truncating to 3
        // decimals can drop contentHeight 1/64px below an integer scrollHeight
        // at the top edge, causing Blink to clamp scrollTop by 1px.
        const roundedHeight = Math.round(nextHeight * 1000000) / 1000000;
        tailSubpixelHeightRef.current = roundedHeight;
        scrollEndRef.current.style.height = `${roundedHeight}px`;
        if (scrollAdjust !== 0) {
          const adjustedTop = clampReverseScrollTop(
            container,
            container.scrollTop + scrollAdjust,
          );
          if (Math.abs(container.scrollTop - adjustedTop) > 0.02) {
            writeScrollTop(container, adjustedTop, "auto");
          }
        }

        let afterSpacerResidual =
          matchedNode.getBoundingClientRect().top - containerTop - targetTop;
        if (Math.abs(afterSpacerResidual) >= 0.5) {
          const slipFix = clampReverseScrollTop(
            container,
            container.scrollTop + afterSpacerResidual,
          );
          if (Math.abs(container.scrollTop - slipFix) > 0.02) {
            writeScrollTop(container, slipFix, "auto");
            afterSpacerResidual =
              matchedNode.getBoundingClientRect().top - containerTop - targetTop;
          }
          if (Math.abs(afterSpacerResidual) > 0.5) {
            const roundedSlipFix = clampReverseScrollTop(
              container,
              Math.round(container.scrollTop + afterSpacerResidual),
            );
            if (Math.abs(container.scrollTop - roundedSlipFix) >= 0.5) {
              writeScrollTop(container, roundedSlipFix, "auto");
              afterSpacerResidual =
                matchedNode.getBoundingClientRect().top - containerTop - targetTop;
            }
          }
        }

        // If shrinking the spacer at the top edge pushed contentHeight a hair
        // below an integer scrollHeight and Blink clamped scrollTop upward by
        // 1px, nudge the spacer up by 1/32px to restore maxScroll and scrollTop.
        if (
          afterSpacerResidual <= -0.5 &&
          Math.abs(afterSpacerResidual) > prevAbsResidual + 0.05
        ) {
          const nudgedHeight = Math.min(
            4,
            Math.round((roundedHeight + 0.03125) * 1000000) / 1000000,
          );
          tailSubpixelHeightRef.current = nudgedHeight;
          scrollEndRef.current.style.height = `${nudgedHeight}px`;
          const targetScrollTop = clampReverseScrollTop(
            container,
            prevScrollTop + scrollAdjust,
          );
          if (Math.abs(container.scrollTop - targetScrollTop) > 0.02) {
            writeScrollTop(container, targetScrollTop, "auto");
          }
          afterSpacerResidual =
            matchedNode.getBoundingClientRect().top - containerTop - targetTop;
        }

        if (Math.abs(afterSpacerResidual) > prevAbsResidual + 0.05) {
          tailSubpixelHeightRef.current = prevHeight;
          scrollEndRef.current.style.height = `${prevHeight}px`;
          const restoreTop = clampReverseScrollTop(container, prevScrollTop);
          if (Math.abs(container.scrollTop - restoreTop) > 0.02) {
            writeScrollTop(container, restoreTop, "auto");
          }
        }
      }
    }
    pauseOriginTopRef.current += container.scrollTop - initialScrollTop;
    if (withinRange) {
      // Preserve the original anchor.top instead of re-capturing a quantized
      // post-write offset so sub-pixel rounding never accumulates into drift.
      const matchedIndex = Number(matchedNode.dataset.timelineIndex || anchor.index);
      readingAnchorRef.current = {
        ...anchor,
        renderKey: matchedNode.dataset.anchorKey || anchor.renderKey,
        index:
          Number.isInteger(matchedIndex) && matchedIndex >= 0
            ? matchedIndex
            : anchor.index,
        top: targetTop,
        scrollTop: container.scrollTop,
        clientHeight: container.clientHeight,
        clamped: false,
      };
    } else if (!anchor.clamped) {
      readingAnchorRef.current = { ...anchor, clamped: true };
    }
  }, [writeScrollTop]);

  // In a flex-direction: column-reverse scroller, prepending older messages at
  // the visual top extends the negative scroll range without changing scrollTop
  // or interrupting native iOS 120fps momentum.
  const loadEarlier = useCallback(
    (options?: { auto?: boolean }) => {
      const auto = options?.auto === true;
      const win = effectiveWindowRef.current;
      if (win.start <= 0) {
        return;
      }
      const nextStart = computeEarlierWindowStart(
        turnModelRef.current.turns,
        win.start,
        auto ? 80 : 120,
        auto ? 100 : 160,
      );
      if (nextStart >= win.start) {
        return;
      }
      const now = performance.now();
      const container = scrollRef.current;
      // History prepends must not land while the scroller is rubber banding at
      // the top: extending the negative range mid-bounce turns the bounce
      // offset into a real scroll position and snaps the reader. Automatic
      // loads retry once the bounce settles; an explicit button press ends the
      // bounce absorb first and proceeds.
      if (container && isTranscriptBouncing(container)) {
        if (auto) {
          return;
        }
        endTopBounceAbsorb();
      }
      const content = scrollEndRef.current?.parentElement || null;
      const isRecentTouch =
        touchActiveRef.current ||
        (lastTouchAtRef.current > 0 &&
          lastTouchAtRef.current >= lastWheelScrollAtRef.current &&
          now - lastTouchAtRef.current < 5000);
      const beforeMaxScroll = container ? getMaxScroll(container) : 0;
      const cancelSmoothScroll = !isRecentTouch;
      let phaseAnchorKey = "";
      let beforeOffsetInContent: number | null = null;
      if (!cancelSmoothScroll && container && content && beforeMaxScroll > 1) {
        const containerTop = container.getBoundingClientRect().top;
        const nodes = Array.from(
          container.querySelectorAll<HTMLElement>("[data-timeline-index]"),
        );
        const visibleNode =
          nodes.find((candidate) => candidate.getBoundingClientRect().bottom > containerTop + 1) ||
          nodes[nodes.length - 1];
        if (visibleNode?.dataset.anchorKey) {
          phaseAnchorKey = visibleNode.dataset.anchorKey;
          beforeOffsetInContent =
            visibleNode.getBoundingClientRect().top -
            content.getBoundingClientRect().top;
        }
      }
      pendingTopPrependRef.current = {
        // Only run the Blink compositor wheel smooth-scroll 1px nudge on
        // non-touch top prepends — never during iOS touch momentum where
        // poking scrollTop causes UIScrollView jitter.
        cancelSmoothScroll,
        wasUnscrollable: beforeMaxScroll <= 1,
        beforeMaxScroll,
        beforeScrollTop: container ? container.scrollTop : 0,
        phaseAnchorKey,
        beforeOffsetInContent,
      };
      if (!readingAnchorRef.current) {
        readingAnchorRef.current = captureReadingAnchor();
      }
      isFollowingRef.current = false;
      touchPauseRef.current = false;
      holdAboveBottomRef.current = false;
      pendingStreamPinAfterTouchRef.current = false;
      lastAutoEdgeLoadAtRef.current = now;
      setWindowState({
        sessionId: currentSessionIdRef.current,
        initialized: true,
        start: nextStart,
        end: win.end,
        attachedToTail: win.attachedToTail,
      });
    },
    [captureReadingAnchor, endTopBounceAbsorb],
  );

  const loadNewer = useCallback(() => {
    const win = effectiveWindowRef.current;
    const total = timelineRef.current.length;
    if (win.attachedToTail || win.end >= total) {
      return;
    }
    const next = computeNewerWindowEnd(turnModelRef.current.turns, win.end, total);
    const container = scrollRef.current;
    if (container) {
      const containerTop = container.getBoundingClientRect().top;
      const firstVisible =
        Array.from(
          container.querySelectorAll<HTMLElement>("[data-timeline-index]"),
        ).find((node) => node.getBoundingClientRect().bottom > containerTop + 1) ||
        container.querySelector<HTMLElement>("[data-timeline-index]");
      if (firstVisible?.dataset.anchorKey) {
        bottomAppendAnchorRef.current = {
          anchorKey: firstVisible.dataset.anchorKey,
          beforeTop: firstVisible.getBoundingClientRect().top - containerTop,
        };
      }
    }
    touchPauseRef.current = false;
    lastAutoEdgeLoadAtRef.current = performance.now();
    setWindowState({
      sessionId: currentSessionIdRef.current,
      initialized: true,
      start: win.start,
      end: next.end,
      attachedToTail: next.attachedToTail,
    });
  }, []);

  const scrollNodeToCenter = useCallback(
    (container: HTMLDivElement, node: HTMLElement) => {
      const containerRect = container.getBoundingClientRect();
      const nodeRect = node.getBoundingClientRect();
      const desired =
        container.scrollTop +
        nodeRect.top -
        containerRect.top -
        container.clientHeight / 2 +
        nodeRect.height / 2;
      const clamped = clampReverseScrollTop(container, desired);
      writeScrollTop(container, clamped, "auto");
      setShowJumpToLatest(
        !effectiveWindowRef.current.attachedToTail || Math.max(0, -clamped) > 40,
      );
      readingAnchorRef.current = captureReadingAnchor();
    },
    [captureReadingAnchor, writeScrollTop],
  );

  const jumpToTimelineIndex = useCallback(
    (targetIndex: number) => {
      const total = timelineRef.current.length;
      if (targetIndex < 0 || targetIndex >= total) {
        return;
      }
      endTopBounceAbsorb();
      intentionalPauseRef.current = true;
      touchPauseRef.current = false;
      isFollowingRef.current = false;
      holdAboveBottomRef.current = false;
      pendingStreamPinAfterTouchRef.current = false;
      bottomAppendAnchorRef.current = null;
      const win = effectiveWindowRef.current;
      const container = scrollRef.current;
      if (targetIndex >= win.start && targetIndex < win.end && container) {
        const node = container.querySelector<HTMLElement>(
          `[data-timeline-index="${targetIndex}"]`,
        );
        if (node) {
          stopScrollMomentum(container, () => {
            const latestContainer = scrollRef.current;
            const latestNode = latestContainer?.querySelector<HTMLElement>(
              `[data-timeline-index="${targetIndex}"]`,
            );
            if (latestContainer && latestNode && !touchActiveRef.current) {
              scrollNodeToCenter(latestContainer, latestNode);
            }
          });
          return;
        }
      }
      pendingJumpIndexRef.current = targetIndex;
      stopScrollMomentum(container);
      const nextWin = computeJumpWindow(turnModelRef.current.turns, targetIndex, total);
      setWindowState({
        sessionId: currentSessionIdRef.current,
        initialized: true,
        ...nextWin,
      });
      setShowJumpToLatest(true);
    },
    [endTopBounceAbsorb, scrollNodeToCenter, stopScrollMomentum],
  );

  // Center the active search highlight inside its scrollable ancestors (both
  // vertical capped bodies like thinking/tool cards AND horizontal overflow
  // blocks like long code lines, ANSI output, and wide tables) and then inside
  // the column-reverse transcript.
  const scrollSearchMatchIntoView = useCallback(
    (mark: HTMLElement) => {
      const container = scrollRef.current;
      if (!container) return false;
      for (
        let node = mark.parentElement;
        node && node !== container;
        node = node.parentElement
      ) {
        const canScrollY = node.scrollHeight > node.clientHeight + 1;
        const canScrollX = node.scrollWidth > node.clientWidth + 1;
        if (!canScrollY && !canScrollX) continue;
        const style = window.getComputedStyle(node);
        const scrollY = canScrollY && isScrollableOverflow(style.overflowY);
        const scrollX = canScrollX && isScrollableOverflow(style.overflowX);
        if (!scrollY && !scrollX) continue;
        const nodeRect = node.getBoundingClientRect();
        const markRect = getSearchMatchRect(mark);
        if (scrollY) {
          const deltaY =
            markRect.top +
            Math.min(markRect.height, nodeRect.height) / 2 -
            (nodeRect.top + nodeRect.height / 2);
          const maxScrollY = Math.max(0, node.scrollHeight - node.clientHeight);
          const nextTop = Math.max(
            0,
            Math.min(maxScrollY, node.scrollTop + deltaY),
          );
          if (Math.abs(nextTop - node.scrollTop) > 0.5) {
            node.scrollTop = nextTop;
          }
        }
        if (scrollX) {
          const deltaX =
            markRect.left +
            Math.min(markRect.width, nodeRect.width) / 2 -
            (nodeRect.left + nodeRect.width / 2);
          const maxScrollX = Math.max(0, node.scrollWidth - node.clientWidth);
          const nextLeft = Math.max(
            0,
            Math.min(maxScrollX, node.scrollLeft + deltaX),
          );
          if (Math.abs(nextLeft - node.scrollLeft) > 0.5) {
            node.scrollLeft = nextLeft;
          }
        }
      }
      const containerRect = container.getBoundingClientRect();
      const markRect = getSearchMatchRect(mark);
      const markCenter =
        markRect.top + Math.min(markRect.height, container.clientHeight) / 2;
      const containerCenter = containerRect.top + container.clientHeight / 2;
      const desired = clampReverseScrollTop(
        container,
        container.scrollTop + (markCenter - containerCenter),
      );
      if (Math.abs(desired - container.scrollTop) > 0.5) {
        writeScrollTop(container, desired, "auto");
      }
      setShowJumpToLatest(
        !effectiveWindowRef.current.attachedToTail || Math.max(0, -desired) > 40,
      );
      readingAnchorRef.current = captureReadingAnchor();
      return true;
    },
    [captureReadingAnchor, writeScrollTop],
  );

  // Measure Chrome-like scrollbar tick positions for all in-session search
  // matches relative to the transcript scroll content.
  const measureSessionSearchScrollbarTicks = useCallback(() => {
    const container = scrollRef.current;
    const shell = contentShellRef.current;
    if (
      !sessionSearchOpen ||
      sessionSearchMatchCount === 0 ||
      !container ||
      !shell
    ) {
      setSessionSearchScrollbarTicks((prev) => (prev.length === 0 ? prev : []));
      return;
    }
    const shellRect = shell.getBoundingClientRect();
    const shellHeight = Math.max(container.scrollHeight, shellRect.height, 1);
    const trackHeight = Math.max(1, container.clientHeight - 4);
    const nextScrollbarWidth = Math.max(
      0,
      container.offsetWidth - container.clientWidth,
    );
    setSessionSearchScrollbarWidth((prev) =>
      prev === nextScrollbarWidth ? prev : nextScrollbarWidth,
    );
    const win = effectiveWindowRef.current;
    const rawTicks: SessionSearchScrollbarTick[] = [];
    const activeItemIndex = activeSessionSearchMatch?.itemIndex ?? -1;

    for (const [itemIndex] of sessionSearchMatchesByItem) {
      if (itemIndex < win.start) {
        rawTicks.push({
          ratio: 0.004,
          active: itemIndex === activeItemIndex,
        });
        continue;
      }
      if (itemIndex >= win.end) {
        rawTicks.push({
          ratio: 0.996,
          active: itemIndex === activeItemIndex,
        });
        continue;
      }
      const row = container.querySelector<HTMLElement>(
        `[data-timeline-index="${itemIndex}"]`,
      );
      if (!row) {
        continue;
      }
      const rowRect = row.getBoundingClientRect();
      const marks = Array.from(
        row.querySelectorAll<HTMLElement>(`mark.${SESSION_SEARCH_HIT_CLASS}`),
      );
      if (marks.length > 0) {
        const stride = marks.length > 120 ? Math.ceil(marks.length / 120) : 1;
        let sawActiveMark = false;
        for (let i = 0; i < marks.length; i += 1) {
          const mark = marks[i];
          const isActiveMark = mark.classList.contains(
            SESSION_SEARCH_HIT_ACTIVE_CLASS,
          );
          if (isActiveMark) {
            sawActiveMark = true;
          } else if (stride > 1 && i % stride !== 0 && i !== marks.length - 1) {
            continue;
          }
          const markRect = getSearchMatchRect(mark);
          const centerY = Math.max(
            rowRect.top,
            Math.min(rowRect.bottom, markRect.top + markRect.height / 2),
          );
          const ratio = Math.max(
            0,
            Math.min(1, (centerY - shellRect.top) / shellHeight),
          );
          rawTicks.push({ ratio, active: isActiveMark });
        }
        if (itemIndex === activeItemIndex && !sawActiveMark) {
          const rowCenterY = rowRect.top + rowRect.height / 2;
          const ratio = Math.max(
            0,
            Math.min(1, (rowCenterY - shellRect.top) / shellHeight),
          );
          rawTicks.push({ ratio, active: true });
        }
      } else {
        const rowCenterY = rowRect.top + rowRect.height / 2;
        const ratio = Math.max(
          0,
          Math.min(1, (rowCenterY - shellRect.top) / shellHeight),
        );
        rawTicks.push({ ratio, active: itemIndex === activeItemIndex });
      }
    }

    const nextTicks = clusterSessionSearchScrollbarTicks(rawTicks, trackHeight);
    setSessionSearchScrollbarTicks((prev) => {
      if (
        prev.length === nextTicks.length &&
        prev.every(
          (tick, idx) =>
            tick.active === nextTicks[idx].active &&
            Math.abs(tick.ratio - nextTicks[idx].ratio) < 0.0005,
        )
      ) {
        return prev;
      }
      return nextTicks;
    });
  }, [
    activeSessionSearchMatch?.itemIndex,
    sessionSearchMatchCount,
    sessionSearchMatchesByItem,
    sessionSearchOpen,
  ]);

  useEffect(() => {
    if (!sessionSearchOpen || sessionSearchMatchCount === 0) {
      setSessionSearchScrollbarTicks((prev) => (prev.length === 0 ? prev : []));
      return;
    }
    let frame: number | null = null;
    let followUpFrame: number | null = null;
    const scheduleMeasure = () => {
      if (frame !== null) return;
      frame = window.requestAnimationFrame(() => {
        frame = null;
        measureSessionSearchScrollbarTicks();
      });
    };
    scheduleMeasure();
    // Re-measure one frame later so card expansions / highlight mounts settle.
    followUpFrame = window.requestAnimationFrame(() => {
      followUpFrame = window.requestAnimationFrame(() => {
        followUpFrame = null;
        measureSessionSearchScrollbarTicks();
      });
    });
    let observer: ResizeObserver | null = null;
    if (typeof ResizeObserver !== "undefined") {
      observer = new ResizeObserver(scheduleMeasure);
      if (contentShellRef.current) observer.observe(contentShellRef.current);
      if (scrollRef.current) observer.observe(scrollRef.current);
    }
    return () => {
      if (frame !== null) window.cancelAnimationFrame(frame);
      if (followUpFrame !== null) window.cancelAnimationFrame(followUpFrame);
      observer?.disconnect();
    };
  }, [
    activeSessionSearchIndex,
    effectiveWindow.end,
    effectiveWindow.start,
    measureSessionSearchScrollbarTicks,
    sessionSearchMatchCount,
    sessionSearchOpen,
    sessionSearchRevealToken,
    streamVersion,
  ]);

  // Scroll to the active in-session search match whenever it changes and
  // re-arm card expansion so collapsed matches reveal their detail. After the
  // jump mounts/expands the row, center the highlighted <mark> itself so a
  // match deep inside a thinking block, tool output, or wide block is visible.
  useEffect(() => {
    if (!sessionSearchOpen) {
      lastSessionSearchJumpKeyRef.current = "";
      return;
    }
    if (pendingSessionSearchAnchorSyncRef.current) {
      return;
    }
    if (!activeSessionSearchMatch) {
      return;
    }
    const key = `${sessionSearchMatchKey(activeSessionSearchMatch)}#${sessionSearchJumpNonce}`;
    if (lastSessionSearchJumpKeyRef.current === key) {
      return;
    }
    lastSessionSearchJumpKeyRef.current = key;
    setSessionSearchRevealToken((token) => token + 1);
    jumpToTimelineIndex(activeSessionSearchMatch.itemIndex);
    const targetIndex = activeSessionSearchMatch.itemIndex;
    let cancelled = false;
    let frame: number | null = null;
    const deadline = performance.now() + 2000;
    let revealFrames = 0;
    const reveal = () => {
      if (cancelled) return;
      const container = scrollRef.current;
      const row = container?.querySelector<HTMLElement>(
        `[data-timeline-index="${targetIndex}"]`,
      );
      const mark = row?.querySelector<HTMLElement>(
        `mark.${SESSION_SEARCH_HIT_CLASS}.${SESSION_SEARCH_HIT_ACTIVE_CLASS}`,
      );
      if (mark && container) {
        // Deferred momentum-stop restores and expansion layout reconciliation
        // can land a frame or two after the first scroll; keep re-centering
        // briefly until the mark stays inside the transcript and block viewports.
        const fullyVisible = isSearchMatchVisibleInContainer(mark, container);
        if (revealFrames === 0 || !fullyVisible) {
          scrollSearchMatchIntoView(mark);
        }
        revealFrames += 1;
        if (revealFrames < 8) {
          frame = window.requestAnimationFrame(reveal);
        }
        return;
      }
      if (performance.now() < deadline) {
        frame = window.requestAnimationFrame(reveal);
      }
    };
    frame = window.requestAnimationFrame(reveal);
    return () => {
      cancelled = true;
      if (frame !== null) {
        window.cancelAnimationFrame(frame);
      }
    };
  }, [
    activeSessionSearchMatch,
    jumpToTimelineIndex,
    scrollSearchMatchIntoView,
    sessionSearchJumpNonce,
    sessionSearchOpen,
  ]);

  // Ctrl/Cmd+F opens the in-session search instead of the browser find bar;
  // F3 / Shift+F3 step through matches only while our search bar is open so
  // the browser's own find (or other handlers) keeps F3/Enter when it is
  // active. Drawer viewers only claim shortcuts while focus is inside them.
  useEffect(() => {
    if (!sessionKey) return;
    const viewerOwnsShortcut = (event: KeyboardEvent) => {
      if (interactionMode !== "drawer") return true;
      const root = sessionSearchRootRef.current;
      const target = event.target as Node | null;
      const active = document.activeElement;
      return (
        !!root &&
        !!((target && root.contains(target)) || (active && root.contains(active)))
      );
    };
    const focusSearchInput = () => {
      const focus = () => {
        sessionSearchInputRef.current?.focus();
        sessionSearchInputRef.current?.select();
      };
      if (sessionSearchInputRef.current) {
        focus();
      } else {
        window.requestAnimationFrame(focus);
      }
    };
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.defaultPrevented) return;
      const key = `${event.key || ""}`;
      const code = `${event.code || ""}`;
      if (key === "Escape" && sessionSearchOpen) {
        if (event.isComposing || event.keyCode === 229) return;
        const target = event.target as HTMLElement | null;
        const tag = `${target?.tagName || ""}`.toLowerCase();
        if (tag !== "input" && tag !== "textarea" && !target?.isContentEditable) {
          closeSessionSearch();
        }
        return;
      }
      if (sessionSearchOpen && (code === "F3" || key === "F3")) {
        if (!viewerOwnsShortcut(event)) return;
        event.preventDefault();
        if (sessionSearchMatchCount === 0) return;
        stepSessionSearch(event.shiftKey ? -1 : 1);
        return;
      }
      if (event.shiftKey || event.altKey || !(event.ctrlKey || event.metaKey)) {
        return;
      }
      if (code !== "KeyF" && key.toLowerCase() !== "f") {
        return;
      }
      // Only the middle region owns in-session search. When the last click or
      // focus was in a sidebar or no region was recorded yet, other handlers
      // (or the browser's native find) handle Ctrl/Cmd+F. Standalone viewers
      // (stories/tests without the app shell tracker) keep the shortcut.
      if (
        isFocusRegionTrackingInstalled() &&
        getLastFocusRegion() !== "main"
      ) {
        return;
      }
      if (!viewerOwnsShortcut(event)) {
        return;
      }
      const input = sessionSearchInputRef.current;
      const inputFocused =
        !!input && (event.target === input || document.activeElement === input);
      if (sessionSearchOpen && inputFocused) {
        // A second Ctrl/Cmd+F from inside our search input hands over to the
        // browser's native find bar: close our search and do not prevent the
        // default action.
        closeSessionSearch();
        return;
      }
      event.preventDefault();
      openSessionSearch();
      if (input && document.activeElement === input) {
        if (!event.isComposing) input.select();
      } else {
        focusSearchInput();
      }
    };
    window.addEventListener("keydown", handleKeyDown);
    return () => window.removeEventListener("keydown", handleKeyDown);
  }, [
    closeSessionSearch,
    interactionMode,
    openSessionSearch,
    sessionKey,
    sessionSearchMatchCount,
    sessionSearchOpen,
    stepSessionSearch,
  ]);

  const locateToolCallInTimeline = useCallback(
    (target: { callId?: string; taskId?: string }): boolean => {
      const callID = `${target?.callId || ""}`.trim();
      const taskID = `${target?.taskId || ""}`.trim();
      const items = timelineRef.current;
      let targetIndex = -1;
      if (callID) {
        for (let i = items.length - 1; i >= 0; i -= 1) {
          const item = items[i];
          if (item.type === "tool" && item.toolCall?.callId === callID) {
            targetIndex = i;
            break;
          }
        }
      }
      if (targetIndex < 0 && taskID) {
        const bareTaskID = taskID.startsWith("subagent:")
          ? taskID.slice("subagent:".length)
          : taskID;
        for (let i = items.length - 1; i >= 0; i -= 1) {
          const item = items[i];
          if (item.type !== "tool") continue;
          const meta = item.toolCall?.meta || {};
          const metaTaskId = `${(meta as any).taskId || ""}`.trim();
          const metaToolUseId = `${(meta as any).toolUseId || ""}`.trim();
          const metaBackgroundTaskId = `${(meta as any).backgroundTaskId || ""}`.trim();
          if (
            (item.toolCall?.callId &&
              (item.toolCall.callId === taskID || item.toolCall.callId === callID)) ||
            (metaTaskId &&
              (metaTaskId === taskID || metaTaskId === bareTaskID)) ||
            (metaToolUseId &&
              (metaToolUseId === taskID ||
                (callID !== "" && metaToolUseId === callID))) ||
            (metaBackgroundTaskId &&
              (metaBackgroundTaskId === taskID ||
                metaBackgroundTaskId === bareTaskID))
          ) {
            targetIndex = i;
            break;
          }
        }
      }
      if (targetIndex < 0) return false;
      const matched = items[targetIndex];
      const locatedCallId =
        (matched.type === "tool" && matched.toolCall?.callId) || callID;
      if (!locatedCallId) return false;
      jumpToTimelineIndex(targetIndex);
      locateTokenRef.current += 1;
      setLocatedToolCall({ callId: locatedCallId, token: locateTokenRef.current });
      if (locateTimerRef.current !== null) {
        window.clearTimeout(locateTimerRef.current);
      }
      locateTimerRef.current = window.setTimeout(() => {
        setLocatedToolCall((current) =>
          current?.callId === locatedCallId ? null : current,
        );
        locateTimerRef.current = null;
      }, 2200);
      return true;
    },
    [jumpToTimelineIndex],
  );

  const locateBackgroundTask = useCallback(
    (task: {
      toolUseId?: string;
      taskId?: string;
      parentToolUseId?: string;
      subagentTaskId?: string;
      subagentDescription?: string;
    }) => {
      if (
        locateToolCallInTimeline({
          callId: task?.toolUseId,
          taskId: task?.taskId,
        })
      ) {
        return;
      }
      // Background tasks launched inside a subagent live in the subagent's
      // child session timeline; open that session and locate the card there.
      if (onOpenSubagentBackgroundTask && isSubagentOwnedBackgroundTask(task)) {
        onOpenSubagentBackgroundTask(task);
      }
    },
    [locateToolCallInTimeline, onOpenSubagentBackgroundTask],
  );

  const appliedLocateRequestTokenRef = useRef(0);
  useEffect(() => {
    const req = locateToolCallRequest;
    if (!req || !req.token || req.token === appliedLocateRequestTokenRef.current) {
      return;
    }
    if (req.sessionKey && req.sessionKey !== sessionKey) {
      return;
    }
    const located = locateToolCallInTimeline({
      callId: req.callId,
      taskId: req.taskId,
    });
    if (!located) {
      return;
    }
    appliedLocateRequestTokenRef.current = req.token;
    onLocateToolCallHandled?.(req.token);
  }, [
    locateToolCallRequest,
    sessionKey,
    timeline,
    locateToolCallInTimeline,
    onLocateToolCallHandled,
  ]);

  const submitEdit = async () => {
    if (!rootId || !sessionKey || !editingMessage?.content.trim() || editSubmitting.current) {
      return;
    }
    const version = editVersion.current;
    editSubmitting.current = true;
    setSavingEdit(true);
    setEditError("");
    try {
      await sessionService.editMessage(
        rootId,
        sessionKey,
        editingMessage.seq,
        editingMessage.content,
        editingMessage.original,
        editingMessage.timestamp,
      );
      if (version === editVersion.current) {
        setEditingMessage(null);
        jumpToLatest("auto");
        window.requestAnimationFrame(() => {
          if (isFollowingRef.current) {
            stickSessionToBottom("auto");
          }
        });
      }
    } catch (error) {
      if (version === editVersion.current) {
        setEditError(error instanceof Error ? error.message : String(error));
      }
    } finally {
      if (version === editVersion.current) {
        editSubmitting.current = false;
        setSavingEdit(false);
      }
    }
  };

  // Synchronous pre-paint scroll reconciliation for:
  // 1) jumping to a target index after a window shift,
  // 2) returning to the tail after resetting the window,
  // 3) preserving scroll position when appending newer history in a detached jump window,
  // 4) holding a paused reader's viewport row across completion/re-sync edits.
  useLayoutEffect(() => {
    const prevTimeline = prevTimelineForAnchorRef.current;
    prevTimelineForAnchorRef.current = timeline;
    const container = scrollRef.current;
    if (!container) {
      return;
    }

    if (pendingJumpIndexRef.current !== null) {
      const targetIndex = pendingJumpIndexRef.current;
      const node = container.querySelector<HTMLElement>(
        `[data-timeline-index="${targetIndex}"]`,
      );
      if (node) {
        pendingJumpIndexRef.current = null;
        scrollNodeToCenter(container, node);
      }
      return;
    }

    if (pendingTailScrollRef.current) {
      pendingTailScrollRef.current = false;
      if (isFollowingRef.current) {
        stickSessionToBottom("auto");
      }
      return;
    }

    if (bottomAppendAnchorRef.current) {
      const anchor = bottomAppendAnchorRef.current;
      bottomAppendAnchorRef.current = null;
      const containerTop = container.getBoundingClientRect().top;
      const node = Array.from(
        container.querySelectorAll<HTMLElement>("[data-anchor-key]"),
      ).find((candidate) => candidate.dataset.anchorKey === anchor.anchorKey);
      if (node) {
        const delta = node.getBoundingClientRect().top - containerTop - anchor.beforeTop;
        if (Math.abs(delta) > 0.5) {
          writeScrollTop(container, container.scrollTop + delta, "auto");
        }
      }
      readingAnchorRef.current = captureReadingAnchor();
      return;
    }

    if (pendingTopPrependRef.current) {
      const prepend = pendingTopPrependRef.current;
      pendingTopPrependRef.current = null;
      // Keep the height prepended above visible rows an exact integer so
      // WebKit's integer column-reverse scrollOrigin and every visible line's
      // sub-pixel glyph phase stay identical across incremental history loads.
      const content = scrollEndRef.current?.parentElement || null;
      if (
        !prepend.wasUnscrollable &&
        prepend.phaseAnchorKey &&
        prepend.beforeOffsetInContent !== null &&
        content &&
        topSubpixelRef.current
      ) {
        const nodes = Array.from(
          container.querySelectorAll<HTMLElement>("[data-timeline-index]"),
        );
        const matchedNode = nodes.find(
          (node) => node.dataset.anchorKey === prepend.phaseAnchorKey,
        );
        if (matchedNode) {
          const afterOffsetInContent =
            matchedNode.getBoundingClientRect().top -
            content.getBoundingClientRect().top;
          const prependedDelta =
            afterOffsetInContent - prepend.beforeOffsetInContent;
          const frac = prependedDelta - Math.round(prependedDelta);
          if (Math.abs(frac) > 0.01) {
            let nextHeight = topSubpixelHeightRef.current - frac;
            while (nextHeight < 1) {
              nextHeight += 1;
            }
            while (nextHeight > 3) {
              nextHeight -= 1;
            }
            const roundedHeight = Math.round(nextHeight * 1000) / 1000;
            topSubpixelHeightRef.current = roundedHeight;
            topSubpixelRef.current.style.height = `${roundedHeight}px`;
          }
        }
      }
      // On desktop Blink with threaded compositing, prepending older messages
      // in column-reverse grows maxScroll while an active compositor wheel
      // scroll still holds a physical offset computed against the old maxScroll.
      // Assigning container.scrollTop = container.scrollTop short-circuits in
      // Blink (new_offset == current_offset) and skips pushing a main-thread
      // scroll override to the compositor, letting the next compositor sync
      // teleport the viewport upward by the entire prepended height. A 1px
      // round-trip nudge forces Blink to commit the updated main-thread offset
      // and cancel any stale smooth-scroll target before paint.
      if (prepend.cancelSmoothScroll) {
        const afterMaxScroll = getMaxScroll(container);
        const deltaHeight = afterMaxScroll - prepend.beforeMaxScroll;
        let curTop = container.scrollTop;
        if (
          deltaHeight >= 200 &&
          !prepend.wasUnscrollable &&
          curTop < prepend.beforeScrollTop - deltaHeight * 0.5
        ) {
          curTop = clampReverseScrollTop(container, curTop + deltaHeight);
        }
        if (afterMaxScroll >= 1) {
          const nudgeTop = curTop <= -afterMaxScroll + 0.5 ? curTop + 1 : curTop - 1;
          writeScrollTop(container, nudgeTop, "auto");
          writeScrollTop(container, curTop, "auto");
        }
        if (deltaHeight >= 200 && !prepend.wasUnscrollable) {
          topPrependGuardRef.current = {
            until: performance.now() + 250,
            beforeScrollTop: curTop,
            deltaHeight,
            userScrollDelta: 0,
          };
        }
      }
      if (prepend.wasUnscrollable && !isFollowingRef.current) {
        readingAnchorRef.current = captureReadingAnchor();
      }
    }

    if (
      prevTimeline === null ||
      prevTimeline === timeline ||
      isFollowingRef.current
    ) {
      return;
    }

    reconcileReadingAnchor();
  }, [
    timeline,
    turnModel,
    effectiveWindow.start,
    effectiveWindow.end,
    currentSessionId,
    captureReadingAnchor,
    reconcileReadingAnchor,
    scrollNodeToCenter,
    stickSessionToBottom,
    writeScrollTop,
  ]);

  // Sending a message or steer follow-up always returns the view to the tail.
  useEffect(() => {
    let pendingUserId = "";
    for (let index = timeline.length - 1; index >= 0; index -= 1) {
      const item = timeline[index];
      if (
        (item.type === "user_text" && item.pendingAck) ||
        (item.type === "steer_user" && item.status === "pending")
      ) {
        pendingUserId = item.id;
        break;
      }
    }
    if (!pendingUserId) {
      return;
    }
    const key = `${sessionKey || ""}:${pendingUserId}`;
    if (lastPendingUserKeyRef.current === key) {
      return;
    }
    lastPendingUserKeyRef.current = key;
    if (targetSeq) {
      targetSeqScrollKeyRef.current = `${sessionKey || ""}:${targetSeq}:${targetSeqRequestKey}`;
    }
    jumpToLatest("auto");
    const frame = window.requestAnimationFrame(() => {
      if (isFollowingRef.current) {
        stickSessionToBottom("auto");
      }
    });
    return () => window.cancelAnimationFrame(frame);
  }, [timeline, sessionKey, targetSeq, targetSeqRequestKey, jumpToLatest, stickSessionToBottom]);

  useEffect(() => {
    onFileClickRef.current = onFileClick;
    onFileLinkClickRef.current = onFileLinkClick;
  }, [onFileClick, onFileLinkClick]);

  useEffect(() => {
    if (typeof window === "undefined") {
      return;
    }
    const media = window.matchMedia("(max-width: 767px)");
    const handleChange = () => {
      setIsMobile(media.matches);
    };
    handleChange();
    media.addEventListener("change", handleChange);
    return () => {
      media.removeEventListener("change", handleChange);
    };
  }, []);

  useEffect(() => {
    setSavedPromptKeys({});
    setCopiedMessageKeys({});
    setUserSummaryHoverOpen(false);
    setUserSummaryPinnedOpen(false);
    setCurrentUserMessageIndex(0);
    readingAnchorRef.current = null;
    if (topSubpixelHeightRef.current !== 2) {
      topSubpixelHeightRef.current = 2;
      if (topSubpixelRef.current) {
        topSubpixelRef.current.style.height = "2px";
      }
    }
    if (tailSubpixelHeightRef.current !== 2) {
      tailSubpixelHeightRef.current = 2;
      if (scrollEndRef.current) {
        scrollEndRef.current.style.height = "2px";
      }
    }
    bottomAppendAnchorRef.current = null;
    pendingTopPrependRef.current = null;
    topPrependGuardRef.current = null;
    pendingJumpIndexRef.current = null;
    cancelMomentumStop();
    relatedFilesDefaultStateRef.current = "";
    Object.values(copyResetTimersRef.current).forEach((timer) =>
      window.clearTimeout(timer),
    );
    copyResetTimersRef.current = {};
  }, [sessionKey]);

  const cumulativeTokenUsage = useMemo(() => {
    let inputTokens = 0;
    let outputTokens = 0;
    return timeline.map((item) => {
      if (item.type === "assistant_text" && item.tokenUsage) {
        inputTokens += Math.max(0, Number(item.tokenUsage.inputTokens || 0));
        outputTokens += Math.max(0, Number(item.tokenUsage.outputTokens || 0));
      }
      return { inputTokens, outputTokens };
    });
  }, [timeline]);

  const btwCardsByTimelineIndex = useMemo(
    () => groupBTWItemsByAnchor(btwItems || [], timeline),
    [btwItems, timeline],
  );

  const userMessageSummaries = useMemo(
    () =>
      timeline
        .filter(
          (item): item is TimelineItem & { type: "user_text" | "steer_user"; id: string; content: string } =>
            item.type === "user_text" || item.type === "steer_user",
        )
        .map((item, index) => ({
          id: item.id || `user-${index}`,
          index: index + 1,
          isSteer: item.type === "steer_user",
          summary: normalizeUserMessageSummary(item.content || "", t("session.emptyMessage")),
        })),
    [timeline, t],
  );
  const userSummaryOpen = userSummaryHoverOpen || userSummaryPinnedOpen;
  const userSummaryOpenRef = useRef(userSummaryOpen);
  userSummaryOpenRef.current = userSummaryOpen;

  const readCurrentUserMessageIndex = useCallback(() => {
    const container = scrollRef.current;
    if (!container) {
      return 0;
    }
    const containerRect = container.getBoundingClientRect();
    const viewportTop = containerRect.top;
    const viewportBottom = containerRect.bottom;
    const nodes = Array.from(
      container.querySelectorAll<HTMLElement>("[data-user-message-index]"),
    );
    let firstVisible = 0;
    let firstFullyEntered = 0;
    let lastBeforeViewport = 0;
    for (const node of nodes) {
      const index = Number(node.dataset.userMessageIndex || 0);
      if (!index) continue;
      const rect = node.getBoundingClientRect();
      if (rect.bottom < viewportTop) {
        lastBeforeViewport = index;
        continue;
      }
      if (rect.top > viewportBottom) {
        break;
      }
      const isVisible = rect.bottom >= viewportTop && rect.top <= viewportBottom;
      if (isVisible && !firstVisible) {
        firstVisible = index;
      }
      if (rect.top >= viewportTop && !firstFullyEntered) {
        firstFullyEntered = index;
      }
    }
    if (firstFullyEntered || firstVisible || lastBeforeViewport) {
      return firstFullyEntered || firstVisible || lastBeforeViewport;
    }
    // Windowed slice may start mid-turn (after the turn's user bubble).
    const firstRow = Array.from(
      container.querySelectorAll<HTMLElement>("[data-timeline-index]"),
    ).find((node) => node.getBoundingClientRect().bottom >= viewportTop);
    if (firstRow) {
      const rowIdx = Number(firstRow.dataset.timelineIndex || -1);
      const userIdx = turnModelRef.current.entries[rowIdx]?.userIndex || 0;
      if (userIdx > 0) {
        return userIdx;
      }
    }
    return Number(nodes[0]?.dataset.userMessageIndex || 0);
  }, []);

  const refreshCurrentUserMessageIndex = useCallback(() => {
    setCurrentUserMessageIndex(readCurrentUserMessageIndex());
  }, [readCurrentUserMessageIndex]);
  const refreshCurrentUserMessageIndexRef = useRef(refreshCurrentUserMessageIndex);
  refreshCurrentUserMessageIndexRef.current = refreshCurrentUserMessageIndex;

  const scrollToUserMessageSummary = (index: number) => {
    const target = turnModel.userIndices[index - 1];
    if (target === undefined) {
      return;
    }
    jumpToTimelineIndex(target);
    setUserSummaryPinnedOpen(false);
    setUserSummaryHoverOpen(false);
    setCurrentUserMessageIndex(index);
  };

  useEffect(() => {
    if (!userSummaryOpen || !currentUserMessageIndex) {
      return;
    }
    const list = userSummaryListRef.current;
    const scroller = list?.parentElement;
    const item = list?.querySelector<HTMLElement>(
      `[data-user-summary-index="${currentUserMessageIndex}"]`,
    );
    if (!scroller || !item) {
      return;
    }
    const itemRect = item.getBoundingClientRect();
    const scrollerRect = scroller.getBoundingClientRect();
    const maxTop = Math.max(0, scroller.scrollHeight - scroller.clientHeight);
    scroller.scrollTop = Math.max(
      0,
      Math.min(
        maxTop,
        scroller.scrollTop +
          itemRect.top -
          scrollerRect.top -
          scroller.clientHeight / 2 +
          itemRect.height / 2,
      ),
    );
  }, [currentUserMessageIndex, userSummaryOpen]);

  useEffect(() => {
    if (!userSummaryOpen) {
      return;
    }
    const handlePointerDown = (event: PointerEvent) => {
      const root = userSummaryRootRef.current;
      if (!root || root.contains(event.target as Node)) {
        return;
      }
      setUserSummaryPinnedOpen(false);
      setUserSummaryHoverOpen(false);
    };
    document.addEventListener("pointerdown", handlePointerDown, true);
    return () => document.removeEventListener("pointerdown", handlePointerDown, true);
  }, [userSummaryOpen]);

  useEffect(() => {
    return () => {
      Object.values(copyResetTimersRef.current).forEach((timer) =>
        window.clearTimeout(timer),
      );
      copyResetTimersRef.current = {};
      if (viewportStickFrameRef.current !== null) {
        window.cancelAnimationFrame(viewportStickFrameRef.current);
        viewportStickFrameRef.current = null;
      }
      cancelMomentumStop();
    };
  }, [cancelMomentumStop]);

  useLayoutEffect(() => {
    if (!viewportControllerRef) {
      return;
    }
    viewportControllerRef.current = {
      capture: () => {
        const container = scrollRef.current;
        const activeSessionId = currentSessionIdRef.current;
        if (
          !container ||
          container.clientHeight <= 0 ||
          !activeSessionId ||
          activeSessionId.endsWith(":")
        ) {
          return null;
        }
        const anchor = captureReadingAnchor();
        return {
          sessionId: activeSessionId,
          window: { ...effectiveWindowRef.current },
          scrollTop: container.scrollTop,
          isFollowing: isFollowingRef.current,
          holdAboveBottom: holdAboveBottomRef.current,
          intentionalPause: intentionalPauseRef.current,
          anchor: anchor
            ? {
                renderKey: anchor.renderKey,
                index: anchor.index,
                callId: anchor.callId,
                thoughtId: anchor.thoughtId,
                itemType: anchor.itemType,
                contentHint: anchor.contentHint,
                top: anchor.top,
                scrollTop: anchor.scrollTop,
                clientHeight: anchor.clientHeight,
              }
            : null,
          capturedAt: Date.now(),
        };
      },
      jumpToLatest: (behavior: ScrollBehavior = "auto") => {
        if (targetSeq) {
          targetSeqScrollKeyRef.current = `${sessionKey || ""}:${targetSeq}:${targetSeqRequestKey}`;
        }
        jumpToLatest(behavior);
        if (viewportStickFrameRef.current !== null) {
          window.cancelAnimationFrame(viewportStickFrameRef.current);
        }
        viewportStickFrameRef.current = window.requestAnimationFrame(() => {
          viewportStickFrameRef.current = null;
          if (isFollowingRef.current) {
            stickSessionToBottom("auto");
          }
        });
      },
    };
    return () => {
      viewportControllerRef.current = null;
    };
  }, [
    viewportControllerRef,
    captureReadingAnchor,
    jumpToLatest,
    stickSessionToBottom,
    sessionKey,
    targetSeq,
    targetSeqRequestKey,
  ]);

  // Follow session switches, initial loads, and genuine streamed content.
  useLayoutEffect(() => {
    const container = scrollRef.current;
    if (!container || !scrollEndRef.current) {
      return;
    }
    const loadingFinished = previousLoadingRef.current && !loading;
    previousLoadingRef.current = loading;
    const isSessionChanged = lastSessionIdRef.current !== currentSessionId;
    const streamedContent =
      !isSessionChanged && streamVersion > followStreamVersionRef.current;
    followStreamVersionRef.current = streamVersion;

    if (isSessionChanged) {
      lastSessionIdRef.current = currentSessionId;
      lastUserScrollAtRef.current = 0;
      lastDownwardIntentAtRef.current = 0;
      lastDownwardScrollAtRef.current = 0;
      pendingStreamPinAfterTouchRef.current = false;
      ownScrollWritesRef.current = [];
      if (!activeRestore) {
        resumeFollowing();
      }
    }

    if (activeRestore) {
      return;
    }

    const pendingTargetSeq =
      !!targetSeq &&
      targetSeqScrollKeyRef.current !==
        `${sessionKey || ""}:${targetSeq}:${targetSeqRequestKey}` &&
      turnModel.seqIndices.has(targetSeq);
    if (pendingTargetSeq) {
      return;
    }

    if (!isFollowingRef.current) {
      return;
    }
    if (!effectiveWindowRef.current.attachedToTail) {
      return;
    }
    if (holdAboveBottomRef.current && !streamedContent && !isSessionChanged && !loadingFinished) {
      return;
    }
    if (!isSessionChanged && !loadingFinished && touchActiveRef.current) {
      if (streamedContent) {
        pendingStreamPinAfterTouchRef.current = true;
      }
      return;
    }
    // Let an active iOS rubber-band bounce settle on its own: writing
    // scrollTop on every streamed chunk fights the bounce animation. The
    // scroller is already at the tail, so it returns to scrollTop 0.
    if (!isSessionChanged && isTranscriptBouncing(container)) {
      return;
    }
    stickSessionToBottom("auto");
  }, [
    activeRestore,
    currentSessionId,
    sessionKey,
    timeline,
    isStreaming,
    streamVersion,
    slashCommandResult,
    loading,
    targetSeq,
    targetSeqRequestKey,
    turnModel,
    resumeFollowing,
    stickSessionToBottom,
  ]);

  // Pre-paint viewport restoration when returning from a file/diff view to a
  // previously read session (including detached mid-transcript windows in long
  // sessions). Waits until the restored slice is mounted and visible.
  useLayoutEffect(() => {
    if (!activeRestore || timeline.length === 0) {
      return;
    }
    if (
      windowState.sessionId !== currentSessionId ||
      !windowState.initialized ||
      appliedRestoreWindowNonceRef.current !== activeRestore.nonce
    ) {
      return;
    }
    const container = scrollRef.current;
    if (!container || container.clientHeight <= 0) {
      return;
    }
    const snap = activeRestore.snapshot;
    appliedRestoreNonceRef.current = activeRestore.nonce;
    onViewportRestoreApplied?.(activeRestore.nonce);
    stopScrollMomentum(container);
    endTopBounceAbsorb();
    lastUserScrollAtRef.current = 0;
    lastDownwardIntentAtRef.current = 0;
    lastDownwardScrollAtRef.current = 0;
    pendingStreamPinAfterTouchRef.current = false;
    ownScrollWritesRef.current = [];

    if (snap.isFollowing && snap.window.attachedToTail && !snap.holdAboveBottom) {
      resumeFollowing();
      stickSessionToBottom("auto");
      refreshCurrentUserMessageIndexRef.current();
      return;
    }

    isFollowingRef.current = snap.isFollowing;
    holdAboveBottomRef.current = snap.holdAboveBottom;
    intentionalPauseRef.current = snap.intentionalPause;
    touchPauseRef.current = false;
    setShowJumpToLatest(!snap.isFollowing || !effectiveWindowRef.current.attachedToTail);

    writeScrollTop(container, snap.scrollTop, "auto");

    const anchor = snap.anchor;
    if (anchor) {
      const anchoredIndex = findAnchoredTimelineIndex(anchor, turnModelRef.current);
      const matchedNode =
        anchoredIndex >= 0
          ? container.querySelector<HTMLElement>(
              `[data-timeline-index="${anchoredIndex}"]`,
            )
          : null;
      if (matchedNode) {
        const containerTop = container.getBoundingClientRect().top;
        const currentTop = matchedNode.getBoundingClientRect().top - containerTop;
        const delta = currentTop - anchor.top;
        if (Math.abs(delta) > 0.5) {
          writeScrollTop(container, container.scrollTop + delta, "auto");
        }
      }
    }

    pauseOriginTopRef.current = container.scrollTop;
    readingAnchorRef.current = captureReadingAnchor();
    refreshCurrentUserMessageIndexRef.current();
  }, [
    activeRestore,
    currentSessionId,
    timeline.length,
    windowState.sessionId,
    windowState.initialized,
    windowState.start,
    windowState.end,
    captureReadingAnchor,
    endTopBounceAbsorb,
    onViewportRestoreApplied,
    resumeFollowing,
    stickSessionToBottom,
    stopScrollMomentum,
    writeScrollTop,
  ]);

  // Keep the tail pinned when visualViewport (iOS keyboard) or safe areas change.
  useEffect(() => {
    const container = scrollRef.current;
    if (!container || typeof window === "undefined") {
      return;
    }
    const queueStickToBottom = () => {
      if (!isFollowingRef.current || !effectiveWindowRef.current.attachedToTail) {
        return;
      }
      if (viewportStickFrameRef.current !== null) {
        window.cancelAnimationFrame(viewportStickFrameRef.current);
      }
      viewportStickFrameRef.current = window.requestAnimationFrame(() => {
        viewportStickFrameRef.current = null;
        if (
          !isFollowingRef.current ||
          !effectiveWindowRef.current.attachedToTail ||
          shouldHoldTailPin() ||
          isTranscriptBouncing(container)
        ) {
          return;
        }
        stickSessionToBottom("auto");
      });
    };
    window.visualViewport?.addEventListener("resize", queueStickToBottom);
    window.visualViewport?.addEventListener("scroll", queueStickToBottom);
    window.addEventListener("mindfs:safe-area-updated", queueStickToBottom as EventListener);
    return () => {
      window.visualViewport?.removeEventListener("resize", queueStickToBottom);
      window.visualViewport?.removeEventListener("scroll", queueStickToBottom);
      window.removeEventListener(
        "mindfs:safe-area-updated",
        queueStickToBottom as EventListener,
      );
      if (viewportStickFrameRef.current !== null) {
        window.cancelAnimationFrame(viewportStickFrameRef.current);
        viewportStickFrameRef.current = null;
      }
    };
  }, [sessionKey, shouldHoldTailPin, stickSessionToBottom]);

  // User scroll & touch gesture listener for the column-reverse transcript.
  useEffect(() => {
    const el = scrollRef.current;
    touchActiveRef.current = false;
    if (!el) {
      resumeFollowing();
      return;
    }
    let lastScrollTop = el.scrollTop;
    let lastScrollHeight = el.scrollHeight;
    let touchY: number | null = null;
    let touchStartTop: number | null = null;
    let touchStartedInNestedScroller = false;
    let settleTimer: number | null = null;
    let edgeLoadTimer: number | null = null;
    let topBounceTimer: number | null = null;
    const bottomSlop = 8;
    const atBottom = () =>
      effectiveWindowRef.current.attachedToTail &&
      getDistanceFromBottom(el) <= bottomSlop;
    const hasNestedVerticalScroller = (target: EventTarget | null): boolean => {
      let node = target instanceof Element ? target : null;
      while (node && node !== el) {
        const overflowY = window.getComputedStyle(node).overflowY;
        if (
          (overflowY === "auto" || overflowY === "scroll") &&
          node.scrollHeight > node.clientHeight + 1
        ) {
          return true;
        }
        node = node.parentElement;
      }
      return false;
    };
    const wheelHitsNestedScroller = (
      target: EventTarget | null,
      deltaY: number,
    ): boolean => {
      let node = target instanceof Element ? target : null;
      while (node && node !== el) {
        const overflowY = window.getComputedStyle(node).overflowY;
        if (
          (overflowY === "auto" || overflowY === "scroll") &&
          node.scrollHeight > node.clientHeight + 1
        ) {
          const maxTop = node.scrollHeight - node.clientHeight;
          if (deltaY < 0 ? node.scrollTop > 1 : node.scrollTop < maxTop - 1) {
            return true;
          }
        }
        node = node.parentElement;
      }
      return false;
    };
    const clearEdgeLoadTimer = () => {
      if (edgeLoadTimer !== null) {
        window.clearTimeout(edgeLoadTimer);
        edgeLoadTimer = null;
      }
    };
    // Safety net for a top bounce whose final scroll event never arrives (or
    // is coalesced away): once the scroller is no longer past the top edge the
    // absorbed padding must be restored.
    const scheduleTopBounceEndCheck = () => {
      if (topBounceTimer !== null) {
        return;
      }
      topBounceTimer = window.setTimeout(() => {
        topBounceTimer = null;
        if (!topBounceRef.current) {
          return;
        }
        if (!isTopOverscrollBounce(el)) {
          endTopBounceAbsorb();
          return;
        }
        scheduleTopBounceEndCheck();
      }, 160);
    };
    const edgeLoadThreshold = () =>
      Math.max(SESSION_EDGE_LOAD_MIN_PX, Math.round(el.clientHeight * 1.2));
    const tryLoadEarlier = () => {
      if (isFollowingRef.current || momentumStopRef.current !== null) {
        return false;
      }
      const now = performance.now();
      if (now - lastAutoEdgeLoadAtRef.current < SESSION_EDGE_LOAD_COOLDOWN_MS) {
        return false;
      }
      const win = effectiveWindowRef.current;
      const distTopSigned = getMaxScroll(el) + el.scrollTop;
      if (distTopSigned >= 0 && distTopSigned <= edgeLoadThreshold() && win.start > 0) {
        loadEarlier({ auto: true });
        return true;
      }
      return false;
    };
    const tryLoadNewer = () => {
      if (
        touchActiveRef.current ||
        isFollowingRef.current ||
        !edgeLoadArmedRef.current ||
        momentumStopRef.current !== null
      ) {
        return false;
      }
      const now = performance.now();
      if (now - lastAutoEdgeLoadAtRef.current < SESSION_EDGE_LOAD_COOLDOWN_MS) {
        return false;
      }
      const win = effectiveWindowRef.current;
      if (!win.attachedToTail && getDistanceFromBottom(el) <= edgeLoadThreshold()) {
        edgeLoadArmedRef.current = false;
        loadNewer();
        return true;
      }
      return false;
    };
    const scheduleEdgeLoad = (waitMs = SESSION_EDGE_LOAD_SETTLE_MS) => {
      clearEdgeLoadTimer();
      edgeLoadTimer = window.setTimeout(() => {
        edgeLoadTimer = null;
        // Prepending older history extends the negative scroll range; doing
        // that while the scroller is still rubber-banding converts the bounce
        // offset into a real position and snaps the viewport. Wait for the
        // bounce to settle first.
        if (isTranscriptBouncing(el)) {
          if (!touchActiveRef.current) {
            scheduleEdgeLoad();
          }
          return;
        }
        const sinceWheel = performance.now() - lastWheelScrollAtRef.current;
        if (
          !touchActiveRef.current &&
          sinceWheel < SESSION_EDGE_LOAD_SETTLE_MS &&
          getDistanceFromTop(el) > 120
        ) {
          scheduleEdgeLoad(Math.max(40, SESSION_EDGE_LOAD_SETTLE_MS - sinceWheel));
          return;
        }
        if (!tryLoadEarlier()) {
          tryLoadNewer();
        }
      }, waitMs);
    };
    const resumeFollowingAtBottom = () => {
      if (
        touchActiveRef.current ||
        intentionalPauseRef.current ||
        !touchPauseRef.current ||
        !effectiveWindowRef.current.attachedToTail
      ) {
        return;
      }
      if (isTranscriptBouncing(el)) {
        settleFollowing();
        return;
      }
      let strayOrGrowth = false;
      if (!atBottom()) {
        const movedUpSincePause = el.scrollTop < pauseOriginTopRef.current - bottomSlop;
        if (movedUpSincePause) {
          const now = performance.now();
          const returnedDown =
            now - lastDownwardIntentAtRef.current < 600 &&
            now - lastDownwardScrollAtRef.current < 600;
          if (!returnedDown || !isNearSessionTail()) {
            // The reader genuinely scrolled upward away from the tail; this
            // pause is no longer a potential stray tap.
            touchPauseRef.current = false;
            return;
          }
        } else {
          // A tap that never moved the transcript upward is not a reading pause.
          strayOrGrowth = true;
        }
      }
      resumeFollowing({ holdAboveBottom: !strayOrGrowth });
      if (strayOrGrowth) {
        stickSessionToBottom("auto");
      }
    };
    const settleFollowing = () => {
      if (settleTimer !== null) {
        window.clearTimeout(settleTimer);
      }
      settleTimer = window.setTimeout(() => {
        settleTimer = null;
        if (!isFollowingRef.current) {
          resumeFollowingAtBottom();
        }
      }, 150);
    };
    const pauseFollowing = (fromTouch: boolean) => {
      if (isFollowingRef.current) {
        // iOS applies a swipe in the compositor before touchmove fires; record
        // the higher of touchStartTop and current scrollTop as the pause origin.
        pauseOriginTopRef.current =
          fromTouch && touchStartTop !== null
            ? Math.max(el.scrollTop, touchStartTop)
            : el.scrollTop;
        intentionalPauseRef.current = false;
        touchPauseRef.current = fromTouch;
      }
      isFollowingRef.current = false;
      holdAboveBottomRef.current = false;
      pendingStreamPinAfterTouchRef.current = false;
      pendingJumpIndexRef.current = null;
      if (viewportStickFrameRef.current !== null) {
        window.cancelAnimationFrame(viewportStickFrameRef.current);
        viewportStickFrameRef.current = null;
      }
      setShowJumpToLatest(!atBottom());
      readingAnchorRef.current = captureReadingAnchor();
      settleFollowing();
    };
    const onWheel = (event: WheelEvent) => {
      clearEdgeLoadTimer();
      cancelMomentumStop();
      edgeLoadArmedRef.current = true;
      ownScrollWritesRef.current = [];
      lastWheelScrollAtRef.current = performance.now();
      if (wheelHitsNestedScroller(event.target, event.deltaY)) {
        return;
      }
      if (event.deltaY < 0) {
        const guard = topPrependGuardRef.current;
        if (guard && performance.now() <= guard.until) {
          const deltaScale =
            event.deltaMode === 1
              ? 16
              : event.deltaMode === 2
                ? el.clientHeight
                : 1;
          guard.userScrollDelta += -event.deltaY * deltaScale;
        }
        pauseFollowing(false);
        const now = performance.now();
        if (
          getMaxScroll(el) <= 1 &&
          effectiveWindowRef.current.start > 0 &&
          (lastAutoEdgeLoadAtRef.current === 0 ||
            now - lastAutoEdgeLoadAtRef.current >= SESSION_EDGE_LOAD_COOLDOWN_MS)
        ) {
          loadEarlier({ auto: true });
        }
      } else if (event.deltaY > 0) {
        lastDownwardIntentAtRef.current = performance.now();
      }
    };
    const onTouchStart = (event: TouchEvent) => {
      clearEdgeLoadTimer();
      cancelMomentumStop();
      topPrependGuardRef.current = null;
      edgeLoadArmedRef.current = true;
      touchActiveRef.current = true;
      lastTouchAtRef.current = performance.now();
      touchStartedInNestedScroller =
        event.touches.length === 1 && hasNestedVerticalScroller(event.target);
      touchY = event.touches.length === 1 ? event.touches[0].clientY : null;
      touchStartTop = event.touches.length === 1 ? el.scrollTop : null;
    };
    const onTouchMove = (event: TouchEvent) => {
      const now = performance.now();
      lastTouchAtRef.current = now;
      const nextY = event.touches.length === 1 ? event.touches[0].clientY : null;
      if (touchY !== null && nextY !== null) {
        const fingerDelta = nextY - touchY;
        // Accumulate until crossing 2px so slow 120Hz drags are not dropped.
        if (fingerDelta >= 2) {
          touchY = nextY;
          ownScrollWritesRef.current = [];
          if (!touchStartedInNestedScroller) {
            pauseFollowing(true);
            if (
              getMaxScroll(el) <= 1 &&
              effectiveWindowRef.current.start > 0 &&
              (lastAutoEdgeLoadAtRef.current === 0 ||
                now - lastAutoEdgeLoadAtRef.current >= SESSION_EDGE_LOAD_COOLDOWN_MS)
            ) {
              loadEarlier({ auto: true });
            }
          }
        } else if (fingerDelta <= -2) {
          touchY = nextY;
          ownScrollWritesRef.current = [];
          lastDownwardIntentAtRef.current = now;
        }
      } else {
        touchY = nextY;
      }
    };
    const finishTouch = () => {
      touchActiveRef.current = false;
      lastTouchAtRef.current = performance.now();
      touchY = null;
      touchStartTop = null;
      touchStartedInNestedScroller = false;
      if (pendingStreamPinAfterTouchRef.current) {
        pendingStreamPinAfterTouchRef.current = false;
        if (
          isFollowingRef.current &&
          effectiveWindowRef.current.attachedToTail &&
          !isTranscriptBouncing(el)
        ) {
          stickSessionToBottom("auto");
        }
      }
      if (!isFollowingRef.current) {
        if (!intentionalPauseRef.current) {
          settleFollowing();
        }
        scheduleEdgeLoad();
      }
    };
    const onTouchEnd = (event: TouchEvent) => {
      if (event.touches.length > 0) {
        return;
      }
      finishTouch();
    };
    const clearStaleTouch = () => {
      if (!touchActiveRef.current) {
        return;
      }
      finishTouch();
    };
    const updateStickiness = (event?: Event) => {
      if (event && event.target !== el) {
        return;
      }
      if (isTopOverscrollBounce(el)) {
        if (!topBounceRef.current) {
          topBounceRef.current = true;
          scheduleTopBounceEndCheck();
        }
      } else if (topBounceRef.current) {
        // The bounce returned into range (or content growth consumed it):
        // restore the absorbed padding and shift scrollTop to keep the
        // reader's rows fixed before the rest of the bookkeeping runs.
        endTopBounceAbsorb();
      }
      const overscrolled = isOverscrollBounce(el);
      const guard = topPrependGuardRef.current;
      if (guard) {
        const guardNow = performance.now();
        if (guardNow > guard.until) {
          topPrependGuardRef.current = null;
        } else if (
          !overscrolled &&
          el.scrollTop <
            guard.beforeScrollTop - guard.deltaHeight * 0.5 - guard.userScrollDelta
        ) {
          const corrected = clampReverseScrollTop(el, el.scrollTop + guard.deltaHeight);
          guard.beforeScrollTop = corrected;
          guard.userScrollDelta = 0;
          writeScrollTop(el, corrected, "auto");
          lastScrollTop = el.scrollTop;
          lastScrollHeight = el.scrollHeight;
          readingAnchorRef.current = captureReadingAnchor();
          return;
        }
      }
      const elBottom = el.getBoundingClientRect().bottom;
      const visibleBottom = window.visualViewport
        ? window.visualViewport.offsetTop + window.visualViewport.height
        : window.innerHeight;
      const viewportGap = Math.max(0, elBottom - visibleBottom);
      const rawDistanceFromBottom = getDistanceFromBottom(el);
      const distanceFromBottom = Math.max(0, rawDistanceFromBottom - viewportGap);
      const isNearBottom =
        effectiveWindowRef.current.attachedToTail && distanceFromBottom < 40;
      const movedUp = el.scrollTop < lastScrollTop;
      const movedDown = el.scrollTop > lastScrollTop;
      const contentShrank = el.scrollHeight < lastScrollHeight;
      const shrinkClamped =
        contentShrank &&
        movedDown &&
        (rawDistanceFromBottom <= 2 || getDistanceFromTop(el) <= 2);
      const now = performance.now();
      const maxScroll = getMaxScroll(el);
      const recentWrites = ownScrollWritesRef.current.filter((w) => now - w.at < 350);
      ownScrollWritesRef.current = recentWrites;
      const isOwnWrite = recentWrites.some(
        (write) =>
          Math.abs(el.scrollTop - write.offset) <= 4 ||
          Math.abs(el.scrollTop - write.rawOffset) <= 4 ||
          (write.rawOffset >= 0 && rawDistanceFromBottom <= 4) ||
          (write.rawOffset <= -maxScroll && getDistanceFromTop(el) <= 4),
      );
      const layoutCorrection =
        shrinkClamped || isOwnWrite || momentumStopRef.current !== null || overscrolled;
      if (shrinkClamped && !isFollowingRef.current) {
        const anchor = readingAnchorRef.current;
        if (anchor && anchor.sessionId === currentSessionIdRef.current) {
          readingAnchorRef.current = {
            ...anchor,
            scrollTop: el.scrollTop,
            clientHeight: el.clientHeight,
          };
        }
      }

      if (movedDown && !layoutCorrection) {
        lastDownwardScrollAtRef.current = now;
        if (now - lastDownwardIntentAtRef.current < 600) {
          lastDownwardIntentAtRef.current = now;
        }
      }
      if ((movedUp || movedDown) && !layoutCorrection) {
        lastUserScrollAtRef.current = now;
        edgeLoadArmedRef.current = true;
      }

      if (
        effectiveWindowRef.current.attachedToTail &&
        ((isFollowingRef.current && rawDistanceFromBottom <= bottomSlop) ||
          (intentionalPauseRef.current &&
            !touchActiveRef.current &&
            contentShrank &&
            rawDistanceFromBottom <= 40))
      ) {
        resumeFollowing({ holdAboveBottom: true });
      } else if (movedUp && !layoutCorrection) {
        isFollowingRef.current = false;
        holdAboveBottomRef.current = false;
        pendingStreamPinAfterTouchRef.current = false;
        if (touchPauseRef.current && el.scrollTop < pauseOriginTopRef.current - bottomSlop) {
          touchPauseRef.current = false;
        }
      } else if (
        movedDown &&
        !layoutCorrection &&
        effectiveWindowRef.current.attachedToTail &&
        (isNearBottom ||
          (now - lastDownwardIntentAtRef.current < 600 && isNearSessionTail()))
      ) {
        resumeFollowing({ holdAboveBottom: true });
      }

      setShowJumpToLatest(
        !effectiveWindowRef.current.attachedToTail ||
          (!isFollowingRef.current && !atBottom()),
      );
      if (userSummaryOpenRef.current) {
        refreshCurrentUserMessageIndexRef.current();
      }
      if (!isFollowingRef.current && !layoutCorrection) {
        readingAnchorRef.current = captureReadingAnchor();
        // During desktop smooth-wheel scrolling, defer top preloading until the
        // wheel settles (unless already near the top edge) so Blink's smooth
        // scroll animation completes cleanly instead of colliding with a prepend.
        const deferWheelPreload =
          !touchActiveRef.current &&
          lastWheelScrollAtRef.current > 0 &&
          now - lastWheelScrollAtRef.current < 400 &&
          getDistanceFromTop(el) > 120;
        if (movedUp && !deferWheelPreload && tryLoadEarlier()) {
          // Preloaded smoothly at the top without touching scrollTop or momentum.
        } else {
          scheduleEdgeLoad();
        }
      }
      lastScrollTop = el.scrollTop;
      lastScrollHeight = el.scrollHeight;
      if (!isFollowingRef.current && !layoutCorrection && touchPauseRef.current) {
        settleFollowing();
      }
    };

    updateStickiness();
    const options = { passive: true, capture: true };
    el.addEventListener("scroll", updateStickiness, options);
    el.addEventListener("wheel", onWheel, options);
    el.addEventListener("touchstart", onTouchStart, options);
    el.addEventListener("touchmove", onTouchMove, options);
    el.addEventListener("touchend", onTouchEnd, options);
    el.addEventListener("touchcancel", onTouchEnd, options);
    window.addEventListener("blur", clearStaleTouch);
    document.addEventListener("visibilitychange", clearStaleTouch);
    return () => {
      if (settleTimer !== null) {
        window.clearTimeout(settleTimer);
      }
      if (topBounceTimer !== null) {
        window.clearTimeout(topBounceTimer);
      }
      topBounceRef.current = false;
      bounceAbsorbRef.current = null;
      if (contentShellRef.current) {
        contentShellRef.current.style.paddingBottom = `${tailPaddingBottomRef.current}px`;
        contentShellRef.current.style.paddingTop = `${SESSION_CONTENT_PADDING_TOP}px`;
      }
      clearEdgeLoadTimer();
      el.removeEventListener("scroll", updateStickiness, true);
      el.removeEventListener("wheel", onWheel, true);
      el.removeEventListener("touchstart", onTouchStart, true);
      el.removeEventListener("touchmove", onTouchMove, true);
      el.removeEventListener("touchend", onTouchEnd, true);
      el.removeEventListener("touchcancel", onTouchEnd, true);
      window.removeEventListener("blur", clearStaleTouch);
      document.removeEventListener("visibilitychange", clearStaleTouch);
      touchActiveRef.current = false;
    };
  }, [
    sessionKey,
    cancelMomentumStop,
    captureReadingAnchor,
    endTopBounceAbsorb,
    isNearSessionTail,
    loadEarlier,
    loadNewer,
    resumeFollowing,
    stickSessionToBottom,
  ]);

  // Follow late content growth (images, diagrams, code blocks, streamed layout)
  // and keep a paused reader anchored synchronously before paint when content
  // grows or shrinks below them in column-reverse coordinates.
  useEffect(() => {
    const container = scrollRef.current;
    const content = scrollEndRef.current?.parentElement;
    if (!container || !content || typeof ResizeObserver === "undefined") {
      return;
    }
    let lastContentHeight = content.getBoundingClientRect().height;
    const update = () => {
      const contentHeight = content.getBoundingClientRect().height;
      const contentDelta = contentHeight - lastContentHeight;
      const contentResized = Math.abs(contentDelta) > 0.05;
      const contentShrank = contentDelta < -1;
      lastContentHeight = contentHeight;
      // A paused reader in a top-edge bounce keeps the bounce geometry intact
      // while streamed text or a card toggle changes content height: trade
      // the delta against the bottom tail padding so scrollHeight stays
      // constant for the duration of the bounce.
      if (contentResized && !isFollowingRef.current && topBounceRef.current) {
        absorbTopBounceGrowth(contentDelta);
        return;
      }
      if (bounceAbsorbRef.current !== null && !isFollowingRef.current) {
        return;
      }
      // Streaming blocks and card toggles change the content height many times
      // per second. Reconciling scrollTop against an active iOS rubber-band
      // bounce shakes the viewport; the bounce returns to the clamped edge on
      // its own and the next update reconciles from there.
      if (isTranscriptBouncing(container)) {
        return;
      }
      if (isFollowingRef.current && effectiveWindowRef.current.attachedToTail) {
        setShowJumpToLatest((prev) => (prev ? false : prev));
        if (shouldHoldTailPin()) {
          return;
        }
        if (Math.abs(container.scrollTop) > 0.02) {
          stickSessionToBottom("auto");
        }
        return;
      }
      // In column-reverse, growth or shrinkage below a paused reader shifts
      // their anchored row; adjust scrollTop synchronously before paint so
      // streaming blocks and expanding cards never push the viewport upward.
      if (contentResized) {
        reconcileReadingAnchor();
      }
      const distanceFromBottom = getDistanceFromBottom(container);
      if (
        effectiveWindowRef.current.attachedToTail &&
        !touchActiveRef.current &&
        intentionalPauseRef.current &&
        contentShrank &&
        distanceFromBottom <= 40
      ) {
        resumeFollowing({ holdAboveBottom: true });
        return;
      }
      setShowJumpToLatest((prev) => {
        const next = !effectiveWindowRef.current.attachedToTail || distanceFromBottom > 40;
        return prev === next ? prev : next;
      });
    };
    const observer = new ResizeObserver(update);
    observer.observe(content);
    return () => {
      observer.disconnect();
    };
  }, [
    sessionKey,
    absorbTopBounceGrowth,
    reconcileReadingAnchor,
    resumeFollowing,
    shouldHoldTailPin,
    stickSessionToBottom,
    isTranscriptBouncing,
  ]);

  // Keep the tail pinned when the transcript container itself resizes
  // (growing composer or mobile keyboard).
  useEffect(() => {
    const container = scrollRef.current;
    if (!container || typeof ResizeObserver === "undefined") {
      return;
    }
    let frame: number | null = null;
    const observer = new ResizeObserver(() => {
      if (!isFollowingRef.current || !effectiveWindowRef.current.attachedToTail) {
        return;
      }
      if (frame !== null) {
        window.cancelAnimationFrame(frame);
      }
      frame = window.requestAnimationFrame(() => {
        frame = null;
        if (
          isFollowingRef.current &&
          effectiveWindowRef.current.attachedToTail &&
          !shouldHoldTailPin() &&
          !isTranscriptBouncing(container)
        ) {
          stickSessionToBottom("auto");
        }
      });
    });
    observer.observe(container);
    return () => {
      observer.disconnect();
      if (frame !== null) {
        window.cancelAnimationFrame(frame);
      }
    };
  }, [sessionKey, shouldHoldTailPin, stickSessionToBottom]);

  // Search target jump (targetSeq).
  useEffect(() => {
    if (!targetSeq) {
      targetSeqScrollKeyRef.current = "";
      return;
    }
    const scrollKey = `${sessionKey || ""}:${targetSeq}:${targetSeqRequestKey}`;
    if (targetSeqScrollKeyRef.current === scrollKey) {
      return;
    }
    const index = turnModel.seqIndices.get(targetSeq);
    if (index === undefined) {
      return;
    }
    targetSeqScrollKeyRef.current = scrollKey;
    jumpToTimelineIndex(index);
  }, [sessionKey, targetSeq, targetSeqRequestKey, turnModel, jumpToTimelineIndex]);

  const rawRelated = session?.related_files || (session as any)?.outputs || [];
  const relatedFiles = (Array.isArray(rawRelated) ? rawRelated : [])
    .map((f: any) => {
      const path =
        typeof f === "string" ? f : typeof f?.path === "string" ? f.path : "";
      const name =
        typeof f?.name === "string" ? f.name : path.split("/").pop() || path;
      const head =
        typeof f !== "string" && typeof f?.head === "string" ? f.head : "";
      const repoPath =
        typeof f !== "string" && typeof f?.repo_path === "string"
          ? f.repo_path
          : "";
      const repoName =
        typeof f !== "string" && typeof f?.repo_name === "string"
          ? f.repo_name
          : repoPath.split(/[\\/]/).filter(Boolean).pop() || "";
      const repoKind =
        typeof f !== "string" && typeof f?.repo_kind === "string"
          ? f.repo_kind
          : "";
      const rootID =
        typeof f !== "string" && typeof f?.root_id === "string"
          ? f.root_id
          : "";
      return { path, name, head, repo_path: repoPath, repo_name: repoName, repo_kind: repoKind, root_id: rootID };
    })
    .filter((f) => f.path);
  // The most recent question still awaits an answer even after the agent
  // finishes its turn (ACP agents complete the ask tool immediately). Only a
  // later user message — typing an answer manually — dismisses it.
  const activeAskUserCallId = (() => {
    for (let i = timeline.length - 1; i >= 0; i -= 1) {
      const item = timeline[i];
      if (item.type === "user_text") {
        return "";
      }
      if (item.type !== "tool") continue;
      const toolCall = item.toolCall || {};
      if (!isAskUserToolCall(toolCall)) continue;
      if (Object.keys(getAskUserAnswers(toolCall)).length > 0) {
        return "";
      }
      return (
        toolCall.callId ||
        (typeof toolCall.meta?.toolUseId === "string"
          ? toolCall.meta.toolUseId
          : "")
      );
    }
    return "";
  })();
  const defaultRelatedFilesCollapsed = shouldDefaultCollapseRelatedFiles(
    isMobile,
    relatedFiles.length,
  );
  const relatedFilesDefaultStateKey = `${sessionKey || ""}:${isMobile ? "mobile" : "desktop"}:${defaultRelatedFilesCollapsed ? "collapsed" : "expanded"}`;

  useEffect(() => {
    if (relatedFilesDefaultStateRef.current === relatedFilesDefaultStateKey) {
      return;
    }
    relatedFilesDefaultStateRef.current = relatedFilesDefaultStateKey;
    setRelatedFilesCollapsed(defaultRelatedFilesCollapsed);
  }, [defaultRelatedFilesCollapsed, relatedFilesDefaultStateKey]);

  if (!session) {
    return (
      <div
        style={{
          padding: "40px",
          textAlign: "center",
          color: "var(--text-secondary)",
        }}
      >
        {t("session.empty")}
      </div>
    );
  }

  const displayFiles = relatedFiles;
  const displayFileGroups = (() => {
    const currentRootPath = String(rootPath || "").replace(/[\\/]+$/, "");
    const repoGroups = displayFiles.reduce<
      Array<{
        key: string;
        repoPath: string;
        repoName: string;
        repoKind: string;
        headGroups: Array<{ key: string; head: string; files: typeof displayFiles }>;
      }>
    >((groups, file) => {
    const head = file.head || "";
    const rawRepoPath = file.repo_path || "";
    const normalizedRepoPath = String(rawRepoPath || "").replace(/[\\/]+$/, "");
    const isCurrentRepoRecord =
      !rawRepoPath ||
      file.repo_name === t("session.currentProject") ||
      (!!currentRootPath && normalizedRepoPath === currentRootPath);
    const repoPath = isCurrentRepoRecord ? "" : rawRepoPath;
    const rawRepoKind = file.repo_kind || "";
    const repoKind = isCurrentRepoRecord && rawRepoKind !== "plain" && rawRepoKind !== "svn"
      ? ""
      : rawRepoKind;
    const repoKey = `${repoKind}\0${repoPath}`;
    let repoGroup = groups.find((group) => group.key === repoKey);
    if (!repoGroup) {
      repoGroup = {
        key: repoKey,
        repoPath,
        repoName: isCurrentRepoRecord
          ? t("session.currentProject")
          : file.repo_name || repoPath.split(/[\\/]/).filter(Boolean).pop() || t("session.currentProject"),
        repoKind,
        headGroups: [],
      };
      groups.push(repoGroup);
    }
    const headKey = `${repoKey}\0${head}`;
    const existing = repoGroup.headGroups.find((group) => group.key === headKey);
    if (existing) {
      existing.files.push(file);
    } else {
      repoGroup.headGroups.push({
        key: headKey,
        head,
        files: [file],
      });
    }
    return groups;
    }, []);
    return repoGroups.flatMap((repoGroup) =>
      repoGroup.headGroups.map((headGroup) => ({
        key: headGroup.key,
        head: headGroup.head,
        repoPath: repoGroup.repoPath,
        repoName: repoGroup.repoName,
        repoKind: repoGroup.repoKind,
        files: headGroup.files,
      })),
    );
  })();
  const displayName =
    session.name ||
    session.purpose ||
    session.key ||
    session.session_key ||
    "Session";
  const hasVisibleTimeline = timeline.length > 0;
  const userMetaButtonStyle: React.CSSProperties = {
    width: "18px",
    height: "18px",
    border: "none",
    background: "transparent",
    padding: 0,
    margin: 0,
    color: "#2563eb",
    cursor: "pointer",
    fontSize: "14px",
    fontWeight: 800,
    lineHeight: 1,
    opacity: 1,
    display: "inline-flex",
    alignItems: "center",
    justifyContent: "center",
    borderRadius: "6px",
    flexShrink: 0,
  };

  const makePromptKey = (
    item: Extract<TimelineItem, { type: "user_text" | "assistant_text" }>,
  ): string =>
    `${item.id}\n${item.timestamp || ""}\n${item.content || ""}`;

  const renderTimelineItem = (
    item: TimelineItem,
    idx: number,
    spacing: string = "0",
  ) => {
    const entry = turnModel.entries[idx];
    const renderKey = entry?.renderKey || item.id || `${item.type}-${idx}`;
    const timelineItemKey = `${rootId}:${sessionKey}:${renderKey}`;
    const itemSearchMatches =
      sessionSearchMatchesByItem.get(idx) || EMPTY_SESSION_SEARCH_MATCHES;
    const hasSessionSearchMatch = itemSearchMatches.length > 0;
    const isActiveSessionSearchMatch =
      activeSessionSearchMatch?.itemIndex === idx;
    const activeSearchFieldOccurrence =
      isActiveSessionSearchMatch && activeSessionSearchMatch
        ? itemSearchMatches.filter(
            (match) =>
              match.field === activeSessionSearchMatch.field &&
              (match.fieldIndex ?? 0) === (activeSessionSearchMatch.fieldIndex ?? 0) &&
              match.start < activeSessionSearchMatch.start,
          ).length
        : undefined;
    const activeSearchHighlightMatch: ActiveSearchHighlightMatch | undefined =
      isActiveSessionSearchMatch &&
      activeSessionSearchMatch &&
      activeSearchFieldOccurrence !== undefined
        ? {
            field: activeSessionSearchMatch.field,
            fieldIndex: activeSessionSearchMatch.fieldIndex ?? 0,
            occurrence: activeSearchFieldOccurrence,
            start: activeSessionSearchMatch.start,
          }
        : undefined;
    const itemSearchQuery = hasSessionSearchMatch
      ? sessionSearchHighlightQuery
      : "";
    const itemSearchRevealToken =
      isActiveSessionSearchMatch && activeSessionSearchMatch?.requiresExpand
        ? sessionSearchRevealToken
        : undefined;
    const searchRowStyle: React.CSSProperties | null = isActiveSessionSearchMatch
      ? {
          borderRadius: 10,
          boxShadow:
            "0 0 0 2px rgba(217, 119, 6, 0.55), 0 0 0 6px rgba(245, 158, 11, 0.16)",
        }
      : null;
    const rowAttrs = {
      "data-timeline-index": idx,
      "data-anchor-key": renderKey,
      "data-item-type": item.type,
      "data-mindfs-search-match": hasSessionSearchMatch ? "1" : undefined,
      "data-mindfs-search-active": isActiveSessionSearchMatch ? "1" : undefined,
    };
    if (item.type === "thought") {
      const thoughtCacheKey =
        item.thoughtId && !duplicatedThoughtIds.has(item.thoughtId)
          ? `thought:${item.thoughtId}`
          : `thought:${timelineItemKey}`;
      return (
        <div
          key={timelineItemKey}
          {...rowAttrs}
          data-thought-id={item.thoughtId || undefined}
          style={{ marginTop: spacing, ...(searchRowStyle || {}) }}
        >
          <ThinkingBlock
            content={item.content || ""}
            startedAt={item.startedAt}
            durationMs={item.durationMs}
            active={Boolean(item.active) && (isAwaiting || isStreaming)}
            defaultExpanded={toolViewCache.expanded.get(thoughtCacheKey) ?? false}
            revealToken={itemSearchRevealToken}
            highlightQuery={itemSearchQuery}
            highlightOptions={sessionSearchOptions}
            highlightActive={isActiveSessionSearchMatch}
            highlightActiveOccurrence={activeSearchFieldOccurrence}
            onExpandedChange={(expanded) => {
              toolViewCache.expanded.set(thoughtCacheKey, expanded);
              if (expanded) pauseSessionFollowing();
              else prepareCollapseAnchor();
            }}
            onLayoutAdjust={reconcileReadingAnchor}
          />
        </div>
      );
    }
    if (item.type === "tool") {
      const rawTc = item.toolCall || {};
      const reconciledTc = rawTc.callId
        ? reconciledToolCalls[rawTc.callId]
        : undefined;
      const tc = reconciledTc ? { ...rawTc, ...reconciledTc } : rawTc;
      const isAskUser = isAskUserToolCall(tc);
      const isUserShell =
        `${tc.kind || ""}`.toLowerCase() === "execute" &&
        tc.meta?.source === "userShell";
      const shouldDefaultExpandTool =
        isUserShell && defaultExpandedUserShellIndices.has(idx);
      const toolUseId =
        tc.callId ||
        (typeof tc.meta?.toolUseId === "string" ? tc.meta.toolUseId : "");
      const isLocatedToolCard =
        !!locatedToolCall && !!tc.callId && locatedToolCall.callId === tc.callId;
      return (
        <div
          key={timelineItemKey}
          {...rowAttrs}
          data-call-id={tc.callId || undefined}
          data-mindfs-located-call={isLocatedToolCard ? "1" : undefined}
          style={{
            marginTop: spacing,
            ...(isLocatedToolCard
              ? {
                  borderRadius: 10,
                  boxShadow:
                    "0 0 0 2px rgba(217, 119, 6, 0.55), 0 0 0 6px rgba(245, 158, 11, 0.16)",
                }
              : null),
            ...(searchRowStyle || {}),
          }}
        >
          {isAskUser ? (
            <AskUserQuestionCard
              toolCall={tc}
              rootId={rootId}
              sessionKey={sessionKey}
              agent={session?.agent}
              active={!!toolUseId && toolUseId === activeAskUserCallId}
              onAnswer={onAskUserAnswer}
            />
          ) : (
            <ToolCallCard
              kind={tc.kind}
              title={
                (tc as any).title ||
                (tc.meta && typeof tc.meta.title === "string"
                  ? (tc.meta.title as string)
                  : "")
              }
              callId={tc.callId || ""}
              status={tc.status || "running"}
              content={tc.content}
              getFallbackResult={formatToolCallFallbackResult}
              viewCache={toolViewCache}
              viewCacheKey={
                tc.callId && !duplicatedToolCallIds.has(tc.callId)
                  ? `tool:${tc.callId}`
                  : timelineItemKey
              }
              locations={tc.locations}
              meta={tc.meta}
              startedAt={tc.startedAt}
              durationMs={tc.durationMs}
              updateSeq={tc.updateSeq}
              rootPath={rootPath || undefined}
              rootId={rootId}
              sessionKey={sessionKey}
              defaultExpanded={shouldDefaultExpandTool}
              revealToken={
                isLocatedToolCard ? locatedToolCall?.token : itemSearchRevealToken
              }
              highlightQuery={itemSearchQuery}
              highlightOptions={sessionSearchOptions}
              highlightActive={isActiveSessionSearchMatch}
              highlightActiveMatch={activeSearchHighlightMatch}
              onExpand={pauseSessionFollowing}
              onCollapse={prepareCollapseAnchor}
              onLayoutAdjust={reconcileReadingAnchor}
              onFileClick={handleMarkdownFileClick}
              onToolCallLoaded={handleToolCallLoaded}
            />
          )}
        </div>
      );
    }
    if (item.type === "todo") {
      return (
        <div
          key={timelineItemKey}
          {...rowAttrs}
          style={{ marginTop: spacing, ...(searchRowStyle || {}) }}
        >
          <TodoUpdateCard
            todoUpdate={item.todoUpdate}
            highlightQuery={itemSearchQuery}
            highlightOptions={sessionSearchOptions}
            highlightActive={isActiveSessionSearchMatch}
            highlightActiveMatch={activeSearchHighlightMatch}
          />
        </div>
      );
    }
    if (item.type === "tasks") {
      return (
        <div
          key={timelineItemKey}
          {...rowAttrs}
          style={{ marginTop: spacing, ...(searchRowStyle || {}) }}
        >
          <TaskListCard
            tasksUpdate={item.tasksUpdate}
            highlightQuery={itemSearchQuery}
            highlightOptions={sessionSearchOptions}
            highlightActive={isActiveSessionSearchMatch}
            highlightActiveMatch={activeSearchHighlightMatch}
          />
        </div>
      );
    }
    if (item.type === "plan") {
      const planProseOccurrence =
        isActiveSessionSearchMatch &&
        activeSessionSearchMatch?.field === "content"
          ? computeProseMatchOccurrence(
              item.planUpdate?.content || "",
              sessionSearchHighlightQuery,
              activeSessionSearchMatch.start,
              sessionSearchOptions,
            )
          : undefined;
      return (
        <div
          key={timelineItemKey}
          {...rowAttrs}
          style={{ marginTop: spacing, ...(searchRowStyle || {}) }}
        >
          <PlanUpdateCard
            content={item.planUpdate?.content || ""}
            rootId={rootId}
            onFileClick={handleMarkdownFileClick}
            highlightQuery={itemSearchQuery}
            highlightOptions={sessionSearchOptions}
            highlightActive={isActiveSessionSearchMatch}
            highlightActiveOccurrence={planProseOccurrence}
          />
        </div>
      );
    }
    if (item.type === "compact") {
      return (
        <div
          key={timelineItemKey}
          {...rowAttrs}
          style={{ marginTop: spacing, ...(searchRowStyle || {}) }}
        >
          <CompactNoticeCard
            notice={item.compactNotice}
            status={item.compactNotice?.status}
            summary={item.compactNotice?.summary}
            rootId={rootId}
            onFileClick={handleMarkdownFileClick}
            revealToken={itemSearchRevealToken}
            highlightQuery={itemSearchQuery}
            highlightOptions={sessionSearchOptions}
            highlightActive={isActiveSessionSearchMatch}
            highlightActiveMatch={activeSearchHighlightMatch}
          />
        </div>
      );
    }
    if (item.type === "steer_user") {
      const isPendingSteer = item.status === "pending";
      const steerTime = formatTime(item.timestamp, locale);
      const steerImageAttachments = extractUploadAttachments(item.content || "").filter(
        (attachment) => attachment.isImage,
      );
      const steerDisplayContent = stripImageAttachmentTokens(item.content || "");
      return (
        <div
          key={timelineItemKey}
          {...rowAttrs}
          data-user-message-index={entry?.userIndex}
          data-steer-user="1"
          data-steer-status={item.status}
          style={{
            marginTop: spacing,
            alignSelf: "flex-start",
            width: "fit-content",
            maxWidth: "min(92%, 640px)",
            minWidth: 0,
            ...(searchRowStyle || {}),
          }}
        >
          <div
            style={{
              display: "flex",
              flexDirection: "column",
              gap: "4px",
              padding: "7px 11px",
              borderRadius: "10px",
              border: isPendingSteer
                ? "1px dashed color-mix(in srgb, var(--accent-color) 45%, transparent)"
                : "1px solid color-mix(in srgb, var(--accent-color) 26%, transparent)",
              borderLeft: isPendingSteer
                ? "3px dashed color-mix(in srgb, var(--accent-color) 70%, transparent)"
                : "3px solid var(--accent-color)",
              background: isPendingSteer
                ? "color-mix(in srgb, var(--accent-color) 5%, var(--panel-bg))"
                : "color-mix(in srgb, var(--accent-color) 9%, var(--panel-bg))",
              opacity: isPendingSteer ? 0.88 : 1,
            }}
          >
            <div
              style={{
                display: "flex",
                alignItems: "center",
                gap: "6px",
                flexWrap: "wrap",
                fontSize: "11px",
                lineHeight: 1.2,
              }}
            >
              <span
                style={{
                  display: "inline-flex",
                  alignItems: "center",
                  gap: "3px",
                  padding: "1px 6px",
                  borderRadius: "999px",
                  background: "color-mix(in srgb, var(--accent-color) 16%, transparent)",
                  color: "var(--accent-color)",
                  fontWeight: 700,
                }}
              >
                <span aria-hidden="true">↪</span>
                <span>{t("session.steerBadge")}</span>
              </span>
              {isPendingSteer ? (
                <span
                  style={{
                    color: "var(--text-secondary)",
                    fontWeight: 600,
                  }}
                >
                  {t("session.steerPending")}
                </span>
              ) : steerTime ? (
                <span style={{ color: "var(--text-secondary)", fontVariantNumeric: "tabular-nums" }}>
                  {steerTime}
                </span>
              ) : null}
              {isPendingSteer && onCancelPendingSteer ? (
                <button
                  type="button"
                  data-steer-withdraw="1"
                  onClick={() =>
                    onCancelPendingSteer({
                      id: item.steerId,
                      requestId: item.requestId,
                      queueId: item.queueId,
                    })
                  }
                  style={{
                    marginLeft: "auto",
                    height: "20px",
                    padding: "0 7px",
                    borderRadius: "6px",
                    border: "1px solid var(--border-color)",
                    background: "var(--content-bg)",
                    color: "var(--text-secondary)",
                    fontSize: "11px",
                    fontWeight: 600,
                    cursor: "pointer",
                  }}
                >
                  {t("session.steerWithdraw")}
                </button>
              ) : null}
            </div>
            {steerImageAttachments.length > 0 ? (
              <div
                style={{
                  display: "grid",
                  gridTemplateColumns:
                    steerImageAttachments.length > 1
                      ? "repeat(2, minmax(0, 1fr))"
                      : "minmax(0, 1fr)",
                  gap: "6px",
                  width: "100%",
                  maxWidth: "260px",
                }}
              >
                {steerImageAttachments.map((attachment) => (
                  <button
                    key={attachment.path}
                    type="button"
                    onClick={() => handleMarkdownFileClick(attachment.path)}
                    style={{
                      border: "none",
                      padding: 0,
                      background: "transparent",
                      cursor: "pointer",
                      borderRadius: "8px",
                      overflow: "hidden",
                    }}
                    title={attachment.name}
                  >
                    <AttachmentImage
                      rootId={rootId || ""}
                      path={attachment.path}
                      name={attachment.name}
                    />
                  </button>
                ))}
              </div>
            ) : null}
            {steerDisplayContent ? (
              <div
                style={{
                  fontSize: "13.5px",
                  lineHeight: 1.55,
                  color: "var(--text-primary)",
                  whiteSpace: "pre-wrap",
                  wordBreak: "break-word",
                }}
              >
                <InlineTokenText
                  content={steerDisplayContent}
                  highlightQuery={itemSearchQuery}
                  highlightOptions={sessionSearchOptions}
                  highlightActive={isActiveSessionSearchMatch}
                  highlightActiveOccurrence={activeSearchFieldOccurrence}
                />
              </div>
            ) : null}
          </div>
        </div>
      );
    }
    const isUser = item.type === "user_text";
    const assistantHighlightOccurrence =
      !isUser &&
      isActiveSessionSearchMatch &&
      activeSessionSearchMatch?.field === "content"
        ? computeProseMatchOccurrence(
            item.content || "",
            sessionSearchHighlightQuery,
            activeSessionSearchMatch.start,
            sessionSearchOptions,
          )
        : undefined;
    const userMessageIndex = isUser
      ? entry?.userIndex
      : undefined;
    const next = idx + 1 < timeline.length ? timeline[idx + 1] : null;
    const hasFollowingAssistantFlow =
      !isUser && !!next && next.type !== "user_text";
    const hideAssistantMeta =
      !isUser &&
      (hasFollowingAssistantFlow ||
        (isStreaming && idx === timeline.length - 1));
    const time = formatTime(item.timestamp, locale);
    const uploadAttachments = isUser
      ? extractUploadAttachments(item.content || "")
      : [];
    const imageAttachments = uploadAttachments.filter(
      (attachment) => attachment.isImage,
    );
    const displayContent = isUser
      ? stripImageAttachmentTokens(item.content || "")
      : item.content || "";
    const userSelection = isUser ? item.selection : undefined;
    const userSelectionChips = (userSelection?.items || [])
      .filter((sel) => Boolean(String(sel?.file_path || "").trim()))
      .map((sel) => {
      const path = String(sel.file_path || "").trim();
      const ranges =
        sel.line_ranges && sel.line_ranges.length > 0
          ? sel.line_ranges
              .filter((range) => range.start_line > 0)
              .map((range) => ({
                startLine: range.start_line,
                endLine: range.end_line > 0 ? range.end_line : range.start_line,
              }))
          : typeof sel.start_line === "number" && sel.start_line > 0
            ? [
                {
                  startLine: sel.start_line,
                  endLine:
                    typeof sel.end_line === "number" && sel.end_line > 0
                      ? sel.end_line
                      : sel.start_line,
                },
              ]
            : [];
      const label =
        ranges.length > 0
          ? formatLineRanges(ranges)
          : String(sel.text || "").trim()
            ? `${Array.from(String(sel.text || "").trim()).slice(0, 3).join("")}...`
            : "";
      const targetLine = ranges[0]?.startLine;
      const title = path ? [path, label].filter(Boolean).join(" ") : "";
      return { path, label, targetLine, title };
    });
    const promptSaveContent = isUser
      ? stripUploadAttachmentTokens(item.content || "")
      : "";
    const promptKey = makePromptKey(item);
    const promptSaved = !!savedPromptKeys[promptKey];
    const copySucceeded = !!copiedMessageKeys[promptKey];
    const userMessageWidth =
      imageAttachments.length > 0 ? "min(320px, 100%)" : "auto";
    const hasRichUserAttachments = imageAttachments.length > 0;
    const assistantMarkdownContent = !isUser ? (item.content || "").trim() : "";
    const assistantExchangeMeta = !isUser
      ? formatAssistantExchangeMeta(item, agents)
      : "";
    const assistantDurationLabel = !isUser
      ? formatSessionDuration(entry?.previousUserTime, item.timestamp)
      : "";
    // Forking needs a server-assigned seq. Streaming replies only exist in the
    // client cache until the turn is persisted, so their inferred seq would be
    // rejected by the fork endpoint with "message not found".
    const canForkAgentMessage =
      !isUser &&
      item.persisted === true &&
      Number(item.seq || 0) > 0 &&
      !!onForkAgentMessage;
    const canStartBTWFromMessage =
      !isUser &&
      item.persisted === true &&
      Number(item.seq || 0) > 0 &&
      !!supportsBTW &&
      !!onStartBTWFromMessage;
    const btwCardsForRow = !isUser ? btwCardsByTimelineIndex.get(idx) : undefined;
    const canEditInPlace = isUser && idx === latestUserIndex && !item.pendingAck && !!item.timestamp && session?.type === "chat" && !(session as any)?.closed_at;
    const isEditing = isUser && editingMessage?.timestamp === item.timestamp && editingMessage?.original === item.content;
    return (
      <div
        key={timelineItemKey}
        {...rowAttrs}
        data-session-seq={item.seq || undefined}
        data-user-message-index={userMessageIndex}
        style={{
          marginTop: spacing,
          alignSelf: isUser ? "flex-end" : "flex-start",
          width: isEditing ? "min(560px, 100%)" : isUser ? userMessageWidth : "100%",
          maxWidth: isEditing ? "100%" : isUser ? "80%" : "100%",
          minWidth: 0,
          position: "relative",
          display: "flex",
          flexDirection: "column",
          ...(searchRowStyle || {}),
        }}
      >
        {isUser ? (
          <div
            style={{
              display: "flex",
              flexDirection: "column",
              alignItems: "stretch",
              gap: "6px",
              width: isEditing ? "100%" : userMessageWidth,
              maxWidth: "100%",
              minWidth: 0,
            }}
          >
            {!isEditing && userSelectionChips.length > 0 ? (
              <div
                style={{
                  display: "flex",
                  flexWrap: "wrap",
                  gap: "6px",
                  justifyContent: "flex-end",
                  maxWidth: "100%",
                }}
              >
                {userSelectionChips.map((chip, chipIdx) => (
                  <button
                    key={`${chip.path}-${chipIdx}`}
                    type="button"
                    onClick={() =>
                      handleMarkdownFileClick(
                        chip.targetLine
                          ? `${chip.path}#L${chip.targetLine}`
                          : chip.path,
                      )
                    }
                    title={chip.title}
                    style={{
                      display: "inline-flex",
                      alignItems: "center",
                      gap: "8px",
                      minWidth: 0,
                      maxWidth: "100%",
                      padding: "4px 8px",
                      borderRadius: "999px",
                      border: "none",
                      background: "rgba(59,130,246,0.10)",
                      color: "var(--text-primary)",
                      fontSize: "12px",
                      cursor: "pointer",
                    }}
                  >
                    <span
                      style={{
                        overflow: "hidden",
                        textOverflow: "ellipsis",
                        whiteSpace: "nowrap",
                        maxWidth: isMobile ? "96px" : "180px",
                      }}
                    >
                      {basename(chip.path)}
                    </span>
                    {chip.label ? (
                      <span
                        style={{
                          color: "var(--text-secondary)",
                          whiteSpace: "nowrap",
                          overflow: "hidden",
                          textOverflow: "ellipsis",
                          maxWidth: isMobile ? "140px" : "240px",
                        }}
                      >
                        {chip.label}
                      </span>
                    ) : null}
                  </button>
                ))}
              </div>
            ) : null}
            {!isEditing && hasRichUserAttachments ? (
              <div
                style={{
                  width: "100%",
                  maxWidth: "100%",
                  minWidth: 0,
                  padding: "8px",
                  borderRadius: "18px 18px 5px 18px",
                  background: "var(--user-bubble-bg, rgba(148,163,184,0.14))",
                  border: "1px solid var(--user-bubble-border, transparent)",
                  display: "flex",
                  flexDirection: "column",
                  gap: "8px",
                  boxSizing: "border-box",
                }}
              >
                {imageAttachments.length > 0 ? (
                  <div
                    style={{
                      display: "grid",
                      gridTemplateColumns:
                        imageAttachments.length > 1
                          ? "repeat(2, minmax(0, 1fr))"
                          : "minmax(0, 1fr)",
                      gap: "8px",
                      width: "100%",
                    }}
                  >
                    {imageAttachments.map((attachment) => (
                      <button
                        key={attachment.path}
                        type="button"
                        onClick={() => handleMarkdownFileClick(attachment.path)}
                        style={{
                          border: "none",
                          padding: 0,
                          background: "transparent",
                          cursor: "pointer",
                          borderRadius: "12px",
                          overflow: "hidden",
                        }}
                        title={attachment.name}
                      >
                        <AttachmentImage
                          rootId={rootId || ""}
                          path={attachment.path}
                          name={attachment.name}
                        />
                      </button>
                    ))}
                  </div>
                ) : null}
                {displayContent ? (
                  <div
                    style={{
                      padding:
                        imageAttachments.length > 0 ? "2px 6px 0" : "6px 8px",
                      color: "var(--text-primary)",
                      fontSize: "14px",
                      lineHeight: "1.5",
                      whiteSpace: "pre-wrap",
                      overflowWrap: "anywhere",
                      wordBreak: "break-word",
                    }}
                  >
                    <InlineTokenText
                      content={displayContent}
                      isDark={false}
                      variant="inverse"
                      highlightQuery={itemSearchQuery}
                      highlightOptions={sessionSearchOptions}
                      highlightActive={isActiveSessionSearchMatch}
                      highlightActiveOccurrence={activeSearchFieldOccurrence}
                    />
                  </div>
                ) : null}
              </div>
            ) : null}
            {!isEditing && !hasRichUserAttachments && displayContent ? (
              <div
                style={{
                  padding: "10px 16px",
                  borderRadius: "18px 18px 5px 18px",
                  background: "var(--user-bubble-bg, rgba(148,163,184,0.14))",
                  border: "1px solid var(--user-bubble-border, transparent)",
                  color: "var(--text-primary)",
                  fontSize: "14px",
                  lineHeight: "1.55",
                  boxShadow: "none",
                  whiteSpace: "pre-wrap",
                  overflowWrap: "anywhere",
                  wordBreak: "break-word",
                  alignSelf: "flex-end",
                  maxWidth: "100%",
                  minWidth: 0,
                }}
              >
                <InlineTokenText
                  content={displayContent}
                  isDark={false}
                  variant="inverse"
                  highlightQuery={itemSearchQuery}
                  highlightOptions={sessionSearchOptions}
                  highlightActive={isActiveSessionSearchMatch}
                  highlightActiveOccurrence={activeSearchFieldOccurrence}
                />
              </div>
            ) : null}
            {isEditing && editingMessage ? (
              <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
                <textarea autoFocus aria-label={t("session.editMessage")} value={editingMessage.content} disabled={savingEdit}
                  onChange={(event) => setEditingMessage({ ...editingMessage, content: event.target.value })}
                  onCompositionStart={() => { editComposing.current = true; }}
                  onCompositionEnd={() => { editComposing.current = false; }}
                  onKeyDown={(event) => {
                    if (editComposing.current || event.nativeEvent.isComposing || event.nativeEvent.keyCode === 229) return;
                    if (event.key === "Escape" && !editSubmitting.current) { event.preventDefault(); setEditingMessage(null); }
                    if (event.key === "Enter" && !event.shiftKey) { event.preventDefault(); void submitEdit(); }
                  }}
                  rows={3} style={{ width: "100%", boxSizing: "border-box", resize: "vertical", padding: "10px 16px", border: "1px solid var(--accent-color)", borderRadius: "16px 16px 5px 16px", font: "inherit", fontSize: 14, lineHeight: 1.55, color: "var(--text-primary)", background: "var(--user-bubble-bg, rgba(148,163,184,0.14))", outline: "none" }} />
                <div style={{ display: "flex", gap: 6, alignItems: "center" }}>
                  <span style={{ flex: "1 1 auto", minWidth: 0, fontSize: 11, lineHeight: 1.5, color: "var(--text-secondary, #64748b)" }}><svg aria-hidden="true" width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" style={{ verticalAlign: "-2px", marginRight: 4 }}><circle cx="12" cy="12" r="9" /><path d="M12 11v6M12 7v1" /></svg>{t("session.editNotice")}</span>
                  <button type="button" disabled={savingEdit} style={{ flexShrink: 0, padding: "4px 10px", fontSize: 12, lineHeight: "16px", borderRadius: 7, border: "1px solid var(--border-color)", background: "transparent", color: "var(--text-primary)", cursor: "pointer" }} onClick={() => setEditingMessage(null)}>{t("common.cancel")}</button>
                  <button type="button" disabled={savingEdit || !editingMessage.content.trim()} style={{ flexShrink: 0, padding: "4px 10px", fontSize: 12, lineHeight: "16px", borderRadius: 7, border: "1px solid transparent", background: "var(--accent-color)", color: "white", cursor: "pointer", opacity: savingEdit || !editingMessage.content.trim() ? 0.5 : 1 }} onClick={() => void submitEdit()}>{t(savingEdit ? "session.editSaving" : "session.editRegenerate")}</button>
                </div>
                {editError && <span role="alert" style={{ fontSize: 12, color: "var(--text-danger, #dc2626)" }}>{editError}</span>}
              </div>
            ) : null}
            <span
              style={{
                fontSize: "10px",
                color: "var(--text-secondary)",
                alignSelf: "flex-end",
                display: isEditing ? "none" : "inline-flex",
                alignItems: "center",
                gap: "4px",
              }}
            >
              {item.pendingAck ? (
                <span
                  aria-label={t("session.sending")}
                  style={{
                    width: "8px",
                    height: "8px",
                    border: "1px solid var(--text-secondary)",
                    borderTopColor: "transparent",
                    borderRadius: "50%",
                    display: "inline-block",
                    animation: "spin 0.8s linear infinite",
                  }}
                />
              ) : null}
              <span style={{ opacity: 0.5 }}>{time}</span>
              <button
                type="button"
                onClick={() => {
                  if (canEditInPlace) {
                    setEditError("");
                    setEditingMessage({ seq: Number(item.seq || 0), original: item.content || "", timestamp: item.timestamp!, content: item.content || "" });
                  } else { onEditUserMessage?.(item.content || ""); }
                }}
                style={userMetaButtonStyle}
                disabled={savingEdit}
                aria-label={t(canEditInPlace ? "session.editMessage" : "session.copyToComposer")}
                title={t(canEditInPlace ? "session.editMessage" : "session.copyToComposer")}
              >
                {renderToolIcon("edit")}
              </button>
              {promptSaved ? (
                <span
                  aria-label={t("session.promptSaved")}
                  title={t("session.promptSaved")}
                  style={{
                    ...userMetaButtonStyle,
                    color: "#2563eb",
                    fontSize: "13px",
                  }}
                >
                  ✓
                </span>
              ) : (
                <button
                  type="button"
                  onClick={() => {
                    if (!promptSaveContent) {
                      reportError(
                        "file.write_failed",
                        t("session.emptyPromptCannotSave"),
                      );
                      return;
                    }
                    void savePrompt(promptSaveContent)
                      .then(() => {
                        setSavedPromptKeys((prev) => ({
                          ...prev,
                          [promptKey]: true,
                        }));
                      })
                      .catch((err) => {
                        reportError(
                          "file.write_failed",
                          String((err as Error)?.message || t("session.savePromptFailed")),
                        );
                      });
                  }}
                  style={userMetaButtonStyle}
                  aria-label={t("session.addPrompt")}
                  title={t("session.addPrompt")}
                >
                  <svg
                    xmlns="http://www.w3.org/2000/svg"
                    width="14"
                    height="14"
                    viewBox="0 0 16 16"
                    aria-hidden="true"
                  >
                    <path
                      fill="currentColor"
                      stroke="currentColor"
                      strokeWidth="0.45"
                      strokeLinejoin="round"
                      d="M1.086 5.183A2.5 2.5 0 0 1 2.854 2.12l3.863-1.035A2.5 2.5 0 0 1 9.78 2.854L10.354 5H9.32l-.506-1.888a1.5 1.5 0 0 0-1.837-1.06L3.112 3.087a1.5 1.5 0 0 0-1.06 1.837l1.035 3.864a1.5 1.5 0 0 0 1.837 1.06L5 9.828v1.028a2.5 2.5 0 0 1-2.879-1.81zM8 6a2 2 0 0 0-2 2v5a2 2 0 0 0 2 2h5a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2zM7 8a1 1 0 0 1 1-1h5a1 1 0 0 1 1 1v5a1 1 0 0 1-1 1H8a1 1 0 0 1-1-1zm4 .5a.5.5 0 0 0-1 0V10H8.5a.5.5 0 0 0 0 1H10v1.5a.5.5 0 0 0 1 0V11h1.5a.5.5 0 0 0 0-1H11z"
                    />
                  </svg>
                </button>
              )}
              <button
                type="button"
                onClick={() => {
                  if (!promptSaveContent) {
                    reportError("clipboard.write_failed", t("session.emptyMessageCannotCopy"));
                    return;
                  }
                  const markCopied = () => {
                    setCopiedMessageKeys((prev) => ({
                      ...prev,
                      [promptKey]: true,
                    }));
                    if (copyResetTimersRef.current[promptKey]) {
                      window.clearTimeout(copyResetTimersRef.current[promptKey]);
                    }
                    copyResetTimersRef.current[promptKey] = window.setTimeout(() => {
                      setCopiedMessageKeys((prev) => {
                        const next = { ...prev };
                        delete next[promptKey];
                        return next;
                      });
                      delete copyResetTimersRef.current[promptKey];
                    }, 1000);
                  };
                  void copyText(promptSaveContent)
                    .then(markCopied)
                    .catch((err) => {
                      reportError(
                        "clipboard.write_failed",
                        String((err as Error)?.message || t("session.copyFailed")),
                      );
                    });
                }}
                style={userMetaButtonStyle}
                aria-label={t("session.copyMessage")}
                title={t("session.copyMessage")}
              >
                {copySucceeded ? (
                  <span
                    aria-hidden="true"
                    style={{ fontSize: "13px", fontWeight: 800, lineHeight: 1 }}
                  >
                    ✓
                  </span>
                ) : (
                  <svg
                    xmlns="http://www.w3.org/2000/svg"
                    width="14"
                    height="14"
                    viewBox="0 0 24 24"
                    aria-hidden="true"
                  >
                    <path
                      fill="currentColor"
                      d="M20 2H10c-1.1 0-2 .9-2 2v10c0 1.1.9 2 2 2h10c1.1 0 2-.9 2-2V4c0-1.1-.9-2-2-2m0 12H10V4h10z"
                    />
                    <path
                      fill="currentColor"
                      d="M14 20H4V10h2V8H4c-1.1 0-2 .9-2 2v10c0 1.1.9 2 2 2h10c1.1 0 2-.9 2-2v-2h-2z"
                    />
                  </svg>
                )}
              </button>
            </span>
          </div>
        ) : (
          <div
            style={{
              width: "100%",
              minWidth: 0,
              display: "flex",
              flexDirection: "column",
              alignItems: "flex-start",
            }}
          >
            <div
              style={{
                color: "var(--text-primary)",
                fontSize: "15px",
                lineHeight: "1.7",
                width: "100%",
                minWidth: 0,
              }}
            >
              <MarkdownViewer
                content={item.content || ""}
                root={rootId || undefined}
                onFileClick={handleMarkdownFileClick}
                highlightQuery={itemSearchQuery}
                highlightOptions={sessionSearchOptions}
                highlightActive={isActiveSessionSearchMatch}
                highlightActiveOccurrence={assistantHighlightOccurrence}
              />
            </div>
            {!hideAssistantMeta && (
              <span
                style={{
                  alignSelf: "flex-start",
                  display: "inline-flex",
                  flexWrap: "nowrap",
                  alignItems: "center",
                  gap: "8px",
                  maxWidth: "100%",
                  minWidth: 0,
                  fontSize: "10px",
                  color: "var(--text-secondary)",
                  marginTop: "0",
                  marginBottom: "4px",
                }}
              >
                <span
                  style={{
                    display: "inline-flex",
                    alignItems: "center",
                    gap: "3px",
                    flexShrink: 0,
                  }}
                >
                  <button
                    type="button"
                    onClick={() => {
                      if (!assistantMarkdownContent) {
                        reportError(
                          "clipboard.write_failed",
                          t("session.emptyMessageCannotCopy"),
                        );
                        return;
                      }
                      void copyText(assistantMarkdownContent)
                        .then(() => {
                          setCopiedMessageKeys((prev) => ({
                            ...prev,
                            [promptKey]: true,
                          }));
                          if (copyResetTimersRef.current[promptKey]) {
                            window.clearTimeout(
                              copyResetTimersRef.current[promptKey],
                            );
                          }
                          copyResetTimersRef.current[promptKey] =
                            window.setTimeout(() => {
                              setCopiedMessageKeys((prev) => {
                                const next = { ...prev };
                                delete next[promptKey];
                                return next;
                              });
                              delete copyResetTimersRef.current[promptKey];
                            }, 1000);
                        })
                        .catch((err) => {
                          reportError(
                            "clipboard.write_failed",
                            String((err as Error)?.message || t("session.copyFailed")),
                          );
                        });
                    }}
                    style={userMetaButtonStyle}
                    aria-label={t("session.copyMarkdown")}
                    title={t("session.copyMarkdown")}
                  >
                    {copySucceeded ? (
                      <span
                        aria-hidden="true"
                        style={{
                          fontSize: "13px",
                          fontWeight: 800,
                          lineHeight: 1,
                        }}
                      >
                        ✓
                      </span>
                    ) : (
                      <svg
                        xmlns="http://www.w3.org/2000/svg"
                        width="14"
                        height="14"
                        viewBox="0 0 24 24"
                        aria-hidden="true"
                      >
                        <path
                          fill="currentColor"
                          d="M20 2H10c-1.1 0-2 .9-2 2v10c0 1.1.9 2 2 2h10c1.1 0 2-.9 2-2V4c0-1.1-.9-2-2-2m0 12H10V4h10z"
                        />
                        <path
                          fill="currentColor"
                          d="M14 20H4V10h2V8H4c-1.1 0-2 .9-2 2v10c0 1.1.9 2 2 2h10c1.1 0 2-.9 2-2v-2h-2z"
                        />
                      </svg>
                    )}
                  </button>
                  {canForkAgentMessage ? (
                    <ForkSessionButton
                      onFork={(independent) => {
                        const seq = Number(item.seq || 0);
                        if (seq > 0) {
                          void onForkAgentMessage?.(seq, independent);
                        }
                      }}
                      style={userMetaButtonStyle}
                    >
                      <ForkIcon />
                    </ForkSessionButton>
                  ) : null}
                  {canStartBTWFromMessage ? (
                    <button
                      type="button"
                      data-btw-anchor-action="1"
                      onClick={() => {
                        const seq = Number(item.seq || 0);
                        if (seq > 0) {
                          const quote = assistantMarkdownContent
                            .replace(/\s+/g, " ")
                            .trim()
                            .slice(0, 160);
                          onStartBTWFromMessage?.(seq, quote || undefined);
                        }
                      }}
                      style={{
                        ...userMetaButtonStyle,
                        width: "auto",
                        padding: "0 5px",
                        gap: "3px",
                        fontSize: "10.5px",
                        fontWeight: 600,
                      }}
                      aria-label={t("btw.askFromMessage")}
                      title={t("btw.askFromMessage")}
                    >
                      <svg
                        width="13"
                        height="13"
                        viewBox="0 0 24 24"
                        fill="none"
                        stroke="currentColor"
                        strokeWidth="2"
                        strokeLinecap="round"
                        strokeLinejoin="round"
                        aria-hidden="true"
                      >
                        <path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z" />
                        <path d="M9.09 9a3 3 0 0 1 5.83 1c0 2-3 3-3 3" />
                        <line x1="12" y1="17" x2="12.01" y2="17" />
                      </svg>
                      <span>{t("btw.askFromMessage")}</span>
                    </button>
                  ) : null}
                  {visibleReplyInfo.agent && <AgentIcon
                    agentName={item.agent || ""}
                    style={{ width: "12px", height: "12px", flexShrink: 0, opacity: 0.5 }}
                  />}
                </span>
                <span
                  style={{
                    display: "inline-flex",
                    flex: "1 1 auto",
                    flexWrap: "wrap",
                    alignItems: "center",
                    gap: "0 8px",
                    minWidth: 0,
                    lineHeight: "16px",
                    opacity: 0.5,
                  }}
                >
                  {visibleReplyInfo.model && assistantExchangeMeta ? (
                    <span
                      style={{
                        display: "inline-flex",
                        alignItems: "center",
                        minHeight: "16px",
                        minWidth: 0,
                        maxWidth: "100%",
                        overflowWrap: "anywhere",
                      }}
                    >
                      {assistantExchangeMeta}
                    </span>
                  ) : null}
                  {visibleReplyInfo.tokens && <span
                    style={{
                      display: "inline-flex",
                      alignItems: "center",
                      minHeight: "16px",
                      minWidth: 0,
                      maxWidth: "100%",
                      overflowWrap: "anywhere",
                    }}
                  >
                    <TurnTokenUsage usage={item.tokenUsage} totalUsage={cumulativeTokenUsage[idx]} />
                  </span>}
                  {visibleReplyInfo.time && <span
                    style={{
                      display: "inline-flex",
                      alignItems: "center",
                      minHeight: "16px",
                      minWidth: 0,
                      maxWidth: "100%",
                      fontVariantNumeric: "tabular-nums",
                      overflowWrap: "anywhere",
                    }}
                  >
                    {time}{assistantDurationLabel}
                  </span>}
                  {visibleReplyInfo.context && <span
                    style={{
                      display: "inline-flex",
                      alignItems: "center",
                      minHeight: "16px",
                      minWidth: 0,
                      maxWidth: "100%",
                      overflowWrap: "anywhere",
                    }}
                  >
                    <ContextWindowBadge contextWindow={item.contextWindow} />
                  </span>}
                </span>
                {isMobile && idx === latestCompletedReplyIndex && (
                  <ReplyInfoMenu key={sessionKey} preferences={replyInfoPreferences} />
                )}
              </span>
            )}
            {btwCardsForRow && btwCardsForRow.length > 0 ? (
              <div style={{ width: "100%", display: "flex", flexDirection: "column", gap: "6px", marginTop: "2px" }}>
                {btwCardsForRow.map((btwItem) => (
                  <BTWInlineCard
                    key={btwItem.session.key || btwItem.session.session_key}
                    item={btwItem}
                    onExpand={(key) => onOpenBTWDrawer?.(key)}
                    onOpenSession={onOpenBTWSession}
                    onMergeToMain={onMergeBTWToMain}
                    onDelete={onDeleteBTW}
                  />
                ))}
              </div>
            ) : null}
          </div>
        )}
      </div>
    );
  };

  const renderSlashCommandResult = () => {
    if (!slashCommandResult) {
      return null;
    }
    const commandLabel = `/${slashCommandResult.command || "status"}`;
    const loginNotice = slashCommandResult.loginNotice;
    const isLogin = (slashCommandResult.command || "") === "login";
    const content =
      slashCommandResult.error ||
      loginNotice?.error ||
      slashCommandResult.content ||
      (slashCommandResult.status === "running"
        ? isLogin
          ? t("session.loginWaiting")
          : t("session.statusFetching")
        : "");
    const loginCodeCopyKey = loginNotice?.loginId
      ? `login-code:${loginNotice.loginId}`
      : `login-code:${slashCommandResult.sessionKey}`;
    const loginCodeCopied = !!copiedMessageKeys[loginCodeCopyKey];
    return (
      <div
        style={{
          marginTop: hasVisibleTimeline ? "18px" : "0",
          width: "100%",
          boxSizing: "border-box",
          border: "1px solid rgba(148,163,184,0.36)",
          background: "rgba(148,163,184,0.10)",
          borderRadius: "8px",
          padding: "10px 12px",
          color: "var(--text-primary)",
        }}
      >
        <div
          style={{
            display: "flex",
            alignItems: "center",
            justifyContent: "space-between",
            gap: "8px",
            marginBottom: content ? "6px" : 0,
            fontSize: "11px",
            lineHeight: 1.4,
            color: "var(--text-secondary)",
          }}
        >
          <span style={{ fontFamily: "ui-monospace, SFMono-Regular, Menlo, Consolas, monospace" }}>
            {commandLabel}
          </span>
          <span>
            {slashCommandResult.status === "running"
              ? t("session.statusRunning")
              : slashCommandResult.status === "failed"
                ? t("session.statusFailed")
                : t("session.statusComplete")}
          </span>
        </div>
        {isLogin && loginNotice?.userCode ? (
          <div
            style={{
              display: "flex",
              flexDirection: "column",
              gap: "8px",
              fontSize: "13px",
              lineHeight: 1.5,
            }}
          >
            {loginNotice.verificationUrl ? (
              <a
                href={loginNotice.verificationUrl}
                target="_blank"
                rel="noreferrer"
                style={{ color: "var(--accent)", overflowWrap: "anywhere" }}
              >
                {loginNotice.verificationUrl}
              </a>
            ) : null}
            <div
              style={{
                display: "flex",
                alignItems: "center",
                gap: "8px",
                flexWrap: "wrap",
              }}
            >
              <span
                style={{
                  fontFamily: "ui-monospace, SFMono-Regular, Menlo, Consolas, monospace",
                  fontSize: "20px",
                  letterSpacing: "0",
                  color: "var(--text-primary)",
                }}
              >
                {loginNotice.userCode}
              </span>
              <button
                type="button"
                onClick={() => {
                  const userCode = loginNotice.userCode || "";
                  if (!userCode) {
                    reportError("clipboard.write_failed", t("session.emptyCodeCannotCopy"));
                    return;
                  }
                  void copyText(userCode)
                    .then(() => {
                      setCopiedMessageKeys((prev) => ({
                        ...prev,
                        [loginCodeCopyKey]: true,
                      }));
                      if (copyResetTimersRef.current[loginCodeCopyKey]) {
                        window.clearTimeout(
                          copyResetTimersRef.current[loginCodeCopyKey],
                        );
                      }
                      copyResetTimersRef.current[loginCodeCopyKey] =
                        window.setTimeout(() => {
                          setCopiedMessageKeys((prev) => {
                            const next = { ...prev };
                            delete next[loginCodeCopyKey];
                            return next;
                          });
                          delete copyResetTimersRef.current[loginCodeCopyKey];
                        }, 1000);
                    })
                    .catch((err) => {
                      reportError(
                        "clipboard.write_failed",
                        String((err as Error)?.message || t("session.copyFailed")),
                      );
                    });
                }}
                style={{
                  display: "inline-flex",
                  alignItems: "center",
                  justifyContent: "center",
                  width: "22px",
                  height: "22px",
                  border: "none",
                  background: "transparent",
                  color: "var(--text-secondary)",
                  borderRadius: "6px",
                  padding: 0,
                  cursor: "pointer",
                }}
                aria-label={loginCodeCopied ? t("session.codeCopied") : t("session.copyCode")}
                title={loginCodeCopied ? t("session.copied") : t("session.copyCode")}
              >
                {loginCodeCopied ? (
                  <span
                    aria-hidden="true"
                    style={{ fontSize: "13px", fontWeight: 800, lineHeight: 1 }}
                  >
                    ✓
                  </span>
                ) : (
                  <svg
                    xmlns="http://www.w3.org/2000/svg"
                    width="14"
                    height="14"
                    viewBox="0 0 24 24"
                    aria-hidden="true"
                  >
                    <path
                      fill="currentColor"
                      d="M20 2H10c-1.1 0-2 .9-2 2v10c0 1.1.9 2 2 2h10c1.1 0 2-.9 2-2V4c0-1.1-.9-2-2-2m0 12H10V4h10z"
                    />
                    <path
                      fill="currentColor"
                      d="M14 20H4V10h2V8H4c-1.1 0-2 .9-2 2v10c0 1.1.9 2 2 2h10c1.1 0 2-.9 2-2v-2h-2z"
                    />
                  </svg>
                )}
              </button>
            </div>
            {slashCommandResult.status === "complete" ? (
              <div style={{ color: "var(--text-secondary)" }}>
                {t("session.loginComplete")}
                {loginNotice.planType ? ` · ${loginNotice.planType}` : ""}
              </div>
            ) : null}
          </div>
        ) : content ? (
          <div
            style={{
              fontSize: "13px",
              lineHeight: "1.6",
              minWidth: 0,
              overflowWrap: "anywhere",
            }}
          >
            <MarkdownViewer
              content={content}
              root={rootId || undefined}
              onFileClick={handleMarkdownFileClick}
            />
          </div>
        ) : null}
      </div>
    );
  };

  return (
    <div
      ref={sessionSearchRootRef}
      style={{
        flex: 1,
        minHeight: 0,
        minWidth: 0,
        display: "flex",
        flexDirection: "column",
        background: "transparent",
      }}
    >
      {interactionMode === "drawer" ? null : (
        <SessionHeader
          key={`${rootId || ""}:${sessionKey || ""}`}
          title={displayName}
          sessionKey={sessionKey || ""}
          rootId={rootId}
          worktree={resolveSessionWorktreeBadge(session.related_worktree, {
            rootPath,
            worktreeItems,
          })}
          pending={isAwaiting}
          backgroundTasks={backgroundTasks}
          chat={!session.type || session.type === "chat"}
          searchOpen={sessionSearchOpen}
          onSearchToggle={toggleSessionSearch}
          onRootClick={onRootClick}
          onWorktreeClick={onWorktreeClick}
          onRenameSession={onRenameSession}
          onDeleteSession={onDeleteSession}
          onDetachSession={session.parent_session_key ? onDetachSession : undefined}
          onHandoffPack={onHandoffPack}
          onScheduledTask={onScheduledTask}
        />
      )}
      {sessionSearchOpen ? (
        <SessionContentSearchBar
          query={sessionSearchQuery}
          onQueryChange={handleSessionSearchQueryChange}
          caseSensitive={sessionSearchCaseSensitive}
          onToggleCaseSensitive={toggleSessionSearchCaseSensitive}
          wholeWord={sessionSearchWholeWord}
          onToggleWholeWord={toggleSessionSearchWholeWord}
          regex={sessionSearchRegex}
          onToggleRegex={toggleSessionSearchRegex}
          regexError={sessionSearchRegexError}
          activeIndex={activeSessionSearchIndex}
          totalMatches={sessionSearchMatchCount}
          onPrevious={() => stepSessionSearch(-1)}
          onNext={() => stepSessionSearch(1)}
          onClose={closeSessionSearch}
          inputRef={sessionSearchInputRef}
        />
      ) : null}

      {/* 滚动容器 */}
      <div style={{ flex: 1, minHeight: 0, minWidth: 0, position: "relative" }}>
        <div
          ref={scrollRef}
          onClick={handleTranscriptClickForSearchAnchor}
          style={{
            flex: 1,
            minHeight: 0,
            minWidth: 0,
            height: "100%",
            overflowY: "auto",
            overflowX: "hidden",
            overflowAnchor: "none",
            position: "relative",
            WebkitOverflowScrolling: "touch",
            display: "flex",
            flexDirection: "column-reverse",
          }}
        >
          <div ref={contentShellRef} style={{
            width: "100%",
            minWidth: 0,
            minHeight: "100%",
            flexShrink: 0,
            display: "flex",
            flexDirection: "column",
            padding: `${SESSION_CONTENT_PADDING_TOP}px 16px ${sessionTailPaddingBottom}px`,
            boxSizing: "border-box",
            overflowX: "hidden",
          }} data-mindfs-session-content-width="1">
          <div style={{ width: "100%", minWidth: 0, margin: "0", display: "flex", flexDirection: "column" }}>
            <div
              ref={topSubpixelRef}
              data-session-top-spacer="1"
              style={{ height: `${topSubpixelHeightRef.current}px`, flexShrink: 0 }}
            />
            {loading && !hasVisibleTimeline ? (
              <div
                style={{
                  display: "flex",
                  flexDirection: "column",
                  gap: "10px",
                  padding: "6px 0 8px",
                }}
              >
                {[0, 1, 2].map((index) => (
                  <div
                    key={index}
                    style={{
                      width: index === 1 ? "78%" : index === 2 ? "64%" : "52%",
                      height: index === 0 ? "18px" : "72px",
                      alignSelf:
                        index === 0
                          ? "flex-start"
                          : index === 1
                            ? "flex-end"
                            : "flex-start",
                      borderRadius: index === 0 ? "8px" : "18px",
                      background:
                        "linear-gradient(90deg, rgba(148,163,184,0.12) 0%, rgba(148,163,184,0.24) 50%, rgba(148,163,184,0.12) 100%)",
                      backgroundSize: "200% 100%",
                      animation:
                        "sessionLoadingPulse 1.1s ease-in-out infinite",
                    }}
                  />
                ))}
              </div>
            ) : null}
            {effectiveWindow.start > 0 ? (
              <div
                style={{
                  display: "flex",
                  justifyContent: "center",
                  marginBottom: "14px",
                }}
              >
                <button
                  type="button"
                  data-mindfs-load-earlier="1"
                  onClick={() => loadEarlier()}
                  style={{
                    border: "1px solid var(--border-color)",
                    background: "var(--content-bg)",
                    color: "var(--text-secondary)",
                    borderRadius: "999px",
                    padding: "6px 14px",
                    fontSize: "12px",
                    lineHeight: "18px",
                    cursor: "pointer",
                  }}
                >
                  {t("session.loadEarlier", { count: effectiveWindow.start })}
                </button>
              </div>
            ) : null}
            {timeline
              .slice(effectiveWindow.start, effectiveWindow.end)
              .map((item, offset) => {
                const idx = effectiveWindow.start + offset;
                return renderTimelineItem(
                  item,
                  idx,
                  timelineItemSpacing(
                    offset > 0 ? timeline[idx - 1] : null,
                    item,
                  ),
                );
              })}
            {!effectiveWindow.attachedToTail && effectiveWindow.end < timeline.length ? (
              <div
                style={{
                  display: "flex",
                  justifyContent: "center",
                  marginTop: "14px",
                }}
              >
                <button
                  type="button"
                  data-mindfs-load-newer="1"
                  onClick={loadNewer}
                  style={{
                    border: "1px solid var(--border-color)",
                    background: "var(--content-bg)",
                    color: "var(--text-secondary)",
                    borderRadius: "999px",
                    padding: "6px 14px",
                    fontSize: "12px",
                    lineHeight: "18px",
                    cursor: "pointer",
                  }}
                >
                  {t("session.loadNewer", {
                    count: timeline.length - effectiveWindow.end,
                  })}
                </button>
              </div>
            ) : null}
            {renderSlashCommandResult()}
            {(isAwaiting || isStreaming) && (
              <div
                style={{
                  marginTop: "16px",
                  display: "flex",
                  alignItems: "center",
                  gap: "6px",
                  fontSize: "12px",
                  color: "var(--text-secondary)",
                }}
              >
                <span
                  style={{
                    width: "8px",
                    height: "8px",
                    borderRadius: "50%",
                    background: "var(--accent-color)",
                    animation: "pulse 1s infinite",
                  }}
                />
                {isStreaming
                  ? streamStatusText || t("session.generating")
                  : t("session.sentWaiting")}
              </div>
            )}

            {relatedFiles.length > 0 && (
              <div
                style={{
                  marginTop: "18px",
                  paddingTop: "14px",
                  borderTop: "1px solid var(--border-color)",
                  width: "100%",
                  boxSizing: "border-box",
                }}
              >
                <div
                  role="button"
                  tabIndex={0}
                  onClick={() => setRelatedFilesCollapsed((value) => !value)}
                  onKeyDown={(event) => {
                    if (event.key === "Enter" || event.key === " ") {
                      event.preventDefault();
                      setRelatedFilesCollapsed((value) => !value);
                    }
                  }}
                  style={{
                    fontSize: "12px",
                    fontWeight: 500,
                    color: "var(--text-secondary)",
                    marginBottom: "6px",
                    display: "flex",
                    alignItems: "center",
                    justifyContent: "space-between",
                    cursor: "pointer",
                    borderRadius: "6px",
                    padding: "2px 0",
                    outline: "none",
                  }}
                >
                  <span>{t("session.relatedFiles", { count: relatedFiles.length })}</span>
                  <div
                    style={{
                      display: "inline-flex",
                      alignItems: "center",
                      gap: "10px",
                    }}
                  >
                    <button
                      type="button"
                      onClick={(event) => {
                        event.stopPropagation();
                        setRelatedFilesCollapsed((value) => !value)
                      }}
                      aria-label={
                        relatedFilesCollapsed ? t("session.expandRelatedFiles") : t("session.collapseRelatedFiles")
                      }
                      title={
                        relatedFilesCollapsed ? t("session.expandRelatedFiles") : t("session.collapseRelatedFiles")
                      }
                      style={{
                        border: "none",
                        background: "transparent",
                        padding: 0,
                        margin: 0,
                        cursor: "pointer",
                        color: "var(--text-secondary)",
                        width: "16px",
                        height: "16px",
                        display: "inline-flex",
                        alignItems: "center",
                        justifyContent: "center",
                        flexShrink: 0,
                      }}
                    >
                      <span
                        aria-hidden="true"
                        style={{
                          flexShrink: 0,
                          transform: relatedFilesCollapsed
                            ? "rotate(0deg)"
                            : "rotate(90deg)",
                          transition: "transform 0.2s",
                          color: "var(--text-secondary)",
                          display: "inline-flex",
                          alignItems: "center",
                        }}
                      >
                        <svg
                          width="12"
                          height="12"
                          viewBox="0 0 24 24"
                          fill="none"
                          stroke="currentColor"
                          strokeWidth="2.25"
                          strokeLinecap="round"
                          strokeLinejoin="round"
                        >
                          <polyline points="9 18 15 12 9 6" />
                        </svg>
                      </span>
                    </button>
                  </div>
                </div>
                {!relatedFilesCollapsed ? (
                  <div
                    style={{
                      display: "flex",
                      flexDirection: "column",
                      gap: "4px",
                    }}
                  >
                    {displayFileGroups.map((group) => {
                      const normalizedRepoPath = String(group.repoPath || "").replace(/[\\/]+$/, "");
                      const normalizedRootPath = String(rootPath || "").replace(/[\\/]+$/, "");
                      const isCurrentRepo =
                        !group.repoPath ||
                        group.repoName === t("session.currentProject") ||
                        normalizedRepoPath === normalizedRootPath;
                      const showGroupHeader = group.repoKind === "plain" || group.head || !isCurrentRepo;
                      return (
                        <div
                          key={group.key}
                          style={{
                            display: "flex",
                            flexDirection: "column",
                            gap: "4px",
                          }}
                        >
                          {showGroupHeader ? (
                            <div
                              title={[group.repoPath, group.head].filter(Boolean).join(" · ") || group.repoName || t("session.currentProject")}
                              style={{
                                padding: "2px 6px 0",
                                fontSize: "11px",
                                color: "var(--text-secondary)",
                                fontFamily: group.head
                                  ? "var(--mono-font, monospace)"
                                  : undefined,
                              }}
                            >
                              {group.repoKind === "plain"
                                ? `${group.repoName || t("session.currentProject")} · ${t("session.nonGit")}`
                                : group.repoKind === "svn"
                                  ? group.head && group.head !== "0"
                                    ? isCurrentRepo
                                      ? t("session.svnRevision", { revision: group.head })
                                      : `${group.repoName || t("session.currentProject")} · ${t("session.svnRevision", { revision: group.head })}`
                                    : group.repoName || t("session.currentProject")
                                  : group.head
                                    ? isCurrentRepo
                                      ? `HEAD ${group.head.slice(0, 8)}`
                                      : `${group.repoName || t("session.currentProject")} · HEAD ${group.head.slice(0, 8)}`
                                    : group.repoName || t("session.currentProject")}
                            </div>
                          ) : null}
                          {group.files.map((file) => {
                            return (
                          <div
                            key={`${file.head || "legacy"}:${file.path}`}
                            style={{
                              display: "flex",
                              alignItems: "center",
                              gap: "6px",
                            }}
                          >
                            <div
                              onClick={() => onFileClickRef.current?.(file)}
                              style={{
                                display: "flex",
                                alignItems: "center",
                                gap: "8px",
                                flex: 1,
                                minWidth: 0,
                                padding: "3px 6px",
                                borderRadius: "6px",
                                cursor: "pointer",
                                transition: "background 0.15s",
                              }}
                              onMouseEnter={(e) => {
                                e.currentTarget.style.background =
                                  "rgba(0,0,0,0.04)";
                              }}
                              onMouseLeave={(e) => {
                                e.currentTarget.style.background =
                                  "transparent";
                              }}
                            >
                              <svg
                                xmlns="http://www.w3.org/2000/svg"
                                width="13"
                                height="13"
                                viewBox="0 0 24 24"
                                fill="none"
                                stroke="#94a3b8"
                                strokeWidth="2"
                                strokeLinecap="round"
                                strokeLinejoin="round"
                                aria-hidden="true"
                                style={{ flexShrink: 0 }}
                              >
                                <path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z" />
                                <polyline points="14 2 14 8 20 8" />
                                <line x1="16" x2="8" y1="13" y2="13" />
                                <line x1="16" x2="8" y1="17" y2="17" />
                                <line x1="10" x2="8" y1="9" y2="9" />
                              </svg>
                              <div
                                style={{
                                  flex: 1,
                                  minWidth: 0,
                                  fontSize: "12px",
                                  color: "var(--text-primary)",
                                  overflow: "hidden",
                                  textOverflow: "ellipsis",
                                  whiteSpace: "nowrap",
                                }}
                              >
                                {file.name}
                              </div>
                            </div>
                            <button
                              type="button"
                              aria-label={t("session.removeRelatedFile", { name: file.name || file.path })}
                              onClick={(event) => {
                                event.stopPropagation();
                                onRemoveRelatedFile?.(
                                  file.path,
                                  file.head,
                                  file.repo_path,
                                  file.repo_kind,
                                );
                              }}
                              style={{
                                border: "none",
                                background: "transparent",
                                color: "#dc2626",
                                cursor: "pointer",
                                fontSize: "14px",
                                lineHeight: 1,
                                padding: "2px 4px",
                                borderRadius: "4px",
                                flexShrink: 0,
                              }}
                            >
                              x
                            </button>
                          </div>
                            );
                          })}
                        </div>
                      );
                    })}
                  </div>
                ) : null}
              </div>
            )}
            <div
              ref={scrollEndRef}
              data-session-scroll-end="1"
              style={{ height: `${tailSubpixelHeightRef.current}px` }}
            />
          </div>
          </div>
        </div>
        {sessionSearchOpen && sessionSearchScrollbarTicks.length > 0 ? (
          <div
            data-mindfs-session-search-scrollbar="1"
            aria-hidden="true"
            style={{
              position: "absolute",
              top: "2px",
              right: 0,
              bottom: "2px",
              width: `${Math.max(8, sessionSearchScrollbarWidth)}px`,
              pointerEvents: "none",
              zIndex: 3,
            }}
          >
            {sessionSearchScrollbarTicks.map((tick, idx) => (
              <div
                key={idx}
                data-mindfs-session-search-tick="1"
                data-active={tick.active ? "1" : undefined}
                data-ratio={tick.ratio.toFixed(4)}
                className={
                  tick.active
                    ? "mindfs-session-search-scrollbar-tick mindfs-session-search-scrollbar-tick-active"
                    : "mindfs-session-search-scrollbar-tick"
                }
                style={{
                  position: "absolute",
                  top: `${(tick.ratio * 100).toFixed(3)}%`,
                  left: tick.active ? 0 : "1px",
                  right: tick.active ? 0 : "1px",
                  height: tick.active ? "3px" : "2px",
                  borderRadius: "1px",
                  transform: "translateY(-50%)",
                  background: tick.active
                    ? "var(--mindfs-search-tick-active-bg, #f97316)"
                    : "var(--mindfs-search-tick-bg, rgba(234, 179, 8, 0.92))",
                  boxShadow: tick.active
                    ? "0 0 0 0.5px rgba(154, 52, 18, 0.6)"
                    : undefined,
                  zIndex: tick.active ? 2 : 1,
                }}
              />
            ))}
          </div>
        ) : null}
        {backgroundTasks.length > 0 || userMessageSummaries.length > 0 || showJumpToLatest || taskItems.length > 0 || showStopButton ? (
          <div
            style={{
              position: "absolute",
              left: 0,
              right: 0,
              bottom: `${10 + composerOverlayInset}px`,
              zIndex: 4,
              padding: isMobile ? "0 14px" : "0 16px",
              display: "flex",
              justifyContent: "center",
              pointerEvents: "none",
              boxSizing: "border-box",
            }}
          >
            <div
              style={{
                width: "100%",
                display: "flex",
                alignItems: "flex-end",
                justifyContent: "flex-end",
                gap: "8px",
                pointerEvents: "none",
              }}
            >
            {backgroundTasks.length > 0 ? (() => {
              const taskTypeInfo = (item: {
                taskType?: string;
                taskId: string;
                parentToolUseId?: string;
                subagentTaskId?: string;
                subagentDescription?: string;
              }) => {
                const type = `${item?.taskType || ""}`.toLowerCase();
                const isCommand =
                  type.includes("command") ||
                  type === "execute" ||
                  type.includes("shell") ||
                  type.includes("bash");
                const isMonitor = type.includes("monitor");
                const isSubagentSelf =
                  type === "subagent" ||
                  type === "local_agent" ||
                  `${item?.taskId || ""}`.startsWith("subagent:");
                const iconKind = isCommand
                  ? "execute"
                  : isSubagentSelf
                    ? "task"
                    : "other";
                if (isSubagentOwnedBackgroundTask(item)) {
                  return {
                    iconKind,
                    label: t("session.backgroundTaskTypeSubagent"),
                    key: "subagent",
                  };
                }
                if (isCommand) {
                  return {
                    iconKind,
                    label: t("session.backgroundTaskTypeExecute"),
                    key: "execute",
                  };
                }
                if (isMonitor) {
                  return {
                    iconKind,
                    label: t("session.backgroundTaskTypeMonitor"),
                    key: "monitor",
                  };
                }
                return { iconKind, label: "", key: "" };
              };
              const taskTitle = (item: {
                description?: string;
                taskType?: string;
                taskId: string;
                subagentDescription?: string;
              }) => {
                const desc =
                  (item?.description || "").trim() ||
                  (item?.taskType || "").trim() ||
                  item?.taskId ||
                  "";
                const owner = (item?.subagentDescription || "").trim();
                if (owner && desc && owner !== desc) {
                  return `${owner} · ${desc}`;
                }
                return desc || owner;
              };
              const descriptions = backgroundTasks
                .map((item) => taskTitle(item))
                .filter(Boolean);
              const detail = descriptions.join(" · ");
              const canLocateTask = (item: {
                toolUseId?: string;
                taskId?: string;
              }) =>
                !!(
                  `${item?.toolUseId || ""}`.trim() ||
                  `${item?.taskId || ""}`.trim()
                );
              const pillStyle: React.CSSProperties = {
                display: "inline-flex",
                alignItems: "center",
                gap: "7px",
                padding: "6px 10px",
                borderRadius: "9px",
                fontSize: "12px",
                lineHeight: "18px",
                color: "#b45309",
                background: "var(--menu-bg)",
                border: "1px solid rgba(217, 119, 6, 0.32)",
                boxShadow: "0 8px 22px rgba(15, 23, 42, 0.14)",
                maxWidth: "100%",
                fontFamily: "inherit",
              };
              const ellipsisStyle: React.CSSProperties = {
                minWidth: 0,
                overflow: "hidden",
                textOverflow: "ellipsis",
                whiteSpace: "nowrap",
              };
              const typeChipStyle: React.CSSProperties = {
                flexShrink: 0,
                padding: "0 5px",
                borderRadius: "999px",
                background: "rgba(217, 119, 6, 0.14)",
                color: "#b45309",
                fontSize: "10px",
                fontWeight: 600,
                lineHeight: "16px",
              };
              const pulsingDot = (
                <span
                  style={{
                    width: "8px",
                    height: "8px",
                    borderRadius: "50%",
                    border: "1.5px solid #d97706",
                    background: "rgba(245, 158, 11, 0.4)",
                    animation: "pulse 1.6s infinite",
                    flexShrink: 0,
                  }}
                />
              );
              const taskIcon = (iconKind: string) => (
                <span
                  style={{
                    display: "inline-flex",
                    flexShrink: 0,
                    alignItems: "center",
                    transform: "scale(0.85)",
                    transformOrigin: "center",
                  }}
                >
                  {renderToolIcon(iconKind)}
                </span>
              );
              const locateIcon = (
                <svg
                  width="12"
                  height="12"
                  viewBox="0 0 24 24"
                  fill="none"
                  stroke="currentColor"
                  strokeWidth="2"
                  strokeLinecap="round"
                  strokeLinejoin="round"
                  aria-hidden="true"
                  style={{ flexShrink: 0, opacity: 0.65 }}
                >
                  <path d="M5 12h14M13 6l6 6-6 6" />
                </svg>
              );
              const label =
                backgroundTasks.length === 1
                  ? detail
                    ? t("session.backgroundRunningDetail", { detail })
                    : t("session.backgroundRunning")
                  : detail
                    ? t("session.backgroundRunningCountDetail", {
                        count: backgroundTasks.length,
                        detail,
                      })
                    : t("session.backgroundRunningCount", {
                        count: backgroundTasks.length,
                      });
              return (
                <div
                  data-mindfs-background-running="1"
                  style={{
                    position: "relative",
                    marginRight: "auto",
                    minWidth: 0,
                    pointerEvents: "auto",
                    maxWidth: "min(420px, calc(100vw - 110px))",
                  }}
                >
                  {backgroundTasksExpanded ? (
                    <div
                      role="dialog"
                      aria-label={label}
                      data-mindfs-background-list="1"
                      style={{
                        position: "absolute",
                        left: 0,
                        bottom: "calc(100% + 8px)",
                        width: "min(360px, calc(100vw - 32px))",
                        maxWidth: "calc(100vw - 32px)",
                        maxHeight: "260px",
                        overflowY: "auto",
                        overflowX: "hidden",
                        padding: "6px",
                        display: "flex",
                        flexDirection: "column",
                        gap: "2px",
                        borderRadius: "10px",
                        border: "1px solid var(--menu-border)",
                        background: "var(--menu-bg)",
                        boxShadow: "0 16px 34px rgba(15, 23, 42, 0.18)",
                        boxSizing: "border-box",
                      }}
                    >
                      {backgroundTasks.map((task, index) => {
                        const title = taskTitle(task);
                        const typeInfo = taskTypeInfo(task);
                        const canLocate = canLocateTask(task);
                        return (
                          <button
                            key={`${task.taskId}:${index}`}
                            type="button"
                            data-mindfs-background-task="1"
                            data-mindfs-background-task-type={typeInfo.key || undefined}
                            disabled={!canLocate}
                            onClick={() => {
                              setBackgroundTasksExpanded(false);
                              locateBackgroundTask(task);
                            }}
                            title={
                              canLocate
                                ? `${typeInfo.label ? `${typeInfo.label} · ` : ""}${title} · ${t("session.backgroundTaskLocate")}`
                                : title
                            }
                            style={{
                              display: "flex",
                              alignItems: "center",
                              gap: "7px",
                              padding: "6px 8px",
                              width: "100%",
                              boxSizing: "border-box",
                              border: "none",
                              borderRadius: "7px",
                              background: "transparent",
                              color: "#b45309",
                              fontFamily: "inherit",
                              fontSize: "12px",
                              lineHeight: "18px",
                              textAlign: "left",
                              cursor: canLocate ? "pointer" : "default",
                            }}
                          >
                            {taskIcon(typeInfo.iconKind)}
                            <span style={{ ...ellipsisStyle, flex: "1 1 auto" }}>
                              {title}
                            </span>
                            {typeInfo.label ? (
                              <span
                                data-mindfs-background-task-type-label="1"
                                style={typeChipStyle}
                              >
                                {typeInfo.label}
                              </span>
                            ) : null}
                            {canLocate ? locateIcon : null}
                          </button>
                        );
                      })}
                    </div>
                  ) : null}
                  <button
                    type="button"
                    data-mindfs-background-toggle="1"
                    aria-expanded={backgroundTasksExpanded}
                    aria-label={t(
                      backgroundTasksExpanded
                        ? "session.backgroundTasksCollapse"
                        : "session.backgroundTasksExpand",
                    )}
                    title={label}
                    onClick={() => setBackgroundTasksExpanded((open) => !open)}
                    style={{ ...pillStyle, cursor: "pointer", textAlign: "left" }}
                  >
                    {pulsingDot}
                    <span style={ellipsisStyle}>{label}</span>
                    <svg
                      width="12"
                      height="12"
                      viewBox="0 0 24 24"
                      fill="none"
                      stroke="currentColor"
                      strokeWidth="2.2"
                      strokeLinecap="round"
                      strokeLinejoin="round"
                      aria-hidden="true"
                      style={{
                        flexShrink: 0,
                        transform: backgroundTasksExpanded
                          ? "rotate(180deg)"
                          : undefined,
                        transition: "transform 0.15s ease",
                      }}
                    >
                      <path d="m6 9 6 6 6-6" />
                    </svg>
                  </button>
                </div>
              );
            })() : null}
            <div
              style={{
                position: "relative",
                display: "flex",
                alignItems: "center",
                gap: "6px",
                flexShrink: 0,
                pointerEvents: "auto",
              }}
            >
            {showJumpToLatest ? (
              <button
                type="button"
                onClick={() => {
                  if (targetSeq) {
                    targetSeqScrollKeyRef.current = `${sessionKey || ""}:${targetSeq}:${targetSeqRequestKey}`;
                  }
                  jumpToLatest("instant");
                }}
                aria-label={t("session.jumpLatest")}
                title={t("session.jumpLatest")}
                data-mindfs-jump-latest="1"
                style={{
                  display: "inline-flex",
                  alignItems: "center",
                  gap: "6px",
                  height: "34px",
                  border: "1px solid color-mix(in srgb, var(--accent-color) 40%, transparent)",
                  background: "var(--accent-color)",
                  color: "#ffffff",
                  borderRadius: "999px",
                  padding: "0 13px",
                  boxShadow: "0 6px 20px color-mix(in srgb, var(--accent-color) 28%, transparent)",
                  cursor: "pointer",
                  fontSize: "12px",
                  fontWeight: 600,
                  whiteSpace: "nowrap",
                }}
              >
                <span>{t("session.jumpBottom")}</span>
              </button>
            ) : null}
            {taskItems.length > 0 ? (
              <div
                onMouseEnter={() => setTaskPanelHoverOpen(true)}
                onMouseLeave={() => setTaskPanelHoverOpen(false)}
                style={{
                  display: "inline-flex",
                }}
              >
                {taskPanelOpen ? (
                  <>
                    <div
                      aria-hidden="true"
                      style={{
                        position: "absolute",
                        right: 0,
                        bottom: "100%",
                        width: "min(340px, calc(100vw - 32px))",
                        height: "8px",
                      }}
                    />
                    <div
                      role="dialog"
                      aria-label={t("taskList.title")}
                      style={{
                        position: "absolute",
                        right: 0,
                        bottom: "calc(100% + 8px)",
                        width: "min(340px, calc(100vw - 32px))",
                        maxWidth: "calc(100vw - 32px)",
                        maxHeight: "280px",
                        overflowY: "auto",
                        overflowX: "hidden",
                        padding: "8px",
                        borderRadius: "8px",
                        border: "1px solid var(--menu-border)",
                        background: "var(--menu-bg)",
                        boxShadow: "0 16px 34px rgba(15, 23, 42, 0.18)",
                        color: "var(--text-primary)",
                        boxSizing: "border-box",
                      }}
                    >
                      <div
                        style={{
                          display: "flex",
                          alignItems: "center",
                          justifyContent: "space-between",
                          gap: "8px",
                          padding: "2px 2px 8px",
                          fontSize: "12px",
                          fontWeight: 700,
                        }}
                      >
                        <span
                          style={{
                            display: "inline-flex",
                            alignItems: "center",
                            gap: "6px",
                          }}
                        >
                          {renderToolIcon("task")}
                          {t("taskList.title")}
                        </span>
                        <span
                          style={{
                            color: "var(--text-secondary)",
                            fontSize: "11px",
                            fontWeight: 600,
                          }}
                        >
                          {completedTaskCount}/{taskItems.length}
                        </span>
                      </div>
                      <TaskListRows items={taskItems} />
                    </div>
                  </>
                ) : null}
                <button
                  type="button"
                  onClick={() => {
                    setTaskPanelPinnedOpen((open) => {
                      const nextOpen = !open;
                      if (!nextOpen) {
                        setTaskPanelHoverOpen(false);
                      }
                      return nextOpen;
                    });
                  }}
                  aria-label={taskPanelOpen ? t("taskList.hide") : t("taskList.show")}
                  title={taskPanelOpen ? t("taskList.hide") : t("taskList.show")}
                  data-mindfs-task-list="1"
                  style={{
                    position: "relative",
                    width: "34px",
                    height: "34px",
                    border: "1px solid var(--border-color)",
                    borderRadius: "10px",
                    background: taskPanelOpen ? "var(--accent-color)" : "var(--menu-bg)",
                    color: taskPanelOpen ? "#ffffff" : "var(--text-secondary)",
                    boxShadow: "var(--panel-shadow)",
                    display: "inline-flex",
                    alignItems: "center",
                    justifyContent: "center",
                    cursor: "pointer",
                    fontSize: "16px",
                  }}
                >
                  {renderToolIcon("task")}
                  <span
                    aria-hidden="true"
                    data-mindfs-task-list-count="1"
                    style={{
                      position: "absolute",
                      top: "-7px",
                      right: "-7px",
                      minWidth: "18px",
                      height: "18px",
                      padding: "0 5px",
                      borderRadius: "999px",
                      background:
                        taskItems.length > 0 && completedTaskCount === taskItems.length
                          ? "#15803d"
                          : "#2563eb",
                      color: "#ffffff",
                      border: "2px solid var(--menu-bg)",
                      fontSize: "10px",
                      fontWeight: 800,
                      lineHeight: "14px",
                      display: "inline-flex",
                      alignItems: "center",
                      justifyContent: "center",
                      boxSizing: "border-box",
                      fontVariantNumeric: "tabular-nums",
                    }}
                  >
                    {completedTaskCount}/{taskItems.length}
                  </span>
                </button>
              </div>
            ) : null}
            {showStopButton ? (
              <button
                type="button"
                data-mindfs-stop-session="1"
                onClick={() => void handleStopCurrentTurn()}
                disabled={stoppingTurn}
                aria-label={t("session.stopTurn")}
                title={t("session.stopTurnHint")}
                style={{
                  position: "relative",
                  width: "34px",
                  height: "34px",
                  border: "1px solid rgba(239, 68, 68, 0.30)",
                  borderRadius: "8px",
                  background: "linear-gradient(rgba(239, 68, 68, 0.14), rgba(239, 68, 68, 0.14)), var(--menu-bg)",
                  color: "#ef4444",
                  boxShadow: "0 10px 24px rgba(15, 23, 42, 0.16)",
                  display: "inline-flex",
                  alignItems: "center",
                  justifyContent: "center",
                  cursor: stoppingTurn ? "wait" : "pointer",
                  flexShrink: 0,
                  transition: "background 0.15s ease, border-color 0.15s ease, color 0.15s ease, transform 0.15s ease, box-shadow 0.15s ease",
                }}
              >
                {stoppingTurn ? (
                  <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="3" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true" style={{ animation: "spin 1s linear infinite" }}>
                    <path d="M21 12a9 9 0 1 1-6.219-8.56" />
                  </svg>
                ) : (
                  <svg width="15" height="15" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
                    <rect x="4.5" y="4.5" width="15" height="15" rx="2.5" />
                  </svg>
                )}
              </button>
            ) : null}
            {userMessageSummaries.length > 0 ? (
              <div
                ref={userSummaryRootRef}
                data-mindfs-user-summary="1"
                onMouseEnter={() => {
                  refreshCurrentUserMessageIndex();
                  setUserSummaryHoverOpen(true);
                }}
                onMouseLeave={() => setUserSummaryHoverOpen(false)}
                style={{
                  position: "relative",
                  display: "inline-flex",
                }}
              >
                {userSummaryOpen ? (
                  <>
                    <div
                      aria-hidden="true"
                      style={{
                        position: "absolute",
                        right: 0,
                        bottom: "100%",
                        width: "min(320px, calc(100vw - 32px))",
                        height: "8px",
                      }}
                    />
                    <div
                      role="dialog"
                      aria-label={t("session.userSummary")}
                      style={{
                        position: "absolute",
                        right: 0,
                        bottom: "calc(100% + 8px)",
                        width: "min(320px, calc(100vw - 32px))",
                        maxWidth: "calc(100vw - 32px)",
                        maxHeight: "260px",
                        overflowY: "auto",
                        overflowX: "hidden",
                        padding: "6px",
                        borderRadius: "8px",
                        border: "1px solid var(--menu-border)",
                        background: "var(--menu-bg)",
                        boxShadow: "0 16px 34px rgba(15, 23, 42, 0.18)",
                        color: "var(--text-primary)",
                        boxSizing: "border-box",
                      }}
                    >
                      <div
                        ref={userSummaryListRef}
                        style={{ display: "flex", flexDirection: "column", gap: "2px" }}
                      >
                        {userMessageSummaries.map((item) => {
                          const isCurrent = item.index === currentUserMessageIndex;
                          return (
                            <button
                              key={item.id}
                              type="button"
                              data-user-summary-index={item.index}
                              onClick={() => scrollToUserMessageSummary(item.index)}
                              style={{
                                width: "100%",
                                border: "none",
                                background: isCurrent
                                  ? "rgba(148, 163, 184, 0.22)"
                                  : "transparent",
                                display: "block",
                                padding: "6px 8px",
                                borderRadius: "6px",
                                cursor: "pointer",
                                textAlign: "left",
                                color: "var(--text-primary)",
                              }}
                              onMouseEnter={(event) => {
                                event.currentTarget.style.background = "var(--menu-active-bg)";
                              }}
                              onMouseLeave={(event) => {
                                event.currentTarget.style.background = isCurrent
                                  ? "rgba(148, 163, 184, 0.22)"
                                  : "transparent";
                              }}
                            >
                              <span
                                title={item.summary}
                                style={{
                                  display: "flex",
                                  alignItems: "center",
                                  gap: "5px",
                                  minWidth: 0,
                                  fontSize: "12px",
                                  lineHeight: "18px",
                                  color: "var(--text-primary)",
                                }}
                              >
                                {item.isSteer ? (
                                  <span
                                    aria-label={t("session.steerBadge")}
                                    style={{
                                      display: "inline-flex",
                                      alignItems: "center",
                                      padding: "0 4px",
                                      borderRadius: "4px",
                                      background: "color-mix(in srgb, var(--accent-color) 14%, transparent)",
                                      color: "var(--accent-color)",
                                      fontSize: "10px",
                                      fontWeight: 700,
                                      lineHeight: "15px",
                                      flexShrink: 0,
                                    }}
                                  >
                                    ↪
                                  </span>
                                ) : null}
                                <span
                                  style={{
                                    minWidth: 0,
                                    overflow: "hidden",
                                    textOverflow: "ellipsis",
                                    whiteSpace: "nowrap",
                                  }}
                                >
                                  {item.summary}
                                </span>
                              </span>
                            </button>
                          );
                        })}
                      </div>
                    </div>
                  </>
                ) : null}
                <button
                  type="button"
                  onClick={() => {
                    refreshCurrentUserMessageIndex();
                    setUserSummaryPinnedOpen((open) => {
                      const nextOpen = !open;
                      if (!nextOpen) {
                        setUserSummaryHoverOpen(false);
                      }
                      return nextOpen;
                    });
                  }}
                  aria-label={userSummaryOpen ? t("session.hideUserSummary") : t("session.showUserSummary")}
                  title={userSummaryOpen ? t("session.hideUserSummary") : t("session.showUserSummary")}
                  style={{
                    position: "relative",
                    width: "34px",
                    height: "34px",
                    border: "1px solid var(--border-color)",
                    borderRadius: "10px",
                    background: userSummaryOpen ? "var(--accent-color)" : "var(--menu-bg)",
                    color: userSummaryOpen ? "#ffffff" : "var(--text-secondary)",
                    boxShadow: "var(--panel-shadow)",
                    display: "inline-flex",
                    alignItems: "center",
                    justifyContent: "center",
                    cursor: "pointer",
                    fontSize: "18px",
                  }}
                >
                  <UserMessageListIcon />
                  <span
                    aria-hidden="true"
                    data-mindfs-user-summary-count="1"
                    style={{
                      position: "absolute",
                      top: "-7px",
                      right: "-7px",
                      minWidth: "18px",
                      height: "18px",
                      padding: "0 5px",
                      borderRadius: "999px",
                      background: "#2563eb",
                      color: "#ffffff",
                      border: "2px solid var(--menu-bg)",
                      fontSize: "10px",
                      fontWeight: 800,
                      lineHeight: "14px",
                      display: "inline-flex",
                      alignItems: "center",
                      justifyContent: "center",
                      boxSizing: "border-box",
                      fontVariantNumeric: "tabular-nums",
                    }}
                  >
                    {userMessageSummaries.length}
                  </span>
                </button>
              </div>
            ) : null}
            </div>
            </div>
          </div>
        ) : null}
      </div>
      <style>{`
        @keyframes pulse {
          0%, 100% { opacity: 1; }
          50% { opacity: 0.5; }
        }
        @keyframes sessionLoadingPulse {
          0% { background-position: 100% 0; opacity: 0.7; }
          50% { opacity: 1; }
          100% { background-position: -100% 0; opacity: 0.7; }
        }
        @keyframes spin {
          to { transform: rotate(360deg); }
        }
        [data-mindfs-stop-session="1"]:not(:disabled):hover {
          background: #ef4444 !important;
          border-color: #ef4444 !important;
          color: #ffffff !important;
          box-shadow: 0 10px 24px rgba(239, 68, 68, 0.32) !important;
          transform: translateY(-1px);
        }
        [data-mindfs-stop-session="1"]:not(:disabled):active {
          background: #dc2626 !important;
          border-color: #dc2626 !important;
          color: #ffffff !important;
          transform: scale(0.95);
        }
      `}</style>
    </div>
  );
}

export const SessionViewer = memo(
  SessionViewerInner,
  (prev, next) =>
    prev.session === next.session &&
    prev.loading === next.loading &&
    prev.rootId === next.rootId &&
    prev.rootPath === next.rootPath &&
    prev.interactionMode === next.interactionMode &&
    prev.targetSeq === next.targetSeq &&
    prev.targetSeqRequestKey === next.targetSeqRequestKey &&
    prev.composerOverlayInset === next.composerOverlayInset &&
    prev.onRootClick === next.onRootClick &&
    prev.onRenameSession === next.onRenameSession &&
    prev.onDeleteSession === next.onDeleteSession &&
    prev.onDetachSession === next.onDetachSession &&
    prev.onHandoffPack === next.onHandoffPack &&
    prev.onScheduledTask === next.onScheduledTask &&
    prev.viewportControllerRef === next.viewportControllerRef &&
    prev.pendingViewportRestore === next.pendingViewportRestore &&
    prev.onViewportRestoreApplied === next.onViewportRestoreApplied &&
    prev.locateToolCallRequest === next.locateToolCallRequest &&
    prev.onLocateToolCallHandled === next.onLocateToolCallHandled &&
    prev.onOpenSubagentBackgroundTask === next.onOpenSubagentBackgroundTask &&
    prev.supportsBTW === next.supportsBTW &&
    prev.btwItems === next.btwItems &&
    prev.onStartBTWFromMessage === next.onStartBTWFromMessage &&
    prev.onOpenBTWDrawer === next.onOpenBTWDrawer &&
    prev.onOpenBTWSession === next.onOpenBTWSession &&
    prev.onMergeBTWToMain === next.onMergeBTWToMain &&
    prev.onDeleteBTW === next.onDeleteBTW &&
    prev.onCancelCurrentTurn === next.onCancelCurrentTurn &&
    prev.onCancelPendingSteer === next.onCancelPendingSteer,
);
