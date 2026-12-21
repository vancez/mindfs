import React, { memo, useEffect, useMemo, useRef } from "react";
import {
  highlightCodeToHtml,
  languageForExtension,
} from "./codeHighlight";
import { scrollElementIntoCenter } from "../services/fileNavigation";
import {
  applyLineRangeOperation,
  isLineSelected,
  mergeLineRanges,
  type CodeLineRange,
} from "../services/codeLineSelection";

export { supportsLineSelection } from "./codeHighlight";
export type { CodeLineRange } from "../services/codeLineSelection";

const EMPTY_LINE_RANGES: CodeLineRange[] = [];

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
  const lineRefs = useRef<Array<HTMLDivElement | null>>([]);
  const lastScrolledKeyRef = useRef("");
  const isDraggingRef = useRef(false);
  const dragAnchorRef = useRef<number | null>(null);
  const dragModeRef = useRef<"add" | "remove">("add");
  const dragBaseRangesRef = useRef<CodeLineRange[]>(EMPTY_LINE_RANGES);

  // 计算行数
  const lines = useMemo(() => content.split("\n"), [content]);
  lineRefs.current.length = lines.length;

  const clampedSelectedRanges = useMemo(
    () => mergeLineRanges(selectedLineRanges, lines.length),
    [selectedLineRanges, lines.length],
  );
  const clampedSelectedRangesRef = useRef<CodeLineRange[]>(clampedSelectedRanges);
  clampedSelectedRangesRef.current = clampedSelectedRanges;

  const html = useMemo(
    () => highlightCodeToHtml(content, language),
    [content, language],
  );

  useEffect(() => {
    const stopDragging = () => {
      isDraggingRef.current = false;
    };
    window.addEventListener("mouseup", stopDragging);
    window.addEventListener("blur", stopDragging);
    return () => {
      window.removeEventListener("mouseup", stopDragging);
      window.removeEventListener("blur", stopDragging);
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
      const target = lineRefs.current[targetLine - 1];
      if (!target) return false;
      return scrollElementIntoCenter(target, scrollContainerRef?.current);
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
  }, [isVisible, targetLine, targetLineNonce, content, scrollContainerRef]);

  const handleLineMouseDown = (event: React.MouseEvent, lineNumber: number) => {
    if (event.button !== 0 || !onLineRangesChange) return;
    event.preventDefault();
    const currentRanges = clampedSelectedRangesRef.current;
    const alreadySelected = isLineSelected(currentRanges, lineNumber);
    const mode: "add" | "remove" = alreadySelected ? "remove" : "add";
    dragModeRef.current = mode;
    dragBaseRangesRef.current = currentRanges;
    if (event.shiftKey && dragAnchorRef.current !== null) {
      const anchor = dragAnchorRef.current;
      isDraggingRef.current = true;
      onLineRangesChange(
        applyLineRangeOperation(currentRanges, anchor, lineNumber, mode, lines.length),
      );
      return;
    }
    dragAnchorRef.current = lineNumber;
    isDraggingRef.current = true;
    onLineRangesChange(
      applyLineRangeOperation(currentRanges, lineNumber, lineNumber, mode, lines.length),
    );
  };

  const handleLineMouseEnter = (lineNumber: number) => {
    if (!isDraggingRef.current || dragAnchorRef.current === null || !onLineRangesChange) {
      return;
    }
    onLineRangesChange(
      applyLineRangeOperation(
        dragBaseRangesRef.current,
        dragAnchorRef.current,
        lineNumber,
        dragModeRef.current,
        lines.length,
      ),
    );
  };

  const handleGutterContextMenu = (event: React.MouseEvent) => {
    if (!onLineRangesChange) return;
    event.preventDefault();
    event.stopPropagation();
    isDraggingRef.current = false;
    dragAnchorRef.current = null;
    dragBaseRangesRef.current = EMPTY_LINE_RANGES;
    onLineRangesChange([]);
  };

  return (
    <div
      style={{
        display: "flex",
        margin: 0,
        fontFamily: 'Menlo, Monaco, "Courier New", monospace',
        fontSize: "13px",
        lineHeight: "20px",
        color: "var(--text-primary)",
        background: "transparent",
      }}
    >
      {/* 行号列 */}
      <div
        onContextMenu={handleGutterContextMenu}
        style={{
          padding: "24px 8px 24px 12px",
          textAlign: "right",
          color: "var(--text-secondary)",
          userSelect: "none",
          borderRight: "1px solid rgba(0,0,0,0.05)",
          minWidth: "40px",
          background: "rgba(0,0,0,0.02)",
          flexShrink: 0,
        }}
      >
        {lines.map((_, i) => {
          const lineNumber = i + 1;
          const matchedRange = clampedSelectedRanges.find(
            (range) => lineNumber >= range.startLine && lineNumber <= range.endLine,
          );
          const isSelected = !!matchedRange;
          const isTarget = targetLine === lineNumber;
          return (
            <div
              key={i}
              ref={(node) => {
                lineRefs.current[i] = node;
              }}
              data-line-number={lineNumber}
              onMouseDown={(event) => handleLineMouseDown(event, lineNumber)}
              onMouseEnter={() => handleLineMouseEnter(lineNumber)}
              onContextMenu={handleGutterContextMenu}
              style={{
                padding: "0 4px",
                borderRadius: matchedRange
                  ? matchedRange.startLine === matchedRange.endLine
                    ? "4px"
                    : lineNumber === matchedRange.startLine
                      ? "4px 4px 0 0"
                      : lineNumber === matchedRange.endLine
                        ? "0 0 4px 4px"
                        : "0"
                  : undefined,
                background: isSelected ? "rgba(59, 130, 246, 0.16)" : undefined,
                color: isSelected || isTarget ? "var(--accent-color)" : undefined,
                opacity: isSelected || isTarget ? 1 : 0.45,
                fontWeight: isSelected ? 700 : isTarget ? 600 : undefined,
                cursor: onLineRangesChange ? "pointer" : undefined,
              }}
            >
              {lineNumber}
            </div>
          );
        })}
      </div>

      {/* 代码内容列 */}
      <div
        style={{
          position: "relative",
          flex: 1,
        }}
      >
        {clampedSelectedRanges.map((range) => (
          <div
            key={`${range.startLine}-${range.endLine}`}
            data-code-selected-lines={`${range.startLine}-${range.endLine}`}
            style={{
              position: "absolute",
              left: 0,
              right: 0,
              top: `${24 + (range.startLine - 1) * 20}px`,
              height: `${(range.endLine - range.startLine + 1) * 20}px`,
              background: "rgba(59, 130, 246, 0.12)",
              borderLeft: "2px solid var(--accent-color)",
              borderRadius: "4px",
              pointerEvents: "none",
            }}
          />
        ))}
        {targetLine && targetLine >= 1 && targetLine <= lines.length ? (
          <div
            style={{
              position: "absolute",
              left: 0,
              right: 0,
              top: `${24 + (targetLine - 1) * 20}px`,
              height: "20px",
              background: "rgba(59, 130, 246, 0.08)",
              borderRadius: "4px",
              pointerEvents: "none",
            }}
          />
        ) : null}
        <pre
          style={{
            margin: 0,
            padding: "24px 8px", // 再次缩小左侧间距
            overflow: "visible",
            background: "transparent",
            position: "relative",
            zIndex: 1,
          }}
        >
        <code 
          ref={(node) => {
            if (contentRef) {
              contentRef.current = node;
            }
          }}
          style={{ whiteSpace: "pre", display: "block", border: "none", background: "transparent" }}
          dangerouslySetInnerHTML={{ __html: html }} 
        />
        </pre>
      </div>
    </div>
  );
});
