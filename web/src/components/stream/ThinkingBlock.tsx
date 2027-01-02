import React, { memo, useEffect, useLayoutEffect, useRef, useState } from "react";
import { useI18n } from "../../i18n";
import { useLiveBlockDuration } from "../../hooks/useLiveBlockDuration";
import {
  SearchHighlightedText,
  type SessionSearchOptions,
} from "../SearchHighlight";

type ThinkingBlockProps = {
  content: string;
  startedAt?: number;
  durationMs?: number;
  active?: boolean;
  defaultExpanded?: boolean;
  revealToken?: number;
  highlightQuery?: string;
  highlightOptions?: SessionSearchOptions;
  highlightActive?: boolean;
  highlightActiveOccurrence?: number;
  onExpandedChange?: (expanded: boolean) => void;
  onLayoutAdjust?: () => void;
};

const THINKING_BODY_BASE_PADDING_BOTTOM = 10;

function snapThinkingBodyHeightToInteger(el: HTMLElement | null) {
  if (!el) return;
  el.style.paddingBottom = `${THINKING_BODY_BASE_PADDING_BOTTOM}px`;
  const rectHeight = el.getBoundingClientRect().height;
  if (!Number.isFinite(rectHeight) || rectHeight <= 0) return;
  const fractional = rectHeight - Math.floor(rectHeight);
  if (fractional <= 0.01 || fractional >= 0.99) return;
  if (el.scrollHeight > el.clientHeight + 1) return;
  const adjust = Math.round((1 - fractional) * 1000) / 1000;
  el.style.paddingBottom = `${THINKING_BODY_BASE_PADDING_BOTTOM + adjust}px`;
}

export const ThinkingBlock = memo(function ThinkingBlock({
  content,
  startedAt,
  durationMs,
  active = false,
  defaultExpanded = false,
  revealToken,
  highlightQuery,
  highlightOptions,
  highlightActive = false,
  highlightActiveOccurrence,
  onExpandedChange,
  onLayoutAdjust,
}: ThinkingBlockProps) {
  const { t } = useI18n();
  const durationText = useLiveBlockDuration({
    active,
    startedAt,
    durationMs,
  });
  const [expanded, setExpanded] = useState(defaultExpanded);
  const bodyRef = useRef<HTMLDivElement | null>(null);
  const layoutAdjustRef = useRef(onLayoutAdjust);
  layoutAdjustRef.current = onLayoutAdjust;
  const didMountRef = useRef(false);
  const prevExpandedRef = useRef(expanded);
  const lastRevealTokenRef = useRef(0);
  useEffect(() => {
    if (!defaultExpanded) {
      setExpanded(false);
    }
  }, [defaultExpanded]);
  useEffect(() => {
    if (!revealToken || revealToken === lastRevealTokenRef.current) {
      return;
    }
    lastRevealTokenRef.current = revealToken;
    if (!expanded) {
      onExpandedChange?.(true);
      setExpanded(true);
    }
  }, [revealToken, expanded, onExpandedChange]);
  useLayoutEffect(() => {
    const wasExpanded = prevExpandedRef.current;
    prevExpandedRef.current = expanded;
    if (expanded) {
      snapThinkingBodyHeightToInteger(bodyRef.current);
    }
    if (!didMountRef.current) {
      didMountRef.current = true;
      return;
    }
    if (expanded || wasExpanded) {
      layoutAdjustRef.current?.();
    }
  }, [expanded, content]);

  if (!content) return null;

  return (
    <div
      className="mindfs-thinking-card"
      style={{
        borderRadius: "10px",
        border: "1px solid var(--border-color)",
        background: "var(--surface-subtle, var(--content-bg))",
        overflow: "hidden",
      }}
    >
      <button
        type="button"
        onClick={() => {
          onExpandedChange?.(!expanded);
          setExpanded(!expanded);
        }}
        style={{
          width: "100%",
          display: "flex",
          alignItems: "center",
          gap: "6px",
          justifyContent: "space-between",
          padding: "7px 10px",
          background: "none",
          border: "none",
          cursor: "pointer",
          fontSize: "12px",
          color: "#7c3aed",
          fontWeight: 500,
          whiteSpace: "nowrap",
          overflow: "hidden",
        }}
      >
        <span style={{ display: "inline-flex", alignItems: "center", gap: "5px", minWidth: 0, flex: 1 }}>
          <span style={{ overflow: "hidden", textOverflow: "ellipsis" }}>{t("thinking.title")}</span>
          <span style={{ color: "var(--text-secondary)", fontWeight: 400, flexShrink: 0 }}>
            ({t("common.characterCount", { count: content.length })})
          </span>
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
              marginRight: "2px",
            }}
          >
            {durationText}
          </span>
        ) : null}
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
      </button>

      {expanded && (
        <div
          ref={bodyRef}
          className="mindfs-thinking-body"
          style={{
            fontSize: "12px",
            lineHeight: 1.5,
            color: "var(--text-secondary)",
            whiteSpace: "pre-wrap",
            wordBreak: "break-word",
            overflow: "auto",
          }}
        >
          <SearchHighlightedText
            text={content}
            query={highlightQuery}
            options={highlightOptions}
            active={highlightActive}
            activeOccurrence={highlightActiveOccurrence}
          />
        </div>
      )}
    </div>
  );
});
