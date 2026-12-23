import React, { memo, useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  highlightCodeToHtml,
  languageForExtension,
} from "./codeHighlight";
import {
  canHighlightCodeWholeFile,
  canHighlightCodeWindow,
  sliceEscapedCodeWindow,
  splitHighlightedHtmlLines,
} from "./codeHighlightLines";
import { scrollElementIntoCenter } from "../services/fileNavigation";
import {
  applyLineRangeOperation,
  computeCodeVisibleWindow,
  isLineSelected,
  lineNumberFromGutterClientY,
  mergeLineRanges,
  type CodeLineRange,
} from "../services/codeLineSelection";

export { supportsLineSelection } from "./codeHighlight";
export type { CodeLineRange } from "../services/codeLineSelection";

const EMPTY_LINE_RANGES: CodeLineRange[] = [];
const CODE_LINE_HEIGHT_PX = 20;
const CODE_PADDING_TOP_PX = 24;
const CODE_PADDING_BOTTOM_PX = 24;
const VIRTUALIZE_LINE_THRESHOLD = 400;
const WINDOW_OVERSCAN_LINES = 80;
const WINDOW_CHUNK_LINES = 40;
const HIGHLIGHT_SLICE_CACHE_LIMIT = 48;

const GutterLineNumbers = memo(function GutterLineNumbers({
  startLine,
  endLine,
  offsetY,
}: {
  startLine: number;
  endLine: number;
  offsetY: number;
}) {
  const text = useMemo(() => {
    const count = Math.max(0, endLine - startLine + 1);
    const nums = new Array<string>(count);
    for (let i = 0; i < count; i += 1) {
      nums[i] = String(startLine + i);
    }
    return nums.join("\n");
  }, [startLine, endLine]);

  return (
    <div
      style={{
        position: "relative",
        zIndex: 1,
        transform: offsetY > 0 ? `translateY(${offsetY}px)` : undefined,
        whiteSpace: "pre",
        color: "var(--text-secondary)",
        opacity: 0.55,
        pointerEvents: "none",
        contain: "layout style",
      }}
    >
      {text}
    </div>
  );
});

const HighlightedCodeBlock = memo(function HighlightedCodeBlock({
  html,
  windowStartLine,
  offsetY,
  contentRef,
}: {
  html: string;
  windowStartLine: number;
  offsetY: number;
  contentRef?: React.RefObject<HTMLElement | null>;
}) {
  const setCodeRef = useCallback(
    (node: HTMLElement | null) => {
      if (contentRef) {
        contentRef.current = node;
      }
    },
    [contentRef],
  );

  return (
    <pre
      style={{
        margin: 0,
        padding: `${CODE_PADDING_TOP_PX}px 8px`,
        overflow: "visible",
        background: "transparent",
        position: "relative",
        zIndex: 1,
        transform: offsetY > 0 ? `translateY(${offsetY}px)` : undefined,
        contain: "layout style",
      }}
    >
      <code
        ref={setCodeRef}
        data-code-window-start-line={windowStartLine}
        style={{
          whiteSpace: "pre",
          display: "block",
          border: "none",
          background: "transparent",
        }}
        dangerouslySetInnerHTML={{ __html: html }}
      />
    </pre>
  );
});

