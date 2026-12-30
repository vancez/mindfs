import React from "react";
import { useI18n } from "../i18n";
import type { SvnStatusItem, SvnStatusPayload } from "../services/svn";

type SvnStatusPanelProps = {
  stateKey?: string;
  status: SvnStatusPayload | null;
  selectedPath?: string;
  loading?: boolean;
  error?: string | null;
  onSelectItem?: (item: SvnStatusItem) => void;
  onOpenItem?: (item: SvnStatusItem) => void;
  onUpdate?: () => void | Promise<void>;
  onCommit?: (message: string, paths: string[]) => void | Promise<void>;
  onRevert?: (item: SvnStatusItem) => void | Promise<void>;
  onResolve?: (item: SvnStatusItem) => void | Promise<void>;
  onRefresh?: () => void | Promise<unknown>;
  actionBusy?: "" | "update" | "commit" | "revert" | "resolve";
  actionError?: string | null;
  actionOutput?: string | null;
  onDismissAction?: () => void;
};

type PersistedPanelState = {
  selectedPaths: Set<string>;
  commitMessage: string;
  commitOpen: boolean;
};

// The panel is unmounted whenever the user changes project-tree tabs or
// collapses the root. Keep the commit selection/draft per root so that
// switching to Files and back does not discard an in-progress commit.
const panelStateCache = new Map<string, PersistedPanelState>();

const statusColors: Record<string, { color: string; background: string }> = {
  M: { color: "#b45309", background: "rgba(245, 158, 11, 0.12)" },
  A: { color: "#15803d", background: "rgba(34, 197, 94, 0.12)" },
  "??": { color: "#15803d", background: "rgba(34, 197, 94, 0.12)" },
  D: { color: "#b91c1c", background: "rgba(239, 68, 68, 0.12)" },
  "!": { color: "#b91c1c", background: "rgba(239, 68, 68, 0.12)" },
  R: { color: "#7c3aed", background: "rgba(124, 58, 237, 0.12)" },
  C: { color: "#dc2626", background: "rgba(220, 38, 38, 0.14)" },
  "~": { color: "#c2410c", background: "rgba(249, 115, 22, 0.13)" },
};

function displayStatus(status: string): string {
  return status === "??" ? "U" : status;
}

const actionButtonStyle: React.CSSProperties = {
  border: "1px solid var(--border-color)",
  borderRadius: "6px",
  background: "transparent",
  color: "var(--text-secondary)",
  padding: "2px 8px",
  fontSize: "11px",
  lineHeight: "16px",
  cursor: "pointer",
  whiteSpace: "nowrap",
};

function statusStyle(status: string) {
  return statusColors[status] || {
    color: "var(--text-secondary)",
    background: "rgba(148, 163, 184, 0.14)",
  };
}

function SvnUpdateIcon() {
  return (
    <svg width="1em" height="1em" viewBox="0 0 16 16" aria-hidden="true">
      <path d="M0 0h16v16H0z" fill="none" />
      <g fill="currentColor">
        <path d="M4.85 6.15a.48.48 0 0 0-.7 0a.48.48 0 0 0 0 .7l3 3a.48.48 0 0 0 .7 0l3-3a.48.48 0 0 0 0-.7a.48.48 0 0 0-.7 0L8 8.29V1.5c0-.28-.22-.5-.5-.5s-.5.22-.5.5v6.79z" />
        <path fillRule="evenodd" d="M9.95 13h2.55c.28 0 .5.22.5.5s-.22.5-.5.5H9.95a2.5 2.5 0 0 1-4.9 0H2.5c-.28 0-.5-.22-.5-.5s.22-.5.5-.5h2.55a2.5 2.5 0 0 1 4.9 0m-3.86 1a1.495 1.495 0 0 0 2.82 0c.06-.16.09-.32.09-.5s-.03-.34-.09-.5a1.495 1.495 0 0 0-2.82 0c-.06.16-.09.32-.09.5s.03.34.09.5" clipRule="evenodd" />
      </g>
    </svg>
  );
}

