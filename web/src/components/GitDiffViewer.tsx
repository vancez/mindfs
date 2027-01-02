import React from "react";
import { useI18n } from "../i18n";
import type { GitDiffPayload } from "../services/git";
import { rootBadgeStyle } from "./rootBadgeStyle";
import { BackToSessionButton } from "./BackToSessionButton";
import {
  buildDiffLines,
  buildDiffNewLineMap,
  buildSideBySideRows,
  buildUnifiedRows,
  getInlineDiffSegments,
  isWorkspaceDiffLineSelectionAllowed,
  type DiffLine,
} from "./gitDiffModel";
import { languageForPath, renderHighlightedCode } from "./codeHighlight";
import { classifySwipeIntent } from "../services/edgeSwipe";
import {
  applySparseLineRangeOperation,
  extractLineRangesFromMap,
  isLineSelected,
  mergeLineRanges,
  type CodeLineRange,
} from "../services/codeLineSelection";

const EMPTY_LINE_RANGES: CodeLineRange[] = [];
const TOUCH_COMPAT_MOUSE_GUARD_MS = 700;
const TOUCH_AUTO_SCROLL_EDGE_PX = 40;
const TOUCH_AUTO_SCROLL_MAX_STEP_PX = 14;

function computeAutoScrollDelta(clientY: number, container: HTMLElement): number {
  const rect = container.getBoundingClientRect();
  if (rect.height <= 0) return 0;
  const topDist = clientY - rect.top;
  if (topDist < TOUCH_AUTO_SCROLL_EDGE_PX) {
    const ratio = Math.min(1, Math.max(0, (TOUCH_AUTO_SCROLL_EDGE_PX - topDist) / TOUCH_AUTO_SCROLL_EDGE_PX));
    return -Math.max(2, Math.round(ratio * TOUCH_AUTO_SCROLL_MAX_STEP_PX));
  }
  const bottomDist = rect.bottom - clientY;
  if (bottomDist < TOUCH_AUTO_SCROLL_EDGE_PX) {
    const ratio = Math.min(1, Math.max(0, (TOUCH_AUTO_SCROLL_EDGE_PX - bottomDist) / TOUCH_AUTO_SCROLL_EDGE_PX));
    return Math.max(2, Math.round(ratio * TOUCH_AUTO_SCROLL_MAX_STEP_PX));
  }
  return 0;
}

type GitDiffViewerProps = {
  diff: GitDiffPayload;
  root?: string | null;
  sideBySide?: boolean;
  onPathClick?: (path: string) => void;
  onSessionClick?: (sessionKey: string) => void;
  onBackToSession?: () => void;
  backToSessionName?: string;
  onSelectionChange?: (selection: {
    filePath: string;
    text?: string;
    startLine?: number;
    endLine?: number;
  } | null) => void;
  selectedLineRanges?: CodeLineRange[];
  onLineSelectionChange?: (selection: {
    filePath: string;
    fileName: string;
    rootId?: string;
    startLine: number;
    endLine: number;
    lineRanges: CodeLineRange[];
    text: string;
  } | null) => void;
};

type RelatedSession = {
  source_session: string;
  session_name?: string;
  agent?: string;
  created_at?: string;
  updated_at?: string;
};

function Breadcrumbs({ root, path, onPathClick }: { root?: string | null; path: string; onPathClick?: (path: string) => void }) {
  const parts = path.split("/").filter(Boolean);
  const getPathAt = (index: number) => parts.slice(0, index + 1).join("/");

  return (
    <div style={{ display: "flex", alignItems: "center", gap: "4px", fontSize: "13px", color: "var(--text-secondary)", overflow: "hidden", whiteSpace: "nowrap", flexShrink: 1, minWidth: 0, justifyContent: "flex-start" }}>
      {root ? (
        <>
          <span
            onClick={() => onPathClick?.(".")}
            style={{
              ...rootBadgeStyle,
              overflow: "hidden",
              textOverflow: "ellipsis",
              cursor: "pointer",
            }}
            onMouseEnter={(e) => { e.currentTarget.style.textDecoration = "underline"; }}
            onMouseLeave={(e) => { e.currentTarget.style.textDecoration = "none"; }}
          >
            {root}
          </span>
          {parts.length > 0 ? <span style={{ opacity: 0.4, fontSize: "10px", flexShrink: 0 }}>❯</span> : null}
        </>
      ) : null}
      {parts.map((part, index) => (
        <React.Fragment key={`${part}-${index}`}>
          <span
            onClick={() => index < parts.length - 1 && onPathClick?.(getPathAt(index))}
            style={{
              fontWeight: index === parts.length - 1 ? 600 : 400,
              color: index === parts.length - 1 ? "var(--text-primary)" : "inherit",
              cursor: index < parts.length - 1 ? "pointer" : "default",
              overflow: "hidden",
              textOverflow: "ellipsis",
            }}
            onMouseEnter={(e) => { if (index < parts.length - 1) e.currentTarget.style.textDecoration = "underline"; }}
            onMouseLeave={(e) => { e.currentTarget.style.textDecoration = "none"; }}
          >
            {part}
          </span>
          {index < parts.length - 1 ? <span style={{ opacity: 0.4, fontSize: "10px", flexShrink: 0 }}>❯</span> : null}
        </React.Fragment>
      ))}
    </div>
  );
}