export const CodeViewer = memo(function CodeViewer({
  content,
  ext,
  targetLine,
  targetLineNonce,
  selectedLineRanges = EMPTY_LINE_RANGES,
  onLineRangesChange,
  isVisible = true,
  scrollContainerRef,
  contentRef,
}: {
  content: string;
  ext?: string;
  targetLine?: number;
  targetColumn?: number;
  targetLineNonce?: number;
  selectedLineRanges?: CodeLineRange[];
  onLineRangesChange?: (ranges: CodeLineRange[]) => void;
  isVisible?: boolean;
  scrollContainerRef?: React.RefObject<HTMLDivElement | null>;
  contentRef?: React.RefObject<HTMLElement | null>;
}) {
  const language = languageForExtension(ext);
  const gutterRef = useRef<HTMLDivElement | null>(null);
  const targetLineMarkerRef = useRef<HTMLDivElement | null>(null);
  const lastScrolledKeyRef = useRef("");

  const isDraggingRef = useRef(false);
  const dragAnchorRef = useRef<number | null>(null);
  const dragLastLineRef = useRef<number | null>(null);
  const dragModeRef = useRef<"add" | "remove">("add");
  const dragBaseRangesRef = useRef<CodeLineRange[]>(EMPTY_LINE_RANGES);
  const draftRangesRef = useRef<CodeLineRange[] | null>(null);
  const [draftRanges, setDraftRanges] = useState<CodeLineRange[] | null>(null);

  const onLineRangesChangeRef = useRef(onLineRangesChange);
  onLineRangesChangeRef.current = onLineRangesChange;

  const lines = useMemo(() => content.split("\n"), [content]);
  const lineCount = lines.length;
  const lineCountRef = useRef(lineCount);
  lineCountRef.current = lineCount;

  const virtualized = Boolean(scrollContainerRef) && lineCount > VIRTUALIZE_LINE_THRESHOLD;

  const maxLineChars = useMemo(() => {
    if (!virtualized) return 0;
    let max = 0;
    for (let i = 0; i < lines.length; i += 1) {
      if (lines[i].length > max) max = lines[i].length;
    }
    return max;
  }, [lines, virtualized]);

  const computeInitialWindow = useCallback(() => {
    if (!virtualized) {
      return { startLine: 1, endLine: lineCount };
    }
    const container = scrollContainerRef?.current;
    const viewportHeight = container?.clientHeight || 900;
    const initialScrollTop =
      targetLine && targetLine >= 1 && targetLine <= lineCount
        ? Math.max(
            0,
            CODE_PADDING_TOP_PX +
              (targetLine - 1) * CODE_LINE_HEIGHT_PX -
              viewportHeight / 2,
          )
        : container?.scrollTop || 0;
    return computeCodeVisibleWindow({
      scrollTop: initialScrollTop,
      viewportHeight,
      paddingTop: CODE_PADDING_TOP_PX,
      lineHeight: CODE_LINE_HEIGHT_PX,
      lineCount,
      overscanLines: WINDOW_OVERSCAN_LINES,
      chunkLines: WINDOW_CHUNK_LINES,
    });
  }, [lineCount, scrollContainerRef, targetLine, virtualized]);

  const [visibleWindow, setVisibleWindow] = useState<{ startLine: number; endLine: number }>(
    computeInitialWindow,
  );

  // Sync window when content, virtualization mode, or visibility changes.
  const syncWindowFromScroll = useCallback(() => {
    if (!virtualized) {
      setVisibleWindow((prev) =>
        prev.startLine === 1 && prev.endLine === lineCount
          ? prev
          : { startLine: 1, endLine: lineCount },
      );
      return;
    }
    const container = scrollContainerRef?.current;
    if (!container) return;
    const next = computeCodeVisibleWindow({
      scrollTop: container.scrollTop,
      viewportHeight: container.clientHeight || 900,
      paddingTop: CODE_PADDING_TOP_PX,
      lineHeight: CODE_LINE_HEIGHT_PX,
      lineCount: lineCountRef.current,
      overscanLines: WINDOW_OVERSCAN_LINES,
      chunkLines: WINDOW_CHUNK_LINES,
    });
    setVisibleWindow((prev) =>
      prev.startLine === next.startLine && prev.endLine === next.endLine ? prev : next,
    );
  }, [lineCount, scrollContainerRef, virtualized]);

  useEffect(() => {
    if (!virtualized) {
      setVisibleWindow({ startLine: 1, endLine: lineCount });
      return;
    }
    const container = scrollContainerRef?.current;
    if (!container) return;
    syncWindowFromScroll();
    let frame = 0;
    const scheduleSync = () => {
      if (frame) return;
      frame = window.requestAnimationFrame(() => {
        frame = 0;
        syncWindowFromScroll();
      });
    };
    container.addEventListener("scroll", scheduleSync, { passive: true });
    const resizeObserver =
      typeof ResizeObserver === "undefined"
        ? null
        : new ResizeObserver(scheduleSync);
    resizeObserver?.observe(container);
    return () => {
      if (frame) window.cancelAnimationFrame(frame);
      container.removeEventListener("scroll", scheduleSync);
      resizeObserver?.disconnect();
    };
  }, [content, isVisible, lineCount, scrollContainerRef, syncWindowFromScroll, virtualized]);

  const windowStartLine = virtualized
    ? Math.max(1, Math.min(lineCount, visibleWindow.startLine))
    : 1;
  const windowEndLine = virtualized
    ? Math.max(windowStartLine, Math.min(lineCount, visibleWindow.endLine))
    : lineCount;
  const windowOffsetY = (windowStartLine - 1) * CODE_LINE_HEIGHT_PX;

  // Highlight the whole file once so multi-line tokens (block comments,
  // template strings, raw strings) keep their state when the virtualized
  // window moves, then slice pre-rendered lines for the visible window.
  // Oversized files fall back to window-level highlighting so scrolling stays
  // responsive without losing all color, or plain text for oversized windows.
  const highlightAllowed = canHighlightCodeWholeFile(content, lineCount);
  const wholeFileHighlight = virtualized && highlightAllowed;
  const highlightedLines = useMemo(() => {
    if (!wholeFileHighlight) return null;
    return splitHighlightedHtmlLines(highlightCodeToHtml(content, language));
  }, [content, language, wholeFileHighlight]);
  const windowHighlightCacheRef = useRef<{
    content: string;
    language: string;
    windows: Map<string, string>;
  }>({ content: "", language: "", windows: new Map() });

  const html = useMemo(() => {
    if (!virtualized) {
      return highlightAllowed
        ? highlightCodeToHtml(content, language)
        : sliceEscapedCodeWindow(lines, 1, lineCount);
    }
    if (!highlightAllowed) {
      const cache = windowHighlightCacheRef.current;
      if (cache.content !== content || cache.language !== language) {
        cache.content = content;
        cache.language = language;
        cache.windows.clear();
      }
      const key = `${windowStartLine}:${windowEndLine}`;
      const cached = cache.windows.get(key);
      if (cached !== undefined) return cached;
      const windowText = lines
        .slice(windowStartLine - 1, windowEndLine)
        .join("\n");
      const rendered = canHighlightCodeWindow(windowText)
        ? highlightCodeToHtml(windowText, language)
        : sliceEscapedCodeWindow(lines, windowStartLine, windowEndLine);
      if (cache.windows.size >= HIGHLIGHT_SLICE_CACHE_LIMIT) {
        const oldestKey = cache.windows.keys().next().value;
        if (oldestKey !== undefined) cache.windows.delete(oldestKey);
      }
      cache.windows.set(key, rendered);
      return rendered;
    }
    if (!highlightedLines) return "";
    return highlightedLines
      .slice(windowStartLine - 1, windowEndLine)
      .join("\n");
  }, [
    content,
    highlightAllowed,
    highlightedLines,
    language,
    lineCount,
    lines,
    virtualized,
    windowEndLine,
    windowStartLine,
  ]);

  const clampedSelectedRanges = useMemo(
    () => mergeLineRanges(selectedLineRanges, lineCount),
    [selectedLineRanges, lineCount],
  );
  const clampedSelectedRangesRef = useRef<CodeLineRange[]>(clampedSelectedRanges);
  clampedSelectedRangesRef.current = clampedSelectedRanges;

  const displayRanges = draftRanges ?? clampedSelectedRanges;

  useEffect(() => {
    isDraggingRef.current = false;
    dragAnchorRef.current = null;
    dragLastLineRef.current = null;
    dragBaseRangesRef.current = EMPTY_LINE_RANGES;
    draftRangesRef.current = null;
    setDraftRanges(null);
  }, [content]);

  // A cleared selection (external clear or switching files) leaves no valid
  // shift-click anchor to extend from.
  useEffect(() => {
    if (
      clampedSelectedRanges.length === 0 &&
      !isDraggingRef.current &&
      draftRangesRef.current === null
    ) {
      dragAnchorRef.current = null;
    }
  }, [clampedSelectedRanges]);

  useEffect(() => {
    const commitDrag = () => {
      if (!isDraggingRef.current) return;
      isDraggingRef.current = false;
      dragLastLineRef.current = null;
      const finalRanges = draftRangesRef.current;
      draftRangesRef.current = null;
      setDraftRanges(null);
      if (finalRanges !== null) {
        onLineRangesChangeRef.current?.(finalRanges);
      }
    };

    const handleWindowMouseMove = (event: MouseEvent) => {
      if (!isDraggingRef.current || dragAnchorRef.current === null) return;
      const gutter = gutterRef.current;
      if (!gutter) return;
      const rect = gutter.getBoundingClientRect();
      const lineNumber = lineNumberFromGutterClientY(
        event.clientY,
        rect.top,
        CODE_PADDING_TOP_PX,
        CODE_LINE_HEIGHT_PX,
        lineCountRef.current,
      );
      if (lineNumber === dragLastLineRef.current) return;
      dragLastLineRef.current = lineNumber;
      const next = applyLineRangeOperation(
        dragBaseRangesRef.current,
        dragAnchorRef.current,
        lineNumber,
        dragModeRef.current,
        lineCountRef.current,
      );
      draftRangesRef.current = next;
      setDraftRanges(next);
    };

    window.addEventListener("mousemove", handleWindowMouseMove);
    window.addEventListener("mouseup", commitDrag);
    window.addEventListener("blur", commitDrag);
    return () => {
      window.removeEventListener("mousemove", handleWindowMouseMove);
      window.removeEventListener("mouseup", commitDrag);
      window.removeEventListener("blur", commitDrag);
    };
  }, []);

  useEffect(() => {
    if (!isVisible || !targetLine || targetLine < 1) return;
    const scrollKey = `${targetLine}:${targetLineNonce ?? ""}`;
    if (lastScrolledKeyRef.current === scrollKey) return;
    let cancelled = false;
    let frame1 = 0;
    let frame2 = 0;
    const scrollToTarget = (): boolean => {
      if (cancelled) return false;
      const target = targetLineMarkerRef.current;
      if (!target) return false;
      const scrolled = scrollElementIntoCenter(target, scrollContainerRef?.current);
      if (scrolled) {
        syncWindowFromScroll();
      }
      return scrolled;
    };
    const didSyncScroll = scrollToTarget();
    frame1 = window.requestAnimationFrame(() => {
      const didFrame1Scroll = scrollToTarget();
      frame2 = window.requestAnimationFrame(() => {
        const didFrame2Scroll = scrollToTarget();
        if (!cancelled && (didSyncScroll || didFrame1Scroll || didFrame2Scroll)) {
          lastScrolledKeyRef.current = scrollKey;
        }
      });
    });
    return () => {
      cancelled = true;
      window.cancelAnimationFrame(frame1);
      window.cancelAnimationFrame(frame2);
    };
  }, [isVisible, targetLine, targetLineNonce, content, scrollContainerRef, syncWindowFromScroll]);

  const handleGutterMouseDown = (event: React.MouseEvent<HTMLDivElement>) => {
    if (event.button !== 0 || !onLineRangesChangeRef.current) return;
    const gutter = gutterRef.current;
    if (!gutter) return;
    event.preventDefault();
    const rect = gutter.getBoundingClientRect();
    const lineNumber = lineNumberFromGutterClientY(
      event.clientY,
      rect.top,
      CODE_PADDING_TOP_PX,
      CODE_LINE_HEIGHT_PX,
      lineCountRef.current,
    );
    const currentRanges = clampedSelectedRangesRef.current;
    const alreadySelected = isLineSelected(currentRanges, lineNumber);
    const mode: "add" | "remove" = alreadySelected ? "remove" : "add";
    const anchor =
      event.shiftKey && dragAnchorRef.current !== null
        ? dragAnchorRef.current
        : lineNumber;
    dragAnchorRef.current = anchor;
    dragLastLineRef.current = lineNumber;
    dragModeRef.current = mode;
    dragBaseRangesRef.current = currentRanges;
    isDraggingRef.current = true;
    const next = applyLineRangeOperation(
      currentRanges,
      anchor,
      lineNumber,
      mode,
      lineCountRef.current,
    );
    draftRangesRef.current = next;
    setDraftRanges(next);
  };

  const handleGutterContextMenu = (event: React.MouseEvent<HTMLDivElement>) => {
    if (!onLineRangesChangeRef.current) return;
    event.preventDefault();
    event.stopPropagation();
    isDraggingRef.current = false;
    dragAnchorRef.current = null;
    dragLastLineRef.current = null;
    dragBaseRangesRef.current = EMPTY_LINE_RANGES;
    draftRangesRef.current = null;
    setDraftRanges(null);
    onLineRangesChangeRef.current([]);
  };

  const hasValidTargetLine =
    typeof targetLine === "number" && targetLine >= 1 && targetLine <= lineCount;
  const totalContentHeight =
    CODE_PADDING_TOP_PX + lineCount * CODE_LINE_HEIGHT_PX + CODE_PADDING_BOTTOM_PX;
  const gutterDigits = Math.max(3, String(lineCount).length);

  return (
    <div
      style={{
        display: "flex",
        margin: 0,
        fontFamily: 'Menlo, Monaco, "Courier New", monospace',
        fontSize: "13px",
        lineHeight: `${CODE_LINE_HEIGHT_PX}px`,
        color: "var(--text-primary)",
        background: "transparent",
        minHeight: virtualized ? `${totalContentHeight}px` : undefined,
      }}
    >
      {/* 行号列（虚拟化窗口 + 独立叠层 + 容器事件委托） */}
      <div
        ref={gutterRef}
        data-code-gutter="1"
        onMouseDown={handleGutterMouseDown}
        onContextMenu={handleGutterContextMenu}
        style={{
          position: "relative",
          padding: `${CODE_PADDING_TOP_PX}px 12px ${CODE_PADDING_BOTTOM_PX}px 16px`,
          textAlign: "right",
          userSelect: "none",
          borderRight: "1px solid rgba(0,0,0,0.05)",
          minWidth: `calc(${gutterDigits}ch + 28px)`,
          boxSizing: "border-box",
          height: virtualized ? `${totalContentHeight}px` : undefined,
          background: "rgba(0,0,0,0.02)",
          flexShrink: 0,
          cursor: onLineRangesChange ? "pointer" : undefined,
        }}
      >
        <div
          style={{
            position: "absolute",
            inset: 0,
            pointerEvents: "none",
            contain: "strict",
          }}
        >
          {displayRanges.map((range) => (
            <div
              key={`g-${range.startLine}-${range.endLine}`}
              style={{
                position: "absolute",
                left: "4px",
                right: "4px",
                top: `${CODE_PADDING_TOP_PX + (range.startLine - 1) * CODE_LINE_HEIGHT_PX}px`,
                height: `${(range.endLine - range.startLine + 1) * CODE_LINE_HEIGHT_PX}px`,
                background: "rgba(59, 130, 246, 0.22)",
                borderRadius: "4px",
              }}
            />
          ))}
          {hasValidTargetLine ? (
            <div
              ref={targetLineMarkerRef}
              style={{
                position: "absolute",
                left: "4px",
                right: "4px",
                top: `${CODE_PADDING_TOP_PX + (targetLine - 1) * CODE_LINE_HEIGHT_PX}px`,
                height: `${CODE_LINE_HEIGHT_PX}px`,
                background: "rgba(59, 130, 246, 0.14)",
                borderRadius: "4px",
              }}
            />
          ) : null}
        </div>
        <GutterLineNumbers
          startLine={windowStartLine}
          endLine={windowEndLine}
          offsetY={windowOffsetY}
        />
      </div>

      {/* 代码内容列 */}
      <div
        style={{
          position: "relative",
          flex: 1,
          minWidth: virtualized ? `calc(${maxLineChars + 4}ch + 16px)` : undefined,
          height: virtualized ? `${totalContentHeight}px` : undefined,
        }}
      >
        <div
          style={{
            position: "absolute",
            inset: 0,
            pointerEvents: "none",
            contain: "strict",
          }}
        >
          {displayRanges.map((range) => (
            <div
              key={`${range.startLine}-${range.endLine}`}
              data-code-selected-lines={`${range.startLine}-${range.endLine}`}
              style={{
                position: "absolute",
                left: 0,
                right: 0,
                top: `${CODE_PADDING_TOP_PX + (range.startLine - 1) * CODE_LINE_HEIGHT_PX}px`,
                height: `${(range.endLine - range.startLine + 1) * CODE_LINE_HEIGHT_PX}px`,
                background: "rgba(59, 130, 246, 0.12)",
                borderLeft: "2px solid var(--accent-color)",
                borderRadius: "4px",
              }}
            />
          ))}
          {hasValidTargetLine ? (
            <div
              style={{
                position: "absolute",
                left: 0,
                right: 0,
                top: `${CODE_PADDING_TOP_PX + (targetLine - 1) * CODE_LINE_HEIGHT_PX}px`,
                height: `${CODE_LINE_HEIGHT_PX}px`,
                background: "rgba(59, 130, 246, 0.08)",
                borderRadius: "4px",
              }}
            />
          ) : null}
        </div>
        <HighlightedCodeBlock
          html={html}
          windowStartLine={windowStartLine}
          offsetY={windowOffsetY}
          contentRef={contentRef}
        />
      </div>
    </div>
  );
});
