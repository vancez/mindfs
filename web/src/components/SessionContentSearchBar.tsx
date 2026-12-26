import React, { useEffect } from "react";
import { useI18n } from "../i18n";

type Props = {
  query: string;
  onQueryChange: (value: string) => void;
  caseSensitive: boolean;
  onToggleCaseSensitive: () => void;
  wholeWord: boolean;
  onToggleWholeWord: () => void;
  regex: boolean;
  onToggleRegex: () => void;
  regexError?: string | null;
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

function optionToggleStyle(active: boolean): React.CSSProperties {
  return {
    width: "24px",
    height: "22px",
    borderRadius: "5px",
    border: active
      ? "1px solid rgba(59, 130, 246, 0.45)"
      : "1px solid transparent",
    background: active ? "rgba(59, 130, 246, 0.16)" : "transparent",
    color: active ? "var(--accent-color, #2563eb)" : "var(--text-secondary)",
    display: "inline-flex",
    alignItems: "center",
    justifyContent: "center",
    cursor: "pointer",
    flexShrink: 0,
    padding: 0,
    outline: "none",
    fontSize: "11px",
    fontWeight: active ? 700 : 500,
    lineHeight: 1,
    fontFamily:
      'ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, "Liberation Mono", monospace',
  };
}

export function SessionContentSearchBar({
  query,
  onQueryChange,
  caseSensitive,
  onToggleCaseSensitive,
  wholeWord,
  onToggleWholeWord,
  regex,
  onToggleRegex,
  regexError,
  activeIndex,
  totalMatches,
  onPrevious,
  onNext,
  onClose,
  inputRef,
}: Props) {
  const { t } = useI18n();
  const trimmedQuery = query.trim();
  const hasRegexError = Boolean(trimmedQuery && regexError);
  const hasMatches = !hasRegexError && totalMatches > 0;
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
          padding: "0 6px 0 8px",
          borderRadius: "8px",
          border: hasRegexError
            ? "1px solid #dc2626"
            : "1px solid var(--border-color)",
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
            if (event.altKey && !event.ctrlKey && !event.metaKey) {
              const lowerKey = event.key.toLowerCase();
              if (event.code === "KeyC" || lowerKey === "c") {
                event.preventDefault();
                onToggleCaseSensitive();
                return;
              }
              if (event.code === "KeyW" || lowerKey === "w") {
                event.preventDefault();
                onToggleWholeWord();
                return;
              }
              if (event.code === "KeyR" || lowerKey === "r") {
                event.preventDefault();
                onToggleRegex();
                return;
              }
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
          aria-invalid={hasRegexError || undefined}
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
            title={hasRegexError ? regexError || undefined : undefined}
            style={{
              flexShrink: 0,
              fontSize: "12px",
              lineHeight: "18px",
              color: hasMatches ? "var(--text-secondary)" : "#dc2626",
              whiteSpace: "nowrap",
              fontVariantNumeric: "tabular-nums",
            }}
          >
            {hasRegexError
              ? t("session.searchInvalidRegex")
              : hasMatches
                ? `${displayIndex}/${totalMatches}`
                : t("session.searchNoMatches")}
          </span>
        ) : null}
        <div
          style={{
            display: "inline-flex",
            alignItems: "center",
            gap: "2px",
            flexShrink: 0,
          }}
        >
          <button
            type="button"
            data-mindfs-session-search-case="1"
            aria-pressed={caseSensitive}
            aria-label={t("session.searchCaseSensitive")}
            title={t("session.searchCaseSensitive")}
            onMouseDown={(event) => event.preventDefault()}
            onClick={onToggleCaseSensitive}
            style={optionToggleStyle(caseSensitive)}
          >
            Aa
          </button>
          <button
            type="button"
            data-mindfs-session-search-word="1"
            aria-pressed={wholeWord}
            aria-label={t("session.searchWholeWord")}
            title={t("session.searchWholeWord")}
            onMouseDown={(event) => event.preventDefault()}
            onClick={onToggleWholeWord}
            style={optionToggleStyle(wholeWord)}
          >
            <span
              style={{
                display: "inline-flex",
                flexDirection: "column",
                alignItems: "center",
                lineHeight: 1,
                gap: "1px",
              }}
            >
              <span>ab</span>
              <span
                aria-hidden="true"
                style={{
                  width: "14px",
                  height: "3px",
                  borderLeft: "1.25px solid currentColor",
                  borderRight: "1.25px solid currentColor",
                  borderBottom: "1.25px solid currentColor",
                  boxSizing: "border-box",
                }}
              />
            </span>
          </button>
          <button
            type="button"
            data-mindfs-session-search-regex="1"
            aria-pressed={regex}
            aria-label={t("session.searchRegex")}
            title={t("session.searchRegex")}
            onMouseDown={(event) => event.preventDefault()}
            onClick={onToggleRegex}
            style={optionToggleStyle(regex)}
          >
            .*
          </button>
        </div>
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
