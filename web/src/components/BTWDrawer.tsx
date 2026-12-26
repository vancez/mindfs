import React, { useEffect, useRef, useState } from "react";
import { useI18n } from "../i18n";
import { useSessionStream } from "../hooks/useSessionStream";
import type { Session } from "../services/session";
import { parseBTWSource, type BTWSessionListItem } from "../services/btw";
import { MarkdownViewer } from "./MarkdownViewer";

const BTW_DRAWER_DEFAULT_WIDTH = 460;
const BTW_DRAWER_MIN_WIDTH = 320;
const BTW_DRAWER_MAX_WIDTH = 960;
const BTW_DRAWER_MAX_VIEWPORT_MARGIN = 120;
const BTW_DRAWER_WIDTH_STORAGE_KEY = "mindfs-btw-drawer-width";
const BTW_DRAWER_MOBILE_BREAKPOINT = 768;

function clampBTWDrawerWidth(width: number): number {
  const safe = Number.isFinite(width) ? width : BTW_DRAWER_DEFAULT_WIDTH;
  const viewportMax =
    typeof window === "undefined"
      ? BTW_DRAWER_MAX_WIDTH
      : Math.max(
          BTW_DRAWER_MIN_WIDTH,
          window.innerWidth - BTW_DRAWER_MAX_VIEWPORT_MARGIN,
        );
  const max = Math.min(BTW_DRAWER_MAX_WIDTH, viewportMax);
  return Math.round(Math.max(BTW_DRAWER_MIN_WIDTH, Math.min(safe, max)));
}

function readStoredBTWDrawerWidth(): number {
  if (typeof window === "undefined") return BTW_DRAWER_DEFAULT_WIDTH;
  try {
    const raw = window.localStorage.getItem(BTW_DRAWER_WIDTH_STORAGE_KEY);
    if (!raw) return BTW_DRAWER_DEFAULT_WIDTH;
    const parsed = Number(raw);
    return Number.isFinite(parsed) ? parsed : BTW_DRAWER_DEFAULT_WIDTH;
  } catch {
    return BTW_DRAWER_DEFAULT_WIDTH;
  }
}

function writeStoredBTWDrawerWidth(width: number): void {
  if (typeof window === "undefined") return;
  try {
    window.localStorage.setItem(
      BTW_DRAWER_WIDTH_STORAGE_KEY,
      String(Math.round(width)),
    );
  } catch {
    // Storage may be unavailable; resizing still works for the current session.
  }
}

type BTWDrawerProps = {
  open: boolean;
  rootId?: string | null;
  session: Session | null;
  btwItem?: BTWSessionListItem | null;
  onClose: () => void;
  onSendFollowUp: (sessionKey: string, question: string) => boolean | void | Promise<boolean | void>;
  onDetach: (sessionKey: string) => Promise<void> | void;
  onMergeToMain: (sessionKey: string) => Promise<void> | void;
  onDelete: (sessionKey: string) => Promise<void> | void;
  onOpenAsSession?: (sessionKey: string) => void;
  onFileClick?: (path: string) => void;
};

