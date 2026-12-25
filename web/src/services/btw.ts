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
  if (normalizedProtocol === "acp") {
    return false;
  }
  const normalizedAgent = String(agentName || "").trim().toLowerCase();
  if (SUPPORTED_BTW_AGENTS.has(normalizedAgent)) {
    return true;
  }
  if (SUPPORTED_BTW_AGENTS.has(normalizedProtocol)) {
    return true;
  }
  return false;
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
