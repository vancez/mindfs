import type { AgentStatus } from "./agents";

export type SteerSelectionLike = {
  file_path?: string;
  start_line?: number;
  end_line?: number;
  line_ranges?: Array<{ start_line: number; end_line: number }>;
  text?: string;
};

export type SteerUserStatus = "pending" | "sent";

export type SteerUserAux = {
  id?: string;
  content: string;
  status?: SteerUserStatus | string;
  timestamp?: string;
  selection?: SteerSelectionLike;
  queueId?: string;
  requestId?: string;
  seq?: number;
  line?: number;
};

export type SteerUserEvent = {
  id?: string;
  content: string;
  status?: string;
  timestamp?: string;
  seq?: number;
  line?: number;
};

export type SteerAcceptedPayload = {
  request_id?: string;
  root_id?: string;
  session_key?: string;
  steered?: boolean;
  queued?: boolean;
  started?: boolean;
  fallback?: string;
  steer?: SteerUserEvent;
};

export type QueueSendNowAcceptedPayload = {
  request_id?: string;
  root_id?: string;
  session_key?: string;
  steered?: boolean;
  interrupted?: boolean;
  fallback?: string;
  steer?: SteerUserEvent;
};

export type SupportsSteerInput = {
  session?: {
    type?: string;
    supports_steer?: boolean;
  } | null;
  agent?: Pick<AgentStatus, "name" | "protocol" | "supports_steer"> | null;
  mode?: "chat" | "plugin" | "command" | string;
};

/**
 * Determines whether mid-turn steer is supported for the current session/agent.
 * Server-reported session.supports_steer takes precedence over agent status
 * (e.g., Claude broadcasts runtime capabilities via session.meta.updated).
 * Command mode and ACP sessions always evaluate to false.
 */
export function resolveSupportsSteer(input: SupportsSteerInput): boolean {
  if (input.mode === "command" || input.session?.type === "command") {
    return false;
  }
  if (typeof input.session?.supports_steer === "boolean") {
    return input.session.supports_steer;
  }
  if (typeof input.agent?.supports_steer === "boolean") {
    return input.agent.supports_steer;
  }
  return false;
}

export type EmptyEnterAction = "steer_queue_head" | "send_queue_head" | "noop" | "none";

export type EmptyEnterInput = {
  hasDraft: boolean;
  isPending: boolean;
  hasSessionKey: boolean;
  supportsSteer: boolean;
  queuedCount: number;
  isComposing?: boolean;
  shiftKey?: boolean;
  hasCandidates?: boolean;
  isBTWMode?: boolean;
};

/**
 * Resolves what happens when the user presses Enter in the current session's
 * composer while the input is empty and the current session is busy (pending).
 *
 * - Regular empty Enter with no queued messages -> safe no-op (never interrupts).
 * - Steer-capable agent with queued messages -> immediately steer the head queued message.
 * - Non-steer agent (e.g. ACP) with queued messages -> interrupt current turn and send head queued message.
 * - Non-empty input, idle session, IME composing, Shift+Enter, candidate menu open,
 *   or /btw mode -> "none" (handled by normal input/send paths).
 */
export function resolveEmptyEnterAction(input: EmptyEnterInput): EmptyEnterAction {
  if (
    input.isComposing ||
    input.shiftKey ||
    input.hasCandidates ||
    input.isBTWMode ||
    input.hasDraft ||
    !input.isPending ||
    !input.hasSessionKey
  ) {
    return "none";
  }
  if (input.queuedCount > 0) {
    return input.supportsSteer ? "steer_queue_head" : "send_queue_head";
  }
  return "noop";
}

export const ESC_DOUBLE_PRESS_WINDOW_MS = 500;

/**
 * Prepends cancelled queued messages to the front of the current composer draft.
 * Each queued item is followed by a newline; when the current draft is empty,
 * no trailing newline is appended after the last queued item.
 */
export function prependQueuedMessagesToDraft(
  queuedContents: readonly string[],
  currentDraft: string,
): string {
  const normalizedQueued = queuedContents.filter((item) => item.length > 0);
  if (normalizedQueued.length === 0) {
    return currentDraft;
  }
  const joinedQueued = normalizedQueued.join("\n");
  if (!currentDraft || currentDraft.trim().length === 0) {
    return joinedQueued;
  }
  return `${joinedQueued}\n${currentDraft}`;
}

export type EscapeActionInput = {
  isDoublePress: boolean;
  canCancelSession: boolean;
  isEditingQueue: boolean;
  hasCandidates: boolean;
  isBTWMode: boolean;
  hasQueuedMessages: boolean;
};

export type EscapeAction =
  | {
      kind: "interrupt";
      cancelQueueEdit: boolean;
      closeCandidates: boolean;
      exitBTW: boolean;
      restoreQueue: boolean;
      recordTimestamp: false;
    }
  | {
      kind: "cancel_queue_edit" | "close_candidates" | "exit_btw" | "restore_queue" | "arm_double_escape";
      recordTimestamp: true;
    };

/**
 * Resolves single-press vs double-press Escape behavior in the composer.
 *
 * - Single press preserves existing priority: queue edit -> candidate menu -> BTW mode ->
 *   restore queued messages into the input box -> no-op (arms double-Esc window).
 * - Double press while a session turn can be cancelled forcefully unwinds any active
 *   mode/queue (including BTW mode and remaining queued messages) and interrupts the turn.
 */