function renderLineStat(value: number, prefix: "+" | "-"): React.ReactNode {
  const color = prefix === "+" ? "#15803d" : "#b91c1c";
  return (
    <span style={{ color, fontVariantNumeric: "tabular-nums" }}>
      {prefix}{value}
    </span>
  );
}

function renderStatusLabel(status: string): string {
  if (status === "??") {
    return "U";
  }
  return status;
}

function lineBackground(kind: DiffLine["kind"]): string {
  switch (kind) {
    case "add":
      return "rgba(34, 197, 94, 0.14)";
    case "del":
      return "rgba(239, 68, 68, 0.14)";
    case "hunk":
      return "rgba(59, 130, 246, 0.10)";
    default:
      return "transparent";
  }
}

function lineColor(kind: DiffLine["kind"]): string {
  switch (kind) {
    case "add":
      return "#166534";
    case "del":
      return "#991b1b";
    case "hunk":
      return "#1d4ed8";
    default:
      return "var(--text-primary)";
  }
}

function displayLineNumber(line: DiffLine): string {
  if (line.kind === "add" && typeof line.newLine === "number") {
    return String(line.newLine);
  }
  if (line.kind === "ctx" && typeof line.newLine === "number") {
    return String(line.newLine);
  }
  return "";
}

function displayOldLineNumber(line?: DiffLine): string {
  return line && typeof line.oldLine === "number" ? String(line.oldLine) : "";
}

function displayNewLineNumber(line?: DiffLine): string {
  return line && typeof line.newLine === "number" ? String(line.newLine) : "";
}

function inlineSegmentBackground(kind: DiffLine["kind"], segmentKind: "ctx" | "add" | "del"): string {
  if (kind === "add" && segmentKind === "add") {
    return "rgba(22, 163, 74, 0.22)";
  }
  if (kind === "del" && segmentKind === "del") {
    return "rgba(220, 38, 38, 0.22)";
  }
  return "transparent";
}

function renderDiffLineContent(
  line: DiffLine,
  counterpart?: DiffLine,
  includePrefix = true,
  language?: string,
): React.ReactNode {
  const prefix = line.kind === "add" ? "+" : line.kind === "del" ? "-" : " ";
  if (!counterpart || line.kind === "ctx" || counterpart.kind === "ctx") {
    return (
      <>
        {includePrefix ? <span>{prefix}</span> : null}
        {renderHighlightedCode(line.text || " ", language)}
      </>
    );
  }

  const oldText = line.kind === "del" ? line.text : counterpart.text;
  const newText = line.kind === "add" ? line.text : counterpart.text;
  const hiddenKind = line.kind === "add" ? "del" : "add";
  const visibleSegments = getInlineDiffSegments(oldText, newText).filter((segment) => segment.kind !== hiddenKind);

  return (
    <>
      {includePrefix ? <span>{prefix}</span> : null}
      {visibleSegments.length > 0
        ? visibleSegments.map((segment, index) => (
          <span
            key={`${index}-${segment.kind}-${segment.text}`}
            style={{
              background: inlineSegmentBackground(line.kind, segment.kind),
              borderRadius: segment.kind === "ctx" ? 0 : "3px",
            }}
          >
            {renderHighlightedCode(segment.text || " ", language)}
          </span>
        ))
        : renderHighlightedCode(line.text || " ", language)}
    </>
  );
}

function normalizeRelatedSessions(raw: unknown): RelatedSession[] {
  if (!raw) return [];
  const list = Array.isArray(raw) ? raw : [raw];
  const normalized = list.map((item): RelatedSession | null => {
    if (!item || typeof item !== "object") return null;
    const value = item as Record<string, unknown>;
    const source = (typeof value.source_session === "string" && value.source_session)
      || (typeof value.sourceSession === "string" && value.sourceSession)
      || (typeof value.session_key === "string" && value.session_key)
      || "";
    if (!source) return null;
    return {
      source_session: source,
      session_name: (typeof value.session_name === "string" && value.session_name) || undefined,
      agent: typeof value.agent === "string" ? value.agent : undefined,
      created_at: typeof value.created_at === "string" ? value.created_at : undefined,
      updated_at: typeof value.updated_at === "string" ? value.updated_at : undefined,
    };
  }).filter((value): value is RelatedSession => Boolean(value));
  const dedup = new Map<string, RelatedSession>();
  normalized.forEach((item) => {
    const existing = dedup.get(item.source_session);
    if (!existing) {
      dedup.set(item.source_session, item);
      return;
    }
    const existingTime = Date.parse(existing.updated_at || existing.created_at || "") || 0;
    const itemTime = Date.parse(item.updated_at || item.created_at || "") || 0;
    if (itemTime >= existingTime) {
      dedup.set(item.source_session, item);
    }
  });
  return Array.from(dedup.values()).sort((left, right) => {
    const leftTime = Date.parse(left.updated_at || left.created_at || "") || 0;
    const rightTime = Date.parse(right.updated_at || right.created_at || "") || 0;
    return rightTime - leftTime;
  });
}

