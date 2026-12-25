import type { Session } from "./session";

export type BTWAnchor = {
  seq: number;
  agent_turn_index?: number;
  quote?: string;
};

export type BTWSource = {
  type: "btw";
  session_key?: string;
  agent?: string;
  agent_session_id?: string;
  anchor?: BTWAnchor;
  mode?: string;
  effort?: string;
  fast_service?: string;
  runtime_root_path?: string;
};

export type BTWSessionListItem = {
  session: Session;
  btw?: BTWSource;
  pending: boolean;
  exchange_count: number;
  last_question: string;
  last_answer: string;
};

export type BTWExchangePair = {
  user_seq?: number;
  question: string;
  agent_seq?: number;
  answer: string;
  timestamp?: string;
};

export type BTWCreateResponse = {
  root_id: string;
  parent_session_key: string;
  session_key: string;
  request_id?: string;
  anchor?: BTWAnchor;
  session?: Session;
};

export type BTWQAResponse = {
  root_id: string;
  session_key: string;
  parent_session_key: string;
  pending: boolean;
  anchor?: BTWAnchor;
  btw?: BTWSource;
  pairs: BTWExchangePair[];
  exchanges?: Session["exchanges"];
  merge_text: string;
};

export type BTWModeState = {
  active: boolean;
  parentSessionKey: string;
  anchorSeq?: number;
  quote?: string;
};

const SUPPORTED_BTW_AGENTS = new Set(["claude", "codex", "antigravity"]);
const SUPPORTED_BTW_PROTOCOLS = new Set([
  "claude-sdk",
  "codex-sdk",
  "antigravity-rpc",
  "claude",
  "codex",
  "antigravity",
]);

export function parseBTWSource(
  source?: string | null,
  sourceType?: string | null,
): BTWSource | null {
  const raw = String(source || "").trim();
  if (raw) {
    try {
      const parsed = JSON.parse(raw) as Record<string, unknown>;
      if (parsed && typeof parsed === "object" && parsed.type === "btw") {
        const anchorRaw =
          parsed.anchor && typeof parsed.anchor === "object"
            ? (parsed.anchor as Record<string, unknown>)
            : null;
        const anchor: BTWAnchor | undefined = anchorRaw
          ? {
              seq: Number(anchorRaw.seq || 0),
              agent_turn_index:
                typeof anchorRaw.agent_turn_index === "number"
                  ? anchorRaw.agent_turn_index
                  : undefined,
              quote:
                typeof anchorRaw.quote === "string" && anchorRaw.quote.trim()
                  ? anchorRaw.quote.trim()
                  : undefined,
            }
          : undefined;
        return {
          type: "btw",
          session_key:
            typeof parsed.session_key === "string" ? parsed.session_key : undefined,
          agent: typeof parsed.agent === "string" ? parsed.agent : undefined,
          agent_session_id:
            typeof parsed.agent_session_id === "string"
              ? parsed.agent_session_id
              : undefined,
          anchor,
          mode: typeof parsed.mode === "string" ? parsed.mode : undefined,
          effort: typeof parsed.effort === "string" ? parsed.effort : undefined,
          fast_service:
            typeof parsed.fast_service === "string" ? parsed.fast_service : undefined,
          runtime_root_path:
            typeof parsed.runtime_root_path === "string"
              ? parsed.runtime_root_path
              : undefined,
        };
      }
    } catch {
      // Non-JSON source strings (e.g. legacy plain text) are ignored unless source_type says btw.
    }
  }
  if (String(sourceType || "").trim().toLowerCase() === "btw") {
    return { type: "btw" };
  }
  return null;
}

export function isBTWSession(
  session?: { source?: string | null; source_type?: string | null } | null,
): boolean {
  if (!session) return false;
  return parseBTWSource(session.source, session.source_type) !== null;
}

export function isBTWAgentSupported(
  agentName?: string | null,
  protocol?: string | null,
): boolean {
  const normalizedProtocol = String(protocol || "").trim().toLowerCase();
  if (normalizedProtocol) {
    return SUPPORTED_BTW_PROTOCOLS.has(normalizedProtocol);
  }
  const normalizedAgent = String(agentName || "").trim().toLowerCase();
  return SUPPORTED_BTW_AGENTS.has(normalizedAgent);
}