export function resolveEscapeAction(input: EscapeActionInput): EscapeAction {
  if (input.isDoublePress && input.canCancelSession) {
    return {
      kind: "interrupt",
      cancelQueueEdit: input.isEditingQueue,
      closeCandidates: input.hasCandidates,
      exitBTW: input.isBTWMode,
      restoreQueue: input.hasQueuedMessages,
      recordTimestamp: false,
    };
  }
  if (input.isEditingQueue) {
    return { kind: "cancel_queue_edit", recordTimestamp: true };
  }
  if (input.hasCandidates) {
    return { kind: "close_candidates", recordTimestamp: true };
  }
  if (input.isBTWMode) {
    return { kind: "exit_btw", recordTimestamp: true };
  }
  if (input.hasQueuedMessages) {
    return { kind: "restore_queue", recordTimestamp: true };
  }
  return { kind: "arm_double_escape", recordTimestamp: true };
}

export type QueueActionMode = "steer" | "interrupt";

export function resolveQueueActionMode(
  supportsSteer: boolean,
  isPending = true,
): QueueActionMode {
  return supportsSteer && isPending ? "steer" : "interrupt";
}

export type SteerExchangeItem = {
  seq?: number;
  role?: string;
  content?: string;
  timestamp?: string;
  steerUser?: SteerUserAux;
  [key: string]: unknown;
};

export function appendPendingSteerExchange<T extends SteerExchangeItem>(
  exchanges: T[],
  steer: {
    id: string;
    content: string;
    timestamp: string;
    queueId?: string;
    requestId?: string;
  },
): T[] {
  const exists = exchanges.some(
    (item) =>
      item.role === "steer_user" &&
      ((steer.id && item.steerUser?.id === steer.id) ||
        (steer.requestId && item.steerUser?.requestId === steer.requestId)),
  );
  if (exists) {
    return exchanges;
  }
  const entry = {
    role: "steer_user",
    content: steer.content,
    timestamp: steer.timestamp,
    steerUser: {
      id: steer.id,
      content: steer.content,
      status: "pending" as const,
      timestamp: steer.timestamp,
      queueId: steer.queueId,
      requestId: steer.requestId,
    },
  } as T;
  return [...exchanges, entry];
}

export function confirmSteerExchange<T extends SteerExchangeItem>(
  exchanges: T[],
  steer: SteerUserEvent,
  matchRequestId?: string,
): T[] {
  const content = String(steer.content || "");
  if (!content.trim()) {
    return exchanges;
  }
  const steerId = String(steer.id || "").trim();
  const timestamp = steer.timestamp || new Date().toISOString();

  // Deduplicate if already confirmed with the same server steer id.
  if (steerId) {
    const alreadySentIndex = exchanges.findIndex(
      (item) =>
        item.role === "steer_user" &&
        item.steerUser?.id === steerId &&
        item.steerUser?.status === "sent",
    );
    if (alreadySentIndex >= 0) {
      return exchanges;
    }
  }

  // Try matching an existing pending steer by requestId, id, or oldest pending content match.
  let pendingIndex = -1;
  if (matchRequestId) {
    pendingIndex = exchanges.findIndex(
      (item) =>
        item.role === "steer_user" &&
        item.steerUser?.status === "pending" &&
        item.steerUser?.requestId === matchRequestId,
    );
  }
  if (pendingIndex < 0 && steerId) {
    pendingIndex = exchanges.findIndex(
      (item) =>
        item.role === "steer_user" &&
        item.steerUser?.status === "pending" &&
        (item.steerUser?.id === steerId || item.steerUser?.queueId === steerId),
    );
  }
  if (pendingIndex < 0) {
    const normalized = content.trim();
    pendingIndex = exchanges.findIndex(
      (item) =>
        item.role === "steer_user" &&
        item.steerUser?.status === "pending" &&
        String(item.steerUser?.content || item.content || "").trim() === normalized,
    );
  }

  const confirmedSteer: SteerUserAux = {
    id: steerId || (pendingIndex >= 0 ? exchanges[pendingIndex].steerUser?.id : undefined),
    content,
    status: "sent",
    timestamp,
    seq: steer.seq,
    line: steer.line,
  };

  if (pendingIndex >= 0) {
    const next = [...exchanges];
    next[pendingIndex] = {
      ...next[pendingIndex],
      role: "steer_user",
      content,
      timestamp,
      steerUser: confirmedSteer,
    };
    return next;
  }

  return [
    ...exchanges,
    {
      role: "steer_user",
      content,
      timestamp,
      steerUser: confirmedSteer,
    } as T,
  ];
}

export function removePendingSteerExchange<T extends SteerExchangeItem>(
  exchanges: T[],
  matcher: {
    id?: string;
    requestId?: string;
    queueId?: string;
    allPending?: boolean;
  },
): T[] {
  let changed = false;
  const next = exchanges.filter((item) => {
    if (item.role !== "steer_user" || item.steerUser?.status !== "pending") {
      return true;
    }
    if (matcher.allPending) {
      changed = true;
      return false;
    }
    const matchesId = matcher.id && item.steerUser?.id === matcher.id;
    const matchesReq = matcher.requestId && item.steerUser?.requestId === matcher.requestId;
    const matchesQueue = matcher.queueId && item.steerUser?.queueId === matcher.queueId;
    if (matchesId || matchesReq || matchesQueue) {
      changed = true;
      return false;
    }
    return true;
  });
  return changed ? next : exchanges;
}
