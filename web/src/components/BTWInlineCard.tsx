import React from "react";
import { useI18n } from "../i18n";
import type { BTWSessionListItem } from "../services/btw";

type BTWInlineCardProps = {
  item: BTWSessionListItem;
  onExpand: (sessionKey: string) => void;
  onOpenSession?: (sessionKey: string) => void;
  onMergeToMain?: (sessionKey: string) => void;
  onDelete?: (sessionKey: string) => void;
};

export function BTWInlineCard({
  item,
  onExpand,
  onOpenSession,
  onMergeToMain,
  onDelete,
}: BTWInlineCardProps) {
  const { t } = useI18n();
  const sessionKey = item.session.key || item.session.session_key || "";
  const isPending = !!item.pending || !!item.session.pending;
  const questionSummary = (item.last_question || item.session.name || "").trim();
  const answerPreview = (item.last_answer || "").trim();

  return (
    <div
      data-btw-inline-card="1"
      data-btw-session-key={sessionKey}
      style={{
        marginTop: "8px",
        borderRadius: "10px",
        border: "1px solid rgba(124, 58, 237, 0.24)",
        borderLeft: "3px solid rgba(124, 58, 237, 0.72)",
        background: "color-mix(in srgb, #7c3aed 5%, var(--panel-bg))",
        padding: "8px 10px",
        display: "flex",
        flexDirection: "column",
        gap: "5px",
        maxWidth: "100%",
        boxSizing: "border-box",
      }}
    >
      <div
        style={{
          display: "flex",
          alignItems: "center",
          justifyContent: "space-between",
          gap: "8px",
          minWidth: 0,
          flexWrap: "wrap",
        }}
      >
        <button
          type="button"
          onClick={() => onExpand(sessionKey)}
          style={{
            display: "inline-flex",
            alignItems: "center",
            gap: "6px",
            minWidth: 0,
            flex: "1 1 180px",
            border: "none",
            background: "transparent",
            padding: 0,
            color: "var(--text-primary)",
            textAlign: "left",
            cursor: "pointer",
          }}
        >
          <span
            style={{
              display: "inline-flex",
              alignItems: "center",
              height: "18px",
              padding: "0 6px",
              borderRadius: "999px",
              background: "rgba(124, 58, 237, 0.14)",
              color: "#7c3aed",
              fontSize: "10px",
              fontWeight: 700,
              flexShrink: 0,
            }}
          >
            {t("btw.badge")}
          </span>
          <span
            style={{
              fontSize: "12.5px",
              fontWeight: 600,
              color: "var(--text-primary)",
              overflow: "hidden",
              textOverflow: "ellipsis",
              whiteSpace: "nowrap",
              minWidth: 0,
            }}
            title={questionSummary}
          >
            {questionSummary || t("btw.drawerTitle")}
          </span>
          <span
            style={{
              display: "inline-flex",
              alignItems: "center",
              gap: "4px",
              fontSize: "11px",
              color: isPending ? "#7c3aed" : "var(--text-secondary)",
              flexShrink: 0,
            }}
          >
            {isPending ? (
              <>
                <span
                  aria-hidden="true"
                  style={{
                    width: "6px",
                    height: "6px",
                    borderRadius: "50%",
                    background: "#7c3aed",
                    display: "inline-block",
                  }}
                />
                {t("btw.generating")}
              </>
            ) : (
              t("btw.completed")
            )}
          </span>
        </button>

        <div
          style={{
            display: "inline-flex",
            alignItems: "center",
            gap: "4px",
            flexShrink: 0,
          }}
        >
          <button
            type="button"
            onClick={() => onExpand(sessionKey)}
            style={{
              height: "22px",
              padding: "0 7px",
              borderRadius: "6px",
              border: "1px solid rgba(124, 58, 237, 0.25)",
              background: "transparent",
              color: "#7c3aed",
              fontSize: "11px",
              fontWeight: 600,
              cursor: "pointer",
            }}
          >
            {t("btw.expand")}
          </button>
          {onOpenSession ? (
            <button
              type="button"
              onClick={() => onOpenSession(sessionKey)}
              title={t("btw.openSession")}
              style={{
                height: "22px",
                padding: "0 7px",
                borderRadius: "6px",
                border: "1px solid var(--border-color)",
                background: "transparent",
                color: "var(--text-secondary)",
                fontSize: "11px",
                cursor: "pointer",
              }}
            >
              {t("btw.openSession")}
            </button>
          ) : null}
          {onMergeToMain ? (
            <button
              type="button"
              disabled={isPending}
              onClick={() => onMergeToMain(sessionKey)}
              title={isPending ? t("btw.mergeBusy") : t("btw.mergeToMain")}
              style={{
                height: "22px",
                padding: "0 7px",
                borderRadius: "6px",
                border: "1px solid var(--border-color)",
                background: "transparent",
                color: "var(--text-secondary)",
                fontSize: "11px",
                cursor: isPending ? "not-allowed" : "pointer",
                opacity: isPending ? 0.45 : 1,
              }}
            >
              {t("btw.mergeToMain")}
            </button>
          ) : null}
          {onDelete ? (
            <button
              type="button"
              onClick={() => onDelete(sessionKey)}
              aria-label={t("btw.delete")}
              title={t("btw.delete")}
              style={{
                width: "22px",
                height: "22px",
                padding: 0,
                borderRadius: "6px",
                border: "none",
                background: "transparent",
                color: "var(--text-secondary)",
                display: "inline-flex",
                alignItems: "center",
                justifyContent: "center",
                cursor: "pointer",
              }}
            >
              <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <polyline points="3 6 5 6 21 6" />
                <path d="M19 6l-1 14H6L5 6" />
                <path d="M10 11v6" />
                <path d="M14 11v6" />
                <path d="M9 6V4h6v2" />
              </svg>
            </button>
          ) : null}
        </div>
      </div>

      {answerPreview ? (
        <div
          role="button"
          tabIndex={0}
          onClick={() => onExpand(sessionKey)}
          onKeyDown={(event) => {
            if (event.key === "Enter" || event.key === " ") {
              event.preventDefault();
              onExpand(sessionKey);
            }
          }}
          style={{
            fontSize: "12px",
            lineHeight: 1.45,
            color: "var(--text-secondary)",
            display: "-webkit-box",
            WebkitLineClamp: 2,
            WebkitBoxOrient: "vertical",
            overflow: "hidden",
            cursor: "pointer",
            wordBreak: "break-word",
          }}
        >
          {answerPreview}
        </div>
      ) : null}
    </div>
  );
}
