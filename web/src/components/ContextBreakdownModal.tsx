import React, { useEffect, useMemo, useState } from "react";
import { createPortal } from "react-dom";
import { useI18n, type MessageKey } from "../i18n";
import type {
  ContextBreakdown,
  ContextBreakdownCategory,
  ContextBreakdownItem,
} from "../services/sessionMetrics";

type ContextBreakdownModalProps = {
  open: boolean;
  onClose: () => void;
  breakdown: ContextBreakdown;
  totalTokens?: number;
  modelContextWindow?: number;
  modelLabel?: string;
};

const CATEGORY_COLORS: Record<string, string> = {
  system_prompt: "#6366f1",
  tools: "#f59e0b",
  injected: "#a855f7",
  skills: "#ea580c",
  user_messages: "#22c55e",
  assistant_messages: "#3b82f6",
  tool_results: "#14b8a6",
  messages: "#3b82f6",
  other: "#94a3b8",
};

const CATEGORY_LABEL_KEYS: Record<string, MessageKey> = {
  system_prompt: "sessionStatus.breakdownCat.system_prompt",
  tools: "sessionStatus.breakdownCat.tools",
  injected: "sessionStatus.breakdownCat.injected",
  skills: "sessionStatus.breakdownCat.skills",
  user_messages: "sessionStatus.breakdownCat.user_messages",
  assistant_messages: "sessionStatus.breakdownCat.assistant_messages",
  tool_results: "sessionStatus.breakdownCat.tool_results",
  messages: "sessionStatus.breakdownCat.messages",
  other: "sessionStatus.breakdownCat.other",
};

export function formatBreakdownTokens(value: number): string {
  const tokens = Math.max(0, Math.round(Number(value) || 0));
  if (tokens >= 1_000_000) {
    const num = tokens / 1_000_000;
    return `${num >= 10 ? num.toFixed(0) : num.toFixed(1)}M`;
  }
  if (tokens >= 1_000) {
    const num = tokens / 1_000;
    return `${num >= 100 ? num.toFixed(1) : num >= 10 ? num.toFixed(1) : num.toFixed(1)}k`;
  }
  return String(tokens);
}

function categoryColor(key: string): string {
  return CATEGORY_COLORS[key] || "#94a3b8";
}

function BreakdownItemList({
  items,
  categoryTokens,
  color,
  depth = 0,
}: {
  items: ContextBreakdownItem[];
  categoryTokens: number;
  color: string;
  depth?: number;
}) {
  const { formatNumber } = useI18n();
  const maxItemTokens = Math.max(
    1,
    ...items.map((item) => Math.max(0, Number(item.tokens) || 0)),
  );
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: depth > 0 ? "4px" : "6px" }}>
      {items.map((item, index) => {
        const sharePct =
          categoryTokens > 0
            ? Math.round((item.tokens / categoryTokens) * 100)
            : 0;
        const barPct = Math.max(
          2,
          Math.min(100, Math.round((item.tokens / maxItemTokens) * 100)),
        );
        const isOverflow = item.detail === "overflow";
        return (
          <div key={`${item.name}-${index}`} style={{ paddingLeft: depth > 0 ? "14px" : 0 }}>
            <div
              style={{
                display: "flex",
                alignItems: "baseline",
                justifyContent: "space-between",
                gap: "10px",
                fontSize: depth > 0 ? "11.5px" : "12px",
                lineHeight: 1.4,
              }}
            >
              <div style={{ minWidth: 0, flex: "1 1 auto" }}>
                <span
                  style={{
                    color: isOverflow ? "var(--text-secondary)" : "var(--text-primary)",
                    fontWeight: depth > 0 || isOverflow ? 500 : 600,
                    overflowWrap: "anywhere",
                  }}
                >
                  {item.name}
                </span>
                {item.detail && !isOverflow ? (
                  <span
                    title={item.detail}
                    style={{
                      marginLeft: "6px",
                      fontSize: "11px",
                      color: "var(--text-secondary)",
                      opacity: 0.8,
                      overflowWrap: "anywhere",
                    }}
                  >
                    {item.detail}
                  </span>
                ) : null}
              </div>
              <div
                title={`${formatNumber(item.tokens)} tokens`}
                style={{
                  flexShrink: 0,
                  display: "inline-flex",
                  alignItems: "baseline",
                  gap: "6px",
                  fontVariantNumeric: "tabular-nums",
                  whiteSpace: "nowrap",
                }}
              >
                <span style={{ color: "var(--text-primary)", fontWeight: 650 }}>
                  {formatBreakdownTokens(item.tokens)}
                </span>
                <span style={{ color: "var(--text-secondary)", fontSize: "11px", minWidth: "28px", textAlign: "right" }}>
                  {`${sharePct}%`}
                </span>
              </div>
            </div>
            {depth === 0 ? (
              <div
                aria-hidden="true"
                style={{
                  marginTop: "3px",
                  height: "3px",
                  borderRadius: "999px",
                  background: "color-mix(in srgb, var(--border-color) 65%, transparent)",
                  overflow: "hidden",
                }}
              >
                <div
                  style={{
                    width: `${barPct}%`,
                    height: "100%",
                    borderRadius: "999px",
                    background: color,
                    opacity: isOverflow ? 0.45 : 0.85,
                  }}
                />
              </div>
            ) : null}
            {item.items && item.items.length > 0 ? (
              <div
                style={{
                  marginTop: "5px",
                  borderLeft: "2px solid color-mix(in srgb, var(--border-color) 80%, transparent)",
                }}
              >
                <BreakdownItemList
                  items={item.items}
                  categoryTokens={item.tokens}
                  color={color}
                  depth={depth + 1}
                />
              </div>
            ) : null}
          </div>
        );
      })}
    </div>
  );
}

