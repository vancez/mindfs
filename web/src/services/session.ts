import { appURL, wsURL } from "./base";
import { protectedAPIReady, protectedFetch, protectedJSON } from "./api";
import { bootstrapService } from "./bootstrap";
import { e2eeService } from "./e2ee";
import type { SteerUserAux, SteerUserEvent } from "./steer";
import type { ContextBreakdown } from "./sessionMetrics";
import type {
  BTWCreateResponse,
  BTWQAResponse,
  BTWSessionListItem,
} from "./btw";

// Session service for managing agent sessions

export type SessionType = "chat" | "plugin" | "command";

export type QueuedUserMessage = {
  id: string;
  agent?: string;
  model?: string;
  mode?: string;
  effort?: string;
  fast_service?: string;
  content: string;
  timestamp: string;
};

export type TokenUsage = {
  inputTokens: number;
  outputTokens: number;
  cacheReadTokens?: number;
  cacheWriteTokens?: number;
};

const commandTerminalFontSize = 12;
const commandTerminalFontFamily =
  '"Cascadia Mono", "Cascadia Code", Consolas, "Microsoft YaHei Mono", "Microsoft YaHei", "Noto Sans Mono CJK SC", monospace';

function measureCommandTerminalCellWidth(): number {
  if (typeof document === "undefined") return 7.25;
  const probe = document.createElement("span");
  probe.textContent = "mmmmmmmmmm";
  probe.style.position = "fixed";
  probe.style.left = "-9999px";
  probe.style.top = "0";
  probe.style.visibility = "hidden";
  probe.style.pointerEvents = "none";
  probe.style.whiteSpace = "pre";
  probe.style.fontFamily = commandTerminalFontFamily;
  probe.style.fontSize = `${commandTerminalFontSize}px`;
  document.body.appendChild(probe);
  const width = probe.getBoundingClientRect().width / 10;
  probe.remove();
  return width > 0 ? width : 7.25;
}

function estimateCommandTerminalCols(): number | undefined {
  if (typeof window === "undefined") return undefined;
  const maxElementWidth = (selector: string) =>
    Array.from(document.querySelectorAll<HTMLElement>(selector)).reduce((max, element) => {
      const rect = element.getBoundingClientRect();
      return rect.width > 0 && rect.height > 0 ? Math.max(max, rect.width) : max;
    }, 0);
  const inputWidth = maxElementWidth('[data-mindfs-command-input-width="1"]');
  const contentWidth = maxElementWidth('[data-mindfs-session-content-width="1"]');
  const elementWidth = Math.max(inputWidth, contentWidth);
  const width = elementWidth || window.visualViewport?.width || window.innerWidth || 0;
  if (width <= 0) return undefined;
  const isMobile = width < 768;
  const terminalChrome = isMobile ? 92 : 72;
  const usableWidth = Math.max(280, width - terminalChrome);
  const cellWidth = measureCommandTerminalCellWidth();
  const cols = Math.floor(usableWidth / cellWidth) - 1;
  return Math.max(40, Math.min(500, cols));
}

export type RelatedFile = {
  root_id?: string;
  repo_path?: string;
  repo_name?: string;
  repo_kind?: "git" | "plain" | string;
  path: string;
  head?: string;
  relation?: string;
  created_by_session?: boolean;
};

export type RelatedWorktree = {
  root_id: string;
  path: string;
  branch?: string;
  head?: string;
  current?: boolean;
  updated_at?: string;
};

export type ExchangeAux = {
  seq: number;
  line: number;
  toolcall?: ToolCall | null;
  thought?: string | null;
  thought_id?: string;
  thought_duration_ms?: number;
  todo?: TodoUpdate | null;
  tasks?: TaskListUpdate | null;
  plan?: PlanUpdate | null;
  compact?: CompactNotice | null;
  steer_user?: SteerUserAux | null;
};

export type Session = {
  key: string;
  history_revision?: number;
  session_key?: string;
  root_id?: string;
  type: SessionType;
  parent_session_key?: string;
  parent_tool_call_id?: string;
  source?: string;
  source_type?: string;
  supports_steer?: boolean;
  task_id?: string;
  agent?: string;
  model?: string;
  shell?: string;
  mode?: string;
  effort?: string;
  fast_service?: string;
  plan_mode?: boolean;
  name: string;
  created_at: string;
  updated_at: string;
  closed_at?: string;
  context_window?: {
    totalTokens: number;
    modelContextWindow: number;
    breakdown?: ContextBreakdown;
  };
  related_files?: RelatedFile[];
  related_worktree?: RelatedWorktree | null;
  pinned_at?: string | null;
  pending?: boolean;
  background_tasks?: BackgroundTask[];
  exchange_aux?: Record<string, ExchangeAux[]>;
  exchanges?: Array<{
    seq?: number;
    role?: string;
    agent?: string;
    model?: string;
    model_display_name?: string;
    mode?: string;
    effort?: string;
    fast_service?: string;
    content?: string;
    context_window?: {
      totalTokens: number;
      modelContextWindow: number;
      breakdown?: ContextBreakdown;
    };
    token_usage?: TokenUsage;
    timestamp?: string;
    toolCall?: ToolCall;
    todoUpdate?: TodoUpdate;
    tasksUpdate?: TaskListUpdate;
    planUpdate?: PlanUpdate;
    compactNotice?: CompactNotice;
    steerUser?: SteerUserAux;
    pending_ack?: boolean;
  }>;
};

export type BackgroundTask = {
  taskId: string;
  toolUseId?: string;
  taskType?: string;
  description?: string;
  parentToolUseId?: string;
  subagentTaskId?: string;
  subagentDescription?: string;
};

// The subagent itself already surfaces as its own timeline task card and child
// session, so it is excluded from the background-task dock. Background tasks
// launched inside a subagent are separate entries carrying subagent
// attribution fields and stay visible.
export function isSubagentBackgroundTask(
  task: Partial<BackgroundTask> | null | undefined,
): boolean {
  if (!task) return false;
  const type = `${task.taskType || ""}`.trim().toLowerCase();
  const taskId = `${task.taskId || ""}`.trim();
  return (
    type === "subagent" ||
    type === "local_agent" ||
    taskId.startsWith("subagent:")
  );
}

export function isSubagentOwnedBackgroundTask(
  task: Partial<BackgroundTask> | null | undefined,
): boolean {
  if (!task) return false;
  return Boolean(
    `${task.parentToolUseId || ""}`.trim() ||
      `${task.subagentTaskId || ""}`.trim() ||
      `${task.subagentDescription || ""}`.trim(),
  );
}

export type SessionSearchHit = {
  root_id?: string;
  key: string;
  type: SessionType;
  parent_session_key?: string;
  parent_tool_call_id?: string;
  source?: string;
  source_type?: string;
  task_id?: string;
  agent?: string;
  model?: string;
  shell?: string;
  name: string;
  related_worktree?: RelatedWorktree | null;
  created_at: string;
  updated_at: string;
  closed_at?: string;
  match_type: "name" | "user" | "reply";
  match_score: number;
  seq: number;
  snippet?: string;
};

export type ToolCallLocation = {
  path: string;
  line?: number;
};

export type ToolCallContentItem =
  | {
      type: "text";
      text?: string;
      path?: string;
      changeKind?: string;
    }
  | {
      type: "diff";
      path?: string;
      oldText?: string;
      newText?: string;
      changeKind?: string;
    }
  | {
      type: "image";
      path?: string;
      text?: string;
    };

export type ToolCall = {
  callId: string;
  title?: string;
  status: string;
  kind: string;
  content?: ToolCallContentItem[];
  locations?: ToolCallLocation[];
  meta?: Record<string, unknown>;
  rawType?: string;
  startedAt?: number;
  durationMs?: number;
  updateSeq?: number;
};

export type TodoItem = {
  content: string;
  activeForm?: string;
  status: string;
};

export type TodoUpdate = {
  items: TodoItem[];
};

export type TaskItem = {
  id: string;
  subject: string;
  description?: string;
  activeForm?: string;
  status: string;
};

export type TaskListUpdate = {
  items: TaskItem[];
};

export type PlanUpdate = {
  id?: string;
  content: string;
  delta?: boolean;
};

export type CompactNotice = {
  id?: string;
  status?: string;
  summary?: string;
  trigger?: string;
  preTokens?: number;
  postTokens?: number;
  durationMs?: number;
  cumulativeDroppedTokens?: number;
  preservedMessages?: number;
  fileReferences?: string[];
  instructions?: string;
  error?: string;
};

export function mergeCompactNotice(
  prev: CompactNotice | undefined,
  next: CompactNotice,
): CompactNotice {
  const base: CompactNotice = prev ? { ...prev } : {};
  if (next.id) base.id = next.id;
  if (next.status) base.status = next.status;
  if (next.summary) base.summary = next.summary;
  if (next.trigger) base.trigger = next.trigger;
  if (typeof next.preTokens === "number" && next.preTokens > 0) base.preTokens = next.preTokens;
  if (typeof next.postTokens === "number" && next.postTokens > 0) base.postTokens = next.postTokens;
  if (typeof next.durationMs === "number" && next.durationMs > 0) base.durationMs = next.durationMs;
  if (typeof next.cumulativeDroppedTokens === "number" && next.cumulativeDroppedTokens > 0) {
    base.cumulativeDroppedTokens = next.cumulativeDroppedTokens;
  }
  if (typeof next.preservedMessages === "number" && next.preservedMessages > 0) {
    base.preservedMessages = next.preservedMessages;
  }
  if (Array.isArray(next.fileReferences) && next.fileReferences.length > 0) {
    base.fileReferences = [...next.fileReferences];
  }
  if (next.instructions) base.instructions = next.instructions;
  if (next.error) base.error = next.error;
  return base;
}

export type StreamEvent = { event_cursor?: string } & (
  | { type: "message_chunk"; data: { content: string } }
  | {
      type: "thought_chunk";
      data: { id?: string; content: string; startedAt?: number; durationMs?: number };
    }
  | { type: "tool_call"; data: ToolCall }
  | { type: "tool_call_update"; data: ToolCall }
  | { type: "todo_update"; data: TodoUpdate }
  | { type: "task_update"; data: TaskListUpdate }
  | { type: "plan_update"; data: PlanUpdate }
  | { type: "compact_notice"; data: CompactNotice }
  | { type: "steer_user"; data: SteerUserEvent }
  | { type: "recovery"; data: { message: string } }
  | {
      type: "context_update";
      data?: {
        contextWindow?: {
          totalTokens: number;
          modelContextWindow: number;
          breakdown?: ContextBreakdown;
        };
        tokenUsage?: TokenUsage;
        parentToolUseId?: string;
        taskId?: string;
        subagentType?: string;
        taskDescription?: string;
      };
    }
  | {
      type: "message_done";
      data?: {
        contextWindow?: {
          totalTokens: number;
          modelContextWindow: number;
          breakdown?: ContextBreakdown;
        };
        tokenUsage?: TokenUsage;
      };
    }
  | { type: "error"; data: { message: string } }
);

export type SyncSessionResult = {
  session: Session | null;
  hasDelta: boolean;
};

type SessionEventHandler = {
  onStream?: (event: StreamEvent) => void;
  onDone?: () => void;
  onError?: (error: string) => void;
};

type SessionServiceEvent = {
  type: string;
  sessionKey?: string;
  payload?: Record<string, unknown>;
};

type FetchSessionsOptions = {
  beforeTime?: string;
  afterTime?: string;
  limit?: number;
  topLevel?: boolean;
  includeChildren?: boolean;
};

export type SessionListPayload = {
  items: Session[];
  pinnedItems: Session[];
  pinnedKeys: string[];
  totalCount: number;
};

export type MultiRootSessionGroup = {
  rootId: string;
  rootName: string;
  latestSessionTime: string;
  items: Session[];
  pinnedItems: Session[];
  pinnedKeys: string[];
  totalCount: number;
};