export const GitDiffViewer = React.memo(function GitDiffViewer({ diff, root, sideBySide = false, onPathClick, onSessionClick, onBackToSession, backToSessionName, onSelectionChange, selectedLineRanges = EMPTY_LINE_RANGES, onLineSelectionChange }: GitDiffViewerProps) {
  const { t } = useI18n();
  const notice = diff.binary
    ? t("svn.binaryDiff")
    : diff.property_only
      ? t("svn.propertyOnlyDiff")
      : diff.property_changes
        ? t("svn.propertyChangesOmitted")
        : "";
  const lines = React.useMemo(() => buildDiffLines(diff.content), [diff.content]);
  const sideBySideRows = React.useMemo(() => buildSideBySideRows(lines), [lines]);
  const unifiedRows = React.useMemo(() => buildUnifiedRows(lines), [lines]);
  const newLineTextMap = React.useMemo(() => buildDiffNewLineMap(lines), [lines]);
  const availableNewLines = React.useMemo(
    () => Array.from(newLineTextMap.keys()).sort((a, b) => a - b),
    [newLineTextMap],
  );
  const lineSelectionEnabled = Boolean(
    onLineSelectionChange && isWorkspaceDiffLineSelectionAllowed(diff),
  );
  const relatedSessions = React.useMemo(() => normalizeRelatedSessions(diff.file_meta), [diff.file_meta]);
  const displayPath = diff.display_path || diff.path;
  const diffLanguage = React.useMemo(
    () => languageForPath(diff.path || displayPath),
    [diff.path, displayPath],
  );
  const scrollContainerRef = React.useRef<HTMLDivElement | null>(null);
  const contentRootRef = React.useRef<HTMLDivElement | null>(null);
  const isDraggingRef = React.useRef(false);
  const activeTouchIdRef = React.useRef<number | null>(null);
  const pendingTouchRef = React.useRef<{
    id: number;
    startX: number;
    startY: number;
    startLine: number;
  } | null>(null);
  const lastTouchInteractionAtRef = React.useRef(0);
  const touchClientYRef = React.useRef<number | null>(null);
  const autoScrollFrameRef = React.useRef(0);
  const dragAnchorRef = React.useRef<number | null>(null);
  const dragLastLineRef = React.useRef<number | null>(null);
  const dragModeRef = React.useRef<"add" | "remove">("add");
  const dragBaseRangesRef = React.useRef<CodeLineRange[]>(EMPTY_LINE_RANGES);
  const draftRangesRef = React.useRef<CodeLineRange[] | null>(null);
  const [draftRanges, setDraftRanges] = React.useState<CodeLineRange[] | null>(null);

  const onLineSelectionChangeRef = React.useRef(onLineSelectionChange);
  onLineSelectionChangeRef.current = onLineSelectionChange;
  const availableNewLinesRef = React.useRef(availableNewLines);
  availableNewLinesRef.current = availableNewLines;
  const newLineTextMapRef = React.useRef(newLineTextMap);
  newLineTextMapRef.current = newLineTextMap;
  const diffIdentityRef = React.useRef({ path: diff.path, root: root || undefined });
  diffIdentityRef.current = { path: diff.path, root: root || undefined };

  const clampedSelectedRanges = React.useMemo(
    () => (lineSelectionEnabled ? mergeLineRanges(selectedLineRanges) : EMPTY_LINE_RANGES),
    [lineSelectionEnabled, selectedLineRanges],
  );
  const clampedSelectedRangesRef = React.useRef<CodeLineRange[]>(clampedSelectedRanges);
  clampedSelectedRangesRef.current = clampedSelectedRanges;

  const displayRanges = draftRanges ?? clampedSelectedRanges;

  const emitLineRanges = React.useCallback((ranges: CodeLineRange[]) => {
    const callback = onLineSelectionChangeRef.current;
    if (!callback) return;
    const { path: filePath, root: rootId } = diffIdentityRef.current;
    const fileName = filePath.split("/").pop() || filePath;
    const merged = mergeLineRanges(ranges);
    if (merged.length === 0) {
      callback({
        filePath,
        fileName,
        rootId,
        startLine: 0,
        endLine: 0,
        lineRanges: [],
        text: "",
      });
      return;
    }
    const text = extractLineRangesFromMap(newLineTextMapRef.current, merged);
    callback({
      filePath,
      fileName,
      rootId,
      startLine: merged[0].startLine,
      endLine: merged[merged.length - 1].endLine,
      lineRanges: merged,
      text,
    });
  }, []);

  React.useEffect(() => {
    isDraggingRef.current = false;
    activeTouchIdRef.current = null;
    pendingTouchRef.current = null;
    touchClientYRef.current = null;
    if (autoScrollFrameRef.current) {
      window.cancelAnimationFrame(autoScrollFrameRef.current);
      autoScrollFrameRef.current = 0;
    }
    dragAnchorRef.current = null;
    dragLastLineRef.current = null;
    dragBaseRangesRef.current = EMPTY_LINE_RANGES;
    draftRangesRef.current = null;
    setDraftRanges(null);
  }, [diff.path, diff.content, lineSelectionEnabled]);

  React.useEffect(() => {
    if (
      clampedSelectedRanges.length === 0 &&
      !isDraggingRef.current &&
      draftRangesRef.current === null
    ) {
      dragAnchorRef.current = null;
    }
  }, [clampedSelectedRanges]);

  const startNewLineDrag = React.useCallback((lineNumber: number, shiftKey: boolean) => {
    const currentRanges = clampedSelectedRangesRef.current;
    const alreadySelected = isLineSelected(currentRanges, lineNumber);
    const mode: "add" | "remove" = alreadySelected ? "remove" : "add";
    const anchor =
      shiftKey && dragAnchorRef.current !== null
        ? dragAnchorRef.current
        : lineNumber;
    dragAnchorRef.current = anchor;
    dragLastLineRef.current = lineNumber;
    dragModeRef.current = mode;
    dragBaseRangesRef.current = currentRanges;
    isDraggingRef.current = true;
    const next = applySparseLineRangeOperation(
      currentRanges,
      anchor,
      lineNumber,
      mode,
      availableNewLinesRef.current,
    );
    draftRangesRef.current = next;
    setDraftRanges(next);
  }, []);

  React.useEffect(() => {
    const findLineFromClientY = (clientY: number, anchorLine: number): number | null => {
      const rootNode = contentRootRef.current;
      if (!rootNode) return null;
      const cells = Array.from(rootNode.querySelectorAll<HTMLElement>("[data-diff-new-line]"));
      if (cells.length === 0) return null;
      const entries: Array<{ line: number; top: number; bottom: number }> = [];
      for (const cell of cells) {
        const line = Number.parseInt(cell.dataset.diffNewLine || "", 10);
        if (!Number.isFinite(line)) continue;
        const rect = cell.getBoundingClientRect();
        entries.push({ line, top: rect.top, bottom: rect.bottom });
      }
      if (entries.length === 0) return null;
      if (clientY <= entries[0].top) return entries[0].line;
      if (clientY >= entries[entries.length - 1].bottom) {
        return entries[entries.length - 1].line;
      }
      for (const entry of entries) {
        if (clientY >= entry.top && clientY <= entry.bottom) {
          return entry.line;
        }
      }
      const anchorEntry = entries.find((entry) => entry.line === anchorLine);
      const draggingDown = anchorEntry ? clientY >= anchorEntry.top : true;
      if (draggingDown) {
        for (let i = entries.length - 1; i >= 0; i -= 1) {
          if (entries[i].top <= clientY) return entries[i].line;
        }
        return entries[0].line;
      }
      for (let i = 0; i < entries.length; i += 1) {
        if (entries[i].bottom >= clientY) return entries[i].line;
      }
      return entries[entries.length - 1].line;
    };

    const stopAutoScroll = () => {
      if (autoScrollFrameRef.current) {
        window.cancelAnimationFrame(autoScrollFrameRef.current);
        autoScrollFrameRef.current = 0;
      }
    };

    const updateDragFromClientY = (clientY: number) => {
      if (!isDraggingRef.current || dragAnchorRef.current === null) return;
      const lineNumber = findLineFromClientY(clientY, dragAnchorRef.current);
      if (lineNumber === null || lineNumber === dragLastLineRef.current) return;
      dragLastLineRef.current = lineNumber;
      const next = applySparseLineRangeOperation(
        dragBaseRangesRef.current,
        dragAnchorRef.current,
        lineNumber,
        dragModeRef.current,
        availableNewLinesRef.current,
      );
      draftRangesRef.current = next;
      setDraftRanges(next);
    };

    const stepTouchAutoScroll = () => {
      autoScrollFrameRef.current = 0;
      if (
        !isDraggingRef.current ||
        activeTouchIdRef.current === null ||
        touchClientYRef.current === null
      ) {
        return;
      }
      const container = scrollContainerRef.current;
      if (!container) return;
      const delta = computeAutoScrollDelta(touchClientYRef.current, container);
      if (delta === 0) return;
      const prevTop = container.scrollTop;
      container.scrollTop += delta;
      if (container.scrollTop !== prevTop) {
        updateDragFromClientY(touchClientYRef.current);
        autoScrollFrameRef.current = window.requestAnimationFrame(stepTouchAutoScroll);
      }
    };

    const commitDrag = () => {
      stopAutoScroll();
      activeTouchIdRef.current = null;
      pendingTouchRef.current = null;
      touchClientYRef.current = null;
      if (!isDraggingRef.current) return;
      isDraggingRef.current = false;
      dragLastLineRef.current = null;
      const finalRanges = draftRangesRef.current;
      draftRangesRef.current = null;
      setDraftRanges(null);
      if (finalRanges !== null) {
        emitLineRanges(finalRanges);
      }
    };

    const handleWindowMouseMove = (event: MouseEvent) => {
      if (activeTouchIdRef.current !== null || pendingTouchRef.current !== null) return;
      updateDragFromClientY(event.clientY);
    };

    const handleWindowTouchMove = (event: TouchEvent) => {
      const pending = pendingTouchRef.current;
      if (pending !== null) {
        const touch =
          Array.from(event.touches).find((item) => item.identifier === pending.id) ||
          Array.from(event.changedTouches).find((item) => item.identifier === pending.id);
        if (!touch) return;
        const dx = touch.clientX - pending.startX;
        const dy = touch.clientY - pending.startY;
        const intent = classifySwipeIntent(dx, dy);
        if (
          intent === "horizontal" ||
          (Math.abs(dx) >= 18 && Math.abs(dx) >= Math.abs(dy))
        ) {
          // Horizontal gesture (e.g. left-edge sidebar swipe): yield without selecting lines.
          pendingTouchRef.current = null;
          return;
        }
        if (
          intent === "vertical" ||
          (Math.abs(dy) >= 18 && Math.abs(dy) > Math.abs(dx))
        ) {
          pendingTouchRef.current = null;
          activeTouchIdRef.current = pending.id;
          lastTouchInteractionAtRef.current = performance.now();
          touchClientYRef.current = touch.clientY;
          if (event.cancelable) {
            event.preventDefault();
          }
          startNewLineDrag(pending.startLine, false);
          updateDragFromClientY(touch.clientY);
          const container = scrollContainerRef.current;
          if (container && computeAutoScrollDelta(touch.clientY, container) !== 0) {
            if (!autoScrollFrameRef.current) {
              autoScrollFrameRef.current = window.requestAnimationFrame(stepTouchAutoScroll);
            }
          }
        }
        return;
      }

      const touchId = activeTouchIdRef.current;
      if (!isDraggingRef.current || touchId === null) return;
      const touch =
        Array.from(event.touches).find((item) => item.identifier === touchId) ||
        Array.from(event.changedTouches).find((item) => item.identifier === touchId);
      if (!touch) return;
      if (event.cancelable) {
        event.preventDefault();
      }
      lastTouchInteractionAtRef.current = performance.now();
      touchClientYRef.current = touch.clientY;
      updateDragFromClientY(touch.clientY);
      const container = scrollContainerRef.current;
      if (container && computeAutoScrollDelta(touch.clientY, container) !== 0) {
        if (!autoScrollFrameRef.current) {
          autoScrollFrameRef.current = window.requestAnimationFrame(stepTouchAutoScroll);
        }
      } else {
        stopAutoScroll();
      }
    };

    const handleWindowTouchEnd = (event: TouchEvent) => {
      const pending = pendingTouchRef.current;
      if (pending !== null) {
        const oursEnded = Array.from(event.changedTouches).some(
          (item) => item.identifier === pending.id,
        );
        if (!oursEnded && event.touches.length > 0) return;
        pendingTouchRef.current = null;
        lastTouchInteractionAtRef.current = performance.now();
        if (event.type === "touchend") {
          startNewLineDrag(pending.startLine, false);
          commitDrag();
        }
        return;
      }

      const touchId = activeTouchIdRef.current;
      if (touchId === null) return;
      const oursEnded = Array.from(event.changedTouches).some(
        (item) => item.identifier === touchId,
      );
      if (!oursEnded && event.touches.length > 0) return;
      lastTouchInteractionAtRef.current = performance.now();
      commitDrag();
    };

    window.addEventListener("mousemove", handleWindowMouseMove);
    window.addEventListener("mouseup", commitDrag);
    window.addEventListener("touchmove", handleWindowTouchMove, { passive: false });
    window.addEventListener("touchend", handleWindowTouchEnd);
    window.addEventListener("touchcancel", handleWindowTouchEnd);
    window.addEventListener("blur", commitDrag);
    return () => {
      stopAutoScroll();
      window.removeEventListener("mousemove", handleWindowMouseMove);
      window.removeEventListener("mouseup", commitDrag);
      window.removeEventListener("touchmove", handleWindowTouchMove);
      window.removeEventListener("touchend", handleWindowTouchEnd);
      window.removeEventListener("touchcancel", handleWindowTouchEnd);
      window.removeEventListener("blur", commitDrag);
    };
  }, [emitLineRanges, startNewLineDrag]);

  const handleNewLineMouseDown = (event: React.MouseEvent<HTMLDivElement>, lineNumber: number) => {
    if (performance.now() - lastTouchInteractionAtRef.current < TOUCH_COMPAT_MOUSE_GUARD_MS) {
      return;
    }
    if (event.button !== 0 || !lineSelectionEnabled || !onLineSelectionChangeRef.current) return;
    event.preventDefault();
    startNewLineDrag(lineNumber, event.shiftKey);
  };

  const handleNewLineTouchStart = (event: React.TouchEvent<HTMLDivElement>, lineNumber: number) => {
    if (!lineSelectionEnabled || !onLineSelectionChangeRef.current) return;
    if (
      event.touches.length !== 1 ||
      activeTouchIdRef.current !== null ||
      pendingTouchRef.current !== null
    ) {
      return;
    }
    const touch = event.changedTouches[0] || event.touches[0];
    if (!touch) return;
    lastTouchInteractionAtRef.current = performance.now();
    pendingTouchRef.current = {
      id: touch.identifier,
      startX: touch.clientX,
      startY: touch.clientY,
      startLine: lineNumber,
    };
  };

  const handleNewLineContextMenu = (event: React.MouseEvent<HTMLDivElement>) => {
    if (!lineSelectionEnabled || !onLineSelectionChangeRef.current) return;
    event.preventDefault();
    event.stopPropagation();
    if (
      activeTouchIdRef.current !== null ||
      pendingTouchRef.current !== null ||
      performance.now() - lastTouchInteractionAtRef.current < TOUCH_COMPAT_MOUSE_GUARD_MS
    ) {
      return;
    }
    isDraggingRef.current = false;
    dragAnchorRef.current = null;
    dragLastLineRef.current = null;
    dragBaseRangesRef.current = EMPTY_LINE_RANGES;
    draftRangesRef.current = null;
    setDraftRanges(null);
    emitLineRanges([]);
  };
  const [isMobile, setIsMobile] = React.useState(() => {
    if (typeof window === "undefined") return false;
    return window.innerWidth <= 768;
  });

  const visibleRelatedSessions = relatedSessions.slice(0, isMobile ? 2 : 3);

  React.useEffect(() => {
    if (typeof window === "undefined") return undefined;
    const media = window.matchMedia("(max-width: 768px)");
    const update = () => setIsMobile(media.matches);
    update();
    media.addEventListener("change", update);
    return () => media.removeEventListener("change", update);
  }, []);

  React.useEffect(() => {
    const updateSelection = () => {
      const rootNode = contentRootRef.current;
      if (!onSelectionChange || !rootNode) {
        return;
      }
      const selection = window.getSelection();
      if (!selection || selection.rangeCount === 0 || selection.isCollapsed) {
        onSelectionChange(null);
        return;
      }
      const range = selection.getRangeAt(0);
      if (!rootNode.contains(range.commonAncestorContainer)
        && !rootNode.contains(range.startContainer)
        && !rootNode.contains(range.endContainer)) {
        onSelectionChange(null);
        return;
      }
      const text = selection.toString();
      if (!text.trim()) {
        onSelectionChange(null);
        return;
      }
      const rows = Array.from(rootNode.querySelectorAll<HTMLElement>("[data-line-number]"));
      const lineNumbers = rows
        .filter((row) => {
          try {
            return range.intersectsNode(row);
          } catch {
            return false;
          }
        })
        .map((row) => Number.parseInt(row.dataset.lineNumber || "", 10))
        .filter((value) => Number.isFinite(value));
      const startLine = lineNumbers.length > 0 ? Math.min(...lineNumbers) : undefined;
      const endLine = lineNumbers.length > 0 ? Math.max(...lineNumbers) : undefined;
      onSelectionChange({
        filePath: diff.path,
        text,
        startLine,
        endLine,
      });
    };

    if (!onSelectionChange) {
      return;
    }
    const handleSelectionChange = () => updateSelection();
    document.addEventListener("selectionchange", handleSelectionChange);
    return () => {
      document.removeEventListener("selectionchange", handleSelectionChange);
      onSelectionChange(null);
    };
  }, [diff.path, onSelectionChange]);

  return (
    <div style={{ display: "flex", flexDirection: "column", flex: 1, minHeight: 0 }}>
      <header className="mindfs-topbar" style={{ height: "var(--mindfs-header-height, 44px)", padding: onBackToSession ? "0 16px 0 8px" : "0 16px", borderBottom: "1px solid var(--border-color)", display: "flex", alignItems: "center", gap: "10px", background: "var(--mindfs-topbar-bg, transparent)", boxSizing: "border-box", flexShrink: 0 }}>
        <div style={{ display: "flex", alignItems: "center", overflow: "hidden", flex: 1, minWidth: 0 }}>
          {onBackToSession ? (
            <BackToSessionButton
              onClick={onBackToSession}
              sessionName={backToSessionName}
              compact={isMobile}
            />
          ) : null}
          <Breadcrumbs root={root} path={displayPath} onPathClick={onPathClick} />

          {relatedSessions.length > 0 ? (
            <div style={{ marginLeft: "16px", display: "flex", alignItems: "center", gap: "6px", minWidth: 0, flexShrink: 0 }}>
              <svg
                width="14"
                height="14"
                viewBox="0 0 24 24"
                fill="none"
                stroke="currentColor"
                strokeWidth="2"
                strokeLinecap="round"
                strokeLinejoin="round"
                style={{ color: "var(--text-secondary)", opacity: 0.4 }}
              >
                <path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z" />
              </svg>
              <div style={{ display: "flex", gap: "4px", overflowX: "auto", whiteSpace: "nowrap", scrollbarWidth: "none" }}>
                {visibleRelatedSessions.map((meta) => (
                  <button
                    key={meta.source_session}
                    type="button"
                    onClick={(e) => {
                      e.preventDefault();
                      e.stopPropagation();
                      if (meta.source_session) {
                        onSessionClick?.(meta.source_session);
                      }
                    }}
                    style={{
                      background: "rgba(0, 0, 0, 0.03)",
                      border: "1px solid rgba(0, 0, 0, 0.05)",
                      borderRadius: "6px",
                      padding: "1px 8px",
                      cursor: "pointer",
                      color: "var(--text-secondary)",
                      fontSize: "11px",
                      fontWeight: 500,
                      flexShrink: 0,
                      transition: "all 0.2s ease",
                    }}
                    onMouseEnter={(e) => {
                      e.currentTarget.style.background = "rgba(59, 130, 246, 0.08)";
                      e.currentTarget.style.color = "var(--accent-color)";
                      e.currentTarget.style.borderColor = "rgba(59, 130, 246, 0.2)";
                    }}
                    onMouseLeave={(e) => {
                      e.currentTarget.style.background = "rgba(0, 0, 0, 0.03)";
                      e.currentTarget.style.color = "var(--text-secondary)";
                      e.currentTarget.style.borderColor = "rgba(0, 0, 0, 0.05)";
                    }}
                  >
                    <span
                      style={{
                        display: "inline-block",
                        maxWidth: isMobile ? "72px" : "120px",
                        overflow: "hidden",
                        textOverflow: "ellipsis",
                        whiteSpace: "nowrap",
                        verticalAlign: "bottom",
                      }}
                      title={meta.session_name || `Session ${meta.source_session.slice(0, 8)}`}
                    >
                      {meta.session_name || `Session ${meta.source_session.slice(0, 8)}`}
                    </span>
                  </button>
                ))}
              </div>
            </div>
          ) : null}
          <div style={{ marginLeft: "auto", display: "inline-flex", alignItems: "center", gap: "8px", fontSize: "11px", color: "var(--text-secondary)", minWidth: 0, flexShrink: 0 }}>
            <span>{renderStatusLabel(diff.status)}</span>
            {renderLineStat(diff.additions, "+")}
            {renderLineStat(diff.deletions, "-")}
          </div>
        </div>
      </header>

      {notice ? (
        <div
          style={{
            padding: "8px 16px",
            borderBottom: "1px solid var(--border-color)",
            background: "rgba(245, 158, 11, 0.08)",
            color: "var(--text-secondary)",
            fontSize: "12px",
          }}
        >
          {notice}
        </div>
      ) : null}

      <div ref={scrollContainerRef} style={{ flex: 1, minHeight: 0, overflow: "auto" }}>
        <div
          style={{
            fontFamily: 'Menlo, Monaco, "Courier New", monospace',
            fontSize: "13px",
            lineHeight: "20px",
            color: "var(--text-primary)",
            background: "transparent",
          }}
        >
          <div ref={contentRootRef} style={{ position: "relative" }}>
            <div style={{ padding: "20px 8px calc(24px + var(--mindfs-floating-composer-height, 0px)) 4px" }}>
              <div style={{ color: "var(--text-primary)", minWidth: sideBySide ? "960px" : 0 }}>
                {sideBySide ? (
                  sideBySideRows.map((row, index) => {
                    if (row.kind === "hunk") {
                      return (
                        <div
                          key={`${index}-hunk`}
                          style={{
                            display: "grid",
                            gridTemplateColumns: "minmax(0, 1fr)",
                            background: lineBackground("hunk"),
                            color: lineColor("hunk"),
                          }}
                        >
                          <div style={{ padding: "0 12px", whiteSpace: "pre-wrap", wordBreak: "break-word" }}>
                            {row.hunkText || " "}
                          </div>
                        </div>
                      );
                    }
                    const leftKind = row.left?.kind || "ctx";
                    const rightKind = row.right?.kind || "ctx";
                    const rightNewLine =
                      typeof row.right?.newLine === "number" ? row.right.newLine : undefined;
                    const canSelectRightLine =
                      lineSelectionEnabled && typeof rightNewLine === "number";
                    const isRightSelected =
                      canSelectRightLine && isLineSelected(displayRanges, rightNewLine);
                    return (
                      <div
                        key={`${index}-${row.left?.oldLine || 0}-${row.right?.newLine || 0}`}
                        data-line-number={rightNewLine}
                        style={{
                          display: "grid",
                          gridTemplateColumns: "48px minmax(0, 1fr) 48px minmax(0, 1fr)",
                          alignItems: "stretch",
                          borderBottom: "1px solid rgba(148, 163, 184, 0.08)",
                        }}
                      >
                        <div
                          style={{
                            padding: "0 6px 0 0",
                            textAlign: "right",
                            color: "var(--text-secondary)",
                            opacity: 0.55,
                            userSelect: "none",
                            fontVariantNumeric: "tabular-nums",
                            background: row.left ? lineBackground(leftKind) : "rgba(148, 163, 184, 0.05)",
                          }}
                        >
                          {displayOldLineNumber(row.left)}
                        </div>
                        <div
                          style={{
                            padding: "0 12px 0 6px",
                            whiteSpace: "pre-wrap",
                            wordBreak: "break-word",
                            background: row.left ? lineBackground(leftKind) : "rgba(148, 163, 184, 0.05)",
                            color: row.left ? lineColor(leftKind) : "var(--text-secondary)",
                            borderRight: "1px solid var(--border-color)",
                          }}
                        >
                          {row.left ? renderDiffLineContent(row.left, row.right, true, diffLanguage) : " "}
                        </div>
                        <div
                          data-diff-new-line={canSelectRightLine ? rightNewLine : undefined}
                          data-diff-selected-line={isRightSelected ? rightNewLine : undefined}
                          data-line-select-gutter={canSelectRightLine ? "1" : undefined}
                          onMouseDown={
                            canSelectRightLine
                              ? (event) => handleNewLineMouseDown(event, rightNewLine)
                              : undefined
                          }
                          onTouchStart={
                            canSelectRightLine
                              ? (event) => handleNewLineTouchStart(event, rightNewLine)
                              : undefined
                          }
                          onContextMenu={canSelectRightLine ? handleNewLineContextMenu : undefined}
                          style={{
                            padding: "0 6px 0 0",
                            textAlign: "right",
                            color: isRightSelected ? "var(--accent-color)" : "var(--text-secondary)",
                            opacity: isRightSelected ? 1 : 0.55,
                            fontWeight: isRightSelected ? 600 : undefined,
                            userSelect: "none",
                            WebkitUserSelect: "none",
                            WebkitTouchCallout: canSelectRightLine ? "none" : undefined,
                            touchAction: canSelectRightLine ? "none" : undefined,
                            fontVariantNumeric: "tabular-nums",
                            cursor: canSelectRightLine ? "pointer" : undefined,
                            backgroundColor: row.right ? lineBackground(rightKind) : "rgba(148, 163, 184, 0.05)",
                            backgroundImage: isRightSelected
                              ? "linear-gradient(rgba(59, 130, 246, 0.22), rgba(59, 130, 246, 0.22))"
                              : undefined,
                          }}
                        >
                          {displayNewLineNumber(row.right)}
                        </div>
                        <div
                          style={{
                            padding: "0 12px 0 6px",
                            whiteSpace: "pre-wrap",
                            wordBreak: "break-word",
                            backgroundColor: row.right ? lineBackground(rightKind) : "rgba(148, 163, 184, 0.05)",
                            backgroundImage: isRightSelected
                              ? "linear-gradient(rgba(59, 130, 246, 0.12), rgba(59, 130, 246, 0.12))"
                              : undefined,
                            boxShadow: isRightSelected
                              ? "inset 2px 0 0 var(--accent-color)"
                              : undefined,
                            color: row.right ? lineColor(rightKind) : "var(--text-secondary)",
                          }}
                        >
                          {row.right ? renderDiffLineContent(row.right, row.left, true, diffLanguage) : " "}
                        </div>
                      </div>
                    );
                  })
                ) : (
                  unifiedRows.map((row, index) => {
                    if (row.kind === "hunk") {
                      return (
                        <div
                          key={`${index}-hunk`}
                          style={{
                            display: "grid",
                            gridTemplateColumns: "minmax(0, 1fr)",
                            background: lineBackground("hunk"),
                            color: lineColor("hunk"),
                          }}
                        >
                          <div style={{ padding: "0 12px", whiteSpace: "pre-wrap", wordBreak: "break-word" }}>
                            {row.hunkText || " "}
                          </div>
                        </div>
                      );
                    }
                    const line = row.line;
                    const unifiedNewLine =
                      (line.kind === "add" || line.kind === "ctx") &&
                      typeof line.newLine === "number"
                        ? line.newLine
                        : undefined;
                    const canSelectUnifiedLine =
                      lineSelectionEnabled && typeof unifiedNewLine === "number";
                    const isUnifiedSelected =
                      canSelectUnifiedLine && isLineSelected(displayRanges, unifiedNewLine);
                    return (
                      <div
                        key={`${index}-${line.kind}-${line.oldLine || 0}-${line.newLine || 0}`}
                        data-line-number={typeof line.newLine === "number" ? line.newLine : undefined}
                        style={{
                          display: "grid",
                          gridTemplateColumns: isMobile ? "40px 14px minmax(0, 1fr)" : "34px 14px minmax(0, 1fr)",
                          alignItems: "stretch",
                          background: lineBackground(line.kind),
                          color: lineColor(line.kind),
                        }}
                      >
                        <div
                          data-diff-new-line={canSelectUnifiedLine ? unifiedNewLine : undefined}
                          data-diff-selected-line={isUnifiedSelected ? unifiedNewLine : undefined}
                          data-line-select-gutter={canSelectUnifiedLine ? "1" : undefined}
                          onMouseDown={
                            canSelectUnifiedLine
                              ? (event) => handleNewLineMouseDown(event, unifiedNewLine)
                              : undefined
                          }
                          onTouchStart={
                            canSelectUnifiedLine
                              ? (event) => handleNewLineTouchStart(event, unifiedNewLine)
                              : undefined
                          }
                          onContextMenu={canSelectUnifiedLine ? handleNewLineContextMenu : undefined}
                          style={{
                            padding: "0 4px 0 0",
                            textAlign: "right",
                            color: isUnifiedSelected ? "var(--accent-color)" : "var(--text-secondary)",
                            opacity: isUnifiedSelected ? 1 : 0.55,
                            fontWeight: isUnifiedSelected ? 600 : undefined,
                            userSelect: "none",
                            WebkitUserSelect: "none",
                            WebkitTouchCallout: canSelectUnifiedLine ? "none" : undefined,
                            touchAction: canSelectUnifiedLine ? "none" : undefined,
                            fontVariantNumeric: "tabular-nums",
                            cursor: canSelectUnifiedLine ? "pointer" : undefined,
                            backgroundImage: isUnifiedSelected
                              ? "linear-gradient(rgba(59, 130, 246, 0.22), rgba(59, 130, 246, 0.22))"
                              : undefined,
                          }}
                        >
                          {displayLineNumber(line)}
                        </div>
                        <div
                          style={{
                            padding: "0",
                            userSelect: "none",
                            fontWeight: 700,
                            backgroundImage: isUnifiedSelected
                              ? "linear-gradient(rgba(59, 130, 246, 0.12), rgba(59, 130, 246, 0.12))"
                              : undefined,
                            boxShadow: isUnifiedSelected
                              ? "inset 2px 0 0 var(--accent-color)"
                              : undefined,
                          }}
                        >
                          {line.kind === "add" ? "+" : line.kind === "del" ? "-" : line.kind === "ctx" ? " " : ""}
                        </div>
                        <div
                          style={{
                            padding: "0 12px 0 4px",
                            whiteSpace: "pre-wrap",
                            wordBreak: "break-word",
                            backgroundImage: isUnifiedSelected
                              ? "linear-gradient(rgba(59, 130, 246, 0.12), rgba(59, 130, 246, 0.12))"
                              : undefined,
                          }}
                        >
                          {renderDiffLineContent(line, row.counterpart, false, diffLanguage)}
                        </div>
                      </div>
                    );
                  })
                )}
              </div>
            </div>
          </div>
        </div>
      </div>
    </div>
  );
});
