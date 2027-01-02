import React, { useEffect, useRef, useState } from "react";
import { useI18n } from "../i18n";
import { copyText } from "../services/clipboard";
import { reportError } from "../services/error";
import { sessionService, type BackgroundTask } from "../services/session";
import { rootBadgeButtonStyle } from "./rootBadgeStyle";
import { MoreMenuButton } from "./FileOperations";
import { WorktreeBadge } from "./WorktreeBadge";
import type { WorktreeBadgeInfo } from "../services/sessionWorktree";

export type SessionHeaderActions = {
  onRenameSession?: (name: string) => boolean | Promise<boolean>;
  onDeleteSession?: () => void;
  onDetachSession?: () => void;
  onHandoffPack?: () => void;
  onScheduledTask?: () => void;
};

type Props = SessionHeaderActions & {
  title: string;
  sessionKey: string;
  rootId?: string | null;
  worktree?: WorktreeBadgeInfo | null;
  pending?: boolean;
  backgroundTasks?: BackgroundTask[];
  chat?: boolean;
  searchOpen?: boolean;
  onSearchToggle?: () => void;
  onRootClick?: (root: string) => void;
  onWorktreeClick?: (worktreePath: string) => void;
};

const itemStyle: React.CSSProperties = { display: "flex", alignItems: "center", gap: 8, width: "100%", padding: "7px 9px", borderRadius: 7, border: 0, background: "transparent", color: "var(--text-primary)", cursor: "pointer", fontSize: 13, textAlign: "left", whiteSpace: "nowrap" };

