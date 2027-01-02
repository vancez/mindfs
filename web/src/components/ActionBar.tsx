import React, { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { type SessionMode } from "./ModeSelector";
import { ModeSelector } from "./ModeSelector";
import { AgentSelector } from "./AgentSelector";
import { useAvailableHeightAbove, useViewportMenuPosition } from "../hooks/useViewportMenuPosition";
import { fetchAgents, fetchShells, restartAgent, type AgentStatus, type ShellStatus } from "../services/agents";
import { fetchCandidatesWithMeta, type CandidateItem } from "../services/candidates";
import { fuzzyMatch, splitFuzzyHighlightSegments } from "../services/fuzzyMatch";
import { formatLineRanges } from "../services/codeLineSelection";
import { reportError } from "../services/error";
import { isUploadAbortError, uploadFiles, type UploadProgress } from "../services/upload";
import {
  buildPendingAttachment,
  extractClipboardImageFiles,
  extractDroppedFiles,
  hasDraggedFiles,
  revokePendingAttachment,
  revokePendingAttachments,
  type PendingAttachment,
} from "../services/attachments";
import {
  APPEARANCE_CHANGE_EVENT,
  getAppearanceMode,
  getEffectiveAppearanceMode,
} from "../services/appearance";
import TokenEditor, {
  type TokenEditorHandle,
} from "./editor/TokenEditor";
import { renderToolIcon } from "./stream/ToolCallCard";
import { useI18n, type MessageKey } from "../i18n";
import { CompactUploadProgress } from "./CompactUploadProgress";
import { fetchGitBranches, type GitBranchesPayload } from "../services/git";
import { WorktreeBranchSelector } from "./WorktreeBranchSelector";
import { NoWorktreeIcon } from "./NoWorktreeIcon";
import { CodexRateLimitIndicator } from "./CodexRateLimitIndicator";
import { AntigravityQuotaIndicator } from "./AntigravityQuotaIndicator";
import { AgentMemoryIndicator } from "./AgentMemoryIndicator";
import { deletePrompt, savePrompt } from "../services/prompts";
import { matchesSendShortcut, type SendShortcut } from "../services/sendShortcut";
import type { BlueRingGestureConfig } from "../services/quickSwitch";
import { SessionQuickActions, type SessionQuickActionsProps } from "./SessionQuickActions";
import {
  ESC_DOUBLE_PRESS_WINDOW_MS,
  prependQueuedMessagesToDraft,
  resolveEmptyEnterAction,
  resolveEscapeAction,
  resolveQueueActionMode,
  resolveSupportsSteer,
} from "../services/steer";
import {
  OVERLAY_WRAPPED_HEIGHT_THRESHOLD,
  resolveOverlayQuotaFirst,
} from "../services/overlayLayout";
import {
  buildBTWCandidate,
  isBTWAgentSupported,
  isBTWSession,
  parseBTWCommand,
  type BTWModeState,
} from "../services/btw";

type SessionInfo = {
  key: string;
  session_key?: string;
  root_id?: string;
  name: string;
  type: "chat" | "plugin" | "command";
  agent: string;
  model?: string;
  shell?: string;
  mode?: string;
  effort?: string;
  fast_service?: string;
  plan_mode?: boolean;
  pending?: boolean;
  supports_steer?: boolean;
  source?: string;
  source_type?: string;
};

type AttachedFileContext = {
  filePath: string;
  fileName: string;
  rootId?: string;
  startLine?: number;
  endLine?: number;
  lineRanges?: Array<{ startLine: number; endLine: number }>;
  text?: string;
};

type QueuedMessageInfo = {
  id: string;
  content: string;
  created_at?: string;
};

type WSStatus = "connecting" | "connected" | "reconnecting" | "disconnected";

function getSelectionPreview(text?: string): string {
  const trimmed = String(text || "").trim();
  if (!trimmed) {
    return "...";
  }
  return `${Array.from(trimmed).slice(0, 3).join("")}...`;
}

type ActionBarProps = {
  onNewSession: SessionQuickActionsProps["onNewSession"];
  onSelectProject: SessionQuickActionsProps["onSelectProject"];
  onSelectSession: SessionQuickActionsProps["onSelectSession"];
  currentDirPath?: SessionQuickActionsProps["currentDirPath"];
  roots?: SessionQuickActionsProps["roots"];
  onOpenRecentDirectory?: SessionQuickActionsProps["onOpenRecentDirectory"];
  onToggleMultiProjectSessions?: SessionQuickActionsProps["onToggleMultiProjectSessions"];
  onToggleEnterKeySends?: SessionQuickActionsProps["onToggleEnterKeySends"];
  onCycleMainFontScale?: SessionQuickActionsProps["onCycleMainFontScale"];
  onToggleMainContentView?: SessionQuickActionsProps["onToggleMainContentView"];
  onCycleKanbanTemplate?: SessionQuickActionsProps["onCycleKanbanTemplate"];
  onCreateTask?: SessionQuickActionsProps["onCreateTask"];
  onOpenScheduledTasks?: SessionQuickActionsProps["onOpenScheduledTasks"];
  taskGroupBadge?: React.ReactNode;
  sessionStatusBadge?: React.ReactNode;
  status?: WSStatus;
  agentsVersion?: number;
  agentMemoryRefreshToken?: number;
  onOverlayHeightChange?: (height: number) => void;
  currentRootId?: string | null;
  currentRootIsGitRepo?: boolean;
  currentSession?: SessionInfo | null;
  pendingPlanMode?: boolean;
  attachedFileContexts?: AttachedFileContext[];
  editDraftRequest?: {
    id: number;
    content: string;
    mode?: "replace" | "append";
  } | null;
  queuedMessages?: QueuedMessageInfo[];
  inputHistory?: string[];
  mobileEnterKeySends?: boolean;
  sendShortcut?: SendShortcut | null;
  onSendMessage?: (
    message: string,
    mode: SessionMode,
    agent: string,
    model?: string,
    agentMode?: string,
    effort?: string,
    fastService?: "" | "on" | "off",
    shell?: string,
    newSessionWorktree?: {
      create: boolean;
      branchMode: "new" | "existing";
      branch: string;
    },
  ) => void | Promise<void>;
  onSetPlanMode?: (
    enabled: boolean,
    sessionKey?: string,
    rootId?: string,
  ) => void | Promise<void>;
  onCancelCurrentTurn?: (sessionKey: string, rootId?: string | null) => void | Promise<void>;
  onRemoveQueuedMessage?: (queueId: string) => void | Promise<void>;
  onUpdateQueuedMessage?: (queueId: string, content: string) => void | Promise<void>;
  onSendQueuedMessageNow?: (queueId: string) => void | Promise<void>;
  btwMode?: BTWModeState | null;
  onEnterBTWMode?: (anchorSeq?: number, quote?: string) => void;
  onExitBTWMode?: () => void;
  onSendBTW?: (
    question: string,
    options?: { anchorSeq?: number; quote?: string },
  ) => boolean | void | Promise<boolean | void>;
  onRequestFileContext?: () => void;
  onRemoveFileContext?: (target: { filePath: string; rootId?: string }) => void;
  onClearFileContext?: () => void;
  onToggleLeftSidebar?: () => void;
  onToggleRightSidebar?: () => void;
  sidebarsSwapped?: boolean;
  blueRingGestures?: BlueRingGestureConfig;
};

function wsStatusMeta(status: WSStatus, t: (key: MessageKey) => string): {
  color: string;
  shadow: string;
  label: string;
} {
  switch (status) {
    case "connected":
      return {
        color: "#22c55e",
        shadow: "none",
        label: t("action.ws.connected"),
      };
    case "connecting":
      return {
        color: "#f59e0b",
        shadow: "none",
        label: t("action.ws.connecting"),
      };
    case "reconnecting":
      return {
        color: "#ef4444",
        shadow: "none",
        label: t("action.ws.reconnecting"),
      };
    case "disconnected":
    default:
      return {
        color: "#94a3b8",
        shadow: "none",
        label: t("action.ws.disconnected"),
      };
  }
}

const MOBILE_BREAKPOINT = 768;
const IME_ENTER_GUARD_MS = 120;
const CANDIDATE_FETCH_DEBOUNCE_MS = 512;

function getAgentDefaults(agent?: AgentStatus | null) {
  return {
    model: agent?.default_model_id || agent?.current_model_id || "",
    effort: agent?.default_effort || "",
    fastService: (agent?.default_fast_service || "") as "" | "on" | "off",
  } as const;
}

function ShellSelector({
  shell,
  shells,
  onShellChange,
  compact = false,
  viewportMenu = false,
}: {
  shell: string;
  shells: ShellStatus[];
  onShellChange: (shell: string) => void;
  compact?: boolean;
  viewportMenu?: boolean;
}) {
  const [isOpen, setIsOpen] = useState(false);
  const dropdownRef = useRef<HTMLDivElement>(null);
  const menuRef = useRef<HTMLDivElement>(null);
  const selected = shells.find((item) => item.id === shell || item.command === shell || item.resolved_command === shell) || shells.find((item) => item.default) || shells[0];

  useEffect(() => {
    if (shells.length === 0) {
      setIsOpen(false);
    }
  }, [shells.length]);

  useEffect(() => {
    const handlePointerOutside = (event: PointerEvent) => {
      if (
        dropdownRef.current &&
        !dropdownRef.current.contains(event.target as Node) &&
        !menuRef.current?.contains(event.target as Node)
      ) {
        setIsOpen(false);
      }
    };
    if (isOpen) {
      document.addEventListener("pointerdown", handlePointerOutside);
      return () => document.removeEventListener("pointerdown", handlePointerOutside);
    }
  }, [isOpen]);

  const viewportMenuPosition = useViewportMenuPosition({
    open: isOpen && shells.length > 0,
    enabled: viewportMenu,
    anchorRef: dropdownRef,
    menuRef,
    deps: [shells.length],
  });

  const renderMenu = () => (
    <div
      ref={menuRef}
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
        borderRadius: "12px",
        boxShadow: "0 8px 32px rgba(0,0,0,0.15)",
        zIndex: viewportMenu ? 10100 : 1000,
        width: "max-content",
        minWidth: "104px",
        maxWidth: "min(72vw, 180px)",
        maxHeight: viewportMenu
          ? viewportMenuPosition
            ? `${viewportMenuPosition.maxHeight}px`
            : "calc(var(--mindfs-viewport-height, 100dvh) - 16px)"
          : undefined,
        overflowY: viewportMenu ? "auto" : undefined,
        padding: "8px 0",
      }}
    >
      <div
        style={{
          padding: "6px 12px",
          fontSize: "11px",
          fontWeight: 600,
          color: "var(--text-secondary)",
          textTransform: "uppercase",
        }}
      >
        Shell
      </div>
      {shells.map((item) => {
        const isSelected = item.id === selected?.id;
        return (
          <button
            key={item.id}
            type="button"
            onClick={() => {
              onShellChange(item.id);
              setIsOpen(false);
            }}
            style={{
              display: "block",
              width: "100%",
              padding: "9px 12px",
              border: "none",
              background: isSelected ? "rgba(59, 130, 246, 0.08)" : "transparent",
              color: isSelected ? "var(--accent-color)" : "var(--text-primary)",
              fontSize: "13px",
              fontWeight: isSelected ? 700 : 500,
              textAlign: "left",
              cursor: "pointer",
              whiteSpace: "nowrap",
            }}
            onMouseEnter={(event) => {
              if (!isSelected) {
                event.currentTarget.style.background = "rgba(0,0,0,0.04)";
              }
            }}
            onMouseLeave={(event) => {
              event.currentTarget.style.background = isSelected ? "rgba(59, 130, 246, 0.08)" : "transparent";
            }}
          >
            {item.label}
          </button>
        );
      })}
    </div>
  );

  return (
    <div ref={dropdownRef} style={{ position: "relative" }}>
      <button
        type="button"
        onClick={() => shells.length > 0 && setIsOpen((prev) => !prev)}
        disabled={shells.length === 0}
        title="Shell"
        style={{
          display: "inline-flex",
          alignItems: "center",
          justifyContent: "center",
          maxWidth: compact ? "72px" : "92px",
          height: compact ? "24px" : "28px",
          border: "none",
          borderRadius: "8px",
          background: "transparent",
          color: "inherit",
          fontSize: "11px",
          fontWeight: 700,
          lineHeight: 1,
          padding: "0 3px",
          outline: "none",
          cursor: shells.length === 0 ? "default" : "pointer",
          opacity: shells.length === 0 ? 0.45 : 1,
        }}
      >
        <span
          style={{
            minWidth: 0,
            overflow: "hidden",
            textOverflow: "ellipsis",
            whiteSpace: "nowrap",
            display: "inline-block",
            maxWidth: "100%",
            padding: "1px 4px",
            borderRadius: "6px",
            background: "#1d4ed8",
            color: "#fff",
            lineHeight: 1.2,
            boxSizing: "border-box",
          }}
        >
          {selected?.label || "shell"}
        </span>
      </button>

      {isOpen && shells.length > 0
        ? viewportMenu && typeof document !== "undefined"
          ? createPortal(renderMenu(), document.body)
          : renderMenu()
        : null}
    </div>
  );
}

function useResponsive() {
  const [isMobile, setIsMobile] = useState(false);
  useEffect(() => {
    const checkSize = () => {
      setIsMobile(window.innerWidth < MOBILE_BREAKPOINT);
    };
    checkSize();
    window.addEventListener("resize", checkSize);
    return () => window.removeEventListener("resize", checkSize);
  }, []);
  return { isMobile };
}

function candidateNameColor(candidateType: CandidateItem["type"], isDark: boolean): string {
  switch (candidateType) {
    case "slash_command":
      return isDark ? "#93c5fd" : "#1d4ed8";
    case "prompt":
      return isDark ? "#fcd34d" : "#b45309";
    case "skill":
      return isDark ? "#c4b5fd" : "#7c3aed";
    default:
      return "var(--text-primary)";
  }
}

function replaceActiveTokenText(input: string, activeToken: { type: "file" | "slash" | "prompt" | "command"; query: string } | null, value: string): string {
  if (!activeToken) return input;
  const trigger = activeToken.type === "file" ? "@" : activeToken.type === "prompt" ? "#" : activeToken.type === "slash" ? "/" : "";
  if (!trigger) return value;
  const needle = `${trigger}${activeToken.query}`;
  const index = input.lastIndexOf(needle);
  if (index < 0) {
    return `${input}${value} `;
  }
  return `${input.slice(0, index)}${value} ${input.slice(index + needle.length)}`;
}

function parsePlanCommand(input: string): boolean | null {
  const normalized = input.trim().toLowerCase();
  if (normalized === "/plan" || normalized.startsWith("/plan ")) {
    return true;
  }
  return null;
}

function stripPlanCommandPrefix(input: string): string {
  const trimmed = input.trim();
  if (trimmed.toLowerCase() === "/plan") {
    return "";
  }
  if (trimmed.toLowerCase().startsWith("/plan ")) {
    return trimmed.slice(5).trimStart();
  }
  return trimmed;
}