function SvnCommitIcon() {
  return (
    <svg width="1em" height="1em" viewBox="0 0 24 24" aria-hidden="true">
      <path d="M0 0h24v24H0z" fill="none" />
      <path fill="currentColor" d="M22 11h-6.141a3.981 3.981 0 0 0-7.718 0H2v2h6.141a3.981 3.981 0 0 0 7.718 0H22Z" />
    </svg>
  );
}

function CommitSubmitIcon() {
  return (
    <svg width="1em" height="1em" viewBox="0 0 24 24" aria-hidden="true">
      <path d="M0 0h24v24H0z" fill="none" />
      <g fill="none" fillRule="evenodd">
        <path d="m12.593 23.258l-.011.002l-.071.035l-.02.004l-.014-.004l-.071-.035q-.016-.005-.024.005l-.004.01l-.017.428l.005.02l.01.013l.104.074l.015.004l.012-.004l.104-.074l.012-.016l.004-.017l-.017-.427q-.004-.016-.017-.018m.265-.113l-.013.002l-.185.093l-.01.01l-.003.011l.018.43l.005.012l.008.007l.201.093q.019.005.029-.008l.004-.014l-.034-.614q-.005-.018-.02-.022m-.715.002a.02.02 0 0 0-.027.006l-.006.014l-.034.614q.001.018.017.024l.015-.002l.201-.093l.01-.008l.004-.011l.017-.43l-.003-.012l-.01-.01z" />
        <path fill="currentColor" d="M21.546 5.111a1.5 1.5 0 0 1 0 2.121L10.303 18.475a1.6 1.6 0 0 1-2.263 0L2.454 12.89a1.5 1.5 0 1 1 2.121-2.121l4.596 4.596L19.424 5.111a1.5 1.5 0 0 1 2.122 0" />
      </g>
    </svg>
  );
}

function OpenFileIcon() {
  return (
    <svg width="1em" height="1em" viewBox="0 0 24 24" aria-hidden="true">
      <path d="M0 0h24v24H0z" fill="none" />
      <path fill="currentColor" d="M6.616 21q-.691 0-1.153-.462T5 19.385V4.615q0-.69.463-1.152T6.616 3H14.5L19 7.5v7h-1V8h-4V4H6.616q-.231 0-.424.192T6 4.615v14.77q0 .23.192.423t.423.192H15.5v1zm15.334.663l-3.45-3.45v2.956h-1V16.5h4.67v1h-2.982l3.45 3.45zM6 20V4z" />
    </svg>
  );
}

function UndoIcon() {
  return (
    <svg width="1em" height="1em" viewBox="0 0 16 16" aria-hidden="true">
      <path d="M0 0h16v16H0z" fill="none" />
      <path fill="currentColor" d="M3.001 2.5a.5.5 0 1 1 1 0v3.843l3.171-3.171a4 4 0 0 1 5.657 5.656l-5.025 5.026a.5.5 0 0 1-.707-.708l5.025-5.025A3 3 0 0 0 7.879 3.88L4.758 7H8.5a.5.5 0 0 1 0 1H3.6a.6.6 0 0 1-.6-.6z" />
    </svg>
  );
}

function SvnIconButton({
  title,
  disabled,
  active,
  children,
  onClick,
}: {
  title: string;
  disabled?: boolean;
  active?: boolean;
  children: React.ReactNode;
  onClick?: () => void | Promise<void>;
}) {
  return (
    <button
      type="button"
      title={title}
      aria-label={title}
      disabled={disabled}
      onClick={(event) => {
        event.stopPropagation();
        void onClick?.();
      }}
      style={{
        width: "18px",
        height: "18px",
        border: "none",
        borderRadius: "5px",
        background: active ? "rgba(59, 130, 246, 0.12)" : "transparent",
        color: active ? "var(--accent-color)" : "var(--text-secondary)",
        display: "inline-flex",
        alignItems: "center",
        justifyContent: "center",
        cursor: disabled ? "not-allowed" : "pointer",
        padding: 0,
        opacity: disabled ? 0.45 : 1,
        fontSize: "13px",
        flexShrink: 0,
      }}
    >
      {children}
    </button>
  );
}

