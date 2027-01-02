import React, { useState, useRef, useEffect, useCallback } from "react";
import { createPortal } from "react-dom";
import { ModeIcon } from "./ModeIcon";
import { useI18n, type MessageKey } from "../i18n";
import { useViewportMenuPosition } from "../hooks/useViewportMenuPosition";

export type SessionMode = "chat" | "plugin" | "command";

type ModeSelectorProps = {
  mode: SessionMode;
  onModeChange: (mode: SessionMode) => void;
  compact?: boolean;
  disabled?: boolean;
  onboardingId?: string;
  viewportMenu?: boolean;
};

const modeLabelKeys: Record<SessionMode, MessageKey> = {
  chat: "mode.chat",
  plugin: "mode.plugin",
  command: "mode.command",
};

export function ModeSelector({
  mode,
  onModeChange,
  compact = false,
  disabled = false,
  onboardingId,
  viewportMenu = false,
}: ModeSelectorProps) {
  const { t } = useI18n();
  const [isOpen, setIsOpen] = useState(false);
  const dropdownRef = useRef<HTMLDivElement>(null);
  const menuRef = useRef<HTMLDivElement>(null);
  const viewportMenuPosition = useViewportMenuPosition({
    open: isOpen && !disabled,
    enabled: viewportMenu,
    anchorRef: dropdownRef,
    menuRef,
  });

  useEffect(() => {
    if (disabled) {
      setIsOpen(false);
    }
  }, [disabled]);

  useEffect(() => {
    const handlePointerOutside = (e: PointerEvent) => {
      if (
        dropdownRef.current &&
        !dropdownRef.current.contains(e.target as Node) &&
        !menuRef.current?.contains(e.target as Node)
      ) {
        setIsOpen(false);
      }
    };
    if (isOpen) {
      document.addEventListener("pointerdown", handlePointerOutside);
      return () => document.removeEventListener("pointerdown", handlePointerOutside);
    }
  }, [isOpen]);

  const handleModeSelect = useCallback(
    (newMode: SessionMode) => {
      onModeChange(newMode);
      setIsOpen(false);
    },
    [onModeChange]
  );

  const renderMenu = () => (
    <div
      ref={menuRef}
      className="mindfs-popover-up"
      style={{
        position: viewportMenu ? "fixed" : "absolute",
        ...(viewportMenu
          ? {
              top: viewportMenuPosition?.top ?? 0,
              left: viewportMenuPosition?.left ?? 0,
              visibility: viewportMenuPosition ? "visible" : "hidden",
            }
          : { bottom: "calc(100% + 8px)", right: 0 }),
        background: "var(--menu-bg)",
        border: "1px solid var(--menu-border)",
        borderRadius: "14px",
        zIndex: viewportMenu ? 10100 : 1000,
        width: "max-content",
        minWidth: "152px",
        maxWidth: "min(80vw, 260px)",
        maxHeight: viewportMenu
          ? viewportMenuPosition
            ? `${viewportMenuPosition.maxHeight}px`
            : "calc(var(--mindfs-viewport-height, 100dvh) - 16px)"
          : undefined,
        overflowY: viewportMenu ? "auto" : undefined,
        padding: "6px",
      }}
    >
      <div style={{ padding: "5px 10px 6px", fontSize: "12px", fontWeight: 600, color: "var(--text-secondary)" }}>
        {t("mode.title")}
      </div>
      {(["chat", "plugin", "command"] as SessionMode[]).map((m) => (
        <button key={m} type="button" className="mindfs-menu-item" onClick={() => handleModeSelect(m)} style={{ display: "flex", alignItems: "center", gap: "8px", width: "100%", padding: "8px 10px", border: "none", borderRadius: "9px", background: m === mode ? "var(--menu-active-bg)" : "transparent", cursor: "pointer", fontSize: "13px", color: m === mode ? "var(--accent-color)" : "var(--text-primary)", fontWeight: m === mode ? 600 : 400, textAlign: "left", whiteSpace: "nowrap" }}>
          <ModeIcon type={m} size={18} style={m === "chat" && m !== mode ? { color: "var(--text-secondary)" } : undefined} />
          <span>{t(modeLabelKeys[m])}</span>
        </button>
      ))}
    </div>
  );

  return (
    <div ref={dropdownRef} data-onboarding={onboardingId} style={{ position: "relative" }}>
      <button
        type="button"
        className="mindfs-icon-btn"
        onClick={() => {
          if (!disabled) {
            setIsOpen((prev) => !prev);
          }
        }}
        disabled={disabled}
        style={{
          display: "flex",
          alignItems: "center",
          justifyContent: "center",
          gap: "4px",
          width: compact ? "30px" : undefined,
          height: compact ? "30px" : undefined,
          padding: compact ? "0" : "6px 8px",
          borderRadius: "9px",
          border: "none",
          background: isOpen ? "var(--surface-hover)" : "transparent",
          cursor: disabled ? "default" : "pointer",
          fontSize: "16px",
          outline: "none",
          opacity: disabled ? 0.65 : 1,
        }}
      >
        <div style={{ width: "18px", height: "18px", display: "flex", alignItems: "center", justifyContent: "center" }}>
          <ModeIcon type={mode} size={18} />
        </div>
      </button>

      {isOpen && !disabled
        ? viewportMenu && typeof document !== "undefined"
          ? createPortal(renderMenu(), document.body)
          : renderMenu()
        : null}
    </div>
  );
}