export type FetchExternalSessionsOptions = {
  beforeTime?: string;
  afterTime?: string;
  filterBound?: boolean;
  limit?: number;
};

type PendingMessage = {
  id: string;
  message: Record<string, unknown>;
};

type PendingAnswerQuestionRequest = {
  resolve: (ok: boolean) => void;
  reject: (err: Error) => void;
  timer: number;
};

type PendingBTWCreateRequest = {
  resolve: (result: BTWCreateResponse) => void;
  reject: (err: Error & { code?: string }) => void;
  timer: number;
};

class SessionService {
  private ws: WebSocket | null = null;
  private handlers = new Map<string, Set<SessionEventHandler>>();
  private pendingStreams = new Map<string, StreamEvent[]>();
  private activeStreams = new Set<string>();
  private eventCursors = new Map<string, string>();
  private pendingMessages = new Map<string, PendingMessage>();
  private answerQuestionRequests = new Map<string, PendingAnswerQuestionRequest>();
  private btwCreateRequests = new Map<string, PendingBTWCreateRequest>();
  private listeners = new Set<(event: SessionServiceEvent) => void>();
  private reconnectTimer: number | null = null;
  private connectTimeoutTimer: number | null = null;
  private probeTimeoutTimer: number | null = null;
  private lifecycleCheckTimer: number | null = null;
  private activeProbeId: string | null = null;
  private consecutiveProbeFailures = 0;
  private connectingStartedAt = 0;
  private openingSocket = false;
  private openingStartedAt = 0;
  private openAttempt = 0;
  private reconnectFailures = 0;
  private nextReconnectAt = 0;
  private socketOpenedAt = 0;
  private wsInboundSeq = 0;
  private wsOutboundSeq = 0;
  private wsConnectionNonce = "";
  private wsReceiveChain: Promise<void> = Promise.resolve();
  private wsSendChain: Promise<unknown> = Promise.resolve();
  private connectionEnabled = false;
  private hasConnected = false;
  private lastReportedFocus: boolean | null = null;
  private focusReportQueue: Promise<void> = Promise.resolve();
  private readonly clientId = this.generateClientId();
  private readonly maxReconnectDelayMs = 30000;
  private readonly fastReconnectDelayMs = 1000;
  private readonly maxReconnectFailures = 5;
  private readonly stableConnectionMs = 10000;
  private readonly connectTimeoutMs = 15000;
  private readonly probeTimeoutMs = 8000;
  private readonly lifecycleCheckDelayMs = 750;
  private readonly maxConsecutiveProbeFailures = 2;
  private readonly reconnectWatchdogMs = 3000;

  constructor() {
    e2eeService.setClientId(this.clientId);
    if (typeof window !== "undefined") {
      window.addEventListener("online", () => this.scheduleLifecycleCheck());
      window.addEventListener("pageshow", () => {
        this.scheduleLifecycleCheck();
        this.reportFocusState();
      });
      window.addEventListener("focus", () => {
        this.scheduleLifecycleCheck();
        this.reportFocusState();
      });
      window.addEventListener("blur", () => this.reportFocusState());
      window.setInterval(() => this.ensureReconnectLoop(), this.reconnectWatchdogMs);
    }
    if (typeof document !== "undefined") {
      document.addEventListener("visibilitychange", () => {
        if (document.visibilityState === "visible") {
          this.scheduleLifecycleCheck();
        }
        this.reportFocusState();
      });
    }
  }

  private generateClientId(): string {
    return `web-${Date.now()}-${Math.random().toString(36).slice(2, 10)}`;
  }

  private isDocumentFocused(): boolean {
    if (typeof document === "undefined") {
      return false;
    }
    return document.visibilityState === "visible" && document.hasFocus();
  }