export function BTWDrawer({
  open,
  rootId,
  session,
  btwItem,
  onClose,
  onSendFollowUp,
  onDetach,
  onMergeToMain,
  onDelete,
  onOpenAsSession,
  onFileClick,
}: BTWDrawerProps) {
  const { t } = useI18n();
  const [followUp, setFollowUp] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const [merging, setMerging] = useState(false);
  const [detaching, setDetaching] = useState(false);
  const scrollRef = useRef<HTMLDivElement | null>(null);
  const isComposingRef = useRef(false);
  const [drawerWidth, setDrawerWidth] = useState<number>(() =>
    clampBTWDrawerWidth(readStoredBTWDrawerWidth()),
  );
  const drawerWidthRef = useRef(drawerWidth);
  drawerWidthRef.current = drawerWidth;
  const [resizing, setResizing] = useState(false);
  const [isMobileViewport, setIsMobileViewport] = useState<boolean>(
    () =>
      typeof window !== "undefined" &&
      window.innerWidth < BTW_DRAWER_MOBILE_BREAKPOINT,
  );

  const sessionKey = session?.key || btwItem?.session?.key || "";
  const isPending = !!session?.pending || !!btwItem?.pending;
  const btwSource =
    btwItem?.btw ||
    parseBTWSource(session?.source || btwItem?.session?.source, session?.source_type || btwItem?.session?.source_type);
  const anchorQuote = btwSource?.anchor?.quote || "";

  const { timeline, isStreaming } = useSessionStream(
    open ? sessionKey || null : null,
    session?.exchanges || [],
    session?.exchange_aux || {},
    session?.context_window,
    isPending,
  );
  const busy = isPending || isStreaming;

  useEffect(() => {
    if (!open) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape" && !event.defaultPrevented) {
        onClose();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [open, onClose]);

  useEffect(() => {
    const onViewportResize = () => {
      setIsMobileViewport(window.innerWidth < BTW_DRAWER_MOBILE_BREAKPOINT);
      setDrawerWidth((prev) => clampBTWDrawerWidth(prev));
    };
    window.addEventListener("resize", onViewportResize);
    return () => window.removeEventListener("resize", onViewportResize);
  }, []);

  useEffect(() => {
    if (!resizing) return;
    const { body } = document;
    const previousCursor = body.style.cursor;
    const previousUserSelect = body.style.userSelect;
    body.style.cursor = "col-resize";
    body.style.userSelect = "none";
    return () => {
      body.style.cursor = previousCursor;
      body.style.userSelect = previousUserSelect;
    };
  }, [resizing]);

  useEffect(() => {
    if (!open) return;
    const node = scrollRef.current;
    if (!node) return;
    node.scrollTop = node.scrollHeight;
  }, [open, timeline.length, isStreaming]);

  useEffect(() => {
    setFollowUp("");
  }, [sessionKey]);

  if (!open || !sessionKey) {
    return null;
  }

  const handleResizePointerDown = (event: React.PointerEvent<HTMLDivElement>) => {
    if (isMobileViewport || event.button !== 0) return;
    event.preventDefault();
    event.stopPropagation();
    const startX = event.clientX;
    const startWidth = drawerWidthRef.current;
    setResizing(true);
    const onMove = (moveEvent: PointerEvent) => {
      const next = clampBTWDrawerWidth(startWidth - (moveEvent.clientX - startX));
      drawerWidthRef.current = next;
      setDrawerWidth(next);
    };
    const onEnd = () => {
      window.removeEventListener("pointermove", onMove);
      window.removeEventListener("pointerup", onEnd);
      window.removeEventListener("pointercancel", onEnd);
      setResizing(false);
      writeStoredBTWDrawerWidth(drawerWidthRef.current);
    };
    window.addEventListener("pointermove", onMove);
    window.addEventListener("pointerup", onEnd);
    window.addEventListener("pointercancel", onEnd);
  };

  const resetDrawerWidth = () => {
    const next = clampBTWDrawerWidth(BTW_DRAWER_DEFAULT_WIDTH);
    drawerWidthRef.current = next;
    setDrawerWidth(next);
    writeStoredBTWDrawerWidth(next);
  };

  const handleFollowUpSubmit = async () => {
    const trimmed = followUp.trim();
    if (!trimmed || submitting || busy) return;
    setSubmitting(true);
    try {
      const ok = await onSendFollowUp(sessionKey, trimmed);
      if (ok !== false) {
        setFollowUp("");
      }
    } catch {
      // Keep draft intact if follow-up failed.
    } finally {
      setSubmitting(false);
    }
  };

  const handleMergeClick = async () => {
    if (busy || merging) return;
    setMerging(true);
    try {
      await onMergeToMain(sessionKey);
    } finally {
      setMerging(false);
    }
  };

  const handleDetachClick = async () => {
    if (busy || detaching) return;
    setDetaching(true);
    try {
      await onDetach(sessionKey);
    } finally {
      setDetaching(false);
    }
  };

  return (
    <>
      <div
        data-btw-drawer-backdrop="1"
        aria-hidden="true"
        onClick={onClose}
        style={{
          position: "fixed",
          inset: 0,
          background: "transparent",
          zIndex: 59,
        }}
      />
      <div
        data-btw-drawer="1"
        data-btw-session-key={sessionKey}
        role="dialog"
        aria-label={t("btw.drawerTitle")}
        style={{
          position: "fixed",
          top: 0,
          right: 0,
          bottom: 0,
          width: `${drawerWidth}px`,
          maxWidth: "100vw",
          background: "var(--menu-bg)",
          borderLeft: "1px solid var(--border-color)",
          boxShadow: "-12px 0 36px rgba(15, 23, 42, 0.16)",
          zIndex: 60,
          display: "flex",
          flexDirection: "column",
          minHeight: 0,
        }}
      >
        {!isMobileViewport ? (
          <div
            data-btw-drawer-resize="1"
            role="separator"
            aria-orientation="vertical"
            aria-label={t("sidebar.resizeHint")}
            title={t("sidebar.resizeHint")}
            onPointerDown={handleResizePointerDown}
            onDoubleClick={resetDrawerWidth}
            style={{
              position: "absolute",
              left: "-4px",
              top: 0,
              bottom: 0,
              width: "8px",
              cursor: "col-resize",
              touchAction: "none",
              zIndex: 2,
            }}
          />
        ) : null}
      <div
        style={{
          padding: "12px 14px",
          borderBottom: "1px solid var(--border-color)",
          display: "flex",
          flexDirection: "column",
          gap: "8px",
          flexShrink: 0,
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
          <div style={{ display: "inline-flex", alignItems: "center", gap: "7px", minWidth: 0 }}>
            <span
              style={{
                display: "inline-flex",
                alignItems: "center",
                height: "20px",
                padding: "0 7px",
                borderRadius: "999px",
                background: "rgba(124, 58, 237, 0.14)",
                color: "#7c3aed",
                fontSize: "11px",
                fontWeight: 700,
                flexShrink: 0,
              }}
            >
              {t("btw.badge")}
            </span>
            <span
              style={{
                fontSize: "14px",
                fontWeight: 700,
                color: "var(--text-primary)",
                overflow: "hidden",
                textOverflow: "ellipsis",
                whiteSpace: "nowrap",
              }}
            >
              {session?.name || btwItem?.last_question || t("btw.drawerTitle")}
            </span>
            <span
              style={{
                fontSize: "11px",
                color: busy ? "#7c3aed" : "var(--text-secondary)",
                flexShrink: 0,
              }}
            >
              {busy ? t("btw.generating") : t("btw.completed")}
            </span>
          </div>
          <button
            type="button"
            onClick={onClose}
            aria-label={t("common.close")}
            title={t("common.close")}
            style={{
              width: "28px",
              height: "28px",
              borderRadius: "7px",
              border: "none",
              background: "transparent",
              color: "var(--text-secondary)",
              display: "inline-flex",
              alignItems: "center",
              justifyContent: "center",
              cursor: "pointer",
              fontSize: "18px",
              lineHeight: 1,
              flexShrink: 0,
            }}
          >
            ×
          </button>
        </div>

        <div style={{ display: "flex", alignItems: "center", flexWrap: "wrap", gap: "6px" }}>
          <button
            type="button"
            disabled={busy || merging}
            onClick={() => void handleMergeClick()}
            title={busy ? t("btw.mergeBusy") : t("btw.mergeToMain")}
            style={{
              height: "26px",
              padding: "0 9px",
              borderRadius: "7px",
              border: "1px solid rgba(124, 58, 237, 0.32)",
              background: "rgba(124, 58, 237, 0.10)",
              color: "#7c3aed",
              fontSize: "12px",
              fontWeight: 600,
              cursor: busy || merging ? "not-allowed" : "pointer",
              opacity: busy || merging ? 0.45 : 1,
            }}
          >
            {t("btw.mergeToMain")}
          </button>
          <button
            type="button"
            disabled={busy || detaching}
            onClick={() => void handleDetachClick()}
            title={busy ? t("btw.mergeBusy") : t("btw.detach")}
            style={{
              height: "26px",
              padding: "0 9px",
              borderRadius: "7px",
              border: "1px solid var(--border-color)",
              background: "transparent",
              color: "var(--text-primary)",
              fontSize: "12px",
              cursor: busy || detaching ? "not-allowed" : "pointer",
              opacity: busy || detaching ? 0.45 : 1,
            }}
          >
            {t("btw.detach")}
          </button>
          {onOpenAsSession ? (
            <button
              type="button"
              onClick={() => onOpenAsSession(sessionKey)}
              style={{
                height: "26px",
                padding: "0 9px",
                borderRadius: "7px",
                border: "1px solid var(--border-color)",
                background: "transparent",
                color: "var(--text-secondary)",
                fontSize: "12px",
                cursor: "pointer",
              }}
            >
              {t("btw.openSession")}
            </button>
          ) : null}
          <button
            type="button"
            onClick={() => void onDelete(sessionKey)}
            style={{
              height: "26px",
              padding: "0 9px",
              borderRadius: "7px",
              border: "1px solid rgba(220, 38, 38, 0.25)",
              background: "transparent",
              color: "#dc2626",
              fontSize: "12px",
              cursor: "pointer",
              marginLeft: "auto",
            }}
          >
            {t("btw.delete")}
          </button>
        </div>

        {anchorQuote ? (
          <div
            style={{
              padding: "6px 8px",
              borderRadius: "7px",
              background: "rgba(124, 58, 237, 0.06)",
              borderLeft: "2px solid rgba(124, 58, 237, 0.45)",
              fontSize: "11.5px",
              color: "var(--text-secondary)",
              lineHeight: 1.4,
              maxHeight: "54px",
              overflow: "hidden",
            }}
          >
            <strong style={{ color: "var(--text-primary)", marginRight: "4px" }}>
              {t("btw.anchorQuote")}:
            </strong>
            {anchorQuote}
          </div>
        ) : null}
      </div>

      <div
        ref={scrollRef}
        style={{
          flex: 1,
          minHeight: 0,
          overflowY: "auto",
          padding: "14px",
          display: "flex",
          flexDirection: "column",
          gap: "12px",
        }}
      >
        {timeline.length === 0 ? (
          <div style={{ fontSize: "13px", color: "var(--text-secondary)", padding: "8px 0" }}>
            {busy ? t("btw.generating") : btwItem?.last_question || t("btw.noQuestionYet")}
          </div>
        ) : (
          timeline.map((item) => {
            if (item.type === "user_text") {
              return (
                <div
                  key={item.id}
                  style={{
                    alignSelf: "flex-end",
                    maxWidth: "88%",
                    padding: "8px 12px",
                    borderRadius: "14px 14px 4px 14px",
                    background: "rgba(124, 58, 237, 0.12)",
                    color: "var(--text-primary)",
                    fontSize: "13.5px",
                    lineHeight: 1.55,
                    whiteSpace: "pre-wrap",
                    wordBreak: "break-word",
                  }}
                >
                  {item.content}
                </div>
              );
            }
            if (item.type === "assistant_text") {
              return (
                <div
                  key={item.id}
                  style={{
                    alignSelf: "stretch",
                    fontSize: "14px",
                    lineHeight: 1.65,
                    color: "var(--text-primary)",
                    minWidth: 0,
                  }}
                >
                  <MarkdownViewer
                    content={item.content || ""}
                    root={rootId || undefined}
                    onFileClick={onFileClick}
                  />
                </div>
              );
            }
            if (item.type === "tool") {
              return (
                <div
                  key={item.id}
                  style={{
                    fontSize: "11.5px",
                    color: "var(--text-secondary)",
                    padding: "4px 8px",
                    borderRadius: "6px",
                    background: "var(--panel-bg)",
                    border: "1px solid var(--border-color)",
                  }}
                >
                  {item.toolCall.title || item.toolCall.kind || "tool"}
                </div>
              );
            }
            return null;
          })
        )}
        {busy ? (
          <div style={{ fontSize: "12px", color: "#7c3aed", fontWeight: 500 }}>
            {t("btw.generating")}
          </div>
        ) : null}
      </div>

      <div
        style={{
          padding: "10px 12px",
          borderTop: "1px solid var(--border-color)",
          display: "flex",
          alignItems: "flex-end",
          gap: "8px",
          flexShrink: 0,
          background: "transparent",
        }}
      >
        <textarea
          value={followUp}
          onChange={(event) => setFollowUp(event.currentTarget.value)}
          onCompositionStart={() => {
            isComposingRef.current = true;
          }}
          onCompositionEnd={() => {
            isComposingRef.current = false;
          }}
          onKeyDown={(event) => {
            if (
              event.key === "Enter" &&
              !event.shiftKey &&
              !isComposingRef.current &&
              !event.nativeEvent.isComposing
            ) {
              event.preventDefault();
              void handleFollowUpSubmit();
            }
          }}
          placeholder={t("btw.followUpPlaceholder")}
          disabled={submitting || busy}
          rows={2}
          style={{
            flex: 1,
            minWidth: 0,
            resize: "none",
            borderRadius: "10px",
            border: "1px solid var(--panel-border)",
            background: "var(--panel-bg)",
            color: "var(--text-primary)",
            padding: "8px 10px",
            fontSize: "13px",
            lineHeight: 1.45,
            outline: "none",
            fontFamily: "inherit",
          }}
        />
        <button
          type="button"
          disabled={!followUp.trim() || submitting || busy}
          onClick={() => void handleFollowUpSubmit()}
          aria-label={t("btw.sendFollowUp")}
          title={t("btw.sendFollowUp")}
          style={{
            height: "36px",
            padding: "0 12px",
            borderRadius: "9px",
            border: "none",
            background: followUp.trim() && !submitting && !busy ? "#7c3aed" : "var(--panel-bg)",
            color: followUp.trim() && !submitting && !busy ? "#fff" : "var(--text-secondary)",
            fontSize: "12.5px",
            fontWeight: 600,
            cursor: !followUp.trim() || submitting || busy ? "not-allowed" : "pointer",
            flexShrink: 0,
          }}
        >
          {t("btw.sendFollowUp")}
        </button>
      </div>
      </div>
    </>
  );
}