export function SessionHeader({ title, sessionKey, rootId, worktree, pending, backgroundTasks, chat = true, searchOpen = false, onSearchToggle, onRootClick, onWorktreeClick, onRenameSession, onDeleteSession, onDetachSession, onHandoffPack, onScheduledTask }: Props) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const [renaming, setRenaming] = useState(false);
  const [draft, setDraft] = useState("");
  const [saving, setSaving] = useState(false);
  const [copyingPath, setCopyingPath] = useState(false);
  const [copied, setCopied] = useState(false);
  const menu = useRef<HTMLDivElement>(null);
  const input = useRef<HTMLInputElement>(null);
  const submitting = useRef(false);
  const closingRename = useRef(false);
  const composing = useRef(false);
  const copyInFlight = useRef(false);

  useEffect(() => {
    if (!open) return;
    const outside = (event: PointerEvent) => { if (!menu.current?.contains(event.target as Node)) setOpen(false); };
    const escape = (event: KeyboardEvent) => {
      if (event.key === "Escape" && !event.isComposing && event.keyCode !== 229) { setOpen(false); menu.current?.querySelector("button")?.focus(); }
    };
    document.addEventListener("pointerdown", outside);
    document.addEventListener("keydown", escape);
    return () => { document.removeEventListener("pointerdown", outside); document.removeEventListener("keydown", escape); };
  }, [open]);
  useEffect(() => { if (renaming && !saving) { input.current?.focus(); input.current?.select(); } }, [renaming, saving]);
  useEffect(() => {
    if (!copied) return;
    const timer = window.setTimeout(() => setCopied(false), 1500);
    return () => window.clearTimeout(timer);
  }, [copied]);

  const cancelRename = () => { closingRename.current = true; setRenaming(false); };
  const submitRename = async () => {
    if (submitting.current || closingRename.current || composing.current || !onRenameSession) return;
    const name = draft.trim();
    if (!name || name === title.trim()) { cancelRename(); return; }
    submitting.current = true;
    setSaving(true);
    try {
      if (await onRenameSession(name)) cancelRename();
      else { input.current?.focus(); input.current?.select(); }
    } catch (error) {
      reportError("session.rename_failed", error instanceof Error ? error.message : t("session.renameFailed"));
    } finally { submitting.current = false; setSaving(false); }
  };
  const copy = async (value: string) => {
    setOpen(false);
    try { await copyText(value); setCopied(true); }
    catch (error) { reportError("clipboard.write_failed", error instanceof Error ? error.message : t("session.copyFailed")); }
  };
  const copyPath = async () => {
    if (!rootId || copyInFlight.current) return;
    copyInFlight.current = true;
    setCopyingPath(true);
    try { const { path } = await sessionService.getSessionLogPath(rootId, sessionKey); await copy(path); }
    catch (error) { reportError("clipboard.write_failed", error instanceof Error ? error.message : t("session.copyFailed")); }
    finally { copyInFlight.current = false; setCopyingPath(false); }
  };
  const run = (action: () => void) => { setOpen(false); action(); };
  const icon = (paths: React.ReactNode) => <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true" style={{ flexShrink: 0 }}>{paths}</svg>;

  return <header className="mindfs-topbar" style={{ height: "var(--mindfs-header-height, 44px)", padding: "0 8px 0 16px", borderBottom: "1px solid var(--border-color)", display: "flex", alignItems: "center", gap: 8, background: "var(--mindfs-topbar-bg, transparent)", boxSizing: "border-box", zIndex: 10, flexShrink: 0 }}>
    <h1 style={{ display: "flex", alignItems: "center", gap: 8, fontSize: 14, fontWeight: 600, letterSpacing: "-0.01em", margin: 0, minWidth: 0, flex: "1 1 auto" }}>
      {rootId ? <button type="button" onClick={() => onRootClick?.(rootId)} style={{ ...rootBadgeButtonStyle, flexShrink: 0, cursor: onRootClick ? "pointer" : "default" }}>{rootId}</button> : null}
      {worktree ? <WorktreeBadge badge={worktree} variant="header" onClick={onWorktreeClick ? () => onWorktreeClick(worktree.path) : undefined} /> : null}
      {renaming ? <input ref={input} aria-label={t("sessionList.rename")} value={draft} disabled={saving} onChange={(event) => setDraft(event.target.value)} onCompositionStart={() => { composing.current = true; }} onCompositionEnd={() => { composing.current = false; }}
        onKeyDown={(event) => {
          if (composing.current || event.nativeEvent.isComposing || event.nativeEvent.keyCode === 229) return;
          if (event.key === "Enter") { event.preventDefault(); void submitRename(); }
          if (event.key === "Escape") { event.preventDefault(); cancelRename(); }
        }} onBlur={() => { void submitRename(); }}
        style={{ minWidth: 0, width: "100%", font: "inherit", padding: "3px 8px", border: "1px solid var(--accent-color)", borderRadius: 7, background: "var(--panel-bg)", color: "var(--text-primary)", outline: "none" }} />
        : <span style={{ minWidth: 0, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>{title}</span>}
      {!pending && Array.isArray(backgroundTasks) && backgroundTasks.length > 0 ? (() => {
        const descriptions = backgroundTasks.map((item) => (item?.description || "").trim()).filter(Boolean);
        const label = backgroundTasks.length > 1
          ? t("sessionList.backgroundRunningCount", { count: backgroundTasks.length })
          : t("sessionList.backgroundRunning");
        const tooltip = descriptions.length > 0 ? `${label}: ${descriptions.join(" / ")}` : label;
        return (
          <span
            data-mindfs-header-background="1"
            title={tooltip}
            style={{
              display: "inline-flex",
              alignItems: "center",
              gap: 5,
              flexShrink: 0,
              padding: "1px 8px",
              borderRadius: 999,
              fontSize: 11,
              fontWeight: 600,
              lineHeight: "18px",
              color: "#b45309",
              background: "rgba(245, 158, 11, 0.14)",
              border: "1px solid rgba(217, 119, 6, 0.28)",
              whiteSpace: "nowrap",
            }}
          >
            <span
              style={{
                width: 6,
                height: 6,
                borderRadius: "50%",
                background: "#d97706",
                animation: "pulse 1.6s infinite",
                flexShrink: 0,
              }}
            />
            {label}
          </span>
        );
      })() : null}
    </h1>
    {onSearchToggle ? <button
      type="button"
      className="mindfs-icon-btn"
      data-mindfs-session-search-toggle="1"
      onClick={onSearchToggle}
      aria-label={t(searchOpen ? "session.closeSearch" : "session.search")}
      title={t(searchOpen ? "session.closeSearch" : "session.search")}
      aria-expanded={searchOpen}
      style={{
        width: "30px",
        height: "30px",
        borderRadius: "9px",
        border: "none",
        background: searchOpen ? "var(--accent-soft)" : "transparent",
        color: searchOpen ? "var(--accent-color)" : "var(--text-secondary)",
        display: "inline-flex",
        alignItems: "center",
        justifyContent: "center",
        cursor: "pointer",
        outline: "none",
        flexShrink: 0,
      }}
    >
      <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
        <circle cx="11" cy="11" r="7" />
        <path d="m20 20-3.2-3.2" />
      </svg>
    </button> : null}
    <div ref={menu} style={{ position: "relative", flexShrink: 0, display: "flex", alignItems: "center" }}>
      <MoreMenuButton open={open} label={t("sessionList.menu")} onClick={() => setOpen(!open)} />
      {copied ? <span role="status" style={{ position: "absolute", right: 0, top: "calc(100% + 4px)", whiteSpace: "nowrap", padding: "5px 9px", borderRadius: 8, border: "1px solid var(--menu-border)", background: "var(--menu-bg)", boxShadow: "var(--menu-shadow)", color: "var(--text-primary)", fontSize: 12, fontWeight: 500 }}>{t("session.copied")}</span> : null}
      {open ? <div className="mindfs-popover" style={{ position: "absolute", top: "calc(100% + 6px)", right: 0, minWidth: 180, padding: 6, borderRadius: 14, border: "1px solid var(--menu-border)", background: "var(--menu-bg)", zIndex: 20 }}>
        {onRenameSession ? <button type="button" className="mindfs-menu-item" style={itemStyle} onClick={() => { setOpen(false); closingRename.current = false; composing.current = false; setDraft(title); setRenaming(true); }}>{icon(<><path d="M12 20h9" /><path d="m16.5 3.5 3 3L7 19l-4 1 1-4z" /></>)}{t("sessionList.rename")}</button> : null}
        <button type="button" className="mindfs-menu-item" style={itemStyle} onClick={() => void copy(sessionKey)}>{icon(<><rect x="9" y="9" width="12" height="12" rx="2" /><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1" /></>)}{t("sessionList.copyId")}</button>
        <button type="button" className="mindfs-menu-item" disabled={copyingPath || !rootId || pending} style={{ ...itemStyle, opacity: copyingPath || !rootId || pending ? 0.55 : 1 }} onClick={() => void copyPath()}>{icon(<><path d="M14 2H6v20h14V8zM14 2v6h6M8 13h8M8 17h8" /></>)}{t("sessionList.copyPath")}</button>
        {onHandoffPack ? <button type="button" className="mindfs-menu-item" disabled={!rootId || pending} style={{ ...itemStyle, opacity: !rootId || pending ? 0.55 : 1 }} onClick={() => run(onHandoffPack)}>{icon(<><path d="M15 3h6v18h-6M10 17l5-5-5-5M15 12H3" /></>)}{t("sessionList.handoffPack")}</button> : null}
        {onScheduledTask && chat && !pending ? <button type="button" className="mindfs-menu-item" style={itemStyle} onClick={() => run(onScheduledTask)}>{icon(<><circle cx="12" cy="12" r="9" /><path d="M12 7v5l3 2" /></>)}{t("scheduled.title")}</button> : null}
        {onDetachSession ? <button type="button" className="mindfs-menu-item" style={itemStyle} onClick={() => run(onDetachSession)}>{icon(<path d="M14 3h7v7M21 3l-9 9M10 3H3v18h18v-7" />)}{t("session.detach")}</button> : null}
        {onDeleteSession ? <button type="button" className="mindfs-menu-item" style={{ ...itemStyle, color: "#dc2626" }} onClick={() => run(onDeleteSession)}>{icon(<><path d="M3 6h18M19 6l-1 14H6L5 6M9 6V4h6v2M10 11v6M14 11v6" /></>)}{t("common.delete")}</button> : null}
      </div> : null}
    </div>
  </header>;
}