export type UserExchangeLike = {
  role?: string;
  content?: string;
  timestamp?: string;
  pending_ack?: boolean;
  [key: string]: unknown;
};

/**
 * Determines whether an incoming server `session.user_message` exchange matches
 * an existing optimistic user exchange (handling JS ISO millisecond vs Go
 * RFC3339Nano timestamp differences for BTW and pending_ack entries).
 */
export function findDuplicateUserExchangeIndex(
  exchanges: UserExchangeLike[],
  incoming: UserExchangeLike | null | undefined,
  options?: { isBTW?: boolean; windowMs?: number; tailOrPendingOnly?: boolean },
): number {
  if (!incoming || !exchanges.length) {
    return -1;
  }
  const incomingContent = String(incoming.content || "");
  const incomingTrimmed = incomingContent.trim();
  const incomingTs = String(incoming.timestamp || "");
  const incomingTime = incomingTs ? Date.parse(incomingTs) : Number.NaN;
  const windowMs = options?.windowMs ?? 15000;
  const tailIndex = exchanges.length - 1;
  const isCandidateIndex = (idx: number, item: UserExchangeLike): boolean =>
    !options?.tailOrPendingOnly || item.pending_ack === true || idx === tailIndex;

  // 1. Exact content + timestamp match
  const exactIndex = exchanges.findIndex(
    (item, idx) =>
      isCandidateIndex(idx, item) &&
      item.role === "user" &&
      item.content === incomingContent &&
      item.timestamp === incomingTs,
  );
  if (exactIndex >= 0) {
    return exactIndex;
  }

  // 2. Relaxed match for BTW sessions or pending_ack optimistic bubbles where
  //    server RFC3339Nano timestamp differs slightly from client ISO ms.
  if (!incomingTrimmed) {
    return -1;
  }
  for (let i = tailIndex; i >= 0; i -= 1) {
    const item = exchanges[i];
    if (!isCandidateIndex(i, item)) continue;
    if (item.role !== "user") continue;
    if (!options?.isBTW && item.pending_ack !== true) continue;
    if (String(item.content || "").trim() !== incomingTrimmed) continue;
    const itemTs = String(item.timestamp || "");
    const itemTime = itemTs ? Date.parse(itemTs) : Number.NaN;
    if (
      Number.isNaN(incomingTime) ||
      Number.isNaN(itemTime) ||
      Math.abs(incomingTime - itemTime) <= windowMs
    ) {
      return i;
    }
  }
  return -1;
}

/**
 * Merges a `createBTWSession` response into any already-cached BTW session
 * without clobbering `session.user_message` or streaming `message_chunk` events
 * that may have arrived before the create response resolved.
 */
