import {
  computeJumpWindow,
  computeTailWindow,
  type TranscriptWindow,
  type TurnTimelineModel,
} from "../components/sessionTurns.ts";

export type SessionViewportAnchor = {
  renderKey: string;
  index: number;
  callId: string;
  thoughtId: string;
  itemType: string;
  contentHint: string;
  top: number;
  scrollTop: number;
  clientHeight: number;
};

export type SessionViewportSnapshot = {
  sessionId: string;
  window: TranscriptWindow;
  scrollTop: number;
  isFollowing: boolean;
  holdAboveBottom: boolean;
  intentionalPause: boolean;
  anchor: SessionViewportAnchor | null;
  capturedAt: number;
};

export type SessionViewportController = {
  capture: () => SessionViewportSnapshot | null;
  jumpToLatest?: (behavior?: ScrollBehavior) => void;
};

export type PendingSessionViewportRestore = {
  nonce: number;
  snapshot: SessionViewportSnapshot;
};

export type SessionReturnTarget = {
  rootId: string;
  sessionKey: string;
  sessionName?: string;
  mode: "main" | "drawer";
  taskId?: string;
  viewport: SessionViewportSnapshot | null;
  nonce: number;
};

function pickNearestIndex(candidates: number[], targetIndex: number): number {
  return candidates.reduce((best, candidate) =>
    Math.abs(candidate - targetIndex) < Math.abs(best - targetIndex)
      ? candidate
      : best,
  );
}

export function findAnchoredTimelineIndex(
  anchor: SessionViewportAnchor | null | undefined,
  turnModel: TurnTimelineModel,
): number {
  if (!anchor || turnModel.entries.length === 0) {
    return -1;
  }
  const entries = turnModel.entries;

  if (anchor.callId) {
    const matches: number[] = [];
    for (const entry of entries) {
      if (entry.item.type === "tool" && entry.item.toolCall?.callId === anchor.callId) {
        matches.push(entry.index);
      }
    }
    if (matches.length > 0) {
      return pickNearestIndex(matches, anchor.index);
    }
  }

  if (anchor.thoughtId) {
    const matches: number[] = [];
    for (const entry of entries) {
      if (entry.item.type === "thought" && entry.item.thoughtId === anchor.thoughtId) {
        matches.push(entry.index);
      }
    }
    if (matches.length > 0) {
      return pickNearestIndex(matches, anchor.index);
    }
  }

  if (anchor.renderKey) {
    const exact = entries.find((entry) => entry.renderKey === anchor.renderKey);
    if (exact) {
      const assistantMatches =
        anchor.itemType !== "assistant_text" ||
        !anchor.contentHint ||
        ("content" in exact.item &&
          (exact.item.content || "").startsWith(anchor.contentHint));
      if (assistantMatches) {
        return exact.index;
      }
    }
  }

  if (anchor.contentHint) {
    const matches: number[] = [];
    for (const entry of entries) {
      if (
        entry.item.type === anchor.itemType &&
        "content" in entry.item &&
        (entry.item.content || "").startsWith(anchor.contentHint)
      ) {
        matches.push(entry.index);
      }
    }
    if (matches.length > 0) {
      return pickNearestIndex(matches, anchor.index);
    }
  }

  if (anchor.index >= 0 && anchor.index < entries.length) {
    return anchor.index;
  }

  return -1;
}

/**
 * Compute the bounded transcript window to mount when returning to a session.
 * - If the reader was following the live tail, mount the tail window.
 * - Otherwise preserve the captured turn window (clamped to current length),
 *   and if the anchored row shifted outside that window (e.g. after re-sync or
 *   compaction), compute a jump window centered on the anchor so the exact
 *   reading position is guaranteed to be in the DOM.
 */
export function resolveRestoredTranscriptWindow(
  snapshot: SessionViewportSnapshot,
  turnModel: TurnTimelineModel,
  timelineLength: number,
): TranscriptWindow {
  if (timelineLength <= 0) {
    return { start: 0, end: 0, attachedToTail: true };
  }

  if (snapshot.isFollowing && snapshot.window.attachedToTail && !snapshot.holdAboveBottom) {
    return computeTailWindow(turnModel.turns, timelineLength);
  }

  const start = Math.max(0, Math.min(snapshot.window.start, timelineLength - 1));
  const end = snapshot.window.attachedToTail
    ? timelineLength
    : Math.max(start + 1, Math.min(snapshot.window.end, timelineLength));

  const anchoredIndex = findAnchoredTimelineIndex(snapshot.anchor, turnModel);
  if (anchoredIndex >= 0 && (anchoredIndex < start || anchoredIndex >= end)) {
    return computeJumpWindow(turnModel.turns, anchoredIndex, timelineLength);
  }

  return {
    start,
    end,
    attachedToTail: snapshot.window.attachedToTail || end >= timelineLength,
  };
}