  private reportFocusState(
    focused = this.isDocumentFocused(),
    force = false,
  ): void {
    if (!force && focused === this.lastReportedFocus) {
      return;
    }
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN) {
      this.lastReportedFocus = null;
      return;
    }
    this.lastReportedFocus = focused;
    // Serialize reports so a slow E2EE encode cannot reorder focus/blur.
    this.focusReportQueue = this.focusReportQueue
      .then(async () => {
        const sent = await this.sendWSMessage({
          type: "client.focus",
          payload: { focused },
        });
        if (!sent) {
          this.lastReportedFocus = null;
        }
      })
      .catch((err) => {
        this.lastReportedFocus = null;
        console.error("[Session] Failed to report focus state:", err);
      });
  }

  createRequestId(prefix = "msg"): string {
    if (typeof crypto !== "undefined" && "randomUUID" in crypto) {
      return `${prefix}-${crypto.randomUUID()}`;
    }
    return `${prefix}-${Date.now()}-${Math.random().toString(36).slice(2, 10)}`;
  }

  private async buildWSUrl(): Promise<{ url: string; connectionNonce: string }> {
    const params = new URLSearchParams({ client_id: this.clientId });
    const proofTarget = wsURL("/ws", params);
    let connectionNonce = "";
    if (e2eeService.isRequired()) {
      const proofParams = await e2eeService.wsProofParams("GET", proofTarget);
      for (const [key, value] of proofParams) {
        params.set(key, value);
      }
      // The handshake proof nonce is generated fresh for every connection and
      // verified by the server; frame protocol v2 binds every frame AAD to it.
      connectionNonce = String(proofParams.get("e2ee_nonce") || "");
    }
    return { url: wsURL("/ws", params), connectionNonce };
  }

  connect() {
    this.connectionEnabled = true;
    if (this.ws?.readyState === WebSocket.OPEN) {
      this.emit({
        type: this.hasConnected ? "ws.reconnected" : "ws.connected",
      });
      this.hasConnected = true;
      return;
    }
    if (this.openingSocket || this.ws?.readyState === WebSocket.CONNECTING) {
      if (
        this.connectingStartedAt > 0 &&
        Date.now() - this.connectingStartedAt > this.connectTimeoutMs
      ) {
        this.failConnectingAttempt("connect_timeout");
        return;
      }
      this.emit({ type: this.hasConnected ? "ws.reconnecting" : "ws.connecting" });
      return;
    }

    this.clearReconnectTimer();
    this.nextReconnectAt = 0;
    this.closeSocket();
    this.emit({ type: this.hasConnected ? "ws.reconnecting" : "ws.connecting" });

    void this.openSocket();
  }

  private failConnectingAttempt(reason: string) {
    this.reconnectFailures = Math.min(
      this.reconnectFailures + 1,
      this.maxReconnectFailures,
    );
    this.emit({
      type: "ws.closed",
      payload: { code: 0, reason, was_clean: false },
    });
    this.closeSocket();
    this.scheduleReconnect();
  }

  private async openSocket() {
    if (this.openingSocket) {
      return;
    }
    this.openingSocket = true;
    this.openingStartedAt = Date.now();
    const attempt = ++this.openAttempt;
    let target = "";
    let connectionNonce = "";
    try {
      const prepared = await this.buildWSUrl();
      target = prepared.url;
      connectionNonce = prepared.connectionNonce;
    } catch (err) {
      if (attempt !== this.openAttempt) {
        return;
      }
      this.openingSocket = false;
      this.openingStartedAt = 0;
      console.error("[Session] Failed to prepare WebSocket proof:", err);
      this.reconnectFailures = Math.min(
        this.reconnectFailures + 1,
        this.maxReconnectFailures,
      );
      this.emit({ type: "ws.closed", payload: { code: 0, reason: "e2ee_proof_failed", was_clean: false } });
      this.scheduleReconnect();
      return;
    }
    if (attempt !== this.openAttempt) {
      // A timeout/watchdog invalidated this attempt while proof preparation
      // was in flight. Do not open a socket outside the backoff schedule.
      return;
    }
    if (!this.connectionEnabled || this.ws) {
      this.openingSocket = false;
      this.openingStartedAt = 0;
      return;
    }
    this.wsInboundSeq = 0;
    this.wsOutboundSeq = 0;
    this.wsConnectionNonce = connectionNonce;
    this.wsReceiveChain = Promise.resolve();
    this.wsSendChain = Promise.resolve();
    const ws = new WebSocket(target);
    ws.binaryType = "arraybuffer";
    this.openingSocket = false;
    this.openingStartedAt = 0;
    this.socketOpenedAt = 0;
    this.ws = ws;
    this.connectingStartedAt = Date.now();
    this.connectTimeoutTimer = window.setTimeout(() => {
      if (this.ws !== ws || ws.readyState !== WebSocket.CONNECTING) return;
      console.warn("[Session] WebSocket connect timed out, backing off");
      this.failConnectingAttempt("connect_timeout");
    }, this.connectTimeoutMs);

    ws.onopen = () => {
      if (this.ws !== ws) return;
      this.clearConnectTimeout();
      this.clearProbe();
      this.clearReconnectTimer();
      this.nextReconnectAt = 0;
      this.socketOpenedAt = Date.now();
      this.consecutiveProbeFailures = 0;
      if (this.hasConnected) {
        this.emit({ type: "ws.reconnected" });
      } else {
        this.emit({ type: "ws.connected" });
      }
      this.hasConnected = true;
      if (e2eeService.isRequired() && e2eeService.hasSecret()) {
        void e2eeService.ensureSession().catch((err) => {
          console.error("[Session] Failed to open E2EE session:", err);
        });
      }
      this.resendPendingMessages();
      this.reportFocusState(this.isDocumentFocused(), true);
    };

    ws.onmessage = (event) => {
      if (this.ws !== ws) return;
      this.consecutiveProbeFailures = 0;
      this.clearProbe();
      this.wsReceiveChain = this.wsReceiveChain
        .then(async () => {
          if (this.ws !== ws) {
            return;
          }
          const sequence = this.wsInboundSeq;
          const connectionNonce = this.wsConnectionNonce;
          let msg: any | null = null;
          try {
            msg = await this.parseWSMessage(event.data, sequence, connectionNonce);
          } catch (err) {
            console.error("[Session] Failed to parse message:", err);
            if (this.ws === ws && e2eeService.isRequired()) {
              ws.close(4001, "e2ee_frame_invalid");
            }
            return;
          }
          if (msg) {
            try {
              this.handleMessage(msg);
            } catch (err) {
              console.error("[Session] Failed to handle message:", err);
            }
          }
        })
        .catch((err) => {
          console.error("[Session] Failed to process message:", err);
        });
    };

    ws.onclose = (event) => {
      if (this.ws !== ws) return;
      this.clearConnectTimeout();
      this.clearProbe();
      this.ws = null;
      for (const requestId of Array.from(this.answerQuestionRequests.keys())) {
        this.resolveAnswerQuestionRequest(requestId, false);
      }
      for (const requestId of Array.from(this.btwCreateRequests.keys())) {
        this.rejectBTWCreateRequest(requestId, "ws_closed", "WebSocket connection closed");
      }
      const openedAt = this.socketOpenedAt;
      this.socketOpenedAt = 0;
      // Only reset the backoff for connections that stayed up long enough to
      // be considered healthy. A server that accepts and immediately closes
      // (or a flapping proxy) must still back off instead of retrying at 1s
      // forever.
      if (openedAt > 0 && Date.now() - openedAt >= this.stableConnectionMs) {
        this.reconnectFailures = 0;
      } else {
        this.reconnectFailures = Math.min(
          this.reconnectFailures + 1,
          this.maxReconnectFailures,
        );
      }
      this.emit({
        type: "ws.closed",
        payload: {
          code: event.code,
          reason: event.reason,
          was_clean: event.wasClean,
        },
      });
      this.scheduleReconnect();
    };

    ws.onerror = (err) => {
      if (this.ws !== ws) return;
      console.error("[Session] WebSocket error:", err);
    };
  }

  disconnect() {
    this.connectionEnabled = false;
    this.clearReconnectTimer();
    this.clearConnectTimeout();
    this.clearProbe();
    this.clearLifecycleCheck();
    this.consecutiveProbeFailures = 0;
    this.reconnectFailures = 0;
    this.nextReconnectAt = 0;
    this.openingStartedAt = 0;
    this.socketOpenedAt = 0;
    this.closeSocket();
  }

  private clearReconnectTimer() {
    if (this.reconnectTimer) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
  }

  private clearConnectTimeout() {
    if (this.connectTimeoutTimer) {
      clearTimeout(this.connectTimeoutTimer);
      this.connectTimeoutTimer = null;
    }
    this.connectingStartedAt = 0;
  }

  private clearProbe() {
    if (this.probeTimeoutTimer) {
      clearTimeout(this.probeTimeoutTimer);
      this.probeTimeoutTimer = null;
    }
    this.activeProbeId = null;
  }

  private clearLifecycleCheck() {
    if (this.lifecycleCheckTimer) {
      clearTimeout(this.lifecycleCheckTimer);
      this.lifecycleCheckTimer = null;
    }
  }

  private scheduleLifecycleCheck() {
    if (!this.connectionEnabled) return;
    this.clearLifecycleCheck();
    this.lifecycleCheckTimer = window.setTimeout(() => {
      this.lifecycleCheckTimer = null;
      this.ensureConnection();
    }, this.lifecycleCheckDelayMs);
  }

  private closeSocket() {
    this.clearConnectTimeout();
    this.clearProbe();
    this.openAttempt += 1;
    this.openingSocket = false;
    this.openingStartedAt = 0;
    const openedAt = this.socketOpenedAt;
    this.socketOpenedAt = 0;
    // onclose is bypassed when a probe or watchdog closes the socket. Still
    // clear the backoff if the connection had been healthy for a while.
    if (openedAt > 0 && Date.now() - openedAt >= this.stableConnectionMs) {
      this.reconnectFailures = 0;
    }
    if (this.ws) {
      const ws = this.ws;
      this.ws = null;
      ws.onclose = null;
      ws.onerror = null;
      ws.onmessage = null;
      ws.onopen = null;
      ws.close();
    }
  }

  private ensureConnection() {
    if (!this.connectionEnabled) return;
    if (!this.ws || this.ws.readyState >= WebSocket.CLOSING) {
      if (this.reconnectTimer) {
        return;
      }
      // Lifecycle events (focus/online/pageshow) must not bypass an active
      // backoff window; they only make sure a scheduled retry exists.
      if (this.nextReconnectAt > Date.now()) {
        this.scheduleReconnect();
        return;
      }
      this.reconnectNow();
      return;
    }
    if (this.ws.readyState === WebSocket.CONNECTING) {
      if (
        this.connectingStartedAt > 0 &&
        Date.now() - this.connectingStartedAt > this.connectTimeoutMs
      ) {
        this.failConnectingAttempt("connect_timeout");
      }
      return;
    }
    this.probeConnection();
  }

  private ensureReconnectLoop() {
    if (!this.connectionEnabled) return;
    if (!this.ws || this.ws.readyState >= WebSocket.CLOSING) {
      // This runs every few seconds. Let the scheduled reconnect (with its
      // backoff delay) do the work instead of forcing an immediate retry and
      // resetting the backoff on every tick.
      if (this.openingSocket) {
        if (
          this.openingStartedAt > 0 &&
          Date.now() - this.openingStartedAt > this.connectTimeoutMs
        ) {
          this.failConnectingAttempt("connect_timeout");
        }
        return;
      }
      if (!this.reconnectTimer) {
        this.scheduleReconnect();
      }
      return;
    }
    if (
      this.ws.readyState === WebSocket.CONNECTING &&
      this.connectingStartedAt > 0 &&
      Date.now() - this.connectingStartedAt > this.connectTimeoutMs
    ) {
      this.failConnectingAttempt("connect_timeout");
    }
  }

  private reconnectNow() {
    if (!this.connectionEnabled) return;
    this.clearReconnectTimer();
    this.clearProbe();
    this.closeSocket();
    this.connect();
  }

  private probeConnection() {
    if (!this.connectionEnabled || !this.ws || this.ws.readyState !== WebSocket.OPEN) {
      this.reconnectNow();
      return;
    }
    if (this.activeProbeId) return;
    const probeId = this.createRequestId("ping");
    this.activeProbeId = probeId;
    void this.sendWSMessage({
      id: probeId,
      type: "ping",
      payload: {},
    }).catch((err) => {
      console.error("[Session] Failed to send probe:", err);
    });
    this.probeTimeoutTimer = window.setTimeout(() => {
      if (this.activeProbeId !== probeId) return;
      this.consecutiveProbeFailures += 1;
      const shouldReconnect =
        this.consecutiveProbeFailures >= this.maxConsecutiveProbeFailures;
      console.warn("[Session] WebSocket probe timed out", {
        consecutiveFailures: this.consecutiveProbeFailures,
        reconnecting: shouldReconnect,
      });
      this.clearProbe();
      if (shouldReconnect) {
        this.consecutiveProbeFailures = 0;
        this.reconnectNow();
        return;
      }
      this.probeConnection();
    }, this.probeTimeoutMs);
  }

  private scheduleReconnect() {
    if (!this.connectionEnabled) return;
    if (this.reconnectTimer) return;
    const exponent = Math.min(this.reconnectFailures, this.maxReconnectFailures);
    const backoffDelay = Math.min(
      this.fastReconnectDelayMs * 2 ** exponent,
      this.maxReconnectDelayMs,
    );
    // Preserve a previously scheduled deadline if a lifecycle event asks for
    // a retry while one is already due later.
    const remaining = this.nextReconnectAt - Date.now();
    const delay = remaining > 0 ? remaining : backoffDelay;
    this.nextReconnectAt = Date.now() + delay;
    this.reconnectTimer = window.setTimeout(() => {
      this.reconnectTimer = null;
      this.nextReconnectAt = 0;
      if (this.connectionEnabled) {
        this.connect();
      }
    }, delay);
  }

  private handleMessage(msg: any) {
    const type = msg.type as string;
    const payload = msg.payload || {};
    if (type === "pong") {
      return;
    }
    if (type === "e2ee.error") {
      const code = typeof payload.code === "string" ? payload.code : "";
      e2eeService.handleServerError(code);
      this.emit({ type, payload });
      return;
    }
    const sessionKey = payload.session_key as string;
    if (type === "session.answer_question.accepted") {
      const requestId =
        typeof payload.request_id === "string"
          ? payload.request_id
          : typeof msg.id === "string"
            ? msg.id
            : "";
      this.resolveAnswerQuestionRequest(requestId, true);
      return;
    }
    if (type === "session.accepted" || type === "session.steer.accepted") {
      const requestId =
        typeof payload.request_id === "string"
          ? payload.request_id
          : typeof msg.id === "string"
            ? msg.id
            : "";
      if (requestId) {
        this.pendingMessages.delete(requestId);
        if (type === "session.accepted" && this.btwCreateRequests.has(requestId)) {
          this.resolveBTWCreateRequest(requestId, payload as unknown as BTWCreateResponse);
        }
      }
    } else if (type === "session.btw.created") {
      const requestId =
        typeof payload.request_id === "string"
          ? payload.request_id
          : typeof msg.id === "string"
            ? msg.id
            : "";
      if (requestId) {
        this.resolveBTWCreateRequest(requestId, payload as unknown as BTWCreateResponse);
      }
    } else if (type === "session.error" && typeof msg.id === "string") {
      const errCode = typeof msg.error?.code === "string" ? msg.error.code : "";
      const errMessage = typeof msg.error?.message === "string" ? msg.error.message : "Request failed";
      if (typeof msg.error?.message === "string" && msg.error.message.trim()) {
        this.rejectAnswerQuestionRequest(msg.id, msg.error.message.trim());
      } else {
        this.resolveAnswerQuestionRequest(msg.id, false);
      }
      this.rejectBTWCreateRequest(msg.id, errCode, errMessage);
      this.pendingMessages.delete(msg.id);
      payload.request_id = msg.id;
      if (errCode) {
        payload.error_code = errCode;
      }
      if (errMessage) {
        payload.error_message = errMessage;
      }
    }
    this.emitDecrypted(type, sessionKey, payload, msg);
  }

  private emitDecrypted(
    type: string,
    sessionKey: string,
    payload: Record<string, unknown>,
    msg: any,
  ) {
    const key = this.eventCursorKey(String(payload.root_id || ""), sessionKey);
    const previous = this.historyEventQueues.get(key);
    if (type !== "session.truncated" && !previous) {
      this.dispatchDecrypted(type, sessionKey, payload, msg);
      return;
    }
    // Keep subsequent user/stream/done events behind the cache reset and any
    // full-history recovery, so a late recovery cannot overwrite a new reply.
    const next = (previous || Promise.resolve()).then(async () => {
      if (type === "session.truncated") {
        const revision = Number(payload.history_revision);
        if ((this.truncatedRevisions.get(key) ?? -1) >= revision) return;
        const rootId = String(payload.root_id || "");
        const boundary = payload as unknown as SessionTruncation;
        let recovered = await truncateCachedSession(rootId, sessionKey, boundary);
        if (!recovered) {
          recovered = await this.getSession(rootId, sessionKey);
          if (recovered && Number(recovered.history_revision || 0) >= revision) {
            await saveCachedSession(rootId, recovered);
          } else {
            recovered = null;
          }
        }
        this.truncatedRevisions.set(key, revision);
        this.dispatchDecrypted(type, sessionKey, { ...payload, recovered_session: recovered }, msg);
      } else {
        this.dispatchDecrypted(type, sessionKey, payload, msg);
      }
    }).catch((error) => console.error("[Session] History synchronization failed", error));
    this.historyEventQueues.set(key, next);
    void next.finally(() => {
      if (this.historyEventQueues.get(key) === next) this.historyEventQueues.delete(key);
    });
  }

  private historyEventQueues = new Map<string, Promise<void>>();
  private truncatedRevisions = new Map<string, number>();

  private dispatchDecrypted(
    type: string,
    sessionKey: string,
    payload: Record<string, unknown>,
    msg: any,
  ) {
    const nextPayload = { ...payload };
    if (type === "session.truncated") {
      this.pendingStreams.delete(sessionKey);
      this.activeStreams.delete(sessionKey);
      this.clearEventCursor(String(payload.root_id || ""), sessionKey);
    }
    if (type === "session.done") {
      // Stream events only queue while no viewer is subscribed. Once the turn
      // is done they must not be replayed to the next subscriber as if the
      // session were still generating.
      this.pendingStreams.delete(sessionKey);
    }
    this.updateActiveStreamState(type, sessionKey, nextPayload);
    this.emit({ type, sessionKey, payload: nextPayload });

    if (!sessionKey) return;
    const rootId =
      typeof nextPayload.root_id === "string" ? nextPayload.root_id : "";
    const cursorKey = this.eventCursorKey(rootId, sessionKey);
    if (type === "session.stream") {
      const event = nextPayload.event as StreamEvent | undefined;
      if (event?.event_cursor && cursorKey) {
        this.eventCursors.set(cursorKey, event.event_cursor);
      }
    } else if (type === "session.user_message" && cursorKey) {
      this.eventCursors.delete(cursorKey);
    } else if (type === "session.done" && cursorKey) {
      this.eventCursors.delete(cursorKey);
    }

    const handlers = this.handlers.get(sessionKey);
    if ((!handlers || handlers.size === 0) && type === "session.stream") {
      const event = nextPayload.event as StreamEvent;
      if (event) {
        const queued = this.pendingStreams.get(sessionKey) || [];
        queued.push(event);
        this.pendingStreams.set(sessionKey, queued);
      }
      return;
    }
    if (!handlers || handlers.size === 0) return;

    switch (type) {
      case "session.stream":
        for (const handler of handlers) {
          handler.onStream?.(nextPayload.event as StreamEvent);
        }
        break;
      case "session.truncated":
      case "session.done":
        for (const handler of handlers) {
          handler.onDone?.();
        }
        break;
      case "session.error":
        for (const handler of handlers) {
          handler.onError?.(msg.error?.message || "Unknown error");
        }
        break;
    }
  }

  private async parseWSMessage(raw: unknown, sequence: number, connectionNonce: string): Promise<any | null> {
    if (!e2eeService.isRequired()) {
      if (typeof raw !== "string") {
        return null;
      }
      return JSON.parse(raw);
    }
    if (typeof raw === "string") {
      const parsed = JSON.parse(raw);
      if (parsed?.type === "e2ee.error") {
        return parsed;
      }
      throw new Error("e2ee_frame_invalid");
    }
    let bytes: Uint8Array;
    if (raw instanceof ArrayBuffer) {
      bytes = new Uint8Array(raw);
    } else if (raw instanceof Uint8Array) {
      bytes = raw;
    } else if (typeof Blob !== "undefined" && raw instanceof Blob) {
      bytes = new Uint8Array(await raw.arrayBuffer());
    } else {
      throw new Error("e2ee_frame_invalid");
    }
    const message = await e2eeService.decodeWSMessage<any>(bytes, sequence, connectionNonce);
    this.wsInboundSeq += 1;
    return message;
  }

  private sendWSMessage(
    message: Record<string, unknown>,
  ): Promise<boolean> {
    const ws = this.ws;
    if (!ws || ws.readyState !== WebSocket.OPEN) {
      return Promise.resolve(false);
    }
    const send = async (): Promise<boolean> => {
      if (this.ws !== ws || ws.readyState !== WebSocket.OPEN) {
        return false;
      }
      if (!e2eeService.isRequired()) {
        ws.send(JSON.stringify(message));
        return true;
      }
      await e2eeService.ensureSession();
      const sequence = this.wsOutboundSeq;
      const connectionNonce = this.wsConnectionNonce;
      const serialized = await e2eeService.encodeWSMessage(message, sequence, connectionNonce);
      if (this.ws !== ws || ws.readyState !== WebSocket.OPEN) {
        return false;
      }
      ws.send(serialized);
      this.wsOutboundSeq += 1;
      return true;
    };
    const next = this.wsSendChain.then(send, send);
    this.wsSendChain = next.then(() => undefined, () => undefined);
    return next;
  }

  subscribeEvents(listener: (event: SessionServiceEvent) => void) {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  }

  private emit(event: SessionServiceEvent) {
    for (const listener of this.listeners) {
      listener(event);
    }
  }

  private updateActiveStreamState(
    type: string,
    sessionKey: string,
    payload: Record<string, unknown>,
  ) {
    if (type === "session.done" || type === "session.error") {
      this.pendingStreams.delete(sessionKey);
      this.activeStreams.delete(sessionKey);
      return;
    }
    if (type !== "session.stream") return;
    const event = payload.event as StreamEvent | undefined;
    if (!event) return;
    if (event.type === "error") {
      this.activeStreams.delete(sessionKey);
      return;
    }
    if (event.type !== "message_done" && event.type !== "context_update") {
      this.activeStreams.add(sessionKey);
    }
  }

  isSessionStreaming(sessionKey: string) {
    return this.activeStreams.has(sessionKey);
  }

  private eventCursorKey(rootId: string, sessionKey: string): string {
    if (!rootId || !sessionKey) return "";
    return `${rootId}::${sessionKey}`;
  }

  getEventCursor(rootId: string, sessionKey: string): string {
    return this.eventCursors.get(this.eventCursorKey(rootId, sessionKey)) || "";
  }

  clearEventCursor(rootId: string, sessionKey: string) {
    this.eventCursors.delete(this.eventCursorKey(rootId, sessionKey));
  }

  subscribe(sessionKey: string, handler: SessionEventHandler) {
    let set = this.handlers.get(sessionKey);
    if (!set) {
      set = new Set<SessionEventHandler>();
      this.handlers.set(sessionKey, set);
    }
    set.add(handler);

    const queued = this.pendingStreams.get(sessionKey);
    if (queued && queued.length > 0) {
      for (const event of queued) {
        handler.onStream?.(event);
      }
      this.pendingStreams.delete(sessionKey);
    }

    return () => {
      const current = this.handlers.get(sessionKey);
      if (!current) return;
      current.delete(handler);
      if (current.size === 0) {
        this.handlers.delete(sessionKey);
      }
    };
  }

  async sendMessage(
    rootId: string,
    sessionKey: string | undefined,
    content: string,
    type: SessionType,
    agent: string,
    model?: string,
    agentMode?: string,
    effort?: string,
    fastService?: string,
    context?: Record<string, unknown>,
    shell?: string,
    requestId = this.createRequestId("msg"),
    newSessionWorktree?: {
      create: boolean;
      branchMode: "new" | "existing";
      branch?: string;
    },
  ): Promise<boolean> {
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN) {
      console.warn("[session/send] blocked", {
        requestId,
        rootId,
        sessionKey: sessionKey || null,
        readyState: this.ws?.readyState ?? null,
      });
      return false;
    }

    if (sessionKey) {
      this.eventCursors.delete(this.eventCursorKey(rootId, sessionKey));
    }

    const msg = {
      id: requestId,
      type: "session.message",
      payload: {
        root_id: rootId,
        session_key: sessionKey || undefined,
        content,
        type,
        agent,
        model,
        agent_mode: agentMode,
        effort,
        fast_service: fastService,
        shell,
        terminal_cols: type === "command" ? estimateCommandTerminalCols() : undefined,
        create_worktree: !sessionKey && newSessionWorktree?.create === true,
        worktree_branch_mode: newSessionWorktree?.branchMode,
        worktree_branch: newSessionWorktree?.branch || "",
        context,
      },
    };

    this.pendingMessages.set(requestId, { id: requestId, message: msg });
    return this.sendWSMessage(msg);
  }

  async setPlanMode(
    rootId: string,
    sessionKey: string,
    enabled: boolean,
    requestId = this.createRequestId("plan"),
  ): Promise<boolean> {
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN) {
      return false;
    }
    if (!rootId || !sessionKey) {
      return false;
    }
    return this.sendWSMessage({
      id: requestId,
      type: "session.plan_mode.set",
      payload: {
        root_id: rootId,
        session_key: sessionKey,
        enabled,
      },
    });
  }

  async runSlashCommand(
    rootId: string,
    sessionKey: string,
    command: string,
    agent: string,
    model?: string,
    agentMode?: string,
    effort?: string,
    fastService?: string,
    requestId = this.createRequestId("slash"),
  ): Promise<boolean> {
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN) {
      return false;
    }
    if (!rootId || !sessionKey || !command || !agent) {
      return false;
    }
    const msg = {
      id: requestId,
      type: "session.slash_command.run",
      payload: {
        root_id: rootId,
        session_key: sessionKey,
        command,
        agent,
        model,
        agent_mode: agentMode,
        effort,
        fast_service: fastService,
      },
    };
    this.pendingMessages.set(requestId, { id: requestId, message: msg });
    return this.sendWSMessage(msg);
  }

  private resendPendingMessages() {
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN) {
      return;
    }
    for (const pending of this.pendingMessages.values()) {
      void this.sendWSMessage(pending.message).catch((err) => {
        console.error("[Session] Failed to resend message:", err);
      });
    }
  }

  async cancelMessage(rootId: string, sessionKey: string): Promise<boolean> {
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN) {
      console.error("[Session] WebSocket not connected");
      return false;
    }
    if (!rootId || !sessionKey) {
      return false;
    }

    const msg = {
      id: this.createRequestId("cancel"),
      type: "session.cancel",
      payload: {
        root_id: rootId,
        session_key: sessionKey,
      },
    };

    return this.sendWSMessage(msg);
  }

  async removeQueuedMessage(rootId: string, sessionKey: string, queueId: string): Promise<boolean> {
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN || !rootId || !sessionKey || !queueId) {
      return false;
    }
    return this.sendWSMessage({
      id: this.createRequestId("queue-remove"),
      type: "session.queue.remove",
      payload: {
        root_id: rootId,
        session_key: sessionKey,
        queue_id: queueId,
      },
    });
  }

  async updateQueuedMessage(rootId: string, sessionKey: string, queueId: string, content: string): Promise<boolean> {
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN || !rootId || !sessionKey || !queueId || !content.trim()) {
      return false;
    }
    return this.sendWSMessage({
      id: this.createRequestId("queue-update"),
      type: "session.queue.update",
      payload: {
        root_id: rootId,
        session_key: sessionKey,
        queue_id: queueId,
        content,
      },
    });
  }

  async sendQueuedMessageNow(
    rootId: string,
    sessionKey: string,
    queueId?: string,
    requestId?: string,
  ): Promise<boolean> {
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN || !rootId || !sessionKey) {
      return false;
    }
    const message: Record<string, unknown> = {
      id: this.createRequestId("queue-send-now"),
      type: "session.queue.send_now",
      payload: {
        root_id: rootId,
        session_key: sessionKey,
        ...(queueId ? { queue_id: queueId } : {}),
      },
    };
    if (requestId) {
      message.id = requestId;
    }
    return this.sendWSMessage(message);
  }

  cancelPendingMessage(requestId: string): boolean {
    if (!requestId) return false;
    return this.pendingMessages.delete(requestId);
  }

  async steerMessage(
    rootId: string,
    sessionKey: string,
    content: string,
    options?: {
      agent?: string;
      model?: string;
      agentMode?: string;
      effort?: string;
      fastService?: string;
      type?: SessionType;
      context?: Record<string, unknown>;
      fallbackToQueue?: boolean;
      requestId?: string;
    },
  ): Promise<{ sent: boolean; requestId: string }> {
    const requestId = options?.requestId || this.createRequestId("steer");
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN || !rootId || !sessionKey || !content.trim()) {
      return { sent: false, requestId };
    }
    const msg = {
      id: requestId,
      type: "session.steer",
      payload: {
        root_id: rootId,
        session_key: sessionKey,
        content,
        agent: options?.agent,
        model: options?.model,
        agent_mode: options?.agentMode,
        effort: options?.effort,
        fast_service: options?.fastService,
        type: options?.type,
        context: options?.context,
        fallback_to_queue: options?.fallbackToQueue ?? true,
      },
    };
    this.pendingMessages.set(requestId, { id: requestId, message: msg });
    const sent = await this.sendWSMessage(msg);
    if (!sent) {
      this.pendingMessages.delete(requestId);
    }
    return { sent, requestId };
  }

  private resolveBTWCreateRequest(requestId: string, result: BTWCreateResponse) {
    if (!requestId) return;
    const pending = this.btwCreateRequests.get(requestId);
    if (!pending) return;
    this.btwCreateRequests.delete(requestId);
    window.clearTimeout(pending.timer);
    pending.resolve(result);
  }

  private cancelBTWCreateRequest(requestId: string) {
    if (!requestId) return;
    const pending = this.btwCreateRequests.get(requestId);
    if (!pending) return;
    this.btwCreateRequests.delete(requestId);
    window.clearTimeout(pending.timer);
  }

  private rejectBTWCreateRequest(requestId: string, code: string, message: string) {
    if (!requestId) return;
    const pending = this.btwCreateRequests.get(requestId);
    if (!pending) return;
    this.btwCreateRequests.delete(requestId);
    window.clearTimeout(pending.timer);
    const err = new Error(message || code || "btw_failed") as Error & { code?: string };
    if (code) err.code = code;
    pending.reject(err);
  }

  async createBTWSession(params: {
    rootId: string;
    sessionKey: string;
    question: string;
    anchorSeq?: number;
    quote?: string;
    selection?: Record<string, unknown>;
  }): Promise<BTWCreateResponse> {
    const payload = {
      root_id: params.rootId,
      session_key: params.sessionKey,
      question: params.question,
      ...(params.anchorSeq && params.anchorSeq > 0 ? { anchor_seq: params.anchorSeq } : {}),
      ...(params.quote ? { quote: params.quote } : {}),
      ...(params.selection ? { selection: params.selection } : {}),
    };
    if (this.ws && this.ws.readyState === WebSocket.OPEN) {
      const requestId = this.createRequestId("btw");
      const msg = {
        id: requestId,
        type: "session.btw.create",
        payload,
      };
      const responsePromise = new Promise<BTWCreateResponse>((resolve, reject) => {
        const timer = window.setTimeout(() => {
          this.btwCreateRequests.delete(requestId);
          const err = new Error("BTW request timed out") as Error & { code?: string };
          err.code = "timeout";
          reject(err);
        }, 20000);
        this.btwCreateRequests.set(requestId, { resolve, reject, timer });
      });
      const sent = await this.sendWSMessage(msg);
      if (sent) {
        return responsePromise;
      }
      this.cancelBTWCreateRequest(requestId);
    }

    const res = await protectedFetch(appURL("/api/sessions/btw"), {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(payload),
    });
    if (!res.ok) {
      const body = await e2eeService.parseProtectedJSONResponse<Record<string, unknown>>(res).catch(() => ({} as Record<string, unknown>));
      const err = new Error(
        typeof body?.error === "string"
          ? body.error
          : typeof body?.message === "string"
            ? body.message
            : `HTTP ${res.status}`,
      ) as Error & { code?: string; status?: number };
      if (typeof body?.code === "string") err.code = body.code;
      err.status = res.status;
      throw err;
    }
    return e2eeService.parseProtectedJSONResponse<BTWCreateResponse>(res);
  }

  async listBTWSessions(
    rootId: string,
    parentSessionKey: string,
    options?: { limit?: number; beforeTime?: string },
  ): Promise<BTWSessionListItem[]> {
    if (!rootId || !parentSessionKey) return [];
    try {
      const params = new URLSearchParams({ root: rootId });
      if (typeof options?.limit === "number" && options.limit > 0) {
        params.set("limit", String(options.limit));
      }
      if (options?.beforeTime) {
        params.set("before_time", options.beforeTime);
      }
      const data = await protectedJSON<{ items?: BTWSessionListItem[] }>(
        appURL(`/api/sessions/${encodeURIComponent(parentSessionKey)}/btw`, params),
      );
      return Array.isArray(data?.items) ? data.items : [];
    } catch (err) {
      console.error("[Session] Failed to list BTW sessions:", err);
      return [];
    }
  }

  async getBTWQA(
    rootId: string,
    sessionKey: string,
    options?: { forMerge?: boolean },
  ): Promise<BTWQAResponse> {
    const params = new URLSearchParams({ root: rootId });
    if (options?.forMerge) {
      params.set("for_merge", "1");
    }
    const res = await protectedFetch(
      appURL(`/api/sessions/${encodeURIComponent(sessionKey)}/btw/qa`, params),
    );
    if (!res.ok) {
      const body = await e2eeService.parseProtectedJSONResponse<Record<string, unknown>>(res).catch(() => ({} as Record<string, unknown>));
      const err = new Error(
        typeof body?.error === "string"
          ? body.error
          : typeof body?.message === "string"
            ? body.message
            : `HTTP ${res.status}`,
      ) as Error & { code?: string; status?: number };
      if (typeof body?.code === "string") err.code = body.code;
      err.status = res.status;
      throw err;
    }
    return e2eeService.parseProtectedJSONResponse<BTWQAResponse>(res);
  }

  async answerQuestion(
    rootId: string,
    sessionKey: string,
    agent: string | undefined,
    toolUseId: string,
    answers: Record<string, string>,
  ): Promise<boolean> {
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN) {
      console.error("[Session] WebSocket not connected");
      return false;
    }
    if (!rootId || !sessionKey || !toolUseId) {
      return false;
    }

    const requestId = this.createRequestId("answer");
    const msg = {
      id: requestId,
      type: "session.answer_question",
      payload: {
        root_id: rootId,
        session_key: sessionKey,
        agent,
        tool_use_id: toolUseId,
        answers,
      },
    };
    // Wait for the server acknowledgement so a rejected answer keeps the
    // question editable instead of closing it and losing the answer.
    const acknowledged = new Promise<boolean>((resolve, reject) => {
      const timer = window.setTimeout(() => {
        this.answerQuestionRequests.delete(requestId);
        resolve(false);
      }, 15000);
      this.answerQuestionRequests.set(requestId, { resolve, reject, timer });
    });
    let sent = false;
    try {
      sent = await this.sendWSMessage(msg);
    } catch (err) {
      this.resolveAnswerQuestionRequest(requestId, false);
      throw err;
    }
    if (!sent) {
      this.resolveAnswerQuestionRequest(requestId, false);
      return false;
    }
    return acknowledged;
  }

  private resolveAnswerQuestionRequest(requestId: string, ok: boolean) {
    if (!requestId) {
      return;
    }
    const pending = this.answerQuestionRequests.get(requestId);
    if (!pending) {
      return;
    }
    this.answerQuestionRequests.delete(requestId);
    window.clearTimeout(pending.timer);
    pending.resolve(ok);
  }

  private rejectAnswerQuestionRequest(requestId: string, message: string) {
    if (!requestId) {
      return;
    }
    const pending = this.answerQuestionRequests.get(requestId);
    if (!pending) {
      return;
    }
    this.answerQuestionRequests.delete(requestId);
    window.clearTimeout(pending.timer);
    pending.reject(new Error(message));
  }

  async markSessionReady(rootId: string, sessionKey: string): Promise<boolean> {
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN) {
      return false;
    }
    if (!rootId || !sessionKey) {
      return false;
    }
    if (e2eeService.isRequired()) {
      await e2eeService.ensureSession();
    }
    const eventCursor = this.eventCursors.get(
      this.eventCursorKey(rootId, sessionKey),
    );
    return this.sendWSMessage({
      id: this.createRequestId("ready"),
      type: "session.ready",
      payload: {
        root_id: rootId,
        session_key: sessionKey,
        ...(eventCursor ? { event_cursor: eventCursor } : {}),
      },
    });
  }

  async fetchSessions(
    rootId: string,
    options?: FetchSessionsOptions,
  ): Promise<SessionListPayload> {
    try {
      const params = new URLSearchParams({ root: rootId });
      if (options?.beforeTime) {
        params.set("before_time", options.beforeTime);
      }
      if (options?.afterTime) {
        params.set("after_time", options.afterTime);
      }
      if (typeof options?.limit === "number" && options.limit > 0) {
        params.set("limit", String(options.limit));
      }
      if (options?.topLevel) {
        params.set("top_level", "1");
      }
      if (options?.includeChildren) {
        params.set("include_children", "1");
      }
      const data = await protectedJSON<any>(appURL("/api/sessions", params));
      if (Array.isArray(data)) {
        return { items: data, pinnedItems: [], pinnedKeys: [], totalCount: data.length };
      }
      const items = Array.isArray(data?.items) ? data.items : [];
      const pinnedItems = Array.isArray(data?.pinned_items) ? data.pinned_items : [];
      const pinnedKeys = Array.isArray(data?.pinned_keys)
        ? data.pinned_keys.map((key: unknown) => String(key || "")).filter(Boolean)
        : pinnedItems.map((item: any) => String(item?.key || item?.session_key || "")).filter(Boolean);
      const totalCount = Number(data?.total_count ?? data?.totalCount ?? items.length) || 0;
      return { items, pinnedItems, pinnedKeys, totalCount };
    } catch (err) {
      console.error("[Session] Failed to fetch sessions:", err);
      return { items: [], pinnedItems: [], pinnedKeys: [], totalCount: 0 };
    }
  }

  async fetchMultiRootSessions(limitPerRoot = 6): Promise<MultiRootSessionGroup[]> {
    try {
      const params = new URLSearchParams({ multi_root: "1" });
      if (limitPerRoot > 0) {
        params.set("limit_per_root", String(limitPerRoot));
      }
      const data = await protectedJSON<any>(appURL("/api/sessions", params));
      const groups = Array.isArray(data?.groups) ? data.groups : [];
      return groups.map((group: any) => ({
        rootId: String(group?.root_id || group?.rootId || ""),
        rootName: String(group?.root_name || group?.rootName || ""),
        latestSessionTime: String(group?.latest_session_time || group?.latestSessionTime || ""),
        items: Array.isArray(group?.items) ? group.items : [],
        pinnedItems: Array.isArray(group?.pinned_items) ? group.pinned_items : [],
        pinnedKeys: Array.isArray(group?.pinned_keys)
          ? group.pinned_keys.map((key: unknown) => String(key || "")).filter(Boolean)
          : Array.isArray(group?.pinned_items)
            ? group.pinned_items.map((item: any) => String(item?.key || item?.session_key || "")).filter(Boolean)
            : [],
        totalCount: Number(group?.total_count ?? group?.totalCount ?? 0) || 0,
      })).filter((group: MultiRootSessionGroup) => !!group.rootId);
    } catch (err) {
      if (err instanceof Error && err.message === "api_not_ready") {
        return [];
      }
      console.error("[Session] Failed to fetch multi-root sessions:", err);
      return [];
    }
  }

  async fetchChildSessions(
    rootId: string,
    parentSessionKey: string,
    options?: { beforeTime?: string; limit?: number; sourceType?: string; throwOnError?: boolean },
  ): Promise<Session[]> {
    try {
      const params = new URLSearchParams({
        root: rootId,
        parent_session_key: parentSessionKey,
      });
      if (options?.beforeTime) {
        params.set("before_time", options.beforeTime);
      }
      if (typeof options?.limit === "number" && options.limit > 0) {
        params.set("limit", String(options.limit));
      }
      if (options?.sourceType) {
        params.set("source_type", options.sourceType);
      }
      const data = await protectedJSON<any[]>(appURL("/api/sessions/children", params));
      return Array.isArray(data) ? data : [];
    } catch (err) {
      console.error("[Session] Failed to fetch child sessions:", err);
      if (options?.throwOnError) throw err;
      return [];
    }
  }

  async searchSessions(
    rootId: string,
    query: string,
    limit?: number,
    options?: { multiRoot?: boolean },
  ): Promise<SessionSearchHit[]> {
    try {
      const trimmed = query.trim();
      if ((!rootId && !options?.multiRoot) || !trimmed) {
        return [];
      }
      const params = new URLSearchParams({ q: trimmed });
      if (options?.multiRoot) {
        params.set("multi_root", "1");
      } else {
        params.set("root", rootId);
      }
      if (typeof limit === "number" && limit > 0) {
        params.set("limit", String(limit));
      }
      const data = await protectedJSON<any>(appURL("/api/sessions/search", params));
      return Array.isArray(data?.items)
        ? (data.items as SessionSearchHit[])
        : [];
    } catch (err) {
      console.error("[Session] Failed to search sessions:", err);
      return [];
    }
  }

  async getSessionLogPath(rootId: string, sessionKey: string): Promise<{ path: string; agentSessionId: string }> {
    const data = await protectedJSON<{ path: string; agent_session_id?: string }>(
      appURL(`/api/sessions/${encodeURIComponent(sessionKey)}/log-path`, new URLSearchParams({ root: rootId })),
    );
    return { path: data.path, agentSessionId: data.agent_session_id || "" };
  }

  async getSession(
    rootId: string,
    sessionKey: string,
    seq?: number,
    historyRevision = 0,
  ): Promise<Session | null> {
    try {
      const params = new URLSearchParams({ root: rootId, history_revision: String(historyRevision) });
      if (typeof seq === "number" && seq > 0) {
        params.set("seq", String(seq));
      }
      const data = await protectedJSON<Session>(
        appURL(`/api/sessions/${encodeURIComponent(sessionKey)}`, params),
      );
      return data as Session;
    } catch (err) {
      console.error("[Session] Failed to get session:", err);
      return null;
    }
  }

  async syncExternalSession(
    rootId: string,
    sessionKey: string,
    seq?: number,
    historyRevision = 0,
  ): Promise<Session | null> {
    try {
      const params = new URLSearchParams({ root: rootId, history_revision: String(historyRevision) });
      if (typeof seq === "number" && seq > 0) {
        params.set("seq", String(seq));
      }
      const data = await protectedJSON<Session>(
        appURL(`/api/sessions/${encodeURIComponent(sessionKey)}/sync`, params),
        { method: "POST" },
      );
      return data as Session;
    } catch (err) {
      console.error("[Session] Failed to sync session:", err);
      return null;
    }
  }

  async getToolCall(
    rootId: string,
    sessionKey: string,
    callId: string,
    options?: { signal?: AbortSignal },
  ): Promise<ToolCall | null> {
    try {
      if (!rootId || !sessionKey || !callId) return null;
      if (!protectedAPIReady() && bootstrapService.snapshot().phase === "pending") {
        await bootstrapService.start();
      }
      if (options?.signal?.aborted) return null;
      const params = new URLSearchParams({ root: rootId });
      const data = await protectedJSON<{ toolcall?: ToolCall; toolCall?: ToolCall } | ToolCall>(
        appURL(
          `/api/sessions/${encodeURIComponent(sessionKey)}/toolcalls/${encodeURIComponent(callId)}`,
          params,
        ),
        options?.signal ? { signal: options.signal } : undefined,
      );
      const wrapped = data as { toolcall?: ToolCall; toolCall?: ToolCall };
      if (wrapped?.toolcall) return wrapped.toolcall;
      if (wrapped?.toolCall) return wrapped.toolCall;
      const direct = data as ToolCall;
      return direct?.callId ? direct : null;
    } catch (err) {
      if (err instanceof Error && err.message === "api_not_ready") {
        throw err;
      }
      if (err instanceof Error && err.name === "AbortError") {
        return null;
      }
      console.error("[Session] Failed to get toolcall:", err);
      return null;
    }
  }

  async searchToolCalls(
    rootId: string,
    sessionKey: string,
    query: string,
    options?: {
      signal?: AbortSignal;
      caseSensitive?: boolean;
      wholeWord?: boolean;
      regex?: boolean;
    },
  ): Promise<ToolCall[]> {
    try {
      const raw = `${query || ""}`;
      const needle = options?.regex ? raw : raw.trim();
      if (!rootId || !sessionKey || !needle.trim()) return [];
      if (!protectedAPIReady() && bootstrapService.snapshot().phase === "pending") {
        await bootstrapService.start();
      }
      if (options?.signal?.aborted) return [];
      const params = new URLSearchParams({ root: rootId, q: needle });
      if (options?.caseSensitive) params.set("case_sensitive", "1");
      if (options?.wholeWord) params.set("whole_word", "1");
      if (options?.regex) params.set("regex", "1");
      const data = await protectedJSON<{ toolcalls?: ToolCall[] } | ToolCall[]>(
        appURL(
          `/api/sessions/${encodeURIComponent(sessionKey)}/toolcalls`,
          params,
        ),
        options?.signal ? { signal: options.signal } : undefined,
      );
      if (Array.isArray(data)) return data;
      return Array.isArray(data?.toolcalls) ? data.toolcalls : [];
    } catch (err) {
      if (err instanceof Error && (err.name === "AbortError" || err.message === "api_not_ready")) {
        return [];
      }
      console.error("[Session] Failed to search toolcalls:", err);
      return [];
    }
  }

  async getSessionRelatedFiles(
    rootId: string,
    sessionKey: string,
  ): Promise<RelatedFile[]> {
    try {
      const params = new URLSearchParams({
        root: rootId,
      });
      const data = await protectedJSON<any[]>(
        appURL(
          `/api/sessions/${encodeURIComponent(sessionKey)}/related-files`,
          params,
        ),
      );
      return Array.isArray(data) ? (data as RelatedFile[]) : [];
    } catch (err) {
      console.error("[Session] Failed to get session related files:", err);
      return [];
    }
  }

  async removeSessionRelatedFile(
    rootId: string,
    sessionKey: string,
    path: string,
    head = "",
    repoPath = "",
    repoKind = "",
  ): Promise<boolean> {
    try {
      const params = new URLSearchParams({ root: rootId, path });
      if (head) {
        params.set("head", head);
      }
      if (repoPath) {
        params.set("repo_path", repoPath);
      }
      if (repoKind) {
        params.set("repo_kind", repoKind);
      }
      const res = await protectedFetch(
        appURL(
          `/api/sessions/${encodeURIComponent(sessionKey)}/related-files`,
          params,
        ),
        { method: "DELETE" },
      );
      if (!res.ok) {
        throw new Error("Failed to remove session related file");
      }
      return true;
    } catch (err) {
      console.error("[Session] Failed to remove session related file:", err);
      return false;
    }
  }

  async deleteSession(rootId: string, sessionKey: string, keepChildren = false): Promise<boolean> {
    try {
      const params = new URLSearchParams({ root: rootId });
      if (keepChildren) params.set("keep_children", "1");
      const res = await protectedFetch(
        appURL(`/api/sessions/${encodeURIComponent(sessionKey)}`, params),
        { method: "DELETE" },
      );
      if (!res.ok) {
        throw new Error("Failed to delete session");
      }
      return true;
    } catch (err) {
      console.error("[Session] Failed to delete session:", err);
      return false;
    }
  }

  async renameSession(
    rootId: string,
    sessionKey: string,
    name: string,
  ): Promise<Session | null> {
    try {
      const params = new URLSearchParams({ root: rootId });
      const data = await protectedJSON<Session>(
        appURL(
          `/api/sessions/${encodeURIComponent(sessionKey)}/rename`,
          params,
        ),
        {
          method: "POST",
          headers: {
            "Content-Type": "application/json",
          },
          body: JSON.stringify({ name }),
        },
      );
      return data as Session;
    } catch (err) {
      console.error("[Session] Failed to rename session:", err);
      return null;
    }
  }

  async detachSession(rootId: string, sessionKey: string): Promise<Session> {
    const params = new URLSearchParams({ root: rootId });
    return protectedJSON<Session>(appURL(`/api/sessions/${encodeURIComponent(sessionKey)}/detach`, params), { method: "POST" });
  }

  async setSessionPinned(
    rootId: string,
    sessionKey: string,
    pinned: boolean,
  ): Promise<Session | null> {
    try {
      const params = new URLSearchParams({ root: rootId });
      const data = await protectedJSON<Session>(
        appURL(
          `/api/sessions/${encodeURIComponent(sessionKey)}/pin`,
          params,
        ),
        {
          method: "POST",
          headers: {
            "Content-Type": "application/json",
          },
          body: JSON.stringify({ pinned }),
        },
      );
      return data as Session;
    } catch (err) {
      console.error("[Session] Failed to update session pin:", err);
      return null;
    }
  }

  async forkSession(
    rootId: string,
    sessionKey: string,
    seq: number,
    independent = false,
  ): Promise<{ session_key: string; session?: Session } | null> {
    try {
      if (!rootId || !sessionKey || !seq) {
        return null;
      }
      return await protectedJSON<{ session_key: string; session?: Session }>(
        appURL("/api/sessions/fork"),
        {
          method: "POST",
          headers: {
            "Content-Type": "application/json",
          },
          body: JSON.stringify({
            root_id: rootId,
            session_key: sessionKey,
            seq,
            independent,
          }),
        },
      );
    } catch (err) {
      console.error("[Session] Failed to fork session:", err);
      throw err;
    }
  }

  async editMessage(rootId: string, sessionKey: string, seq: number, content: string, originalContent: string, originalTimestamp: string): Promise<void> {
    await protectedJSON(appURL("/api/sessions/edit"), {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ root_id: rootId, session_key: sessionKey, seq, content, original_content: originalContent, original_timestamp: originalTimestamp }),
    });
  }

  async fetchExternalSessions(
    rootId: string,
    agent: string,
    options?: FetchExternalSessionsOptions,
  ): Promise<Session[]> {
    if (!rootId || !agent) {
      return [];
    }
    const params = new URLSearchParams({ root: rootId, agent });
    if (options?.beforeTime) {
      params.set("before_time", options.beforeTime);
    }
    if (options?.afterTime) {
      params.set("after_time", options.afterTime);
    }
    if (options?.filterBound) {
      params.set("filter_bound", "true");
    }
    if (typeof options?.limit === "number" && options.limit > 0) {
      params.set("limit", String(options.limit));
    }
    const data = await protectedJSON<any[]>(appURL("/api/sessions/external", params));
    return Array.isArray(data) ? data : [];
  }

  async importExternalSession(
    rootId: string,
    agent: string,
    agentSessionId: string,
  ): Promise<{ session_key: string } | null> {
    try {
      return await protectedJSON<{ session_key: string }>(appURL("/api/sessions/import"), {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
        },
        body: JSON.stringify({
          root_id: rootId,
          agent,
          agent_session_id: agentSessionId,
        }),
      });
    } catch (err) {
      console.error("[Session] Failed to import external session:", err);
      return null;
    }
  }

  async importExternalSessionsBatch(
    rootId: string,
    agent: string,
    agentSessionIds: string[],
  ): Promise<{
    items: Array<{
      agent_session_id: string;
      session_key?: string;
      imported_count?: number;
      success: boolean;
      error?: string;
      error_code?: string;
      error_detail?: string;
      error_path?: string;
      error_operation?: string;
    }>;
  } | null> {
    try {
      return await protectedJSON(appURL("/api/sessions/import/batch"), {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
        },
        body: JSON.stringify({
          root_id: rootId,
          agent,
          agent_session_ids: agentSessionIds,
        }),
      });
    } catch (err) {
      console.error("[Session] Failed to import external sessions:", err);
      return null;
    }
  }
}