export function mergeBTWCreatedSession(
  existing: Session | null | undefined,
  resSession: Session | null | undefined,
  fallback: {
    rootId: string;
    parentKey: string;
    btwSessionKey: string;
    question: string;
    now: string;
  },
): Session {
  const existingExchanges = Array.isArray(existing?.exchanges)
    ? existing.exchanges
    : [];
  const resExchanges = Array.isArray(resSession?.exchanges)
    ? resSession.exchanges
    : [];
  const baseExchanges =
    existingExchanges.length > 0 ? existingExchanges : resExchanges;
  const trimmedQuestion = fallback.question.trim();
  const hasUserQuestion = baseExchanges.some(
    (ex) =>
      ex?.role === "user" &&
      String(ex.content || "").trim() === trimmedQuestion,
  );
  const exchanges = hasUserQuestion
    ? baseExchanges
    : [
        {
          role: "user",
          content: trimmedQuestion,
          timestamp: resSession?.updated_at || resSession?.created_at || fallback.now,
        },
        ...baseExchanges,
      ];
  // Preserve an explicit terminal state (e.g. stream errored or finished before
  // createBTWSession resolved) rather than forcing pending back to true.
  const resolvedPending =
    existing && existing.pending === false ? false : true;

  return {
    ...(resSession || {
      key: fallback.btwSessionKey,
      type: "chat",
      name: trimmedQuestion.slice(0, 60),
      created_at: fallback.now,
      updated_at: fallback.now,
    }),
    ...(existing || {}),
    ...(resSession
      ? {
          name: resSession.name || existing?.name || trimmedQuestion.slice(0, 60),
          agent: resSession.agent || existing?.agent,
          model: resSession.model || existing?.model,
          mode: resSession.mode || existing?.mode,
          effort: resSession.effort || existing?.effort,
          fast_service: resSession.fast_service || existing?.fast_service,
          source: resSession.source || existing?.source,
          source_type: resSession.source_type || existing?.source_type || "btw",
          created_at: resSession.created_at || existing?.created_at || fallback.now,
        }
      : {}),
    key: fallback.btwSessionKey,
    root_id: fallback.rootId,
    parent_session_key: fallback.parentKey,
    source_type: resSession?.source_type || existing?.source_type || "btw",
    pending: resolvedPending,
    exchanges,
    updated_at:
      existing?.updated_at || resSession?.updated_at || fallback.now,
  };
}

export function parseBTWCommand(input: string): { isBTW: boolean; question: string } {
  const trimmed = String(input || "").trim();
  const match = trimmed.match(/^\/btw(?:\s+([\s\S]*))?$/i);
  if (!match) {
    return { isBTW: false, question: "" };
  }
  return {
    isBTW: true,
    question: (match[1] || "").trim(),
  };
}

export type BTWCandidateItem = {
  id: string;
  type: "command";
  label: string;
  value: string;
  description: string;
};

export function buildBTWCandidate(
  query: string,
  description: string,
): BTWCandidateItem | null {
  const normalized = String(query || "")
    .trim()
    .toLowerCase()
    .replace(/^\/+/, "");
  if (normalized && !"btw".includes(normalized)) {
    return null;
  }
  return {
    id: "builtin-command-btw",
    type: "command",
    label: "/btw",
    value: "/btw",
    description,
  };
}

export type BTWAnchorTimelineLike = {
  type: string;
  seq?: number;
  persisted?: boolean;
};

/**
 * Maps BTW side-question items to the timeline index of the assistant message
 * where their compact inline card should appear. Each assistant seq maps to
 * its last `assistant_text` segment so a multi-segment reply displays each card once.
 * If an item's anchor seq is absent from the timeline, it falls back to the
 * latest persisted assistant segment.
 */
export function groupBTWItemsByAnchor(
  items: BTWSessionListItem[],
  timeline: BTWAnchorTimelineLike[],
): Map<number, BTWSessionListItem[]> {
  const result = new Map<number, BTWSessionListItem[]>();
  if (!items.length || !timeline.length) {
    return result;
  }

  const lastIndexBySeq = new Map<number, number>();
  let fallbackIndex = -1;
  for (let i = 0; i < timeline.length; i += 1) {
    const item = timeline[i];
    if (item.type !== "assistant_text") continue;
    const seq = Number(item.seq || 0);
    if (seq > 0) {
      lastIndexBySeq.set(seq, i);
      if (item.persisted !== false) {
        fallbackIndex = i;
      }
    } else if (fallbackIndex < 0) {
      fallbackIndex = i;
    }
  }
  if (fallbackIndex < 0) {
    // No assistant message yet; attach to last timeline item if any.
    fallbackIndex = timeline.length - 1;
  }

  for (const item of items) {
    const parsedSource =
      item.btw || parseBTWSource(item.session?.source, item.session?.source_type);
    const anchorSeq = Number(parsedSource?.anchor?.seq || 0);
    const targetIndex =
      anchorSeq > 0 && lastIndexBySeq.has(anchorSeq)
        ? lastIndexBySeq.get(anchorSeq)!
        : fallbackIndex;
    const bucket = result.get(targetIndex) || [];
    bucket.push(item);
    result.set(targetIndex, bucket);
  }
  return result;
}