export function ActionBar({
  onNewSession,
  onSelectProject,
  onSelectSession,
  taskGroupBadge,
  sessionStatusBadge,
  status = "disconnected",
  agentsVersion = 0,
  agentMemoryRefreshToken = 0,
  onOverlayHeightChange,
  currentRootId,
  currentRootIsGitRepo = false,
  currentSession,
  pendingPlanMode = false,
  attachedFileContexts = [],
  editDraftRequest = null,
  queuedMessages = [],
  inputHistory = [],
  onSendMessage,
  onSetPlanMode,
  onCancelCurrentTurn,
  onRemoveQueuedMessage,
  onUpdateQueuedMessage,
  onSendQueuedMessageNow,
  btwMode = null,
  onEnterBTWMode,
  onExitBTWMode,
  onSendBTW,
  onRequestFileContext,
  onRemoveFileContext,
  onClearFileContext,
  onToggleLeftSidebar,
  onToggleRightSidebar,
  mobileEnterKeySends = false,
  sendShortcut = null,
  sidebarsSwapped = false,
  blueRingGestures,
  currentDirPath,
  roots,
  onOpenRecentDirectory,
  onToggleMultiProjectSessions,
  onToggleEnterKeySends,
  onCycleMainFontScale,
  onToggleMainContentView,
  onCycleKanbanTemplate,
  onCreateTask,
  onOpenScheduledTasks,
}: ActionBarProps) {
  const { t } = useI18n();
  const [modelSelectorSignal, setModelSelectorSignal] = useState(0);
  const actionBarRootRef = useRef<HTMLDivElement | null>(null);
  const overlayBarRef = useRef<HTMLDivElement | null>(null);
  const overlayLeftRef = useRef<HTMLDivElement | null>(null);
  const overlayStatusRef = useRef<HTMLDivElement | null>(null);
  const overlayQuotaRef = useRef<HTMLDivElement | null>(null);
  const lastOverlayHeightRef = useRef(-1);
  const [overlayQuotaFirst, setOverlayQuotaFirst] = useState(false);
  const [mode, setMode] = useState<SessionMode>("chat");
  const [agent, setAgent] = useState("");
  const [model, setModel] = useState("");
  const [agentMode, setAgentMode] = useState("");
  const [effort, setEffort] = useState("");
  const [fastService, setFastService] = useState<"" | "on" | "off">("");
  const [agents, setAgents] = useState<AgentStatus[]>([]);
  const [shells, setShells] = useState<ShellStatus[]>([]);
  const [shell, setShell] = useState("");
  const [serializedInput, setSerializedInput] = useState("");
  const serializedInputRef = useRef("");
  serializedInputRef.current = serializedInput;
  const lastEscAtRef = useRef(0);
  const lastHandledEscapeEventRef = useRef<KeyboardEvent | null>(null);
  const restoredQueueIdsRef = useRef<Set<string>>(new Set());
  const [inputHistoryIndex, setInputHistoryIndex] = useState<number | null>(null);
  const [activeToken, setActiveToken] = useState<{ type: "file" | "slash" | "prompt" | "command"; query: string } | null>(null);
  const [sending, setSending] = useState(false);
  const [uploadProgress, setUploadProgress] = useState<UploadProgress | null>(null);
  const [cancelling, setCancelling] = useState(false);
  const [editingQueueId, setEditingQueueId] = useState<string | null>(null);
  const [editingQueueText, setEditingQueueText] = useState("");
  const [isMultiLine, setIsMultiLine] = useState(false);
  const [isFocused, setIsFocused] = useState(false);
  const [placeholderVariant, setPlaceholderVariant] = useState(0);
  const [isDark, setIsDark] = useState(() => getEffectiveAppearanceMode() === "dark");
  const [candidates, setCandidates] = useState<CandidateItem[]>([]);
  const [candidatesLoading, setCandidatesLoading] = useState(false);
  const [candidatesTruncatedInfo, setCandidatesTruncatedInfo] = useState<{ shown: number; total: number } | null>(null);
  const [activeCandidateIndex, setActiveCandidateIndex] = useState(0);
  const [addingPrompt, setAddingPrompt] = useState(false);
  const [newPromptText, setNewPromptText] = useState("");
  const [savingPrompt, setSavingPrompt] = useState(false);
  const [deletingPrompt, setDeletingPrompt] = useState("");
  const [promptSaveError, setPromptSaveError] = useState("");
  const [promptCandidateRefresh, setPromptCandidateRefresh] = useState(0);
  const [pendingAttachments, setPendingAttachments] = useState<PendingAttachment[]>([]);
  const pendingAttachmentsRef = useRef<PendingAttachment[]>(pendingAttachments);
  pendingAttachmentsRef.current = pendingAttachments;
  const [isFileDragOver, setIsFileDragOver] = useState(false);
  const fileDragDepthRef = useRef(0);
  const [createWorktree, setCreateWorktree] = useState(false);
  const [worktreeBranchMode, setWorktreeBranchMode] = useState<"new" | "existing">("new");
  const [worktreeBranch, setWorktreeBranch] = useState("");
  const [worktreeBranches, setWorktreeBranches] = useState<GitBranchesPayload>({ branches: [] });
  const [worktreeBranchesLoading, setWorktreeBranchesLoading] = useState(false);
  const [worktreeBranchError, setWorktreeBranchError] = useState("");
  const syncedSessionSignatureRef = useRef<string>("");
  const editorRef = useRef<TokenEditorHandle>(null);
  const composerInputBoxRef = useRef<HTMLDivElement>(null);
  const candidateAbortRef = useRef<AbortController | null>(null);
  const candidateItemRefs = useRef<Array<HTMLDivElement | null>>([]);
  const suppressedCommandCandidateTextRef = useRef("");
  const attachmentInputRef = useRef<HTMLInputElement>(null);
  const uploadAbortRef = useRef<AbortController | null>(null);
  const isComposingRef = useRef(false);
  const compositionGuardUntilRef = useRef(0);
  const inputHistoryDraftRef = useRef("");
  const applyingInputHistoryRef = useRef(false);
  const { isMobile } = useResponsive();
  useLayoutEffect(() => {
    const node = actionBarRootRef.current;
    const report = () => {
      const clearance = actionBarRootRef.current
        ? Math.max(0, Math.ceil(actionBarRootRef.current.getBoundingClientRect().height))
        : 0;
      if (typeof document !== "undefined") {
        document.documentElement.style.setProperty(
          "--mindfs-floating-composer-height",
          `${clearance}px`,
        );
      }
      if (!onOverlayHeightChange) return;
      if (clearance !== lastOverlayHeightRef.current) {
        lastOverlayHeightRef.current = clearance;
        onOverlayHeightChange(clearance);
      }
    };
    report();
    if (!node || typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(report);
    observer.observe(node);
    return () => {
      observer.disconnect();
    };
  }, [onOverlayHeightChange, isMobile]);
  useLayoutEffect(() => {
    if (!isMobile) {
      setOverlayQuotaFirst(false);
      return;
    }
    const container = overlayBarRef.current;
    if (!container) {
      return;
    }
    const syncOverlayOrder = () => {
      const containerWidth = container.getBoundingClientRect().width;
      const leftRect = overlayLeftRef.current?.getBoundingClientRect();
      const statusRect = overlayStatusRef.current?.getBoundingClientRect();
      const quotaRect = overlayQuotaRef.current?.getBoundingClientRect();
      const next = resolveOverlayQuotaFirst({
        isMobile: true,
        containerWidth,
        leftWidth: leftRect?.width || 0,
        statusWidth: statusRect?.width || 0,
        quotaWidth: quotaRect?.width || 0,
        leftWrapped: (leftRect?.height || 0) > OVERLAY_WRAPPED_HEIGHT_THRESHOLD,
        statusWrapped: (statusRect?.height || 0) > OVERLAY_WRAPPED_HEIGHT_THRESHOLD,
        quotaWrapped: (quotaRect?.height || 0) > OVERLAY_WRAPPED_HEIGHT_THRESHOLD,
        gap: 6,
      });
      setOverlayQuotaFirst((previous) => (previous === next ? previous : next));
    };
    syncOverlayOrder();
    if (typeof ResizeObserver === "undefined") {
      return;
    }
    const observer = new ResizeObserver(syncOverlayOrder);
    observer.observe(container);
    if (overlayLeftRef.current) observer.observe(overlayLeftRef.current);
    if (overlayStatusRef.current) observer.observe(overlayStatusRef.current);
    if (overlayQuotaRef.current) observer.observe(overlayQuotaRef.current);
    return () => observer.disconnect();
  }, [isMobile]);
  const inputControlsRef = useRef<HTMLDivElement | null>(null);
  const previousInputControlsWidthRef = useRef(0);
  const [inputControlsWidth, setInputControlsWidth] = useState(0);
  const isConnected = status === "connected";
  const [displayStatus, setDisplayStatus] = useState<WSStatus>(status);
  const reconnectDisplayTimerRef = useRef<number | null>(null);
  const connectionMeta = wsStatusMeta(displayStatus, t);

  // The composer controls float over the editor. Their width varies with the
  // selected mode/agent and with the viewport, so reserve the measured width
  // instead of a fixed inset; otherwise the leftmost control (quick switch)
  // slides over the last characters of a long draft.
  useEffect(() => {
    const element = inputControlsRef.current;
    if (!element) {
      return;
    }
    const measure = () => {
      const width = Math.ceil(element.getBoundingClientRect().width);
      setInputControlsWidth((previous) => (previous === width ? previous : width));
    };
    measure();
    if (typeof ResizeObserver === "undefined") {
      return;
    }
    const observer = new ResizeObserver(measure);
    observer.observe(element);
    return () => observer.disconnect();
  }, []);

  // Controls can grow while a draft is already wrapped as single-line (for
  // example after switching agent). Promote to the multi-line layout so the
  // new inset cannot leave text hidden behind the controls.
  useEffect(() => {
    const previous = previousInputControlsWidthRef.current;
    previousInputControlsWidthRef.current = inputControlsWidth;
    if (!inputControlsWidth || inputControlsWidth <= previous || isMultiLine) {
      return;
    }
    const frame = window.requestAnimationFrame(() => {
      if (editorRef.current && editorRef.current.getHeight() > 50) {
        setIsMultiLine(true);
      }
    });
    return () => window.cancelAnimationFrame(frame);
  }, [inputControlsWidth, isMultiLine]);

  useEffect(() => {
    if (reconnectDisplayTimerRef.current) {
      window.clearTimeout(reconnectDisplayTimerRef.current);
      reconnectDisplayTimerRef.current = null;
    }
    if (status !== "reconnecting") {
      setDisplayStatus(status);
      return;
    }
    setDisplayStatus("connecting");
    reconnectDisplayTimerRef.current = window.setTimeout(() => {
      reconnectDisplayTimerRef.current = null;
      setDisplayStatus("reconnecting");
    }, 800);
    return () => {
      if (reconnectDisplayTimerRef.current) {
        window.clearTimeout(reconnectDisplayTimerRef.current);
        reconnectDisplayTimerRef.current = null;
      }
    };
  }, [status]);

  useEffect(() => {
    const media = window.matchMedia("(prefers-color-scheme: dark)");
    const syncAppearance = () => setIsDark(getEffectiveAppearanceMode() === "dark");
    const onSystemChange = () => {
      if (getAppearanceMode() === "system") {
        syncAppearance();
      }
    };
    window.addEventListener(APPEARANCE_CHANGE_EVENT, syncAppearance);
    if (typeof media.addEventListener === "function") {
      media.addEventListener("change", onSystemChange);
      return () => {
        window.removeEventListener(APPEARANCE_CHANGE_EVENT, syncAppearance);
        media.removeEventListener("change", onSystemChange);
      };
    }
    media.addListener(onSystemChange);
    return () => {
      window.removeEventListener(APPEARANCE_CHANGE_EVENT, syncAppearance);
      media.removeListener(onSystemChange);
    };
  }, []);

  const resetForNewSession = useCallback(() => {
    const nextAgent = agents.find((item) => item.name === agent)
      || agents.find((item) => item.available) || agents[0];
    if (nextAgent) {
      const defaults = getAgentDefaults(nextAgent);
      setAgent(nextAgent.name);
      setModel(defaults.model);
      setAgentMode("");
      setEffort(defaults.effort);
      setFastService(defaults.fastService);
    }
    syncedSessionSignatureRef.current = "";
  }, [agent, agents]);

  // Blue-ring agent quick switch: ping-pong between the two most recently used
  // agents. Switching always applies the target agent's default model/effort —
  // nothing else is touched.
  const lastAgentRef = useRef("");
  const applyAgentSelection = useCallback((name: string) => {
    const nextStatus = agents.find((item) => item.name === name);
    if (!nextStatus) return false;
    const defaults = getAgentDefaults(nextStatus);
    setAgent(nextStatus.name);
    setModel(defaults.model);
    setAgentMode("");
    setEffort(defaults.effort);
    setFastService(defaults.fastService);
    return true;
  }, [agents]);
  const toggleRecentAgent = useCallback(() => {
    if (!agent) return;
    // 上一个 agent 可能已被卸载/改名，失效时回退到第一个可用的其他 agent
    const lastValid = lastAgentRef.current && lastAgentRef.current !== agent && agents.some((item) => item.name === lastAgentRef.current)
      ? lastAgentRef.current
      : "";
    const target = lastValid || (agents.find((item) => item.available && item.name !== agent)?.name || "");
    if (!target || !applyAgentSelection(target)) return;
    lastAgentRef.current = agent;
  }, [agent, agents, applyAgentSelection]);
  const pickAgent = useCallback((name: string) => {
    // 绑定的 pick 可能因 agent 卸载/改名而失效，回退到第一个可用 agent，避免手势静默无效
    const status = name ? agents.find((item) => item.name === name) : null;
    const target = status ? name : (agents.find((item) => item.available)?.name || "");
    if (!target || target === agent) return;
    if (applyAgentSelection(target)) {
      lastAgentRef.current = agent;
    }
  }, [agent, agents, applyAgentSelection]);

  useEffect(() => {
    const sessionKey = currentSession?.key || currentSession?.session_key || null;
    if (!currentSession) {
      if (syncedSessionSignatureRef.current) resetForNewSession();
      syncedSessionSignatureRef.current = "";
      return;
    }
    const nextMode = currentSession.type === "plugin" ? "plugin" : currentSession.type === "command" ? "command" : "chat";
    const nextAgent = currentSession.agent || "";
    const nextModel = currentSession.model || "";
    const nextShell = currentSession.shell || "";
    const nextAgentMode = currentSession.mode || "";
    const nextEffort = currentSession.effort || "";
    const nextFastService = (currentSession.fast_service || "") as "" | "on" | "off";
    const signature = `${sessionKey || ""}::${nextMode}::${nextAgent}::${nextModel}::${nextShell}::${nextAgentMode}::${nextEffort}::${nextFastService}`;
    if (syncedSessionSignatureRef.current === signature) {
      return;
    }
    syncedSessionSignatureRef.current = signature;
    setMode(nextMode);
    setAgent(nextAgent);
    setModel(nextModel);
    setShell(nextShell);
    setAgentMode(nextAgentMode);
    setEffort(nextEffort);
    setFastService(nextFastService);
  }, [currentSession, resetForNewSession]);

  useEffect(() => {
    if (!currentSession?.pending) {
      setCancelling(false);
    }
    if (currentSession) {
      setCreateWorktree(false);
      setWorktreeBranchMode("new");
      setWorktreeBranch("");
    }
  }, [currentSession?.key, currentSession?.session_key, currentSession?.pending]);

  useEffect(() => {
    setCreateWorktree(false);
    setWorktreeBranchMode("new");
    setWorktreeBranch("");
    setWorktreeBranches({ branches: [] });
    setWorktreeBranchError("");
  }, [currentRootId]);

  useEffect(() => {
    if (!createWorktree || currentSession || mode === "command" || !currentRootId || !currentRootIsGitRepo) {
      setWorktreeBranchError("");
      return;
    }
    let active = true;
    setWorktreeBranchesLoading(true);
    setWorktreeBranchError("");
    fetchGitBranches(currentRootId)
      .then((payload) => {
        if (active) setWorktreeBranches(payload);
      })
      .catch((error) => {
        if (!active) return;
        setWorktreeBranches({ branches: [] });
        setWorktreeBranchError(error instanceof Error ? error.message : t("worktree.loadBranchFailed"));
      })
      .finally(() => {
        if (active) setWorktreeBranchesLoading(false);
      });
    return () => {
      active = false;
    };
  }, [createWorktree, currentRootId, currentRootIsGitRepo, currentSession, mode, t]);

  useEffect(() => {
    Promise.all([fetchAgents(true), fetchShells(true)])
      .then(([nextAgents, nextShells]) => {
        setAgents(nextAgents);
        setShells(nextShells);
      })
      .catch((err) => console.error("Failed to fetch agents:", err));
  }, [agentsVersion]);

  useEffect(() => {
    if (mode !== "command" || shells.length === 0) {
      return;
    }
    if (shells.some((item) => item.id === shell || item.command === shell || item.resolved_command === shell)) {
      return;
    }
    const preferred = shells.find((item) => item.default) || shells[0];
    setShell(preferred?.id || "");
  }, [mode, shell, shells]);

  useEffect(() => {
    if (currentSession || agents.length === 0) return;
    if (agents.some((a) => a.name === agent)) return;
    const preferred = agents.find((a) => a.last_used && a.available)
      ?? agents.find((a) => a.available) ?? agents[0];
    if (!preferred) {
      return;
    }
    const defaults = getAgentDefaults(preferred);
    setAgent(preferred.name);
    setModel(defaults.model);
    setAgentMode("");
    setEffort(defaults.effort);
    setFastService(defaults.fastService);
  }, [agent, agents, currentSession]);

  useEffect(() => {
    if (!agent || !model) {
      return;
    }
    const selectedAgent = agents.find((item) => item.name === agent);
    if (!selectedAgent) {
      return;
    }
    const hasModel = (selectedAgent.models ?? []).some((item) => item.id === model);
    if (!hasModel) {
      setModel("");
    }
  }, [agent, model, agents]);

  const selectedAgent = agents.find((item) => item.name === agent);
  const selectedModelInfo =
    (selectedAgent?.models ?? []).find((item) => item.id === model)
    || (selectedAgent?.models ?? []).find(
      (item) => item.id === (selectedAgent?.default_model_id || selectedAgent?.current_model_id),
    );
  const availableEfforts = selectedModelInfo?.efforts ?? selectedAgent?.efforts ?? [];
  const isCodexEffortAgent = selectedAgent?.name === "codex";
  const supportsEffort =
    availableEfforts.length > 0 && !!selectedModelInfo?.supportEffort;
  const supportsServiceTier = !!selectedAgent?.supports_fast_service;
  const planModeActive = (!!currentSession?.plan_mode || pendingPlanMode) && mode !== "command";
  const activeSessionKey = currentSession?.key || currentSession?.session_key || "";
  const supportsSteer = resolveSupportsSteer({
    session: currentSession,
    agent: selectedAgent,
    mode,
  });
  const queueActionMode = resolveQueueActionMode(
    supportsSteer,
    !!currentSession?.pending,
  );
  const isSteerQueueAction = queueActionMode === "steer";
  const btwAgentSupported = isBTWAgentSupported(agent, selectedAgent?.protocol);
  const hasReadyBTWSession =
    !!activeSessionKey && !activeSessionKey.startsWith("pending-");
  const isCurrentSessionBTW = isBTWSession(currentSession);
  const supportsBTW =
    mode !== "command" &&
    hasReadyBTWSession &&
    !isCurrentSessionBTW &&
    btwAgentSupported;
  const isBTWModeActive =
    !!btwMode?.active &&
    !!activeSessionKey &&
    btwMode.parentSessionKey === activeSessionKey;
  const planSessionKey = activeSessionKey;
  const planRootId = currentSession?.root_id || currentRootId || "";
  const sessionHistoryKey = currentSession?.key || currentSession?.session_key || "";

  useEffect(() => {
    if (isBTWModeActive && !isMobile) {
      requestAnimationFrame(() => editorRef.current?.focus());
    }
  }, [isBTWModeActive, btwMode?.anchorSeq, isMobile]);

  useEffect(() => {
    if (!supportsEffort) {
      if (effort) {
        setEffort("");
      }
      return;
    }
    if (effort && !availableEfforts.includes(effort)) {
      const defaultEffort = getAgentDefaults(selectedAgent).effort;
      setEffort(defaultEffort && availableEfforts.includes(defaultEffort) ? defaultEffort : "");
    }
  }, [supportsEffort, effort, availableEfforts, selectedAgent, isCodexEffortAgent]);

  useEffect(() => {
    if (!supportsServiceTier) {
      return;
    }
    if (fastService === "on" && !selectedAgent?.supports_fast_service) {
      setFastService(getAgentDefaults(selectedAgent).fastService);
    }
  }, [supportsServiceTier, fastService, selectedAgent]);

  useEffect(() => {
    setInputHistoryIndex(null);
    inputHistoryDraftRef.current = "";
  }, [sessionHistoryKey]);

  useEffect(() => {
    if (inputHistoryIndex !== null && inputHistoryIndex >= inputHistory.length) {
      setInputHistoryIndex(null);
      inputHistoryDraftRef.current = "";
    }
  }, [inputHistory.length, inputHistoryIndex]);

  const dismissCandidates = useCallback(() => {
    candidateAbortRef.current?.abort();
    setCandidates([]);
    setCandidatesLoading(false);
    setCandidatesTruncatedInfo(null);
    setActiveCandidateIndex(0);
  }, []);

  useEffect(() => () => candidateAbortRef.current?.abort(), []);

  useEffect(() => {
    if (mode !== "command") {
      return;
    }
    if (!isFocused) {
      dismissCandidates();
      setActiveToken(null);
    }
  }, [dismissCandidates, mode, isFocused]);

  useEffect(() => {
    return () => {
      revokePendingAttachments(pendingAttachmentsRef.current);
    };
  }, []);

  useEffect(() => {
    if (!isFileDragOver) {
      return;
    }
    const clearDragState = () => {
      fileDragDepthRef.current = 0;
      setIsFileDragOver(false);
    };
    window.addEventListener("dragend", clearDragState);
    window.addEventListener("drop", clearDragState);
    window.addEventListener("blur", clearDragState);
    return () => {
      window.removeEventListener("dragend", clearDragState);
      window.removeEventListener("drop", clearDragState);
      window.removeEventListener("blur", clearDragState);
    };
  }, [isFileDragOver]);

  useEffect(() => {
    if (sending || !currentRootId || isBTWModeActive) {
      fileDragDepthRef.current = 0;
      setIsFileDragOver(false);
    }
  }, [sending, currentRootId, isBTWModeActive]);

  useEffect(() => {
    if (!activeToken || !currentRootId || (activeToken.type === "slash" && mode !== "command" && !agent)) {
      dismissCandidates();
      return;
    }
    const isSlashSkillSearch = activeToken.type === "slash" && mode !== "command";
    const btwCandidateMatch =
      isSlashSkillSearch && supportsBTW
        ? buildBTWCandidate(activeToken.query, t("btw.commandDescription"))
        : null;
    const btwCandidateItem: CandidateItem | null = btwCandidateMatch
      ? {
          name: "btw",
          type: "slash_command",
          description: btwCandidateMatch.description,
        }
      : null;
    if (isSlashSkillSearch) {
      setCandidates([]);
      setCandidatesTruncatedInfo(null);
      setActiveCandidateIndex(0);
      setCandidatesLoading(true);
    } else {
      setCandidatesLoading(false);
    }
    const controller = new AbortController();
    candidateAbortRef.current?.abort();
    candidateAbortRef.current = controller;
    const timer = window.setTimeout(() => {
      if (controller.signal.aborted) return;
      fetchCandidatesWithMeta({
        rootId: currentRootId,
        type: activeToken.type === "file"
          ? "file"
          : activeToken.type === "prompt"
            ? "prompt"
            : activeToken.type === "command" || mode === "command"
              ? "command"
              : "skill",
        query: activeToken.query,
        agent: isSlashSkillSearch ? agent : undefined,
        sessionKey: isSlashSkillSearch ? activeSessionKey : undefined,
        signal: controller.signal,
      })
        .then((result) => {
          if (controller.signal.aborted) return;
          const items = result.items;
          const supportsPlanCommand =
            activeToken.type !== "slash" ||
            mode === "command" ||
            ["codex", "claude"].includes(agent.trim().toLowerCase());
          const filteredItems = supportsPlanCommand
            ? items
            : items.filter(
                (item) =>
                  item.type !== "slash_command" ||
                  item.name.trim().toLowerCase() !== "plan",
              );
          const mergedItems = btwCandidateItem
            ? [
                btwCandidateItem,
                ...filteredItems.filter(
                  (item) =>
                    !(item.type === "slash_command" && item.name.trim().toLowerCase() === "btw"),
                ),
              ]
            : filteredItems;
          const nextItems = activeToken.type === "command"
            ? mergedItems.filter((item) => item.name.trim() !== activeToken.query.trim())
            : mergedItems;
          setCandidates(nextItems);
          setCandidatesLoading(false);
          if (result.truncated && nextItems.length > 0) {
            const delta = nextItems.length - items.length;
            setCandidatesTruncatedInfo({
              shown: nextItems.length,
              total: Math.max(nextItems.length, result.total + delta),
            });
          } else {
            setCandidatesTruncatedInfo(null);
          }
          setActiveCandidateIndex(activeToken.type === "command" ? -1 : 0);
        })
        .catch((err) => {
          if (controller.signal.aborted) return;
          console.error("Failed to fetch candidates:", err);
          setCandidates(btwCandidateItem ? [btwCandidateItem] : []);
          setCandidatesLoading(false);
          setCandidatesTruncatedInfo(null);
          setActiveCandidateIndex(0);
        });
    }, CANDIDATE_FETCH_DEBOUNCE_MS);
    return () => {
      window.clearTimeout(timer);
      controller.abort();
    };
  }, [activeToken, currentRootId, agent, mode, promptCandidateRefresh, activeSessionKey, supportsBTW, t, dismissCandidates]);

  useEffect(() => {
    if (activeToken?.type === "prompt") {
      return;
    }
    setAddingPrompt(false);
    setNewPromptText("");
    setPromptSaveError("");
  }, [activeToken?.type]);

  useEffect(() => {
    if (candidates.length === 0) {
      candidateItemRefs.current = [];
      return;
    }
    if (activeCandidateIndex < 0) {
      return;
    }
    const activeItem = candidateItemRefs.current[activeCandidateIndex];
    if (!activeItem) {
      return;
    }
    activeItem.scrollIntoView({ block: "nearest" });
  }, [candidates, activeCandidateIndex]);

  const syncEditorHeight = useCallback(() => {
    const height = editorRef.current?.getHeight() || 44;
    setIsMultiLine(height > 50);
  }, []);

  useEffect(() => {
    if (!editDraftRequest) {
      return;
    }
    const incoming = editDraftRequest.content || "";
    // append 模式（接力包填入）：已有草稿时拼在后面，空草稿才直接放入
    const existing = serializedInput.trim();
    const nextText = editDraftRequest.mode === "append" && existing
      ? `${serializedInput.replace(/\s+$/, "")}\n\n${incoming}`
      : incoming;
    editorRef.current?.setText(nextText);
    setSerializedInput(nextText);
    setActiveToken(null);
    dismissCandidates();
    requestAnimationFrame(() => {
      syncEditorHeight();
      editorRef.current?.focus();
    });
  }, [dismissCandidates, editDraftRequest, syncEditorHeight]);

  const appendPendingAttachments = useCallback((files: File[]) => {
    if (files.length === 0) {
      return;
    }
    setPendingAttachments((prev) => [...prev, ...files.map(buildPendingAttachment)]);
  }, []);

  const handleAttachmentPreviewError = useCallback((id: string) => {
    setPendingAttachments((prev) =>
      prev.map((item) => {
        if (item.id !== id) {
          return item;
        }
        revokePendingAttachment(item);
        return { ...item, previewUrl: undefined };
      }),
    );
  }, []);

  const handleEditorChange = useCallback((payload: {
    serializedText: string;
    displayText: string;
    activeToken: { type: "file" | "slash" | "prompt" | "command"; query: string } | null;
  }) => {
    const previousSerialized = serializedInputRef.current;
    serializedInputRef.current = payload.serializedText;
    setSerializedInput(payload.serializedText);
    if (!applyingInputHistoryRef.current && inputHistoryIndex !== null && payload.serializedText !== previousSerialized) {
      setInputHistoryIndex(null);
      inputHistoryDraftRef.current = payload.serializedText;
    }
    if (mode === "command") {
      const query = payload.displayText.trim();
      if (!query) {
        suppressedCommandCandidateTextRef.current = "";
        setActiveToken(null);
      } else if (payload.activeToken) {
        suppressedCommandCandidateTextRef.current = "";
        setActiveToken(payload.activeToken);
      } else if (query === suppressedCommandCandidateTextRef.current) {
        setActiveToken(null);
      } else {
        suppressedCommandCandidateTextRef.current = "";
        setActiveToken({ type: "command", query });
      }
    } else {
      suppressedCommandCandidateTextRef.current = "";
      setActiveToken(payload.activeToken);
    }
    if (payload.displayText.trim().length === 0) {
      setIsMultiLine(false);
      return;
    }
    requestAnimationFrame(syncEditorHeight);
  }, [inputHistoryIndex, mode, syncEditorHeight]);

  const applyInputHistoryAt = useCallback((index: number | null) => {
    const nextText = index === null ? inputHistoryDraftRef.current : inputHistory[index] || "";
    applyingInputHistoryRef.current = true;
    editorRef.current?.setText(nextText);
    setSerializedInput(nextText);
    setInputHistoryIndex(index);
    setActiveToken(null);
    dismissCandidates();
    requestAnimationFrame(() => {
      applyingInputHistoryRef.current = false;
      syncEditorHeight();
    });
  }, [dismissCandidates, inputHistory, syncEditorHeight]);

  const navigateInputHistory = useCallback((direction: "previous" | "next"): boolean => {
    if (inputHistory.length === 0) {
      return false;
    }
    if (direction === "previous") {
      if (inputHistoryIndex === null) {
        inputHistoryDraftRef.current = serializedInput;
        applyInputHistoryAt(inputHistory.length - 1);
        return true;
      }
      if (inputHistoryIndex > 0) {
        applyInputHistoryAt(inputHistoryIndex - 1);
      }
      return true;
    }
    if (inputHistoryIndex === null) {
      return false;
    }
    if (inputHistoryIndex < inputHistory.length - 1) {
      applyInputHistoryAt(inputHistoryIndex + 1);
    } else {
      applyInputHistoryAt(null);
    }
    return true;
  }, [applyInputHistoryAt, inputHistory, inputHistoryIndex, serializedInput]);

  const applyCandidate = useCallback((candidate: CandidateItem) => {
    if (!activeToken) return;
    dismissCandidates();
    if (
      candidate.type === "slash_command" &&
      candidate.name.trim().toLowerCase() === "btw" &&
      supportsBTW
    ) {
      suppressedCommandCandidateTextRef.current = "";
      const needle = `/${activeToken.query}`;
      const idx = serializedInput.lastIndexOf(needle);
      const nextText =
        idx >= 0
          ? `${serializedInput.slice(0, idx)}${serializedInput.slice(idx + needle.length)}`.trimStart()
          : "";
      if (nextText) {
        editorRef.current?.setText(nextText);
      } else {
        editorRef.current?.clear();
      }
      setSerializedInput(nextText);
      setActiveToken(null);
      onEnterBTWMode?.();
      editorRef.current?.focus();
      syncEditorHeight();
      return;
    }
    if (candidate.type === "command") {
      suppressedCommandCandidateTextRef.current = candidate.name.trim();
      editorRef.current?.setText(candidate.name);
    } else if (mode === "command" && candidate.type === "file") {
      suppressedCommandCandidateTextRef.current = "";
      const nextText = replaceActiveTokenText(serializedInput, activeToken, candidate.name);
      editorRef.current?.setText(nextText);
      setSerializedInput(nextText);
    } else {
      suppressedCommandCandidateTextRef.current = "";
      editorRef.current?.insertCandidate(candidate.type, candidate.name);
    }
    editorRef.current?.focus();
    syncEditorHeight();
  }, [activeToken, dismissCandidates, mode, onEnterBTWMode, serializedInput, supportsBTW, syncEditorHeight]);

  const cancelAddPrompt = useCallback(() => {
    if (savingPrompt) return;
    setAddingPrompt(false);
    setNewPromptText("");
    setPromptSaveError("");
    requestAnimationFrame(() => editorRef.current?.focus());
  }, [savingPrompt]);

  const submitNewPrompt = useCallback(async () => {
    const text = newPromptText.trim();
    if (!text || savingPrompt) return;
    setSavingPrompt(true);
    setPromptSaveError("");
    try {
      await savePrompt(text);
      setAddingPrompt(false);
      setNewPromptText("");
      setPromptCandidateRefresh((value) => value + 1);
      requestAnimationFrame(() => editorRef.current?.focus());
    } catch (error) {
      setPromptSaveError(String((error as Error)?.message || t("action.addPromptFailed")));
    } finally {
      setSavingPrompt(false);
    }
  }, [newPromptText, savingPrompt, t]);

  const removePrompt = useCallback(async (text: string) => {
    if (deletingPrompt) return;
    setDeletingPrompt(text);
    setPromptSaveError("");
    try {
      await deletePrompt(text);
      setCandidates((items) => items.filter((item) => item.type !== "prompt" || item.name !== text));
      setActiveCandidateIndex(0);
      setPromptCandidateRefresh((value) => value + 1);
    } catch (error) {
      setPromptSaveError(String((error as Error)?.message || t("action.deletePromptFailed")));
    } finally {
      setDeletingPrompt("");
    }
  }, [deletingPrompt, t]);

  const handleSend = useCallback(async () => {
    if (currentSession?.key?.startsWith("pending-")) return;
    const messageText = serializedInput.trim();
    if ((!messageText && pendingAttachments.length === 0) || !isConnected || sending || (mode !== "command" && !agent)) return;
    const btwCommand =
      mode !== "command"
        ? parseBTWCommand(messageText)
        : { isBTW: false, question: "" };
    if (btwCommand.isBTW || isBTWModeActive) {
      if (pendingAttachments.length > 0) {
        reportError("session.create_failed", t("btw.errorAttachmentsUnsupported"));
        return;
      }
      if (!supportsBTW) {
        const reason = !btwAgentSupported
          ? t("btw.errorUnsupported")
          : isCurrentSessionBTW
            ? t("btw.errorNestedNotAllowed")
            : t("btw.errorSessionRequired");
        reportError("session.create_failed", reason);
        return;
      }
      const question = btwCommand.isBTW ? btwCommand.question : messageText;
      if (!question) {
        onEnterBTWMode?.();
        editorRef.current?.clear();
        setSerializedInput("");
        setActiveToken(null);
        dismissCandidates();
        if (!isMobile) {
          requestAnimationFrame(() => editorRef.current?.focus());
        }
        return;
      }
      setSending(true);
      dismissCandidates();
      try {
        const ok = await onSendBTW?.(question, {
          anchorSeq: btwMode?.anchorSeq,
          quote: btwMode?.quote,
        });
        if (ok !== false) {
          editorRef.current?.clear();
          setSerializedInput("");
          setInputHistoryIndex(null);
          inputHistoryDraftRef.current = "";
          setActiveToken(null);
          setIsMultiLine(false);
          onExitBTWMode?.();
          if (isMobile) {
            requestAnimationFrame(() => editorRef.current?.blur());
          }
        }
      } catch {
        // Error already reported by caller; keep draft and BTW mode intact.
      } finally {
        setSending(false);
        if (!isMobile) {
          requestAnimationFrame(() => editorRef.current?.focus());
        }
      }
      return;
    }
    const planCommand = pendingAttachments.length === 0 ? parsePlanCommand(messageText) : null;
    if (planCommand !== null) {
      const planContent = stripPlanCommandPrefix(messageText);
      if (!planContent) {
        setSending(true);
        try {
          await onSetPlanMode?.(planCommand, planSessionKey, planRootId);
          editorRef.current?.clear();
          setSerializedInput("");
          setActiveToken(null);
          dismissCandidates();
        } finally {
          setSending(false);
          if (!isMobile) {
            requestAnimationFrame(() => editorRef.current?.focus());
          }
        }
        return;
      }
    }
    setSending(true);
    setUploadProgress(null);
    dismissCandidates();
    try {
      let attachmentTokens = "";
      if (pendingAttachments.length > 0) {
        if (!currentRootId) {
          reportError("file.write_failed", t("action.uploadNoProject"));
          return;
        }
        const uploadAbort = new AbortController();
        uploadAbortRef.current = uploadAbort;
        const uploaded = await uploadFiles({
          rootId: currentRootId,
          files: pendingAttachments.map((attachment) => attachment.file),
          onProgress: setUploadProgress,
          signal: uploadAbort.signal,
        });
        attachmentTokens = uploaded
          .map((file) => `[file: ${file.agent_path || file.path}]`)
          .join("\n");
      }
      const payload = [messageText, attachmentTokens].filter(Boolean).join("\n");
      if (!payload) {
        return;
      }
      await onSendMessage?.(
        payload,
        mode,
        mode === "command" ? "" : agent,
        model || undefined,
        agentMode || undefined,
        supportsEffort ? effort || undefined : undefined,
        supportsServiceTier ? fastService : undefined,
        mode === "command" ? shell || undefined : undefined,
        !currentSession && mode !== "command" && currentRootIsGitRepo
          ? {
              create: createWorktree,
              branchMode: worktreeBranchMode,
              branch: worktreeBranchMode === "existing" ? worktreeBranch : "",
            }
          : undefined,
      );
      editorRef.current?.clear();
      setSerializedInput("");
      setInputHistoryIndex(null);
      inputHistoryDraftRef.current = "";
      setActiveToken(null);
      dismissCandidates();
      setPendingAttachments((prev) => {
        prev.forEach((attachment) => {
          if (attachment.previewUrl) {
            URL.revokeObjectURL(attachment.previewUrl);
          }
        });
        return [];
      });
      onClearFileContext?.();
      setIsMultiLine(false);
      setCreateWorktree(false);
      setWorktreeBranchMode("new");
      setWorktreeBranch("");
      if (isMobile) {
        requestAnimationFrame(() => editorRef.current?.blur());
      }
    } catch (err) {
      if (!isUploadAbortError(err)) {
        reportError("file.write_failed", String((err as Error)?.message || t("action.uploadFailed")));
      }
    } finally {
      uploadAbortRef.current = null;
      setSending(false);
      setUploadProgress(null);
      if (!isMobile) {
        requestAnimationFrame(() => editorRef.current?.focus());
      }
    }
  }, [serializedInput, pendingAttachments, isConnected, sending, mode, agent, currentRootId, planSessionKey, planRootId, onSetPlanMode, isMobile, model, agentMode, onSendMessage, onClearFileContext, supportsEffort, effort, supportsServiceTier, fastService, shell, t, currentSession, currentRootIsGitRepo, createWorktree, worktreeBranchMode, worktreeBranch, isBTWModeActive, supportsBTW, btwAgentSupported, isCurrentSessionBTW, onEnterBTWMode, onExitBTWMode, onSendBTW, btwMode, dismissCandidates]);

  const handleCancel = useCallback(async () => {
    const sessionKey = currentSession?.key;
    if (!sessionKey || cancelling) return;
    setCancelling(true);
    try {
      await onCancelCurrentTurn?.(sessionKey, currentSession?.root_id);
    } finally {
      setCancelling(false);
    }
  }, [currentSession?.key, currentSession?.root_id, cancelling, onCancelCurrentTurn]);

  const startEditQueuedMessage = useCallback((item: QueuedMessageInfo) => {
    setEditingQueueId(item.id);
    setEditingQueueText(item.content || "");
  }, []);

  const saveEditQueuedMessage = useCallback(async () => {
    const queueId = editingQueueId;
    const nextText = editingQueueText.trim();
    if (!queueId || !nextText) return;
    await onUpdateQueuedMessage?.(queueId, nextText);
    setEditingQueueId(null);
    setEditingQueueText("");
  }, [editingQueueId, editingQueueText, onUpdateQueuedMessage]);

  const cancelEditQueuedMessage = useCallback(() => {
    setEditingQueueId(null);
    setEditingQueueText("");
  }, []);

  useEffect(() => {
    if (!editingQueueId) return;
    if (!queuedMessages.some((item) => item.id === editingQueueId)) {
      cancelEditQueuedMessage();
    }
  }, [cancelEditQueuedMessage, editingQueueId, queuedMessages]);

  useEffect(() => {
    const currentIds = new Set(queuedMessages.map((item) => item.id));
    for (const id of restoredQueueIdsRef.current) {
      if (!currentIds.has(id)) {
        restoredQueueIdsRef.current.delete(id);
      }
    }
  }, [queuedMessages]);

  useEffect(() => {
    lastEscAtRef.current = 0;
    lastHandledEscapeEventRef.current = null;
    restoredQueueIdsRef.current.clear();
  }, [activeSessionKey]);

  const isCompositionActive = useCallback((event?: KeyboardEvent | null) => {
    const nativeEvent = event as (KeyboardEvent & { isComposing?: boolean; keyCode?: number }) | null | undefined;
    return isComposingRef.current
      || performance.now() < compositionGuardUntilRef.current
      || !!nativeEvent?.isComposing
      || nativeEvent?.keyCode === 229;
  }, []);

  const canCancelSession =
    !!currentSession?.pending &&
    !!currentSession?.key &&
    !currentSession.key.startsWith("pending-");

  const restoreQueuedMessagesToInput = useCallback(() => {
    const remaining = queuedMessages.filter(
      (item) => item?.id && !restoredQueueIdsRef.current.has(item.id),
    );
    if (remaining.length === 0) {
      return false;
    }
    const nextText = prependQueuedMessagesToDraft(
      remaining.map((item) => item.content || ""),
      serializedInputRef.current,
    );
    for (const item of remaining) {
      restoredQueueIdsRef.current.add(item.id);
    }
    serializedInputRef.current = nextText;
    editorRef.current?.setText(nextText);
    setSerializedInput(nextText);
    setActiveToken(null);
    dismissCandidates();
    setInputHistoryIndex(null);
    requestAnimationFrame(() => {
      syncEditorHeight();
      if (!isMobile) {
        editorRef.current?.focus();
      }
    });
    for (const item of remaining) {
      void onRemoveQueuedMessage?.(item.id);
    }
    return true;
  }, [dismissCandidates, isMobile, onRemoveQueuedMessage, queuedMessages, syncEditorHeight]);

  const showSlashCandidatesLoading =
    activeToken?.type === "slash" && mode !== "command" && candidatesLoading;
  const candidateMenuOpen = Boolean(
    activeToken && (candidates.length > 0 || showSlashCandidatesLoading || activeToken.type === "prompt"),
  );
  const candidateMenuMaxHeight = useAvailableHeightAbove({
    open: candidateMenuOpen,
    anchorRef: composerInputBoxRef,
    gap: 8,
    margin: 8,
    maxCap: isMobile ? 416 : 320,
    deps: [
      isMobile,
      isMultiLine,
      candidates.length,
      showSlashCandidatesLoading,
      addingPrompt,
      queuedMessages.length,
      pendingAttachments.length,
    ],
  });

  const handleActionBarEscape = useCallback(
    (event: KeyboardEvent) => {
      if (lastHandledEscapeEventRef.current === event) {
        return;
      }
      lastHandledEscapeEventRef.current = event;
      const now = performance.now();
      const hasRemainingQueued = queuedMessages.some(
        (item) => item?.id && !restoredQueueIdsRef.current.has(item.id),
      );
      const isDoublePress =
        lastEscAtRef.current > 0 && now - lastEscAtRef.current <= ESC_DOUBLE_PRESS_WINDOW_MS;
      const action = resolveEscapeAction({
        isDoublePress,
        canCancelSession,
        isEditingQueue: editingQueueId !== null,
        hasCandidates: candidates.length > 0 || showSlashCandidatesLoading,
        isBTWMode: isBTWModeActive,
        hasQueuedMessages: hasRemainingQueued,
      });

      if (action.kind === "interrupt") {
        lastEscAtRef.current = 0;
        event.preventDefault();
        event.stopPropagation();
        if (action.cancelQueueEdit) {
          cancelEditQueuedMessage();
        }
        if (action.closeCandidates) {
          dismissCandidates();
        }
        if (action.exitBTW) {
          onExitBTWMode?.();
        }
        if (action.restoreQueue) {
          restoreQueuedMessagesToInput();
        }
        void handleCancel();
        return;
      }

      lastEscAtRef.current = now;
      if (action.kind === "cancel_queue_edit") {
        event.preventDefault();
        event.stopPropagation();
        cancelEditQueuedMessage();
        return;
      }
      if (action.kind === "close_candidates") {
        event.preventDefault();
        event.stopPropagation();
        dismissCandidates();
        return;
      }
      if (action.kind === "exit_btw") {
        event.preventDefault();
        event.stopPropagation();
        onExitBTWMode?.();
        return;
      }
      if (action.kind === "restore_queue") {
        event.preventDefault();
        event.stopPropagation();
        restoreQueuedMessagesToInput();
      }
    },
    [
      canCancelSession,
      cancelEditQueuedMessage,
      candidates.length,
      dismissCandidates,
      editingQueueId,
      handleCancel,
      isBTWModeActive,
      onExitBTWMode,
      queuedMessages,
      restoreQueuedMessagesToInput,
      showSlashCandidatesLoading,
    ],
  );

  const handleKeyDown = useCallback((e: React.KeyboardEvent<HTMLDivElement>) => {
    if (isCompositionActive(e.nativeEvent)) {
      return;
    }
    if (e.key !== "Enter" && !e.repeat && matchesSendShortcut(e.nativeEvent, sendShortcut)) {
      e.preventDefault();
      e.stopPropagation();
      void handleSend();
      return;
    }
    if (e.key === "Escape") {
      if (!e.repeat) {
        handleActionBarEscape(e.nativeEvent);
      }
      return;
    }
    if (candidates.length > 0) {
      if (e.key === "ArrowDown") {
        e.preventDefault();
        setActiveCandidateIndex((prev) => (prev < 0 ? 0 : (prev + 1) % candidates.length));
        return;
      }
      if (e.key === "ArrowUp") {
        e.preventDefault();
        setActiveCandidateIndex((prev) => (prev < 0 ? candidates.length - 1 : (prev - 1 + candidates.length) % candidates.length));
        return;
      }
      if (e.key === "Tab") {
        e.preventDefault();
        if (activeCandidateIndex >= 0) {
          applyCandidate(candidates[activeCandidateIndex]);
        }
        return;
      }
    }
    if (!activeToken && !e.altKey && !e.ctrlKey && !e.metaKey && !e.shiftKey) {
      if (
        e.key === "ArrowUp" &&
        inputHistory.length > 0 &&
        editorRef.current?.isSelectionOnFirstLine() &&
        navigateInputHistory("previous")
      ) {
        e.preventDefault();
        e.stopPropagation();
        return;
      }
      if (
        e.key === "ArrowDown" &&
        inputHistoryIndex !== null &&
        editorRef.current?.isSelectionOnLastLine() &&
        navigateInputHistory("next")
      ) {
        e.preventDefault();
        e.stopPropagation();
      }
    }
  }, [candidates, activeCandidateIndex, applyCandidate, handleSend, handleActionBarEscape, isCompositionActive, activeToken, inputHistory.length, inputHistoryIndex, navigateInputHistory, sendShortcut]);

  const isSelectedAgentUnavailable = agents.length > 0 ? agents.find((a) => a.name === agent)?.available === false : false;
  const hasDraft = !!serializedInput.trim() || pendingAttachments.length > 0;
  const canSend = hasDraft && isConnected && !sending && !currentSession?.key?.startsWith("pending-") && (mode === "command" || !!agent);
  const showSendQueueHead =
    !isBTWModeActive &&
    !!currentSession?.pending &&
    !!currentSession?.key &&
    !hasDraft &&
    queuedMessages.length > 0 &&
    isConnected &&
    !sending;
  const isModeLocked = !!currentSession;

  const handleEditorEnter = useCallback((event: KeyboardEvent | null) => {
    if (isCompositionActive(event)) {
      // Stop Lexical's plain-text Enter handler without preventing the native
      // event, so an IME can finish committing its composition text.
      return true;
    }
    if (event && !event.repeat && matchesSendShortcut(event, sendShortcut)) {
      event.preventDefault();
      event.stopPropagation();
      void handleSend();
      return true;
    }
    if (event?.shiftKey) {
      return false;
    }
    if (candidates.length > 0) {
      if (activeCandidateIndex >= 0) {
        event?.preventDefault();
        event?.stopPropagation();
        applyCandidate(candidates[activeCandidateIndex]);
        return true;
      }
      if (mode !== "command") {
        event?.preventDefault();
        event?.stopPropagation();
        applyCandidate(candidates[0]);
        return true;
      }
    }
    const emptyEnterAction = resolveEmptyEnterAction({
      hasDraft,
      isPending: !!currentSession?.pending,
      hasSessionKey: !!activeSessionKey,
      supportsSteer,
      queuedCount: queuedMessages.length,
      isComposing: false,
      shiftKey: !!event?.shiftKey,
      hasCandidates: candidates.length > 0,
      isBTWMode: isBTWModeActive,
    });
    if (emptyEnterAction === "steer_queue_head" || emptyEnterAction === "send_queue_head") {
      event?.preventDefault();
      event?.stopPropagation();
      const head = queuedMessages[0];
      if (head?.id) {
        void onSendQueuedMessageNow?.(head.id);
      }
      return true;
    }
    if (emptyEnterAction === "noop") {
      event?.preventDefault();
      event?.stopPropagation();
      return true;
    }
    if (!isMobile || (mobileEnterKeySends && mode === "chat")) {
      event?.preventDefault();
      event?.stopPropagation();
      void handleSend();
      return true;
    }
    return false;
  }, [candidates, activeCandidateIndex, applyCandidate, handleSend, isCompositionActive, isMobile, mobileEnterKeySends, mode, sendShortcut, hasDraft, currentSession?.pending, activeSessionKey, supportsSteer, queuedMessages, isBTWModeActive, onSendQueuedMessageNow]);

  const handleEditorPaste = useCallback((event: React.ClipboardEvent<HTMLDivElement>) => {
    if (sending || !currentRootId) {
      return;
    }
    const imageFiles = extractClipboardImageFiles(event.clipboardData);
    if (imageFiles.length === 0) {
      return;
    }
    event.preventDefault();
    if (isBTWModeActive) {
      reportError("session.create_failed", t("btw.errorAttachmentsUnsupported"));
      return;
    }
    appendPendingAttachments(imageFiles);
  }, [appendPendingAttachments, currentRootId, isBTWModeActive, sending, t]);

  const canAcceptFileDrop = !!currentRootId && !sending && !isBTWModeActive;

  const handleComposerDragEnter = useCallback((event: React.DragEvent<HTMLDivElement>) => {
    if (!hasDraggedFiles(event.dataTransfer)) {
      return;
    }
    event.preventDefault();
    fileDragDepthRef.current += 1;
    if (canAcceptFileDrop) {
      setIsFileDragOver(true);
    }
  }, [canAcceptFileDrop]);

  const handleComposerDragOver = useCallback((event: React.DragEvent<HTMLDivElement>) => {
    if (!hasDraggedFiles(event.dataTransfer)) {
      return;
    }
    event.preventDefault();
    if (event.dataTransfer) {
      event.dataTransfer.dropEffect = canAcceptFileDrop ? "copy" : "none";
    }
    if (canAcceptFileDrop && !isFileDragOver) {
      setIsFileDragOver(true);
    }
  }, [canAcceptFileDrop, isFileDragOver]);

  const handleComposerDragLeave = useCallback((event: React.DragEvent<HTMLDivElement>) => {
    if (fileDragDepthRef.current === 0 && !isFileDragOver) {
      return;
    }
    const related = event.relatedTarget as Node | null;
    if (related && event.currentTarget.contains(related)) {
      return;
    }
    fileDragDepthRef.current = Math.max(0, fileDragDepthRef.current - 1);
    if (fileDragDepthRef.current === 0 || !related) {
      fileDragDepthRef.current = 0;
      setIsFileDragOver(false);
    }
  }, [isFileDragOver]);

  const handleComposerDrop = useCallback((event: React.DragEvent<HTMLDivElement>) => {
    fileDragDepthRef.current = 0;
    setIsFileDragOver(false);
    if (!hasDraggedFiles(event.dataTransfer)) {
      return;
    }
    event.preventDefault();
    event.stopPropagation();
    if (sending) {
      return;
    }
    if (!currentRootId) {
      reportError("file.write_failed", t("action.uploadNoProject"));
      return;
    }
    if (isBTWModeActive) {
      reportError("session.create_failed", t("btw.errorAttachmentsUnsupported"));
      return;
    }
    const { files, skippedDirectories } = extractDroppedFiles(event.dataTransfer);
    if (files.length > 0) {
      appendPendingAttachments(files);
    }
    if (skippedDirectories > 0) {
      reportError("file.write_failed", t("action.dropDirectoryUnsupported"));
    }
  }, [appendPendingAttachments, currentRootId, isBTWModeActive, sending, t]);

  useEffect(() => {
    const onWindowEscape = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.key !== "Escape" || isCompositionActive(event) || event.repeat) {
        return;
      }
      if (typeof document !== "undefined" && document.querySelector('[data-btw-drawer="1"], dialog[open]')) {
        return;
      }
      const target = event.target instanceof HTMLElement ? event.target : null;
      const editable = target?.closest('input, textarea, select, [contenteditable="true"], [contenteditable=""]');
      if (editable && !actionBarRootRef.current?.contains(editable)) {
        return;
      }
      handleActionBarEscape(event);
    };
    window.addEventListener("keydown", onWindowEscape);
    return () => window.removeEventListener("keydown", onWindowEscape);
  }, [handleActionBarEscape, isCompositionActive]);

  const inputPlaceholder = isBTWModeActive
    ? t("btw.placeholder")
    : mode === "chat"
      ? !isFocused && placeholderVariant !== 0
        ? t(placeholderVariant === 1 ? "action.placeholder.tip" : "action.placeholder.quickSwitch")
        : t(currentSession ? "action.placeholder.continueSession" : "action.placeholder.newSession")
      : t(mode === "command" ? "action.placeholder.command" : "action.placeholder.plugin");
  const inputControlsRightOffset = isMobile ? 6 : 8;
  const singleLineRightInset = mode === "command" ? (isMobile ? 84 : 108) : isMobile ? 116 : 140;
  const editorRightInset = isMultiLine
    ? 14
    : Math.ceil(Math.max(singleLineRightInset, inputControlsWidth + inputControlsRightOffset + 8));
  const editorBottomInset = isMultiLine ? 44 : 12;
  const editorMinHeight = isMobile ? 46 : 48;
  const mobileFileSidebarButton = isMobile ? (
    <button
      type="button"
      className="mindfs-mobile-drawer-btn"
      onClick={onToggleLeftSidebar}
      style={{
        width: "26px",
        height: "44px",
        borderRadius: "9px",
        border: "none",
        background: "transparent",
        color: "var(--text-secondary)",
        opacity: 0.74,
        display: "inline-flex",
        alignItems: "center",
        justifyContent: "center",
        cursor: "pointer",
        padding: 0,
        outline: "none",
        boxShadow: "none",
        WebkitTapHighlightColor: "transparent" as any,
        overflow: "hidden",
      }}
      aria-label={t("sidebar.openFile")}
      title={t("sidebar.file")}
    >
      <svg xmlns="http://www.w3.org/2000/svg" width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.9" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
        <rect x="3" y="4" width="18" height="16" rx="3" />
        <line x1="9" y1="4" x2="9" y2="20" />
        <line x1="13" y1="9" x2="17" y2="9" />
        <line x1="13" y1="13" x2="16" y2="13" />
      </svg>
    </button>
  ) : null;
  const mobileSessionSidebarButton = isMobile ? (
    <button
      type="button"
      className="mindfs-mobile-drawer-btn"
      onClick={onToggleRightSidebar}
      style={{
        width: "26px",
        height: "44px",
        borderRadius: "9px",
        border: "none",
        background: "transparent",
        color: "var(--text-secondary)",
        opacity: 0.74,
        display: "inline-flex",
        alignItems: "center",
        justifyContent: "center",
        cursor: "pointer",
        padding: 0,
        outline: "none",
        boxShadow: "none",
        WebkitTapHighlightColor: "transparent" as any,
        overflow: "hidden",
      }}
      aria-label={t("sidebar.openSession")}
      title={t("sidebar.session")}
    >
      <svg xmlns="http://www.w3.org/2000/svg" width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.9" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
        <line x1="4" y1="7" x2="20" y2="7" />
        <line x1="4" y1="12" x2="16" y2="12" />
        <line x1="4" y1="17" x2="20" y2="17" />
      </svg>
    </button>
  ) : null;

  const imagePreviewAttachments = pendingAttachments.filter(
    (attachment) => attachment.isImage && Boolean(attachment.previewUrl),
  );
  const fileChipAttachments = pendingAttachments.filter(
    (attachment) => !(attachment.isImage && Boolean(attachment.previewUrl)),
  );

  return (
    <div
      ref={actionBarRootRef}
      data-onboarding="action-bar"
      onDragEnter={handleComposerDragEnter}
      onDragOver={handleComposerDragOver}
      onDragLeave={handleComposerDragLeave}
      onDrop={handleComposerDrop}
      style={{
        width: "100%",
        minWidth: 0,
        padding: isMobile
          ? "16px 0 var(--mindfs-actionbar-bottom-padding, 10px)"
          : "14px 16px 12px",
        display: "flex",
        justifyContent: "center",
        boxSizing: "border-box",
        background: isMobile
          ? "linear-gradient(to top, var(--content-bg) 36%, color-mix(in srgb, var(--content-bg) 82%, transparent) 64%, color-mix(in srgb, var(--content-bg) 34%, transparent) 84%, transparent 100%)"
          : "linear-gradient(to top, var(--content-bg) 44%, color-mix(in srgb, var(--content-bg) 78%, transparent) 76%, transparent 100%)",
        pointerEvents: "none",
      }}
    >
      <div style={{ position: "relative", width: "100%", minWidth: 0, display: "flex", flexDirection: "column", gap: 0, pointerEvents: "none" }}>
        <div
            ref={overlayBarRef}
            data-actionbar-overlay="1"
            style={{
              position: "relative",
              padding: isMobile ? "0 10px 6px" : "0 6px 6px",
              zIndex: 7,
              minWidth: 0,
              display: "flex",
              alignItems: "center",
              justifyContent: "flex-end",
              flexWrap: "wrap-reverse",
              gap: isMobile ? "4px 5px" : "4px 6px",
              pointerEvents: "none",
            }}
          >
            <div
              ref={overlayLeftRef}
              data-actionbar-overlay-left="1"
              style={{
                display: "flex",
                alignItems: "flex-end",
                flexWrap: "wrap",
                gap: "6px",
                minWidth: 0,
                maxWidth: "100%",
                marginRight: "auto",
                order: 0,
                pointerEvents: "auto",
              }}
            >
              {taskGroupBadge}
              {planModeActive ? (
                <div style={{ display: "inline-flex", alignItems: "center", gap: "5px", height: "20px", padding: "0 5px 0 8px", borderRadius: "999px", border: "1px solid rgba(37, 99, 235, 0.24)", background: "linear-gradient(rgba(37, 99, 235, 0.10), rgba(37, 99, 235, 0.10)), var(--mobile-overlay-bg)", color: "#2563eb", fontSize: "11px", fontWeight: 700, lineHeight: 1, flexShrink: 0 }}>
                  <span>Plan</span>
                  <button type="button" aria-label={t("action.closePlanMode")} title={t("action.closePlanMode")} onMouseDown={(event) => event.preventDefault()} onClick={() => void onSetPlanMode?.(false, planSessionKey, planRootId)} style={{ width: "14px", height: "14px", border: "none", borderRadius: "999px", background: "transparent", color: "currentColor", display: "inline-flex", alignItems: "center", justifyContent: "center", cursor: "pointer", fontSize: "14px", lineHeight: 1, padding: 0 }}>
                    <svg xmlns="http://www.w3.org/2000/svg" width="1em" height="1em" viewBox="0 0 24 24" aria-hidden="true"><path d="M0 0h24v24H0z" fill="none" /><path fill="currentColor" fillRule="evenodd" d="M21 12a9 9 0 1 1-18 0a9 9 0 0 1 18 0M7.293 16.707a1 1 0 0 1 0-1.414L10.586 12L7.293 8.707a1 1 0 0 1 1.414-1.414L12 10.586l3.293-3.293a1 1 0 1 1 1.414 1.414L13.414 12l3.293 3.293a1 1 0 0 1-1.414 1.414L12 13.414l-3.293 3.293a1 1 0 0 1-1.414 0" clipRule="evenodd" /></svg>
                  </button>
                </div>
              ) : null}
              {isBTWModeActive ? (
                <div
                  data-btw-mode-pill="1"
                  style={{
                    display: "inline-flex",
                    alignItems: "center",
                    gap: "5px",
                    height: "20px",
                    padding: "0 6px 0 8px",
                    borderRadius: "999px",
                    border: "1px solid rgba(124, 58, 237, 0.24)",
                    background: "linear-gradient(rgba(124, 58, 237, 0.12), rgba(124, 58, 237, 0.12)), var(--mobile-overlay-bg)",
                    color: isDark ? "#c4b5fd" : "#6d28d9",
                    fontSize: "11px",
                    fontWeight: 700,
                    lineHeight: 1,
                    flexShrink: 0,
                    maxWidth: "100%",
                  }}
                >
                  <span style={{ whiteSpace: "nowrap", overflow: "hidden", textOverflow: "ellipsis" }}>
                    {btwMode?.anchorSeq
                      ? t("btw.modePillAnchored", { seq: btwMode.anchorSeq })
                      : t("btw.modePill")}
                  </span>
                  <button
                    type="button"
                    aria-label={t("btw.closeMode")}
                    title={t("btw.closeMode")}
                    onMouseDown={(event) => event.preventDefault()}
                    onClick={() => onExitBTWMode?.()}
                    style={{
                      width: "14px",
                      height: "14px",
                      border: "none",
                      borderRadius: "999px",
                      background: "transparent",
                      color: "currentColor",
                      display: "inline-flex",
                      alignItems: "center",
                      justifyContent: "center",
                      cursor: "pointer",
                      fontSize: "14px",
                      lineHeight: 1,
                      padding: 0,
                      flexShrink: 0,
                    }}
                  >
                    <svg xmlns="http://www.w3.org/2000/svg" width="1em" height="1em" viewBox="0 0 24 24" aria-hidden="true">
                      <path d="M0 0h24v24H0z" fill="none" />
                      <path fill="currentColor" fillRule="evenodd" d="M21 12a9 9 0 1 1-18 0a9 9 0 0 1 18 0M7.293 16.707a1 1 0 0 1 0-1.414L10.586 12L7.293 8.707a1 1 0 0 1 1.414-1.414L12 10.586l3.293-3.293a1 1 0 1 1 1.414 1.414L13.414 12l3.293 3.293a1 1 0 0 1-1.414 1.414L12 13.414l-3.293 3.293a1 1 0 0 1-1.414 0" clipRule="evenodd" />
                    </svg>
                  </button>
                </div>
              ) : null}
              {mode !== "command" && !currentSession && currentRootIsGitRepo ? (
                <>
                  <button type="button" className="mindfs-overlay-pill-btn" data-pill-tone={createWorktree ? undefined : "neutral"} onClick={() => setCreateWorktree((value) => !value)} disabled={sending} aria-label={createWorktree ? t("task.worktreeTitle") : t("task.noWorktreeTitle")} title={createWorktree ? t("task.worktreeTitle") : t("task.noWorktreeTitle")} style={{ ...(createWorktree ? ({ "--pill-color": "#15803d", "--pill-tint": "#16a34a" } as React.CSSProperties) : undefined), height: "20px", borderRadius: "999px", padding: createWorktree ? "0 8px" : "0 8px 0 6px", fontSize: "11px", fontWeight: 700, lineHeight: 1, cursor: sending ? "not-allowed" : "pointer", whiteSpace: "nowrap", display: "inline-flex", alignItems: "center", justifyContent: "center", gap: "3px" }}>
                    {createWorktree ? "worktree" : <><NoWorktreeIcon size={12} />worktree</>}
                  </button>
                  {createWorktree ? <><WorktreeBranchSelector branchMode={worktreeBranchMode} branch={worktreeBranch} branches={worktreeBranches.branches} disabled={sending} maxWidth={isMobile ? 150 : 240} menuAlign={isMobile ? "left" : "right"} menuPlacement="top" onChange={(nextMode, nextBranch) => { setWorktreeBranchMode(nextMode); setWorktreeBranch(nextBranch); }} />{worktreeBranchesLoading ? <span style={{ fontSize: "11px", color: "var(--text-secondary)", whiteSpace: "nowrap" }}>{t("common.loading")}</span> : worktreeBranchError ? <span title={worktreeBranchError} style={{ fontSize: "11px", color: "#b45309", whiteSpace: "nowrap" }}>{t("common.loadingFailed")}</span> : null}</> : null}
                </>
              ) : null}
            </div>
            <div
              ref={overlayStatusRef}
              data-actionbar-overlay-status="1"
              style={{
                pointerEvents: "auto",
                order: overlayQuotaFirst ? 2 : 1,
                display: "inline-flex",
                alignItems: "flex-end",
                flexWrap: "wrap",
                justifyContent: "flex-end",
                gap: "4px 5px",
                minWidth: 0,
                maxWidth: "100%",
              }}
            >
              {sessionStatusBadge}
            </div>
            <div
              ref={overlayQuotaRef}
              data-actionbar-overlay-quota="1"
              style={{
                pointerEvents: "auto",
                order: overlayQuotaFirst ? 1 : 2,
                display: "inline-flex",
                alignItems: "center",
                flexWrap: "wrap",
                justifyContent: "flex-end",
                gap: "4px 5px",
                minWidth: 0,
                maxWidth: "100%",
              }}
            >
              <AgentMemoryIndicator refreshToken={agentsVersion + agentMemoryRefreshToken} compact={isMobile} />
              <CodexRateLimitIndicator agent={agent} />
              <AntigravityQuotaIndicator agent={agent} model={model} compact={isMobile} />
            </div>
        </div>
        {queuedMessages.length > 0 ? (
          <div
            style={{
              display: "flex",
              flexDirection: "column",
              gap: "3px",
              padding: isMobile ? "0 12px 6px" : "0 0 4px",
              maxHeight: isMobile ? "116px" : "144px",
              overflowY: "auto",
              scrollbarWidth: "thin",
              pointerEvents: "auto",
            }}
          >
            {queuedMessages.map((item) => (
              <div
                key={item.id}
                style={{
                  position: "relative",
                  display: "grid",
                  gridTemplateColumns: "minmax(0, 1fr) auto",
                  alignItems: "center",
                  gap: "6px",
                  minHeight: "28px",
                  padding: "2px 3px 2px 9px",
                  border: "1px solid color-mix(in srgb, var(--accent-color) 32%, transparent)",
                  borderRadius: "8px",
                  background: "var(--panel-bg)",
                  boxShadow: isMobile ? "none" : "var(--panel-shadow)",
                }}
              >
                {editingQueueId === item.id ? (
                  <input
                    value={editingQueueText}
                    onChange={(event) => setEditingQueueText(event.currentTarget.value)}
                    onKeyDown={(event) => {
                      if (event.key === "Enter") {
                        event.preventDefault();
                        void saveEditQueuedMessage();
                      } else if (event.key === "Escape") {
                        if (!event.repeat && !isCompositionActive(event.nativeEvent)) {
                          handleActionBarEscape(event.nativeEvent);
                        }
                      }
                    }}
                    autoFocus
                    style={{
                      minWidth: 0,
                      height: "24px",
                      border: "none",
                      borderRadius: 0,
                      background: "transparent",
                      color: "var(--text-primary)",
                      fontSize: "12px",
                      padding: 0,
                      outline: "none",
                    }}
                  />
                ) : (
                  <div
                    title={item.content}
                    style={{
                      minWidth: 0,
                      overflow: "hidden",
                      textOverflow: "ellipsis",
                      whiteSpace: "nowrap",
                      fontSize: "12px",
                      color: "var(--text-secondary)",
                      lineHeight: 1.35,
                    }}
                  >
                    {item.content}
                  </div>
                )}
                <div
                  style={{
                    display: "flex",
                    alignItems: "center",
                    gap: "3px",
                  }}
                >
                  {editingQueueId === item.id ? (
                    <>
                      <button
                        type="button"
                        aria-label={t("action.queueSave")}
                        title={t("common.save")}
                        onMouseDown={(event) => event.preventDefault()}
                        onClick={() => void saveEditQueuedMessage()}
                        disabled={!editingQueueText.trim()}
                        style={{ width: "28px", height: "28px", border: "none", borderRadius: "7px", background: "transparent", color: editingQueueText.trim() ? "var(--accent-color)" : "var(--text-secondary)", display: "inline-flex", alignItems: "center", justifyContent: "center", cursor: editingQueueText.trim() ? "pointer" : "not-allowed", opacity: editingQueueText.trim() ? 1 : 0.45 }}
                      >
                        <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.4" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                          <path d="M20 6 9 17l-5-5" />
                        </svg>
                      </button>
                      <button
                        type="button"
                        aria-label={t("action.queueCancelEdit")}
                        title={t("common.cancel")}
                        onMouseDown={(event) => event.preventDefault()}
                        onClick={cancelEditQueuedMessage}
                        style={{ width: "28px", height: "28px", border: "none", borderRadius: "7px", background: "transparent", color: "var(--text-secondary)", display: "inline-flex", alignItems: "center", justifyContent: "center", cursor: "pointer" }}
                      >
                        <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.4" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                          <path d="M18 6 6 18" />
                          <path d="m6 6 12 12" />
                        </svg>
                      </button>
                    </>
                  ) : (
                    <>
                      <button
                        type="button"
                        aria-label={t("action.queueDelete")}
                        title={t("common.delete")}
                        onMouseDown={(event) => event.preventDefault()}
                        onClick={() => void onRemoveQueuedMessage?.(item.id)}
                        style={{ width: "28px", height: "28px", border: "none", borderRadius: "7px", background: "transparent", color: "#dc2626", display: "inline-flex", alignItems: "center", justifyContent: "center", cursor: "pointer" }}
                      >
                        <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                          <polyline points="3 6 5 6 21 6" />
                          <path d="M19 6l-1 14H6L5 6" />
                          <path d="M10 11v6" />
                          <path d="M14 11v6" />
                          <path d="M9 6V4h6v2" />
                        </svg>
                      </button>
                      <button
                        type="button"
                        aria-label={t("action.queueEdit")}
                        title={t("common.edit")}
                        onMouseDown={(event) => event.preventDefault()}
                        onClick={() => startEditQueuedMessage(item)}
                        style={{ width: "28px", height: "28px", border: "none", borderRadius: "7px", background: "transparent", color: "var(--text-secondary)", display: "inline-flex", alignItems: "center", justifyContent: "center", cursor: "pointer" }}
                      >
                        <span style={{ display: "inline-flex", transform: "scale(1.125)" }}>
                          {renderToolIcon("edit")}
                        </span>
                      </button>
                      <button
                        type="button"
                        data-queue-action={queueActionMode}
                        aria-label={isSteerQueueAction ? t("action.queueSteerNow") : t("action.queueSendNow")}
                        title={isSteerQueueAction ? t("action.queueSteerNow") : t("action.queueSendNow")}
                        onMouseDown={(event) => event.preventDefault()}
                        onClick={() => void onSendQueuedMessageNow?.(item.id)}
                        style={
                          isSteerQueueAction
                            ? {
                                height: "24px",
                                padding: "0 7px",
                                border: "1px solid color-mix(in srgb, var(--accent-color) 35%, transparent)",
                                borderRadius: "6px",
                                background: "color-mix(in srgb, var(--accent-color) 10%, transparent)",
                                color: "var(--accent-color)",
                                display: "inline-flex",
                                alignItems: "center",
                                justifyContent: "center",
                                gap: "3px",
                                fontSize: "11px",
                                fontWeight: 600,
                                whiteSpace: "nowrap",
                                cursor: "pointer",
                              }
                            : {
                                width: "28px",
                                height: "28px",
                                border: "none",
                                borderRadius: "7px",
                                background: "transparent",
                                color: "var(--text-secondary)",
                                display: "inline-flex",
                                alignItems: "center",
                                justifyContent: "center",
                                cursor: "pointer",
                              }
                        }
                      >
                        {isSteerQueueAction ? (
                          <>
                            <span aria-hidden="true" style={{ fontSize: "12px", lineHeight: 1 }}>↪</span>
                            <span>{t("action.queueSteerNowShort")}</span>
                          </>
                        ) : (
                          <svg xmlns="http://www.w3.org/2000/svg" width="18" height="18" viewBox="0 0 24 24" aria-hidden="true">
                            <path d="M0 0h24v24H0z" fill="none" />
                            <g fill="currentColor" fillRule="evenodd" clipRule="evenodd">
                              <path d="M3 14a1 1 0 0 1 1-1h12a3 3 0 0 0 3-3V6a1 1 0 1 1 2 0v4a5 5 0 0 1-5 5H4a1 1 0 0 1-1-1" />
                              <path d="M3.293 14.707a1 1 0 0 1 0-1.414l4-4a1 1 0 0 1 1.414 1.414L5.414 14l3.293 3.293a1 1 0 1 1-1.414 1.414z" />
                            </g>
                          </svg>
                        )}
                      </button>
                    </>
                  )}
                </div>
              </div>
            ))}
          </div>
        ) : null}
        <div style={{ display: "grid", gridTemplateColumns: isMobile ? "26px minmax(0, 1fr) 26px" : "1fr", alignItems: isMobile ? "end" : "center", gap: isMobile ? "4px" : 0, padding: isMobile ? "0 6px" : 0, minWidth: 0, maxWidth: "100%", pointerEvents: "auto" }}>
          {sidebarsSwapped ? mobileSessionSidebarButton : mobileFileSidebarButton}

          <div
            style={{
              display: "flex",
              flexDirection: "column",
              alignItems: "flex-start",
              gap: 0,
              minWidth: 0,
            }}
          >
            <div
              ref={composerInputBoxRef}
              className="mindfs-composer-box"
              data-mindfs-command-input-width="1"
              data-onboarding="message-input"
              data-file-drag-over={isFileDragOver ? "1" : undefined}
              style={{
                background: isFileDragOver
                  ? "color-mix(in srgb, var(--accent-color) 8%, var(--panel-bg))"
                  : "var(--panel-bg)",
                border: isFileDragOver
                  ? "1.5px dashed var(--accent-color)"
                  : isBTWModeActive
                    ? "1px solid rgba(124, 58, 237, 0.55)"
                    : isFocused
                      ? "1px solid var(--accent-color)"
                      : "1px solid var(--panel-border)",
                borderRadius: isMobile ? "16px" : "18px",
                boxShadow: isFileDragOver
                  ? "0 0 0 3px color-mix(in srgb, var(--accent-color) 16%, transparent)"
                  : isMobile
                    ? (isFocused ? "0 0 0 2px color-mix(in srgb, var(--accent-color) 18%, transparent), 0 4px 16px rgba(15, 23, 42, 0.08)" : "0 2px 8px rgba(15, 23, 42, 0.06), 0 6px 20px rgba(15, 23, 42, 0.06)")
                    : (isFocused ? "var(--panel-focus-shadow)" : "0 2px 8px rgba(15, 23, 42, 0.05), 0 12px 32px rgba(15, 23, 42, 0.08)"),
                display: "flex",
                alignItems: "center",
                position: "relative",
                minHeight: `${editorMinHeight}px`,
                minWidth: 0,
                width: "100%",
                overflow: "visible",
              }}
            >
            {isFileDragOver ? (
              <div
                aria-hidden="true"
                style={{
                  position: "absolute",
                  inset: 0,
                  borderRadius: "inherit",
                  background: isDark ? "rgba(15, 23, 42, 0.68)" : "rgba(255, 255, 255, 0.82)",
                  backdropFilter: "blur(2px)",
                  display: "flex",
                  alignItems: "center",
                  justifyContent: "center",
                  gap: "6px",
                  color: "var(--accent-color)",
                  fontSize: "13px",
                  fontWeight: 600,
                  pointerEvents: "none",
                  zIndex: 15,
                }}
              >
                <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" strokeLinejoin="round">
                  <path d="M12 16V4" />
                  <path d="m7 9 5-5 5 5" />
                  <path d="M4 17v2a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2v-2" />
                </svg>
                <span>{t("action.dropFilesHint")}</span>
              </div>
            ) : null}
	            <TokenEditor
	              ref={editorRef}
	              placeholder={inputPlaceholder}
	              disabled={sending}
	              isDark={isDark}
	              rightInset={editorRightInset}
	              topInset={0}
	              bottomInset={editorBottomInset}
              onChange={handleEditorChange}
              onFocusChange={(focused) => {
                setIsFocused(focused);
                if (!focused) {
                  isComposingRef.current = false;
                  if (mode === "chat") {
                    setPlaceholderVariant((previous) => (previous + 1) % 3);
                  }
                }
                if (focused) {
                  if (mode === "command" && serializedInput.trim()) {
                    setActiveToken({ type: "command", query: serializedInput.trim() });
                  }
                  onRequestFileContext?.();
                }
              }}
              onKeyDown={handleKeyDown}
              onPaste={handleEditorPaste}
              onEnter={handleEditorEnter}
              enterKeyHint={isMobile && mobileEnterKeySends && mode === "chat" ? "send" : undefined}
              onCompositionStart={() => {
                isComposingRef.current = true;
                compositionGuardUntilRef.current = 0;
              }}
              onCompositionEnd={() => {
                isComposingRef.current = false;
                compositionGuardUntilRef.current = performance.now() + IME_ENTER_GUARD_MS;
              }}
            />

            {activeToken && candidateMenuOpen ? (
              <div
                className="mindfs-popover-up"
                data-candidate-menu="1"
                style={{
                  position: "absolute",
                  left: "6px",
                  right: "6px",
                  bottom: "calc(100% + 8px)",
                  background: "var(--menu-bg)",
                  border: "1px solid var(--menu-border)",
                  borderRadius: "14px",
                  overflowX: "hidden",
                  overflowY: "auto",
                  maxHeight: candidateMenuMaxHeight !== null
                    ? `${candidateMenuMaxHeight}px`
                    : isMobile
                      ? "min(416px, max(64px, calc(var(--mindfs-viewport-height, 100dvh) - var(--mindfs-safe-area-top, env(safe-area-inset-top, 0px)) - 96px)))"
                      : "320px",
                  WebkitOverflowScrolling: "touch",
                  scrollbarWidth: "thin",
                  zIndex: 20,
                }}
              >
                {showSlashCandidatesLoading ? (
                  <div
                    role="status"
                    data-slash-candidates-loading="1"
                    style={{
                      display: "flex",
                      alignItems: "center",
                      gap: "8px",
                      padding: "11px 12px",
                      fontSize: "12px",
                      color: "var(--text-secondary)",
                      lineHeight: 1.5,
                    }}
                  >
                    <svg
                      width="13"
                      height="13"
                      viewBox="0 0 24 24"
                      fill="none"
                      stroke="currentColor"
                      strokeWidth="2.4"
                      strokeLinecap="round"
                      aria-hidden="true"
                      style={{
                        flexShrink: 0,
                        opacity: 0.75,
                        animation: "mindfs-update-spin 0.9s linear infinite",
                      }}
                    >
                      <path d="M21 12a9 9 0 1 1-6.219-8.56" />
                    </svg>
                    <span>{t("common.loading")}</span>
                  </div>
                ) : candidates.length === 0 ? (
                  <div
                    style={{
                      padding: "11px 12px",
                      fontSize: "12px",
                      color: "var(--text-secondary)",
                      lineHeight: 1.5,
                    }}
                  >
                    {activeToken.type === "command" ? t("action.noCommandHistory") : t("action.noPromptFavorites")}
                  </div>
                ) : (
                  candidates.map((candidate, index) => (
                    <div
                      key={`${candidate.type}:${candidate.name}`}
                      ref={(element) => {
                        candidateItemRefs.current[index] = element;
                      }}
                      onMouseDown={(e) => {
                        e.preventDefault();
                        applyCandidate(candidate);
                      }}
                      role="option"
                      aria-selected={index === activeCandidateIndex}
                      style={{
                        display: "flex",
                        flexDirection: candidate.type === "command" ? "row" : "column",
                        alignItems: candidate.type === "command" ? "center" : "flex-start",
                        gap: candidate.type === "command" ? "0" : "2px",
                        width: "100%",
                        padding: candidate.type === "command" ? "8px 12px" : "10px 12px",
                        border: "none",
                        borderTop: index === 0 ? "none" : "1px solid var(--menu-divider)",
                        background: index === activeCandidateIndex ? "var(--menu-active-bg)" : "transparent",
                        color: "var(--text-primary)",
                        cursor: "pointer",
                        textAlign: "left",
                      }}
                    >
                      <div style={{ display: "flex", alignItems: "center", gap: "8px", width: "100%", minWidth: 0 }}>
                        <span style={{
                          fontSize: "13px",
                          fontWeight: 500,
                          color: candidateNameColor(candidate.type, isDark),
                          minWidth: 0,
                          flex: 1,
                          overflow: candidate.type === "command" || candidate.type === "prompt" ? "hidden" : "visible",
                          textOverflow: candidate.type === "command" || candidate.type === "prompt" ? "ellipsis" : "clip",
                          whiteSpace: candidate.type === "command" || candidate.type === "prompt" ? "nowrap" : "normal",
                        }}>
                          {candidate.type === "file" ? (() => {
                            const prefix = mode === "command" ? "" : "@";
                            const match = activeToken?.type === "file" && activeToken.query
                              ? fuzzyMatch(candidate.name, activeToken.query)
                              : null;
                            if (!match || match.indices.length === 0) {
                              return `${prefix}${candidate.name}`;
                            }
                            return (
                              <>
                                {prefix}
                                {splitFuzzyHighlightSegments(candidate.name, match.indices).map((seg, segIdx) =>
                                  seg.matched ? (
                                    <mark
                                      key={segIdx}
                                      style={{
                                        background: "transparent",
                                        color: "var(--accent-color)",
                                        fontWeight: 700,
                                        textDecoration: "underline",
                                        textUnderlineOffset: "2px",
                                      }}
                                    >
                                      {seg.text}
                                    </mark>
                                  ) : (
                                    <React.Fragment key={segIdx}>{seg.text}</React.Fragment>
                                  ),
                                )}
                              </>
                            );
                          })() : candidate.type === "prompt" ? `#${candidate.name}` : candidate.type === "command" ? candidate.name : `/${candidate.name}`}
                        </span>
                        {candidate.type === "prompt" ? (
                          <button
                            type="button"
                            onMouseDown={(event) => {
                              event.preventDefault();
                              event.stopPropagation();
                            }}
                            onClick={(event) => {
                              event.stopPropagation();
                              void removePrompt(candidate.name);
                            }}
                            disabled={!!deletingPrompt}
                            aria-label={t("action.deletePrompt", { name: candidate.name })}
                            title={t("common.delete")}
                            style={{ width: "28px", height: "28px", margin: "-5px -4px -5px 0", flexShrink: 0, border: "none", borderRadius: "7px", background: "transparent", color: "#dc2626", display: "inline-flex", alignItems: "center", justifyContent: "center", cursor: deletingPrompt ? "wait" : "pointer", opacity: deletingPrompt && deletingPrompt !== candidate.name ? 0.35 : 1 }}
                          >
                            <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                              <polyline points="3 6 5 6 21 6" />
                              <path d="M19 6l-1 14H6L5 6" />
                              <path d="M10 11v6" />
                              <path d="M14 11v6" />
                              <path d="M9 6V4h6v2" />
                            </svg>
                          </button>
                        ) : null}
                      </div>
                      {candidate.type !== "command" && candidate.description ? (
                        <span style={{ fontSize: "11px", color: "var(--text-secondary)" }}>{candidate.description}</span>
                      ) : null}
                    </div>
                  ))
                )}
                {candidates.length > 0 && candidatesTruncatedInfo ? (
                  <div
                    role="status"
                    style={{
                      position: "sticky",
                      bottom: 0,
                      padding: "4px 12px",
                      borderTop: "1px solid var(--menu-divider)",
                      background: "var(--menu-bg)",
                      fontSize: "11px",
                      color: "var(--text-secondary)",
                      lineHeight: 1.3,
                    }}
                  >
                    {t("action.candidatesTruncated", {
                      shown: candidatesTruncatedInfo.shown,
                      total: candidatesTruncatedInfo.total,
                    })}
                  </div>
                ) : null}
                {activeToken.type === "prompt" ? (
                  <div
                    style={{
                      display: "flex",
                      flexDirection: "column",
                      gap: "5px",
                      padding: addingPrompt ? "8px" : 0,
                      borderTop: "1px solid var(--menu-divider)",
                      background: "var(--menu-bg)",
                    }}
                  >
                    {addingPrompt ? (
                      <>
                        <div style={{ display: "flex", alignItems: "center", gap: "6px" }}>
                          <input
                            value={newPromptText}
                            onChange={(event) => {
                              setNewPromptText(event.currentTarget.value);
                              if (promptSaveError) setPromptSaveError("");
                            }}
                            onKeyDown={(event) => {
                              if (event.key === "Enter" && !event.nativeEvent.isComposing) {
                                event.preventDefault();
                                void submitNewPrompt();
                              } else if (event.key === "Escape") {
                                event.preventDefault();
                                cancelAddPrompt();
                              }
                            }}
                            placeholder={t("action.addPromptPlaceholder")}
                            aria-label={t("action.addPromptPlaceholder")}
                            disabled={savingPrompt}
                            autoFocus
                            style={{
                              minWidth: 0,
                              flex: 1,
                              height: "32px",
                              padding: "0 9px",
                              border: "1px solid var(--accent-color)",
                              borderRadius: "8px",
                              outline: "none",
                              background: "var(--panel-bg)",
                              color: "var(--text-primary)",
                              fontSize: "13px",
                            }}
                          />
                          <button
                            type="button"
                            onClick={() => void submitNewPrompt()}
                            disabled={!newPromptText.trim() || savingPrompt}
                            aria-label={t("common.save")}
                            title={t("common.save")}
                            style={{ width: "32px", height: "32px", border: "none", borderRadius: "8px", background: "transparent", color: newPromptText.trim() && !savingPrompt ? "var(--accent-color)" : "var(--text-secondary)", display: "inline-flex", alignItems: "center", justifyContent: "center", cursor: newPromptText.trim() && !savingPrompt ? "pointer" : "not-allowed", opacity: newPromptText.trim() && !savingPrompt ? 1 : 0.45 }}
                          >
                            <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.4" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                              <path d="M20 6 9 17l-5-5" />
                            </svg>
                          </button>
                          <button
                            type="button"
                            onClick={cancelAddPrompt}
                            disabled={savingPrompt}
                            aria-label={t("common.cancel")}
                            title={t("common.cancel")}
                            style={{ width: "32px", height: "32px", border: "none", borderRadius: "8px", background: "transparent", color: "var(--text-secondary)", display: "inline-flex", alignItems: "center", justifyContent: "center", cursor: savingPrompt ? "not-allowed" : "pointer" }}
                          >
                            <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.4" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                              <path d="M18 6 6 18" />
                              <path d="m6 6 12 12" />
                            </svg>
                          </button>
                        </div>
                        {promptSaveError ? (
                          <div role="alert" style={{ padding: "0 2px", color: "#dc2626", fontSize: "11px", lineHeight: 1.4 }}>
                            {promptSaveError}
                          </div>
                        ) : null}
                      </>
                    ) : (
                      <>
                        {promptSaveError ? (
                          <div role="alert" style={{ padding: "7px 12px 0", color: "#dc2626", fontSize: "11px", lineHeight: 1.4 }}>
                            {promptSaveError}
                          </div>
                        ) : null}
                        <button
                          type="button"
                          onMouseDown={(event) => event.preventDefault()}
                          onClick={() => {
                            setPromptSaveError("");
                            setAddingPrompt(true);
                          }}
                          style={{
                            display: "flex",
                            alignItems: "center",
                            gap: "7px",
                            width: "100%",
                            padding: "9px 12px",
                            border: "none",
                            background: "transparent",
                            color: "var(--accent-color)",
                            fontSize: "13px",
                            fontWeight: 600,
                            textAlign: "left",
                            cursor: "pointer",
                          }}
                        >
                          <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" aria-hidden="true">
                            <path d="M12 5v14" />
                            <path d="M5 12h14" />
                          </svg>
                          {t("action.addPrompt")}
                        </button>
                      </>
                    )}
                  </div>
                ) : null}
              </div>
            ) : null}

            <span
              aria-label={connectionMeta.label}
              title={connectionMeta.label}
              style={{
                position: "absolute",
                left: "7px",
                bottom: "6px",
                width: "6px",
                height: "6px",
                borderRadius: "50%",
                background: connectionMeta.color,
                boxShadow: status === "connected" ? "0 0 0 2px color-mix(in srgb, #22c55e 18%, transparent)" : connectionMeta.shadow,
                pointerEvents: "auto",
                zIndex: 6,
              }}
            />

            <div ref={inputControlsRef} data-onboarding="input-controls" style={{ position: "absolute", right: `${inputControlsRightOffset}px`, bottom: isMultiLine ? "7px" : "50%", transform: isMultiLine ? "none" : "translateY(50%)", display: "flex", alignItems: "center", gap: isMobile ? "3px" : "4px", zIndex: 5, transition: "bottom 180ms cubic-bezier(0.22, 1, 0.36, 1), transform 180ms cubic-bezier(0.22, 1, 0.36, 1)" }}>
              <SessionQuickActions currentRootId={currentRootId} currentSessionKey={currentSession?.key || currentSession?.session_key} currentDirPath={currentDirPath} gestureConfig={blueRingGestures} roots={roots} onNewSession={() => { resetForNewSession(); onNewSession(); }} onSelectProject={onSelectProject} onSelectSession={onSelectSession} onToggleFileSidebar={onToggleLeftSidebar} onToggleSessionSidebar={onToggleRightSidebar} onOpenModelSelector={() => setModelSelectorSignal((value) => value + 1)} onToggleRecentAgent={toggleRecentAgent} onPickAgent={pickAgent} onOpenRecentDirectory={onOpenRecentDirectory} onToggleMultiProjectSessions={onToggleMultiProjectSessions} onToggleEnterKeySends={onToggleEnterKeySends} onCycleMainFontScale={onCycleMainFontScale} onToggleMainContentView={onToggleMainContentView} onCycleKanbanTemplate={onCycleKanbanTemplate} onCreateTask={onCreateTask} onOpenScheduledTasks={onOpenScheduledTasks} />
              <>
                <ModeSelector mode={mode} onModeChange={setMode} compact={true} disabled={isModeLocked} onboardingId="mode-selector" viewportMenu />
                {mode !== "command" ? (
                  <div>
                    <AgentSelector
                    agent={agent}
                    model={model}
                    mode={agentMode}
                    effort={effort}
                    agents={agents}
                    onAgentChange={(nextAgent, nextModel) => {
                      const nextStatus = agents.find((item) => item.name === nextAgent);
                      const defaults = getAgentDefaults(nextStatus);
                      if (nextAgent && nextAgent !== agent) {
                        lastAgentRef.current = agent;
                      }
                      setAgent(nextAgent);
                      setModel(nextModel || defaults.model);
                      setAgentMode("");
                      setEffort(defaults.effort);
                      setFastService(defaults.fastService);
                    }}
                    onModeChange={(nextAgentMode) => setAgentMode(nextAgentMode || "")}
                    onEffortChange={(nextEffort) => setEffort(nextEffort || "")}
                    fastService={fastService}
                    onFastServiceChange={(nextFastService) => setFastService(nextFastService || "")}
                    onAgentRestart={async (targetAgent) => {
                      await restartAgent(targetAgent);
                      const items = await fetchAgents(true);
                      setAgents(items);
                    }}
                    compact={true}
                    warnUnavailable={isSelectedAgentUnavailable}
                    defaultExpandOptions
                    onboardingId="agent-selector"
                    viewportMenu
                    openSignal={modelSelectorSignal}
                    />
                  </div>
                ) : (
                  <ShellSelector
                    shell={shell}
                    shells={shells}
                    onShellChange={setShell}
                    compact={true}
                    viewportMenu
                  />
                )}
              </>

              <>
                <button
                className="mindfs-icon-btn"
                data-onboarding="attachment-action"
                type="button"
                onClick={() => attachmentInputRef.current?.click()}
                disabled={!currentRootId || sending}
                style={{
                  width: "30px",
                  height: "30px",
                  borderRadius: "9px",
                  border: "none",
                  background: pendingAttachments.length > 0
                    ? "var(--accent-soft)"
                    : "transparent",
                  color: pendingAttachments.length > 0
                    ? "var(--accent-color)"
                    : "var(--text-secondary)",
                  display: "flex",
                  alignItems: "center",
                  justifyContent: "center",
                  cursor: !currentRootId || sending ? "not-allowed" : "pointer",
                  opacity: !currentRootId || sending ? 0.35 : 1,
                }}
                title={t("action.addAttachment")}
                aria-label={t("action.addAttachment")}
              >
                <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.1" strokeLinecap="round">
                  <path d="M12 5v14" />
                  <path d="M5 12h14" />
                </svg>
                </button>
                <button
                data-onboarding="send-action"
                data-send-action-mode={
                  showSendQueueHead
                    ? supportsSteer
                      ? "steer"
                      : "send_queue_head"
                    : "send"
                }
                type="button"
                aria-label={
                  showSendQueueHead
                    ? supportsSteer
                      ? t("action.steerQueueHead")
                      : t("action.queueSendNow")
                    : undefined
                }
                title={
                  showSendQueueHead
                    ? supportsSteer
                      ? t("action.steerQueueHead")
                      : t("action.queueSendNow")
                    : undefined
                }
                onClick={
                  showSendQueueHead
                    ? () => {
                        const head = queuedMessages[0];
                        if (head?.id) {
                          void onSendQueuedMessageNow?.(head.id);
                        }
                      }
                    : handleSend
                }
                disabled={showSendQueueHead ? false : !canSend}
                style={{
                  width: "30px",
                  height: "30px",
                  borderRadius: "10px",
                  border: "none",
                  background: showSendQueueHead
                    ? "color-mix(in srgb, var(--accent-color) 16%, transparent)"
                    : canSend
                      ? isBTWModeActive
                        ? "#7c3aed"
                        : "var(--accent-color)"
                      : "var(--surface-subtle)",
                  color: showSendQueueHead
                    ? "var(--accent-color)"
                    : canSend
                      ? "#fff"
                      : "var(--text-tertiary)",
                  display: "flex",
                  alignItems: "center",
                  justifyContent: "center",
                  cursor: showSendQueueHead || canSend
                    ? "pointer"
                    : "not-allowed",
                  transition: "background-color 160ms cubic-bezier(0.22, 1, 0.36, 1), color 160ms cubic-bezier(0.22, 1, 0.36, 1), transform 130ms cubic-bezier(0.22, 1, 0.36, 1), opacity 160ms cubic-bezier(0.22, 1, 0.36, 1)",
                  opacity: showSendQueueHead ? 1 : canSend ? 1 : 0.65,
                }}
              >
                {sending || cancelling ? (
                  <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="3" strokeLinecap="round" strokeLinejoin="round" style={{ animation: "spin 1s linear infinite" }}><path d="M21 12a9 9 0 1 1-6.219-8.56"/></svg>
                ) : showSendQueueHead ? (
                  supportsSteer ? (
                    <span aria-hidden="true" style={{ fontSize: "15px", fontWeight: 700, lineHeight: 1 }}>↪</span>
                  ) : (
                    <svg xmlns="http://www.w3.org/2000/svg" width="16" height="16" viewBox="0 0 24 24" aria-hidden="true">
                      <path d="M0 0h24v24H0z" fill="none" />
                      <g fill="currentColor" fillRule="evenodd" clipRule="evenodd">
                        <path d="M3 14a1 1 0 0 1 1-1h12a3 3 0 0 0 3-3V6a1 1 0 1 1 2 0v4a5 5 0 0 1-5 5H4a1 1 0 0 1-1-1" />
                        <path d="M3.293 14.707a1 1 0 0 1 0-1.414l4-4a1 1 0 0 1 1.414 1.414L5.414 14l3.293 3.293a1 1 0 1 1-1.414 1.414z" />
                      </g>
                    </svg>
                  )
                ) : (
                  <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.5" strokeLinecap="round" strokeLinejoin="round"><line x1="12" y1="19" x2="12" y2="5"/><polyline points="5 12 12 5 19 12"/></svg>
                )}
                </button>
              </>
              <input
                ref={attachmentInputRef}
                type="file"
                multiple
                style={{ display: "none" }}
                onChange={(event) => {
                  const selectedFiles = Array.from(event.target.files || []);
                  if (selectedFiles.length > 0) {
                    appendPendingAttachments(selectedFiles);
                  }
                  event.currentTarget.value = "";
                }}
              />
            </div>
          </div>
          </div>

          {sidebarsSwapped ? mobileFileSidebarButton : mobileSessionSidebarButton}
        </div>
        {attachedFileContexts.length > 0 ? (
          <div style={{ display: "flex", flexWrap: "wrap", gap: "6px", padding: isMobile ? "6px 4px 0" : "0 4px" }}>
            {attachedFileContexts.map((ctx) => (
              <span
                key={`${ctx.rootId || ""}\0${ctx.filePath}`}
                style={{
                  display: "inline-flex",
                  alignItems: "center",
                  gap: "8px",
                  minWidth: 0,
                  maxWidth: "100%",
                  padding: "4px 8px",
                  borderRadius: "999px",
                  background: isDark ? "rgba(59,130,246,0.14)" : "rgba(59,130,246,0.08)",
                  color: "var(--text-primary)",
                  fontSize: "12px",
                }}
              >
                <span
                  title={ctx.filePath}
                  style={{ overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap", maxWidth: isMobile ? "96px" : "140px" }}
                >
                  {ctx.fileName}
                </span>
                {ctx.lineRanges && ctx.lineRanges.length > 0 ? (
                  <span
                    style={{
                      color: "var(--text-secondary)",
                      whiteSpace: "nowrap",
                      overflow: "hidden",
                      textOverflow: "ellipsis",
                      maxWidth: isMobile ? "140px" : "240px",
                    }}
                    title={formatLineRanges(ctx.lineRanges)}
                  >
                    {formatLineRanges(ctx.lineRanges)}
                  </span>
                ) : typeof ctx.startLine === "number" && typeof ctx.endLine === "number" ? (
                  <span style={{ color: "var(--text-secondary)", whiteSpace: "nowrap" }}>
                    {ctx.startLine === ctx.endLine
                      ? `L${ctx.startLine}`
                      : `L${ctx.startLine}-${ctx.endLine}`}
                  </span>
                ) : ctx.text ? (
                  <span style={{ color: "var(--text-secondary)", whiteSpace: "nowrap" }}>
                    {getSelectionPreview(ctx.text)}
                  </span>
                ) : null}
                <button
                  type="button"
                  onClick={() => onRemoveFileContext?.({ filePath: ctx.filePath, rootId: ctx.rootId })}
                  onMouseDown={(event) => event.preventDefault()}
                  onTouchStart={(event) => event.preventDefault()}
                  style={{
                    border: "none",
                    background: "transparent",
                    color: "var(--text-secondary)",
                    cursor: "pointer",
                    padding: 0,
                    lineHeight: 1,
                    fontSize: "14px",
                  }}
                  aria-label={t("action.removeFileContext", { name: ctx.fileName })}
                  title={t("action.removeItem", { name: ctx.fileName })}
                >
                  ×
                </button>
              </span>
            ))}
          </div>
        ) : null}
        {pendingAttachments.length > 0 || uploadProgress ? (
          <div style={{ display: "flex", flexDirection: "column", gap: "8px", padding: isMobile ? "6px 4px 0" : "0 4px" }}>
            {imagePreviewAttachments.length > 0 ? (
              <div style={{ display: "grid", gridTemplateColumns: "repeat(auto-fill, minmax(72px, 1fr))", gap: "8px" }}>
                {imagePreviewAttachments.map((attachment) => (
                    <div
                      key={attachment.id}
                      style={{
                        position: "relative",
                        borderRadius: "12px",
                        overflow: "hidden",
                        background: isDark ? "rgba(15,23,42,0.55)" : "rgba(15,23,42,0.06)",
                        aspectRatio: "1 / 1",
                      }}
                    >
                      <img
                        src={attachment.previewUrl}
                        alt={attachment.file.name}
                        title={attachment.file.name}
                        draggable={false}
                        onError={() => handleAttachmentPreviewError(attachment.id)}
                        style={{ display: "block", width: "100%", height: "100%", objectFit: "cover" }}
                      />
                      <button
                        type="button"
                        onClick={() => {
                          setPendingAttachments((prev) => {
                            const target = prev.find((item) => item.id === attachment.id);
                            revokePendingAttachment(target);
                            return prev.filter((item) => item.id !== attachment.id);
                          });
                        }}
                        style={{
                          position: "absolute",
                          top: "6px",
                          right: "6px",
                          width: "22px",
                          height: "22px",
                          borderRadius: "999px",
                          border: "none",
                          background: "rgba(15,23,42,0.72)",
                          color: "#fff",
                          cursor: "pointer",
                          lineHeight: 1,
                          fontSize: "14px",
                        }}
                        aria-label={t("action.removeAttachment", { name: attachment.file.name })}
                        title={t("action.removeItem", { name: attachment.file.name })}
                      >
                        ×
                      </button>
                    </div>
                  ))}
              </div>
            ) : null}
            <div style={{ display: "flex", flexWrap: "wrap", gap: "6px" }}>
              {fileChipAttachments.map((attachment) => (
              <span
                key={attachment.id}
                style={{
                  display: "inline-flex",
                  alignItems: "center",
                  gap: "6px",
                  maxWidth: "220px",
                  padding: "4px 8px",
                  borderRadius: "999px",
                  background: isDark ? "rgba(59,130,246,0.14)" : "rgba(59,130,246,0.08)",
                  color: "var(--text-primary)",
                  fontSize: "12px",
                }}
              >
                <span style={{ overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>{attachment.file.name}</span>
                <button
                  type="button"
                  onClick={() => {
                    setPendingAttachments((prev) => {
                      const target = prev.find((item) => item.id === attachment.id);
                      revokePendingAttachment(target);
                      return prev.filter((item) => item.id !== attachment.id);
                    });
                  }}
                  style={{
                    border: "none",
                    background: "transparent",
                    color: "var(--text-secondary)",
                    cursor: "pointer",
                    padding: 0,
                    lineHeight: 1,
                    fontSize: "14px",
                  }}
                  aria-label={t("action.removeAttachment", { name: attachment.file.name })}
                  title={t("action.removeItem", { name: attachment.file.name })}
                >
                  ×
                </button>
              </span>
              ))}
              <CompactUploadProgress
                progress={uploadProgress}
                label={t("upload.attachmentsProgress")}
                statusLabel={t("upload.inProgress")}
                cancelLabel={t("upload.cancel")}
                onCancel={() => uploadAbortRef.current?.abort()}
              />
            </div>
          </div>
        ) : null}
      </div>
      <style>{`
        @keyframes spin {
          to { transform: rotate(360deg); }
        }
        [data-actionbar-overlay-left="1"]:empty,
        [data-actionbar-overlay-status="1"]:empty,
        [data-actionbar-overlay-quota="1"]:empty {
          display: none;
        }
        [data-actionbar-overlay="1"]:not(:has(> *:not(:empty))) {
          display: none !important;
        }
      `}</style>
    </div>
  );
}