export const sessionService = new SessionService();

type CachedSessionRecord = {
  cacheKey: string;
  rootId: string;
  sessionKey: string;
  touchedAt: number;
  session: Session;
};

type CachedSessionListRecord<T> = {
  cacheKey: string;
  touchedAt: number;
  payload: T;
};

const SESSION_CACHE_DB = "mindfs-session-cache";
const SESSION_CACHE_STORE = "sessions";
const SESSION_LIST_CACHE_STORE = "session-lists";
// v6 drops cached sessions once so settled background tool calls (which missed
// out-of-band updates and durationMs in older caches) are re-fetched cleanly.
const SESSION_CACHE_VERSION = 6;
const MULTI_ROOT_SESSION_LIST_CACHE_KEY = "multi-root";
let sessionDBPromise: Promise<IDBDatabase> | null = null;

function buildSessionCacheKey(rootId: string, sessionKey: string): string {
  return `${rootId}::${sessionKey}`;
}

function openSessionDB(): Promise<IDBDatabase> {
  if (typeof window === "undefined" || !("indexedDB" in window)) {
    return Promise.reject(new Error("indexeddb unavailable"));
  }
  if (sessionDBPromise) {
    return sessionDBPromise;
  }
  sessionDBPromise = new Promise((resolve, reject) => {
    const request = window.indexedDB.open(
      SESSION_CACHE_DB,
      SESSION_CACHE_VERSION,
    );
    request.onerror = () =>
      reject(request.error || new Error("failed to open indexeddb"));
    request.onupgradeneeded = (event) => {
      const db = request.result;
      if (
        (event as IDBVersionChangeEvent).oldVersion < SESSION_CACHE_VERSION &&
        db.objectStoreNames.contains(SESSION_CACHE_STORE)
      ) {
        db.deleteObjectStore(SESSION_CACHE_STORE);
      }
      if (!db.objectStoreNames.contains(SESSION_CACHE_STORE)) {
        db.createObjectStore(SESSION_CACHE_STORE, { keyPath: "cacheKey" });
      }
      if (!db.objectStoreNames.contains(SESSION_LIST_CACHE_STORE)) {
        db.createObjectStore(SESSION_LIST_CACHE_STORE, { keyPath: "cacheKey" });
      }
    };
    request.onsuccess = () => resolve(request.result);
  });
  return sessionDBPromise;
}