export function SvnStatusPanel({
  stateKey = "",
  status,
  selectedPath,
  loading = false,
  error = null,
  onSelectItem,
  onOpenItem,
  onUpdate,
  onCommit,
  onRevert,
  onResolve,
  onRefresh,
  actionBusy = "",
  actionError = null,
  actionOutput = null,
  onDismissAction,
}: SvnStatusPanelProps) {
  const { t } = useI18n();
  const panelRef = React.useRef<HTMLDivElement | null>(null);
  const selectAllRef = React.useRef<HTMLInputElement | null>(null);
  const isSelectionControlled = selectedPath !== undefined;
  const persisted = stateKey ? panelStateCache.get(stateKey) : undefined;
  const [commitOpen, setCommitOpen] = React.useState(persisted?.commitOpen ?? false);
  const [commitMessage, setCommitMessage] = React.useState(persisted?.commitMessage ?? "");
  const [selectedPaths, setSelectedPaths] = React.useState<Set<string>>(
    () => new Set(persisted?.selectedPaths ?? []),
  );
  const [selectedActionPath, setSelectedActionPath] = React.useState("");
  const [hoveredActionPath, setHoveredActionPath] = React.useState("");

  React.useEffect(() => {
    if (isSelectionControlled && !selectedPath) {
      setHoveredActionPath("");
      setSelectedActionPath("");
    }
  }, [isSelectionControlled, selectedPath]);

  React.useEffect(() => {
    if (!selectedActionPath) {
      return;
    }
    const handlePointerDown = (event: MouseEvent) => {
      if (!panelRef.current?.contains(event.target as Node)) {
        setSelectedActionPath("");
      }
    };
    document.addEventListener("mousedown", handlePointerDown);
    return () => document.removeEventListener("mousedown", handlePointerDown);
  }, [selectedActionPath]);
  React.useEffect(() => {
    if (!stateKey) {
      return;
    }
    panelStateCache.set(stateKey, { selectedPaths, commitMessage, commitOpen });
  }, [commitOpen, commitMessage, selectedPaths, stateKey]);
  const selectablePaths = React.useMemo(
    () =>
      (status?.items || [])
        .filter(
          (item) => item.status !== "C" && item.status !== "~",
        )
        .map((item) => item.path),
    [status],
  );
  const selectablePathSet = React.useMemo(
    () => new Set(selectablePaths),
    [selectablePaths],
  );

  React.useEffect(() => {
    // The panel remounts before the first status request finishes; do not
    // discard a restored selection just because the item list is not here yet.
    if (!status?.available) {
      return;
    }
    setSelectedPaths((prev) => {
      if (prev.size === 0) {
        return prev;
      }
      const next = new Set<string>();
      for (const path of prev) {
        if (selectablePathSet.has(path)) {
          next.add(path);
        }
      }
      return next.size === prev.size ? prev : next;
    });
  }, [selectablePathSet, status?.available]);

  const allSelected =
    selectablePaths.length > 0 &&
    selectablePaths.every((path) => selectedPaths.has(path));
  React.useEffect(() => {
    if (selectAllRef.current) {
      selectAllRef.current.indeterminate =
        selectedPaths.size > 0 && !allSelected;
    }
  }, [allSelected, selectedPaths.size]);
  const commitDisabled =
    !!actionBusy ||
    selectablePaths.length === 0 ||
    selectedPaths.size === 0;

  const toggleSelected = (path: string) => {
    setSelectedPaths((prev) => {
      const next = new Set(prev);
      if (next.has(path)) {
        next.delete(path);
      } else {
        next.add(path);
      }
      return next;
    });
  };

  const toggleAll = () => {
    setSelectedPaths(allSelected ? new Set() : new Set(selectablePaths));
  };

  const submitCommit = async () => {
    const message = commitMessage.trim();
    const paths = Array.from(selectedPaths).sort();
    if (!message || !onCommit || actionBusy || paths.length === 0) {
      return;
    }
    try {
      await onCommit(message, paths);
      setCommitMessage("");
      setCommitOpen(false);
    } catch {
    }
  };

  const runUpdate = async () => {
    if (!onUpdate || actionBusy) {
      return;
    }
    try {
      await onUpdate();
    } catch {
    }
  };

  const runRevert = async (item: SvnStatusItem) => {
    if (!onRevert || actionBusy) {
      return;
    }
    try {
      await onRevert(item);
    } catch {
    }
  };

  const runResolve = async (item: SvnStatusItem) => {
    if (!onResolve || actionBusy) {
      return;
    }
    try {
      await onResolve(item);
    } catch {
    }
  };

  if (loading && !status) {
    return (
      <div style={{ padding: "8px 4px", fontSize: "12px", color: "var(--text-secondary)" }}>
        {t("svn.loadingStatus")}
      </div>
    );
  }
  if (error) {
    return (
      <div style={{ padding: "8px 4px", fontSize: "12px", color: "#b91c1c", wordBreak: "break-word" }}>
        <div>
          {t("svn.loadFailed")}
          {error ? `: ${error}` : ""}
        </div>
        {onRefresh ? (
          <button
            type="button"
            onClick={() => void onRefresh()}
            style={{ ...actionButtonStyle, marginTop: "6px" }}
          >
            {t("common.retry")}
          </button>
        ) : null}
      </div>
    );
  }
  if (!status) {
    return null;
  }
  if (!status.available) {
    return (
      <div style={{ padding: "8px 4px", fontSize: "12px", color: "var(--text-secondary)" }}>
        {t("svn.notWorkingCopy")}
      </div>
    );
  }

  const revision = String(status.revision || "").trim();
  const showRevision = /^\d+$/.test(revision) && revision !== "0";
  const hasItems = status.items.length > 0;
  const headerMarginBottom = commitOpen ? "6px" : hasItems ? "10px" : "4px";
  const countTitle =
    selectedPaths.size > 0
      ? `${t("svn.selectedCount", { count: selectedPaths.size })} · ${t("svn.dirtyCount", { count: status.dirty_count })}`
      : t("svn.dirtyCount", { count: status.dirty_count });
  const countLabel = loading
    ? "..."
    : selectedPaths.size > 0
      ? `${selectedPaths.size}/${status.dirty_count}`
      : String(status.dirty_count);

  return (
    <div ref={panelRef} style={{ display: "flex", flexDirection: "column", padding: 0, flexShrink: 0, minWidth: 0 }}>
      <div
        style={{
          display: "grid",
          gridTemplateColumns: "minmax(0, 1fr) auto",
          alignItems: "center",
          gap: "8px",
          minHeight: "24px",
          marginBottom: headerMarginBottom,
          padding: "0 4px 0 0",
          minWidth: 0,
          width: "100%",
        }}
      >
        <div style={{ display: "flex", alignItems: "center", gap: "8px", minWidth: 0 }}>
          {onCommit && selectablePaths.length > 0 ? (
            <input
              ref={selectAllRef}
              type="checkbox"
              checked={allSelected}
              disabled={!!actionBusy}
              onChange={toggleAll}
              title={allSelected ? t("svn.clearSelection") : t("svn.selectAll")}
              aria-label={allSelected ? t("svn.clearSelection") : t("svn.selectAll")}
              style={{
                flexShrink: 0,
                width: "13px",
                height: "13px",
                margin: 0,
                accentColor: "var(--accent-color)",
                cursor: actionBusy ? "not-allowed" : "pointer",
              }}
            />
          ) : null}
          {showRevision ? (
            <span
              title={t("svn.revision", { revision })}
              style={{
                padding: "3px 6px",
                fontSize: "12px",
                fontWeight: 600,
                color: "var(--text-primary)",
                fontVariantNumeric: "tabular-nums",
                overflow: "hidden",
                textOverflow: "ellipsis",
                whiteSpace: "nowrap",
              }}
            >
              {t("svn.revision", { revision })}
            </span>
          ) : onCommit && selectablePaths.length > 0 ? (
            <button
              type="button"
              disabled={!!actionBusy}
              onClick={toggleAll}
              style={{
                border: "none",
                background: "transparent",
                padding: "3px 6px",
                fontSize: "12px",
                fontWeight: 500,
                color: "var(--text-secondary)",
                cursor: actionBusy ? "not-allowed" : "pointer",
                whiteSpace: "nowrap",
              }}
            >
              {allSelected ? t("svn.clearSelection") : t("svn.selectAll")}
            </button>
          ) : null}
        </div>
        <div style={{ display: "flex", alignItems: "center", gap: "4px", flex: "0 0 auto", minWidth: "fit-content" }}>
          {onUpdate ? (
            <SvnIconButton
              title={actionBusy === "update" ? t("svn.updating") : t("svn.update")}
              disabled={!!actionBusy}
              onClick={() => void runUpdate()}
            >
              <SvnUpdateIcon />
            </SvnIconButton>
          ) : null}
          {onCommit ? (
            <SvnIconButton
              title={actionBusy === "commit" ? t("svn.committing") : t("svn.commit")}
              active={commitOpen}
              disabled={commitDisabled && !commitOpen}
              onClick={() => setCommitOpen((open) => !open)}
            >
              <SvnCommitIcon />
            </SvnIconButton>
          ) : null}
          <div
            title={countTitle}
            style={{
              fontSize: "11px",
              fontWeight: 700,
              color: selectedPaths.size > 0 ? "var(--accent-color)" : "var(--text-secondary)",
              fontVariantNumeric: "tabular-nums",
              paddingLeft: "4px",
            }}
          >
            {countLabel}
          </div>
        </div>
      </div>

      {commitOpen && onCommit ? (
        <div
          style={{
            display: "flex",
            alignItems: "flex-end",
            gap: "6px",
            marginBottom: "10px",
            padding: "0 4px 0 0",
            minWidth: 0,
          }}
        >
          <textarea
            value={commitMessage}
            disabled={actionBusy === "commit"}
            autoFocus
            rows={3}
            aria-label={t("svn.commitMessagePlaceholder")}
            placeholder={t("svn.commitMessagePlaceholder")}
            onChange={(event) => setCommitMessage(event.target.value)}
            onKeyDown={(event) => {
              if (event.key === "Escape") {
                event.preventDefault();
                setCommitOpen(false);
                return;
              }
              if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) {
                if (event.nativeEvent.isComposing) {
                  return;
                }
                event.preventDefault();
                void submitCommit();
              }
            }}
            style={{
              flex: 1,
              minWidth: 0,
              minHeight: "54px",
              resize: "vertical",
              border: "1px solid var(--border-color)",
              borderRadius: "7px",
              background: "transparent",
              color: "var(--text-primary)",
              padding: "6px 8px",
              fontFamily: "inherit",
              fontSize: "12px",
              lineHeight: 1.45,
              outline: "none",
            }}
          />
          <button
            type="button"
            title={
              actionBusy === "commit"
                ? t("svn.committing")
                : t("svn.commitSelected", { count: selectedPaths.size })
            }
            aria-label={
              actionBusy === "commit"
                ? t("svn.committing")
                : t("svn.commitSelected", { count: selectedPaths.size })
            }
            disabled={
              !commitMessage.trim() ||
              selectedPaths.size === 0 ||
              !!actionBusy
            }
            onClick={() => void submitCommit()}
            style={{
              width: "26px",
              height: "26px",
              border: "none",
              borderRadius: "7px",
              background: "var(--accent-color)",
              color: "#fff",
              padding: 0,
              fontSize: "15px",
              display: "inline-flex",
              alignItems: "center",
              justifyContent: "center",
              flexShrink: 0,
              opacity:
                !commitMessage.trim() ||
                selectedPaths.size === 0 ||
                !!actionBusy
                  ? 0.55
                  : 1,
              cursor:
                !commitMessage.trim() ||
                selectedPaths.size === 0 ||
                !!actionBusy
                  ? "not-allowed"
                  : "pointer",
            }}
          >
            <CommitSubmitIcon />
          </button>
        </div>
      ) : null}

      {actionError || actionOutput ? (
        <div
          style={{
            display: "flex",
            flexDirection: "column",
            gap: "3px",
            margin: "0 4px 8px 0",
            minWidth: 0,
          }}
        >
          {onDismissAction ? (
            <div style={{ display: "flex", justifyContent: "flex-end" }}>
              <button
                type="button"
                onClick={onDismissAction}
                style={{
                  ...actionButtonStyle,
                  padding: "1px 7px",
                  fontSize: "10px",
                }}
              >
                {t("common.close")}
              </button>
            </div>
          ) : null}
          {actionError ? (
            <div style={{ fontSize: "11px", color: "#b91c1c", wordBreak: "break-word" }}>
              {actionError}
            </div>
          ) : null}
          {actionOutput ? (
            <pre
              style={{
                margin: 0,
                padding: "4px 6px",
                maxHeight: "110px",
                overflow: "auto",
                borderRadius: "6px",
                background: "rgba(148, 163, 184, 0.10)",
                color: "var(--text-secondary)",
                fontSize: "11px",
                lineHeight: 1.4,
                whiteSpace: "pre-wrap",
                wordBreak: "break-word",
              }}
            >
              {actionOutput}
            </pre>
          ) : null}
        </div>
      ) : null}

      {status.items.length === 0 ? (
        <div style={{ padding: "8px 6px", fontSize: "12px", color: "var(--text-secondary)" }}>
          {t("svn.emptyChanges")}
        </div>
      ) : (
        <div style={{ display: "flex", flexDirection: "column", gap: "6px", minWidth: 0 }}>
        {status.items.map((item) => {
          const style = statusStyle(item.status);
          const actionKey = `${item.status}:${item.path}`;
          // Directory content is not expanded by `svn status`; only a
          // property-only (M) directory has a useful depth-empty diff.
          const clickable = item.is_dir !== true || item.status === "M";
          const canOpen =
            !!onOpenItem &&
            item.is_dir !== true &&
            item.status !== "D" &&
            item.status !== "!";
          const canRevert = !!onRevert && item.status !== "??";
          const canResolve = !!onResolve && (item.conflicted === true || item.status === "C");
          const selectable = item.status !== "C" && item.status !== "~";
          const isSelected = isSelectionControlled
            ? !clickable
              ? selectedActionPath === actionKey
              : selectedPath === item.path
            : selectedActionPath === actionKey;
          const isHovered = hoveredActionPath === actionKey;
          const showActions = isSelected || isHovered;
          return (
            <div key={item.path} style={{ display: "flex", alignItems: "center", gap: "8px", minWidth: 0 }}>
              {selectable ? (
                <input
                  type="checkbox"
                  checked={selectedPaths.has(item.path)}
                  disabled={!!actionBusy}
                  onChange={() => toggleSelected(item.path)}
                  aria-label={t("svn.selectFile", { name: item.path })}
                  style={{
                    flexShrink: 0,
                    width: "13px",
                    height: "13px",
                    margin: 0,
                    accentColor: "var(--accent-color)",
                    cursor: actionBusy ? "not-allowed" : "pointer",
                  }}
                />
              ) : (
                <span aria-hidden="true" style={{ width: "13px", flexShrink: 0 }} />
              )}
              <div
                role="button"
                tabIndex={clickable ? 0 : -1}
                title={item.path}
                onClick={() => {
                  if (!clickable) {
                    setSelectedActionPath((current) =>
                      current === actionKey ? "" : actionKey,
                    );
                    return;
                  }
                  if (!isSelectionControlled) {
                    setSelectedActionPath(actionKey);
                  } else if (selectedActionPath) {
                    setSelectedActionPath("");
                  }
                  if (!actionBusy) {
                    onSelectItem?.(item);
                  }
                }}
                onKeyDown={(event) => {
                  if (
                    (event.key === "Enter" || event.key === " ") &&
                    clickable &&
                    !actionBusy
                  ) {
                    event.preventDefault();
                    if (!isSelectionControlled) {
                      setSelectedActionPath(actionKey);
                    } else if (selectedActionPath) {
                      setSelectedActionPath("");
                    }
                    onSelectItem?.(item);
                  }
                }}
                style={{
                  position: "relative",
                  display: "flex",
                  alignItems: "center",
                  gap: "6px",
                  flex: 1,
                  minWidth: 0,
                  border: "none",
                  background: isSelected
                    ? "linear-gradient(180deg, rgba(59, 130, 246, 0.14), rgba(59, 130, 246, 0.06))"
                    : isHovered
                      ? "linear-gradient(180deg, rgba(59, 130, 246, 0.12), rgba(59, 130, 246, 0.05))"
                      : "linear-gradient(180deg, rgba(59, 130, 246, 0.08), rgba(59, 130, 246, 0.03))",
                  borderRadius: "8px",
                  padding: "6px 7px",
                  textAlign: "left",
                  cursor: clickable ? "pointer" : "default",
                  color: "var(--text-primary)",
                  fontSize: "12px",
                  transition: "background 0.15s",
                  opacity: !clickable ? 0.72 : 1,
                }}
                onMouseEnter={() => {
                  setHoveredActionPath(actionKey);
                }}
                onMouseLeave={() => {
                  setHoveredActionPath((current) =>
                    current === actionKey ? "" : current,
                  );
                }}
              >
                <span
                  aria-hidden="true"
                  style={{
                    width: "18px",
                    color: style.color,
                    fontSize: "12px",
                    fontWeight: 700,
                    flexShrink: 0,
                  }}
                >
                  {displayStatus(item.status)}
                </span>
                <span
                  style={{
                    flex: 1,
                    minWidth: 0,
                    overflow: "hidden",
                    textOverflow: "ellipsis",
                    whiteSpace: "nowrap",
                    color: item.is_dir ? "var(--text-secondary)" : "inherit",
                  }}
                >
                  {item.old_path
                    ? `${item.old_path} → ${item.path}`
                    : item.path === "."
                      ? "/"
                      : item.is_dir
                        ? `${item.path}/`
                        : item.path}
                </span>
                {item.conflicted ? (
                  <span style={{ flexShrink: 0, fontSize: "10px", fontWeight: 700, color: "#dc2626" }}>
                    {t("svn.conflicted")}
                  </span>
                ) : null}
                <span
                  style={{
                    display: "inline-flex",
                    alignItems: "center",
                    gap: "2px",
                    flexShrink: 0,
                    fontSize: "11px",
                    color: "var(--text-secondary)",
                    fontVariantNumeric: "tabular-nums",
                  }}
                >
                  <span style={{ color: "#15803d" }}>+{item.additions}</span>
                  <span style={{ color: "#b91c1c" }}>-{item.deletions}</span>
                </span>
                {showActions ? (
                  <span
                    style={{
                      position: "absolute",
                      top: "50%",
                      right: "4px",
                      transform: "translateY(-50%)",
                      display: "inline-flex",
                      alignItems: "center",
                      gap: 0,
                      padding: "2px",
                      borderRadius: "7px",
                      border: "1px solid var(--border-color)",
                      background: "var(--menu-bg)",
                      boxShadow: "0 6px 16px rgba(15, 23, 42, 0.14)",
                      zIndex: 3,
                    }}
                  >
                    <SvnIconButton
                      title={t("svn.openFile")}
                      disabled={!canOpen || !!actionBusy}
                      onClick={() => onOpenItem?.(item)}
                    >
                      <OpenFileIcon />
                    </SvnIconButton>
                    <SvnIconButton
                      title={t("svn.revertFile", { name: item.path })}
                      disabled={!canRevert || !!actionBusy}
                      onClick={() => void runRevert(item)}
                    >
                      <UndoIcon />
                    </SvnIconButton>
                  </span>
                ) : null}
              </div>
              {canResolve ? (
                <button
                  type="button"
                  disabled={!!actionBusy}
                  title={t("svn.resolveFile", { name: item.path })}
                  aria-label={t("svn.resolveFile", { name: item.path })}
                  onClick={() => void runResolve(item)}
                  style={{
                    flexShrink: 0,
                    border: "none",
                    borderRadius: "5px",
                    background: "transparent",
                    color: "#0f766e",
                    padding: "3px 4px",
                    fontSize: "10px",
                    lineHeight: "14px",
                    cursor: actionBusy ? "not-allowed" : "pointer",
                    opacity: actionBusy ? 0.5 : 0.85,
                  }}
                >
                  {actionBusy === "resolve" ? t("svn.resolving") : t("svn.resolve")}
                </button>
              ) : null}
            </div>
          );
        })}
        </div>
      )}
    </div>
  );
}