export function ContextBreakdownModal({
  open,
  onClose,
  breakdown,
  totalTokens: propTotalTokens,
  modelContextWindow: propModelContextWindow,
  modelLabel,
}: ContextBreakdownModalProps) {
  const { t, formatNumber } = useI18n();
  const [selectedKey, setSelectedKey] = useState<string | null>(null);
  const [hoverCompact, setHoverCompact] = useState(false);

  useEffect(() => {
    if (!open) {
      setSelectedKey(null);
      setHoverCompact(false);
      return;
    }
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") onClose();
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [open, onClose]);

  const categories = useMemo(
    () => (breakdown.categories || []).filter((cat) => cat.tokens > 0),
    [breakdown.categories],
  );
  const categorySum = useMemo(
    () => categories.reduce((sum, cat) => sum + cat.tokens, 0),
    [categories],
  );
  const totalTokens = Math.max(
    0,
    Number(propTotalTokens || breakdown.totalTokens || categorySum),
  );
  const modelContextWindow = Math.max(
    0,
    Number(propModelContextWindow || breakdown.modelContextWindow || 0),
  );
  const usedDenom = Math.max(1, categorySum || totalTokens);
  const barDenom = Math.max(1, modelContextWindow > 0 ? modelContextWindow : totalTokens || categorySum);
  const usedWindowPercent =
    modelContextWindow > 0
      ? Math.round(Math.max(0, Math.min(1, totalTokens / modelContextWindow)) * 100)
      : null;

  const autoCompactThreshold = Math.max(0, Number(breakdown.autoCompactThreshold || 0));
  const showCompactLine =
    autoCompactThreshold > 0 && modelContextWindow > 0 && autoCompactThreshold < modelContextWindow;
  const compactLeftPct = showCompactLine
    ? Math.max(2, Math.min(98, (autoCompactThreshold / modelContextWindow) * 100))
    : 0;
  const compactWindowPct = showCompactLine
    ? Math.round((autoCompactThreshold / modelContextWindow) * 100)
    : 0;

  const hasAnyDetails = categories.some((cat) => (cat.items?.length || 0) > 0);
  const selectedCategory: ContextBreakdownCategory | null =
    selectedKey ? categories.find((cat) => cat.key === selectedKey) || null : null;

  const getCategoryLabel = (key: string) => {
    const msgKey = CATEGORY_LABEL_KEYS[key];
    return msgKey ? t(msgKey) : key;
  };

  if (!open || typeof document === "undefined") {
    return null;
  }

  return createPortal(
    <div
      role="presentation"
      onMouseDown={(event) => {
        if (event.target === event.currentTarget) onClose();
      }}
      style={{
        position: "fixed",
        inset: 0,
        zIndex: 10050,
        display: "grid",
        placeItems: "center",
        padding: "16px",
        background: "rgba(15, 23, 42, 0.44)",
        backdropFilter: "blur(5px)",
      }}
    >
      <div
        role="dialog"
        aria-modal="true"
        aria-labelledby="context-breakdown-title"
        data-mindfs-context-breakdown-modal="1"
        style={{
          width: "min(560px, calc(100vw - 24px))",
          maxHeight: "min(84vh, 720px)",
          display: "flex",
          flexDirection: "column",
          borderRadius: "16px",
          border: "1px solid var(--panel-border)",
          background: "var(--panel-bg)",
          boxShadow: "0 24px 70px rgba(15, 23, 42, 0.28)",
          padding: "18px 20px",
          color: "var(--text-primary)",
          overflow: "hidden",
        }}
      >
        {/* Header */}
        <div
          style={{
            display: "flex",
            alignItems: "center",
            justifyContent: "space-between",
            gap: "12px",
            paddingBottom: "12px",
            borderBottom: "1px solid var(--border-color)",
            flexShrink: 0,
          }}
        >
          <div style={{ display: "inline-flex", alignItems: "center", gap: "8px", minWidth: 0 }}>
            <svg
              width="16"
              height="16"
              viewBox="0 0 24 24"
              fill="none"
              stroke="currentColor"
              strokeWidth="2"
              strokeLinecap="round"
              strokeLinejoin="round"
              aria-hidden="true"
              style={{ color: "var(--text-secondary)", flexShrink: 0 }}
            >
              <path d="M12 14l4-4" />
              <path d="M3.34 19a10 10 0 1 1 17.32 0" />
            </svg>
            <h2
              id="context-breakdown-title"
              style={{ margin: 0, fontSize: "14px", fontWeight: 700, color: "var(--text-primary)" }}
            >
              {t("sessionStatus.breakdownTitle")}
            </h2>
          </div>
          <div style={{ display: "inline-flex", alignItems: "center", gap: "8px", minWidth: 0 }}>
            {modelLabel ? (
              <span
                title={modelLabel}
                style={{
                  fontSize: "12px",
                  color: "var(--text-secondary)",
                  overflow: "hidden",
                  textOverflow: "ellipsis",
                  whiteSpace: "nowrap",
                  maxWidth: "240px",
                }}
              >
                {modelLabel}
              </span>
            ) : null}
            <button
              type="button"
              onClick={onClose}
              aria-label={t("common.close")}
              style={{
                width: "26px",
                height: "26px",
                borderRadius: "8px",
                border: "none",
                background: "transparent",
                color: "var(--text-secondary)",
                display: "inline-flex",
                alignItems: "center",
                justifyContent: "center",
                cursor: "pointer",
                fontSize: "16px",
                lineHeight: 1,
                flexShrink: 0,
              }}
            >
              ×
            </button>
          </div>
        </div>

        {/* Scrollable Body */}
        <div style={{ overflowY: "auto", paddingTop: "14px", display: "flex", flexDirection: "column", gap: "14px" }}>
          {/* Hero total */}
          <div style={{ display: "flex", alignItems: "baseline", justifyContent: "space-between", gap: "10px", flexWrap: "wrap" }}>
            <div style={{ display: "inline-flex", alignItems: "baseline", gap: "6px", fontVariantNumeric: "tabular-nums" }}>
              <span
                title={`${formatNumber(totalTokens)} tokens`}
                style={{ fontSize: "24px", fontWeight: 800, letterSpacing: "-0.02em", color: "var(--text-primary)" }}
              >
                {formatBreakdownTokens(totalTokens)}
              </span>
              {modelContextWindow > 0 ? (
                <span style={{ fontSize: "13px", fontWeight: 500, color: "var(--text-secondary)" }}>
                  {`/ ${formatBreakdownTokens(modelContextWindow)} tokens`}
                </span>
              ) : (
                <span style={{ fontSize: "13px", fontWeight: 500, color: "var(--text-secondary)" }}>
                  tokens
                </span>
              )}
            </div>
            {usedWindowPercent !== null ? (
              <span
                style={{
                  fontSize: "12px",
                  fontWeight: 700,
                  padding: "2px 8px",
                  borderRadius: "999px",
                  fontVariantNumeric: "tabular-nums",
                  color:
                    usedWindowPercent >= 90
                      ? "#dc2626"
                      : usedWindowPercent >= 75
                        ? "#ea580c"
                        : "#0f766e",
                  background:
                    usedWindowPercent >= 90
                      ? "rgba(220, 38, 38, 0.12)"
                      : usedWindowPercent >= 75
                        ? "rgba(234, 88, 12, 0.12)"
                        : "rgba(15, 118, 110, 0.12)",
                }}
              >
                {`${usedWindowPercent}%`}
              </span>
            ) : null}
          </div>

          {/* Segmented progress bar + optional auto-compact trigger line */}
          <div style={{ position: "relative" }}>
            <div
              style={{
                position: "relative",
                height: "14px",
                borderRadius: "7px",
                background: "color-mix(in srgb, var(--border-color) 55%, transparent)",
                overflow: "hidden",
                display: "flex",
              }}
            >
              {categories.map((cat) => {
                const widthPct = Math.max(0, (cat.tokens / barDenom) * 100);
                if (widthPct <= 0) return null;
                const sharePct = Math.round((cat.tokens / usedDenom) * 100);
                const label = getCategoryLabel(cat.key);
                const isActive = selectedKey === cat.key;
                return (
                  <div
                    key={cat.key}
                    title={`${label}: ${formatBreakdownTokens(cat.tokens)} (${sharePct}%)`}
                    onClick={() => {
                      if (cat.items && cat.items.length > 0) {
                        setSelectedKey((prev) => (prev === cat.key ? null : cat.key));
                      }
                    }}
                    style={{
                      width: `${widthPct}%`,
                      minWidth: widthPct > 0.2 ? "2px" : "1px",
                      height: "100%",
                      background: categoryColor(cat.key),
                      opacity: selectedKey && !isActive ? 0.45 : 1,
                      cursor: cat.items && cat.items.length > 0 ? "pointer" : "default",
                      transition: "opacity 120ms ease",
                    }}
                  />
                );
              })}

              {showCompactLine ? (
                <>
                  <div
                    aria-hidden="true"
                    style={{
                      position: "absolute",
                      top: 0,
                      bottom: 0,
                      left: `${compactLeftPct}%`,
                      right: 0,
                      background:
                        "repeating-linear-gradient(-45deg, rgba(245, 158, 11, 0.18) 0 4px, transparent 4px 8px)",
                      pointerEvents: "none",
                    }}
                  />
                  <div
                    role="note"
                    aria-label={t("sessionStatus.breakdownAutoCompact")}
                    onMouseEnter={() => setHoverCompact(true)}
                    onMouseLeave={() => setHoverCompact(false)}
                    style={{
                      position: "absolute",
                      top: 0,
                      bottom: 0,
                      left: `${compactLeftPct}%`,
                      width: "2px",
                      background: "#d97706",
                      boxShadow: "0 0 0 1px rgba(217, 119, 6, 0.25)",
                      cursor: "help",
                    }}
                  />
                </>
              ) : null}
            </div>

            {showCompactLine && hoverCompact ? (
              <div
                style={{
                  position: "absolute",
                  right: 0,
                  bottom: "calc(100% + 8px)",
                  padding: "8px 10px",
                  borderRadius: "10px",
                  border: "1px solid var(--panel-border)",
                  background: "var(--menu-bg)",
                  boxShadow: "0 10px 28px rgba(15, 23, 42, 0.18)",
                  fontSize: "11.5px",
                  lineHeight: 1.45,
                  zIndex: 5,
                  maxWidth: "260px",
                  pointerEvents: "none",
                }}
              >
                <div style={{ fontWeight: 700, color: "var(--text-primary)" }}>
                  {t("sessionStatus.breakdownAutoCompact")}
                </div>
                <div style={{ color: "var(--text-secondary)", marginTop: "2px" }}>
                  {t("sessionStatus.breakdownAutoCompactDesc", {
                    tokens: formatBreakdownTokens(autoCompactThreshold),
                    percent: compactWindowPct,
                  })}
                </div>
              </div>
            ) : null}

            {showCompactLine ? (
              <div
                style={{
                  marginTop: "6px",
                  display: "flex",
                  alignItems: "center",
                  justifyContent: "flex-end",
                  gap: "6px",
                  fontSize: "11px",
                  color: "var(--text-secondary)",
                  fontVariantNumeric: "tabular-nums",
                }}
              >
                <span
                  aria-hidden="true"
                  style={{
                    width: "8px",
                    height: "8px",
                    borderRadius: "2px",
                    background: "#d97706",
                    flexShrink: 0,
                  }}
                />
                <span>
                  {`${t("sessionStatus.breakdownAutoCompact")}: ${t("sessionStatus.breakdownAutoCompactDesc", {
                    tokens: formatBreakdownTokens(autoCompactThreshold),
                    percent: compactWindowPct,
                  })}`}
                </span>
              </div>
            ) : null}
          </div>

          {/* Category Grid */}
          <div
            style={{
              display: "grid",
              gridTemplateColumns: "repeat(auto-fit, minmax(220px, 1fr))",
              gap: "6px 14px",
            }}
          >
            {categories.map((cat) => {
              const color = categoryColor(cat.key);
              const label = getCategoryLabel(cat.key);
              const sharePct = Math.round((cat.tokens / usedDenom) * 100);
              const expandable = (cat.items?.length || 0) > 0;
              const isSelected = selectedKey === cat.key;
              return (
                <button
                  key={cat.key}
                  type="button"
                  className="mindfs-context-cat-btn"
                  disabled={!expandable}
                  aria-expanded={expandable ? isSelected : undefined}
                  onClick={() => {
                    if (!expandable) return;
                    setSelectedKey((prev) => (prev === cat.key ? null : cat.key));
                  }}
                  title={`${label}: ${formatNumber(cat.tokens)} tokens (${sharePct}%)`}
                  style={{
                    display: "flex",
                    alignItems: "center",
                    justifyContent: "space-between",
                    gap: "8px",
                    width: "100%",
                    padding: "6px 8px",
                    borderRadius: "8px",
                    border: isSelected
                      ? `1px solid color-mix(in srgb, ${color} 55%, var(--border-color))`
                      : "1px solid transparent",
                    background: isSelected
                      ? `color-mix(in srgb, ${color} 10%, transparent)`
                      : "transparent",
                    color: "var(--text-primary)",
                    cursor: expandable ? "pointer" : "default",
                    textAlign: "left",
                    fontSize: "12.5px",
                  }}
                >
                  <span style={{ display: "inline-flex", alignItems: "center", gap: "7px", minWidth: 0 }}>
                    <span
                      aria-hidden="true"
                      style={{
                        width: "8px",
                        height: "8px",
                        borderRadius: "2.5px",
                        background: color,
                        flexShrink: 0,
                      }}
                    />
                    <span style={{ fontWeight: 600, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>
                      {label}
                    </span>
                    {expandable ? (
                      <span
                        aria-hidden="true"
                        style={{
                          fontSize: "10px",
                          color: "var(--text-secondary)",
                          transform: isSelected ? "rotate(90deg)" : "none",
                          transition: "transform 120ms ease",
                          display: "inline-block",
                        }}
                      >
                        ▸
                      </span>
                    ) : null}
                  </span>
                  <span
                    style={{
                      display: "inline-flex",
                      alignItems: "baseline",
                      gap: "6px",
                      flexShrink: 0,
                      fontVariantNumeric: "tabular-nums",
                      whiteSpace: "nowrap",
                    }}
                  >
                    <span style={{ fontWeight: 700, color: "var(--text-primary)" }}>
                      {formatBreakdownTokens(cat.tokens)}
                    </span>
                    <span style={{ fontSize: "11.5px", color: "var(--text-secondary)", minWidth: "28px", textAlign: "right" }}>
                      {`${sharePct}%`}
                    </span>
                  </span>
                </button>
              );
            })}
          </div>

          {/* Expandable 2nd-level Detail Panel */}
          {selectedCategory && selectedCategory.items && selectedCategory.items.length > 0 ? (
            <div
              data-mindfs-context-breakdown-details={selectedCategory.key}
              style={{
                borderRadius: "12px",
                border: "1px solid var(--border-color)",
                background: "var(--content-bg)",
                padding: "12px 14px",
                display: "flex",
                flexDirection: "column",
                gap: "10px",
              }}
            >
              <div
                style={{
                  display: "flex",
                  alignItems: "center",
                  justifyContent: "space-between",
                  gap: "8px",
                }}
              >
                <div style={{ display: "inline-flex", alignItems: "center", gap: "7px", fontSize: "12px", fontWeight: 700 }}>
                  <span
                    aria-hidden="true"
                    style={{
                      width: "8px",
                      height: "8px",
                      borderRadius: "2.5px",
                      background: categoryColor(selectedCategory.key),
                    }}
                  />
                  <span>
                    {t("sessionStatus.breakdownDetailTitle", {
                      category: getCategoryLabel(selectedCategory.key),
                    })}
                  </span>
                </div>
                <span style={{ fontSize: "11.5px", fontWeight: 650, color: "var(--text-secondary)", fontVariantNumeric: "tabular-nums" }}>
                  {`${formatNumber(selectedCategory.tokens)} tokens`}
                </span>
              </div>
              <BreakdownItemList
                items={selectedCategory.items}
                categoryTokens={selectedCategory.tokens}
                color={categoryColor(selectedCategory.key)}
              />
            </div>
          ) : hasAnyDetails ? (
            <div style={{ fontSize: "11.5px", color: "var(--text-secondary)", opacity: 0.8 }}>
              {t("sessionStatus.breakdownExpandHint")}
            </div>
          ) : null}
        </div>
      </div>
    </div>,
    document.body,
  );
}