function sessionRequestToPromise<T>(request: IDBRequest<T>): Promise<T> {
  return new Promise((resolve, reject) => {
    request.onsuccess = () => resolve(request.result);
    request.onerror = () =>
      reject(request.error || new Error("indexeddb request failed"));
  });
}

function withSessionStore<T>(
  mode: IDBTransactionMode,
  run: (store: IDBObjectStore) => Promise<T>,
): Promise<T> {
  return openSessionDB().then((db) => {
    const tx = db.transaction(SESSION_CACHE_STORE, mode);
    const store = tx.objectStore(SESSION_CACHE_STORE);
    const completion = new Promise<void>((resolve, reject) => {
      tx.oncomplete = () => resolve();
      tx.onerror = () =>
        reject(tx.error || new Error("indexeddb transaction failed"));
      tx.onabort = () =>
        reject(tx.error || new Error("indexeddb transaction aborted"));
    });
    return run(store).then(async (result) => {
      await completion;
      return result;
    });
  });
}

function withSessionListStore<T>(
  mode: IDBTransactionMode,
  run: (store: IDBObjectStore) => Promise<T>,
): Promise<T> {
  return openSessionDB().then((db) => {
    const tx = db.transaction(SESSION_LIST_CACHE_STORE, mode);
    const store = tx.objectStore(SESSION_LIST_CACHE_STORE);
    const completion = new Promise<void>((resolve, reject) => {
      tx.oncomplete = () => resolve();
      tx.onerror = () =>
        reject(tx.error || new Error("indexeddb transaction failed"));
      tx.onabort = () =>
        reject(tx.error || new Error("indexeddb transaction aborted"));
    });
    return run(store).then(async (result) => {
      await completion;
      return result;
    });
  });
}

