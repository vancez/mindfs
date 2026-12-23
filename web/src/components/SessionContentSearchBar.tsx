import React, { useEffect } from "react";
import { useI18n } from "../i18n";

type Props = {
  query: string;
  onQueryChange: (value: string) => void;
  activeIndex: number;
  totalMatches: number;
  onPrevious: () => void;
  onNext: () => void;
  onClose: () => void;
  inputRef: React.RefObject<HTMLInputElement | null>;
};

const iconButtonStyle: React.CSSProperties = {
  width: "28px",
  height: "28px",
  borderRadius: "8px",
  border: "none",
  background: "transparent",
  color: "var(--text-secondary)",
  display: "inline-flex",
  alignItems: "center",
  justifyContent: "center",
  cursor: "pointer",
  flexShrink: 0,
  padding: 0,
  outline: "none",
};

export function SessionContentSearchBar({
  query,
  onQueryChange,
  activeIndex,
  totalMatches,
  onPrevious,
  onNext,
  onClose,
  inputRef,
}: Props) {
  const { t } = useI18n();
  const trimmedQuery = query.trim();
  const hasMatches = totalMatches > 0;
  const displayIndex = hasMatches
    ? Math.min(Math.max(activeIndex, 0), totalMatches - 1) + 1
    : 0;

  useEffect(() => {
    const input = inputRef.current;
    if (!input) return;
    input.focus();
    input.select();
  }, [inputRef]);

  return (
    <div
      data-mindfs-session-search="1"
      style={{
        display: "flex",
        alignItems: "center",
        gap: "6px",
        padding: "6px 10px 6px 16px",
        borderBottom: "1px solid var(--border-color)",
        background: "var(--mindfs-topbar-bg, transparent)",
        flexShrink: 0,
        zIndex: 9,
        boxSizing: "border-box",
      }}
    >
      <div
        style={{
          flex: "1 1 auto",
          minWidth: 0,
          display: "flex",
          alignItems: "center",
          gap: "6px",
          height: "30px",
          padding: "0 8px",
          borderRadius: "8px",
          border: "1px solid var(--border-color)",
          background: "var(--content-bg)",
          boxSizing: "border-box",
        }}
      >
        <svg
          width="14"
          height="14"
          viewBox="0 0 24 24"
          fill="none"
          stroke="currentColor"
          strokeWidth="2"
          strokeLinecap="round"
          strokeLinejoin="round"
          aria-hidden="true"
          style={{ flexShrink: 0, color: "var(--text-secondary)" }}
        >
          <circle cx="11" cy="11" r="7" />
          <path d="m20 20-3.2-3.2" />
        </svg>
        <input
          ref={inputRef}
          data-mindfs-session-search-input="1"
          type="text"
          value={query}
          onChange={(event) => onQueryChange(event.target.value)}
          onKeyDown={(event) => {
            if (event.nativeEvent.isComposing || event.nativeEvent.keyCode === 229) {
              return;
            }
            if (event.key === "Enter") {
              event.preventDefault();
              if (!hasMatches) return;
              if (event.shiftKey) onPrevious();
              else onNext();
            } else if (event.key === "Escape") {
              event.preventDefault();
              event.stopPropagation();
              onClose();
            }
          }}
          placeholder={t("session.searchPlaceholder")}
          aria-label={t("session.searchPlaceholder")}
          autoComplete="off"
          autoCorrect="off"
          spellCheck={false}
          style={{
            flex: "1 1 auto",
            minWidth: 0,
            border: "none",
            outline: "none",
            background: "transparent",
            color: "var(--text-primary)",
            fontSize: "13px",
            fontFamily: "inherit",
            padding: 0,
          }}
        />
        {trimmedQuery ? (
          <span
            data-mindfs-session-search-count="1"
            aria-live="polite"
            style={{
              flexShrink: 0,
              fontSize: "12px",
              lineHeight: "18px",
              color: hasMatches ? "var(--text-secondary)" : "#dc2626",
              whiteSpace: "nowrap",
              fontVariantNumeric: "tabular-nums",
            }}
          >
            {hasMatches
              ? `${displayIndex}/${totalMatches}`
              : t("session.searchNoMatches")}
          </span>
        ) : null}
      </div>
      <button
        type="button"
        data-mindfs-session-search-prev="1"
        onClick={onPrevious}
        disabled={!hasMatches}
        aria-label={t("session.searchPrevious")}
        title={t("session.searchPrevious")}
        style={{ ...iconButtonStyle, opacity: hasMatches ? 1 : 0.35 }}
      >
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
        >
          <path d="m18 15-6-6-6 6" />
        </svg>
      </button>
      <button
        type="button"
        data-mindfs-session-search-next="1"
        onClick={onNext}
        disabled={!hasMatches}
        aria-label={t("session.searchNext")}
        title={t("session.searchNext")}
        style={{ ...iconButtonStyle, opacity: hasMatches ? 1 : 0.35 }}
      >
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
        >
          <path d="m6 9 6 6 6-6" />
        </svg>
      </button>
      <button
        type="button"
        data-mindfs-session-search-close="1"
        onClick={onClose}
        aria-label={t("session.closeSearch")}
        title={t("session.closeSearch")}
        style={iconButtonStyle}
      >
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
        >
          <path d="M18 6 6 18M6 6l12 12" />
        </svg>
      </button>
    </div>
  );
}
