import React from "react";
import type { WorktreeBadgeInfo } from "../services/sessionWorktree";

type WorktreeBadgeProps = {
  badge: WorktreeBadgeInfo;
  variant?: "list" | "header" | "compact";
  onClick?: () => void;
};

function WorktreeBranchIcon({ size }: { size: number }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="5 3 13 18"
      fill="none"
      aria-hidden="true"
      style={{ flexShrink: 0, display: "block" }}
    >
      <path
        fill="currentColor"
        d="M7 5a2 2 0 1 1 3.763.945h.58a4 4 0 0 1 4 4v1.28a2 2 0 0 1-1.02 3.72a2 2 0 0 1-.98-3.745V9.945a2 2 0 0 0-2-2H10v9.323A2 2 0 0 1 9 21a2 2 0 0 1-1-3.732V6.732A2 2 0 0 1 7 5"
      />
    </svg>
  );
}

export function WorktreeBadge({
  badge,
  variant = "list",
  onClick,
}: WorktreeBadgeProps) {
  const isHeader = variant === "header";
  const isCompact = variant === "compact";
  const baseStyle: React.CSSProperties = {
    display: "inline-flex",
    alignItems: "center",
    gap: isHeader ? "3px" : "2px",
    minWidth: 0,
    maxWidth: isHeader ? "180px" : isCompact ? "120px" : "100%",
    padding: isHeader ? "1px 5px 1px 4px" : "0 4px 0 3px",
    borderRadius: isHeader ? "6px" : "3px",
    border: "1px solid var(--worktree-badge-border, rgba(16, 185, 129, 0.28))",
    background: "var(--worktree-badge-bg, rgba(16, 185, 129, 0.12))",
    color: "var(--worktree-badge-text, #047857)",
    fontSize: isHeader ? "11px" : "9px",
    fontWeight: 600,
    lineHeight: isHeader ? "1.2" : "12px",
    boxSizing: "border-box",
    flexShrink: isHeader || isCompact ? 0 : 1,
    verticalAlign: "middle",
  };

  const content = (
    <>
      <WorktreeBranchIcon size={isHeader ? 11 : 8} />
      <span
        style={{
          minWidth: 0,
          overflow: "hidden",
          textOverflow: "ellipsis",
          whiteSpace: "nowrap",
        }}
      >
        {badge.label}
      </span>
    </>
  );

  if (onClick) {
    return (
      <button
        type="button"
        data-worktree-badge="1"
        data-worktree-path={badge.path}
        title={badge.title}
        aria-label={badge.title}
        onClick={onClick}
        style={{
          ...baseStyle,
          cursor: "pointer",
        }}
      >
        {content}
      </button>
    );
  }

  return (
    <span
      data-worktree-badge="1"
      data-worktree-path={badge.path}
      title={badge.title}
      style={baseStyle}
    >
      {content}
    </span>
  );
}