function buildSessionListCacheKey(rootId: string): string {
  return `root::${rootId}`;
}

async function readCachedSessionList<T>(cacheKey: string): Promise<T | null> {
  try {
    const record = await withSessionListStore("readonly", (store) =>
      sessionRequestToPromise(
        store.get(cacheKey) as IDBRequest<CachedSessionListRecord<T> | undefined>,
      ),
    );
    return record?.payload || null;
  } catch {
    return null;
  }
}

async function writeCachedSessionList<T>(cacheKey: string, payload: T): Promise<void> {
  try {
    await withSessionListStore("readwrite", (store) =>
      sessionRequestToPromise(store.put({
        cacheKey,
        touchedAt: Date.now(),
        payload,
      } satisfies CachedSessionListRecord<T>)),
    );
  } catch {}
}

function toPersistentSessionListItem(item: Session): Session {
  return {
    ...item,
    pending: undefined,
    background_tasks: undefined,
  };
}

export function sanitizeCachedSessionListPayload(
  payload: SessionListPayload,
): SessionListPayload {
  return {
    ...payload,
    items: Array.isArray(payload.items)
      ? payload.items.map(toPersistentSessionListItem)
      : [],
    pinnedItems: Array.isArray(payload.pinnedItems)
      ? payload.pinnedItems.map(toPersistentSessionListItem)
      : [],
    pinnedKeys: Array.isArray(payload.pinnedKeys) ? [...payload.pinnedKeys] : [],
  };
}

export function sanitizeCachedMultiRootSessionGroups(
  groups: MultiRootSessionGroup[],
): MultiRootSessionGroup[] {
  return Array.isArray(groups)
    ? groups.map((group) => ({
        ...group,
        items: Array.isArray(group.items)
          ? group.items.map(toPersistentSessionListItem)
          : [],
        pinnedItems: Array.isArray(group.pinnedItems)
          ? group.pinnedItems.map(toPersistentSessionListItem)
          : [],
        pinnedKeys: Array.isArray(group.pinnedKeys) ? [...group.pinnedKeys] : [],
      }))
    : [];
}

export async function getCachedSessionList(rootId: string): Promise<SessionListPayload | null> {
  if (!rootId) return null;
  const cached = await readCachedSessionList<SessionListPayload>(buildSessionListCacheKey(rootId));
  return cached ? sanitizeCachedSessionListPayload(cached) : null;
}

export function saveCachedSessionList(rootId: string, payload: SessionListPayload): Promise<void> {
  if (!rootId) return Promise.resolve();
  return writeCachedSessionList(
    buildSessionListCacheKey(rootId),
    sanitizeCachedSessionListPayload(payload),
  );
}

export async function getCachedMultiRootSessionList(): Promise<MultiRootSessionGroup[] | null> {
  const cached = await readCachedSessionList<MultiRootSessionGroup[]>(MULTI_ROOT_SESSION_LIST_CACHE_KEY);
  return cached ? sanitizeCachedMultiRootSessionGroups(cached) : null;
}

export function saveCachedMultiRootSessionList(groups: MultiRootSessionGroup[]): Promise<void> {
  return writeCachedSessionList(
    MULTI_ROOT_SESSION_LIST_CACHE_KEY,
    sanitizeCachedMultiRootSessionGroups(groups),
  );
}

function getSessionMaxSeq(session: Session | null | undefined): number {
  const exchanges = Array.isArray(session?.exchanges) ? session.exchanges : [];
  return exchanges.reduce((max, exchange) => {
    const seq = Number((exchange as any)?.seq || 0);
    return Number.isFinite(seq) && seq > max ? seq : max;
  }, 0);
}

function cloneExchangeAux(
  exchangeAux?: Record<string, ExchangeAux[]>,
): Record<string, ExchangeAux[]> {
  const out: Record<string, ExchangeAux[]> = {};
  for (const [seq, items] of Object.entries(exchangeAux || {})) {
    out[seq] = Array.isArray(items) ? [...items] : [];
  }
  return out;
}

function toPersistentExchangeAux(
  exchangeAux?: Record<string, ExchangeAux[]>,
): Record<string, ExchangeAux[]> {
  const out: Record<string, ExchangeAux[]> = {};
  for (const [seq, items] of Object.entries(exchangeAux || {})) {
    const seqNum = Number(seq || 0);
    if (!Number.isFinite(seqNum) || seqNum <= 0) {
      continue;
    }
    const nextItems = Array.isArray(items)
      ? items.filter((item) => Number(item?.seq || 0) > 0)
      : [];
    if (nextItems.length > 0) {
      out[String(seqNum)] = nextItems;
    }
  }
  return out;
}

function appendExchangeAuxDelta(
  base?: Record<string, ExchangeAux[]>,
  incoming?: Record<string, ExchangeAux[]>,
): Record<string, ExchangeAux[]> {
  const out = cloneExchangeAux(base);
  for (const [seq, items] of Object.entries(incoming || {})) {
    if (!Array.isArray(items) || items.length === 0) {
      continue;
    }
    out[seq] = [...(out[seq] || []), ...items];
  }
  return out;
}

function preferIncomingText(next?: string, prev?: string) {
  const normalizedNext = (next || "").trim();
  if (normalizedNext) {
    return next;
  }
  return prev;
}

function withSessionMeta(
  base: Session | null | undefined,
  incoming: Session | null | undefined,
): Session | null {
  if (!base && !incoming) {
    return null;
  }
  if (!base) {
    return incoming
      ? {
          ...incoming,
          exchanges: Array.isArray(incoming.exchanges)
            ? [...incoming.exchanges]
            : [],
        }
      : null;
  }
  if (!incoming) {
    return {
      ...base,
      exchanges: Array.isArray(base.exchanges) ? [...base.exchanges] : [],
    };
  }
  return {
    ...base,
    ...incoming,
    agent: preferIncomingText(incoming.agent, base.agent),
    model: preferIncomingText((incoming as any).model, (base as any).model),
    mode: preferIncomingText((incoming as any).mode, (base as any).mode),
    effort: preferIncomingText((incoming as any).effort, (base as any).effort),
    fast_service:
      typeof (incoming as any).fast_service === "string"
        ? (incoming as any).fast_service
        : typeof (base as any).fast_service === "string"
          ? (base as any).fast_service
          : "",
    plan_mode:
      typeof (incoming as any).plan_mode === "boolean"
        ? (incoming as any).plan_mode
        : !!(base as any).plan_mode,
    supports_steer:
      typeof incoming.supports_steer === "boolean"
        ? incoming.supports_steer
        : base.supports_steer,
    source_type: preferIncomingText(incoming.source_type, base.source_type),
    name: preferIncomingText(incoming.name, base.name) || "",
    exchanges: Array.isArray(incoming.exchanges) ? [...incoming.exchanges] : [],
    exchange_aux: cloneExchangeAux(incoming.exchange_aux || base.exchange_aux),
  };
}

function appendSessionDelta(
  base: Session | null | undefined,
  incoming: Session | null | undefined,
): Session | null {
  if (Number(incoming?.history_revision || 0) !== Number(base?.history_revision || 0)) {
    return withSessionMeta(null, incoming);
  }
  const baseWithMeta = withSessionMeta(base, incoming);
  if (!baseWithMeta) {
    return null;
  }
  const baseExchanges = Array.isArray(base?.exchanges)
    ? base.exchanges.filter(
        (exchange) => Number((exchange as any)?.seq || 0) > 0,
      )
    : [];
  const incomingExchanges = Array.isArray(incoming?.exchanges)
    ? incoming.exchanges.filter(
        (exchange) => Number((exchange as any)?.seq || 0) > 0,
      )
    : [];
  const baseExchangeAux = toPersistentExchangeAux(base?.exchange_aux);
  const incomingExchangeAux = toPersistentExchangeAux(incoming?.exchange_aux);
  return {
    ...baseWithMeta,
    exchanges: [...baseExchanges, ...incomingExchanges],
    exchange_aux: appendExchangeAuxDelta(baseExchangeAux, incomingExchangeAux),
  };
}

export type SessionTruncation = {
  from_seq: number;
  previous_revision: number;
  history_revision: number;
};

export function truncateSessionHistory(base: Session | null | undefined, boundary: SessionTruncation): Session | null {
  if (!base || (base as any).history_incomplete) return null;
  const revision = Number(base.history_revision || 0);
  if (revision >= boundary.history_revision) return base;
  if (revision !== boundary.previous_revision) return null;
  const retained = (seq: unknown) => Number(seq) > 0 && Number(seq) < boundary.from_seq;
  return {
    ...base,
    history_revision: boundary.history_revision,
    exchanges: (base.exchanges || []).filter((item) => retained(item.seq) && !item.pending_ack),
    exchange_aux: Object.fromEntries(Object.entries(base.exchange_aux || {})
      .filter(([seq]) => retained(seq))
      .map(([seq, items]) => [seq, items.filter((item) => retained(item.seq))])),
    context_window: undefined,
    pending: false,
  } as Session;
}

// Read, validate and truncate in one transaction; other tabs may share this DB.
async function truncateCachedSession(rootId: string, sessionKey: string, boundary: SessionTruncation): Promise<Session | null> {
  try {
    return await withSessionStore("readwrite", (store) => new Promise<Session | null>((resolve, reject) => {
      const key = buildSessionCacheKey(rootId, sessionKey);
      const get = store.get(key);
      get.onerror = () => reject(get.error);
      get.onsuccess = () => {
        const record = get.result as CachedSessionRecord | undefined;
        const next = truncateSessionHistory(record?.session, boundary);
        // Keep a revision marker even when recovery is required. Deleting the
        // record would let an older in-flight HTTP response recreate stale history.
        const stored = next || {
          key: sessionKey, history_revision: boundary.history_revision,
          history_incomplete: true, exchanges: [], exchange_aux: {},
        } as unknown as Session;
        const write = store.put({ ...record, cacheKey: key, rootId, sessionKey,
          session: toPersistentSession(stored), touchedAt: Date.now() });
        write.onerror = () => reject(write.error);
        write.onsuccess = () => resolve(next);
      };
    }));
  } catch { return null; }
}

async function loadCachedSession(
  rootId: string,
  sessionKey: string,
): Promise<Session | null> {
  try {
    const record = await withSessionStore("readonly", (store) =>
      sessionRequestToPromise(
        store.get(buildSessionCacheKey(rootId, sessionKey)) as IDBRequest<
          CachedSessionRecord | undefined
        >,
      ),
    );
    return (record?.session as any)?.history_incomplete ? null : record?.session || null;
  } catch {
    return null;
  }
}

async function saveCachedSession(
  rootId: string,
  session: Session | null | undefined,
): Promise<void> {
  if (!rootId || !session?.key) {
    return;
  }
  const persistentSession = toPersistentSession(session);
  const record: CachedSessionRecord = {
    cacheKey: buildSessionCacheKey(rootId, session.key),
    rootId,
    sessionKey: session.key,
    touchedAt: Date.now(),
    session: persistentSession,
  };
  try {
    await withSessionStore("readwrite", (store) =>
      new Promise<void>((resolve, reject) => {
        const get = store.get(record.cacheKey);
        get.onerror = () => reject(get.error);
        get.onsuccess = () => {
          if (Number(get.result?.session?.history_revision || 0) > Number(persistentSession?.history_revision || 0)) { resolve(); return; }
          const put = store.put(record);
          put.onsuccess = () => resolve();
          put.onerror = () => reject(put.error);
        };
      }),
    );
  } catch {}
}

export async function deleteCachedSession(
  rootId: string,
  sessionKey: string,
): Promise<void> {
  try {
    await withSessionStore("readwrite", (store) =>
      sessionRequestToPromise(
        store.delete(buildSessionCacheKey(rootId, sessionKey)),
      ),
    );
  } catch {}
}

export async function clearCachedSessionsForRoot(rootId: string): Promise<void> {
  if (!rootId) {
    return;
  }
  try {
    await withSessionStore("readwrite", async (store) => {
      const entries =
        (await sessionRequestToPromise(
          store.getAll() as IDBRequest<CachedSessionRecord[]>,
        )) || [];
      await Promise.all(
        entries
          .filter((record) => record.rootId === rootId)
          .map((record) => sessionRequestToPromise(store.delete(record.cacheKey))),
      );
    });
    await withSessionListStore("readwrite", (store) =>
      sessionRequestToPromise(store.delete(buildSessionListCacheKey(rootId))),
    );
  } catch {}
}

function cloneSession(session: Session): Session {
  return {
    ...session,
    related_files: Array.isArray(session.related_files)
      ? [...session.related_files]
      : [],
    exchanges: Array.isArray(session.exchanges) ? [...session.exchanges] : [],
    exchange_aux: cloneExchangeAux(session.exchange_aux),
  };
}

function toPersistentSession(session: Session): Session {
  return {
    ...session,
    pending: undefined,
    background_tasks: undefined,
    exchanges: Array.isArray(session.exchanges)
      ? session.exchanges.filter((exchange) => {
          const seq = Number((exchange as any)?.seq || 0);
          return Number.isFinite(seq) && seq > 0;
        })
      : [],
    exchange_aux: toPersistentExchangeAux(session.exchange_aux),
  };
}

export async function getCachedSession(
  rootId: string,
  sessionKey: string,
): Promise<Session | null> {
  const cached = await loadCachedSession(rootId, sessionKey);
  return cached ? cloneSession(cached) : null;
}

export async function setCachedSessionRelatedFiles(
  rootId: string,
  sessionKey: string,
  relatedFiles: RelatedFile[],
): Promise<Session | null> {
  const cached = await loadCachedSession(rootId, sessionKey);
  if (!cached) {
    return null;
  }
  const next: Session = {
    ...cached,
    related_files: Array.isArray(relatedFiles) ? [...relatedFiles] : [],
  };
  await saveCachedSession(rootId, next);
  return cloneSession(next);
}

export async function updateCachedSessionToolCall(
  rootId: string,
  sessionKey: string,
  callId: string,
  merge: (existing: ToolCall) => ToolCall,
): Promise<Session | null> {
  const trimmedCallId = String(callId || "").trim();
  if (!trimmedCallId) {
    return null;
  }
  const cached = await loadCachedSession(rootId, sessionKey);
  if (!cached || !cached.exchange_aux || typeof cached.exchange_aux !== "object") {
    return null;
  }
  let changed = false;
  const nextAux: Record<string, ExchangeAux[]> = {};
  for (const [seq, list] of Object.entries(cached.exchange_aux)) {
    if (!Array.isArray(list)) {
      nextAux[seq] = list;
      continue;
    }
    let listChanged = false;
    const updatedList = list.map((aux) => {
      const tc = aux?.toolcall as (ToolCall & { toolCallId?: string; tool_call_id?: string }) | undefined;
      if (!tc) return aux;
      const tcId = tc.callId || tc.toolCallId || tc.tool_call_id || "";
      if (tcId !== trimmedCallId) return aux;
      listChanged = true;
      return { ...aux, toolcall: merge(tc) };
    });
    if (listChanged) {
      changed = true;
      nextAux[seq] = updatedList;
    } else {
      nextAux[seq] = list;
    }
  }
  if (!changed) {
    return null;
  }
  const next: Session = {
    ...cached,
    exchange_aux: nextAux,
    updated_at: new Date().toISOString(),
  };
  await saveCachedSession(rootId, next);
  return cloneSession(next);
}

function hasExchangeAuxEntries(
  exchangeAux?: Record<string, ExchangeAux[]>,
): boolean {
  for (const items of Object.values(exchangeAux || {})) {
    if (Array.isArray(items) && items.length > 0) {
      return true;
    }
  }
  return false;
}

function stableJSONEqual(left: unknown, right: unknown): boolean {
  if (left === right) return true;
  if (left == null && right == null) return true;
  try {
    return JSON.stringify(left ?? null) === JSON.stringify(right ?? null);
  } catch {
    return false;
  }
}

export function isSessionDisplayEquivalent(
  left: Session | null | undefined,
  right: Session | null | undefined,
): boolean {
  if (left === right) return true;
  if (!left || !right) return false;
  if (
    left.key !== right.key ||
    Number(left.history_revision || 0) !== Number(right.history_revision || 0) ||
    Boolean(left.pending) !== Boolean(right.pending) ||
    (left.name || "") !== (right.name || "") ||
    (left.type || "") !== (right.type || "") ||
    (left.agent || "") !== (right.agent || "") ||
    (left.model || "") !== (right.model || "") ||
    (left.mode || "") !== (right.mode || "") ||
    (left.effort || "") !== (right.effort || "") ||
    (left.fast_service || "") !== (right.fast_service || "") ||
    Boolean(left.plan_mode) !== Boolean(right.plan_mode) ||
    Boolean(left.supports_steer) !== Boolean(right.supports_steer) ||
    (left.shell || "") !== (right.shell || "") ||
    (left.source || "") !== (right.source || "") ||
    (left.source_type || "") !== (right.source_type || "") ||
    (left.parent_session_key || "") !== (right.parent_session_key || "") ||
    (left.parent_tool_call_id || "") !== (right.parent_tool_call_id || "") ||
    (left.task_id || "") !== (right.task_id || "") ||
    (left.pinned_at || "") !== (right.pinned_at || "") ||
    (left.updated_at || "") !== (right.updated_at || "") ||
    (left.closed_at || "") !== (right.closed_at || "")
  ) {
    return false;
  }
  const leftExchanges = Array.isArray(left.exchanges) ? left.exchanges : [];
  const rightExchanges = Array.isArray(right.exchanges) ? right.exchanges : [];
  if (leftExchanges !== rightExchanges) {
    if (leftExchanges.length !== rightExchanges.length) {
      return false;
    }
    if (!stableJSONEqual(leftExchanges, rightExchanges)) {
      return false;
    }
  }
  const leftAux = left.exchange_aux || {};
  const rightAux = right.exchange_aux || {};
  if (leftAux !== rightAux && !stableJSONEqual(leftAux, rightAux)) {
    return false;
  }
  if (!stableJSONEqual(left.context_window, right.context_window)) {
    return false;
  }
  if (!stableJSONEqual(left.related_files || [], right.related_files || [])) {
    return false;
  }
  if (!stableJSONEqual(left.related_worktree || null, right.related_worktree || null)) {
    return false;
  }
  if (!stableJSONEqual(left.background_tasks || [], right.background_tasks || [])) {
    return false;
  }
  return true;
}

export async function syncSession(
  rootId: string,
  sessionKey: string,
  options?: { full?: boolean; baseSession?: Session | null },
): Promise<SyncSessionResult> {
  // Prefer the live in-memory session when the caller has one: it may carry
  // out-of-band tool-call updates (session.tool_call.updated) that have not
  // been written to the IndexedDB cache yet. Using the stale persisted copy
  // as the merge base would silently revert those updates on the next sync.
  const base = options?.baseSession || (await getCachedSession(rootId, sessionKey));
  const seq = getSessionMaxSeq(base);
  const incoming = options?.full
    ? await sessionService.syncExternalSession(rootId, sessionKey, seq, base?.history_revision || 0)
    : await sessionService.getSession(rootId, sessionKey, seq, base?.history_revision || 0);
  if (!incoming) {
    return { session: base, hasDelta: false };
  }
  const incomingExchanges = Array.isArray(incoming.exchanges)
    ? incoming.exchanges
    : [];
  const persistedDelta = incomingExchanges.filter((exchange) => {
    const exchangeSeq = Number((exchange as any)?.seq || 0);
    return Number.isFinite(exchangeSeq) && exchangeSeq > 0;
  });
  const transientTail = incomingExchanges.filter(
    (exchange) => Number((exchange as any)?.seq || 0) === 0,
  );
  const incomingPersistentAux = toPersistentExchangeAux(incoming.exchange_aux);
  const sameRevision =
    !!base &&
    Number(incoming.history_revision || 0) === Number(base.history_revision || 0);
  const baseHasTransientExchanges =
    Array.isArray(base?.exchanges) &&
    base.exchanges.some((exchange) => Number((exchange as any)?.seq || 0) <= 0);
  const canReuseBaseHistory =
    sameRevision &&
    persistedDelta.length === 0 &&
    transientTail.length === 0 &&
    !baseHasTransientExchanges &&
    !hasExchangeAuxEntries(incomingPersistentAux);
  let persistedSession: Session | null;
  if (canReuseBaseHistory && base) {
    const baseWithMeta = withSessionMeta(base, {
      ...incoming,
      key: sessionKey,
      exchanges: [],
      exchange_aux: undefined,
    });
    persistedSession = baseWithMeta
      ? {
          ...baseWithMeta,
          exchanges: Array.isArray(base.exchanges) ? base.exchanges : [],
          exchange_aux: base.exchange_aux || {},
        }
      : null;
  } else {
    persistedSession = appendSessionDelta(base, {
      ...incoming,
      key: sessionKey,
      exchanges: persistedDelta,
      exchange_aux: incomingPersistentAux,
    });
  }
  if (!persistedSession) {
    return { session: null, hasDelta: false };
  }
  const shouldPersist =
    !canReuseBaseHistory ||
    !isSessionDisplayEquivalent(
      base ? toPersistentSession(base) : null,
      toPersistentSession(persistedSession),
    );
  if (shouldPersist) {
    await saveCachedSession(rootId, persistedSession);
  }
  const displaySession = withSessionMeta(persistedSession, {
    ...incoming,
    key: sessionKey,
    exchanges:
      transientTail.length === 0
        ? persistedSession.exchanges || []
        : [...(persistedSession.exchanges || []), ...transientTail],
    exchange_aux: persistedSession.exchange_aux,
  });
  if (!displaySession) {
    return { session: null, hasDelta: persistedDelta.length > 0 };
  }
  if (canReuseBaseHistory) {
    displaySession.exchanges = persistedSession.exchanges || [];
    displaySession.exchange_aux = persistedSession.exchange_aux || {};
  }
  return {
    session: canReuseBaseHistory ? displaySession : cloneSession(displaySession),
    hasDelta: persistedDelta.length > 0,
  };
}
