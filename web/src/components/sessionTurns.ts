import type { TimelineItem } from "../hooks/useSessionStream";

export const WINDOW_TARGET_ITEMS = 80;
export const WINDOW_MAX_SNAP_ITEMS = 120;
export const WINDOW_JUMP_BEFORE_ITEMS = 24;
export const WINDOW_JUMP_AFTER_ITEMS = 56;

export type SessionTurn = {
  turnIndex: number;
  key: string;
  startIndex: number;
  endIndex: number; // exclusive
  userMessageIndex: number | null;
};

export type TurnTimelineEntry = {
  item: TimelineItem;
  index: number;
  turnIndex: number;
  turnKey: string;
  renderKey: string;
  userIndex: number;
  previousUserTime: string;
};

export type TurnTimelineModel = {
  turns: SessionTurn[];
  entries: TurnTimelineEntry[];
  seqIndices: Map<number, number>;
  userIndices: number[];
};

export type TranscriptWindow = {
  start: number;
  end: number;
  attachedToTail: boolean;
};

export function buildTurnTimeline(timeline: TimelineItem[]): TurnTimelineModel {
  const turns: SessionTurn[] = [];
  const entries: TurnTimelineEntry[] = [];
  const seqIndices = new Map<number, number>();
  const userIndices: number[] = [];

  let currentTurn: SessionTurn | null = null;
  let userMessageCount = 0;
  let previousUserTime = "";

  // Per-turn occurrence counters so keys stay identical between live streaming
  // (transient role:"tool"/"thought" exchanges) and persisted exchange_aux
  // re-syncs, while duplicate callIds/thoughtIds in the same or different turns
  // remain distinct.
  let assistantSegCount = 0;
  let toolUnnamedCount = 0;
  let thoughtUnnamedCount = 0;
  let todoCount = 0;
  let tasksCount = 0;
  let planUnnamedCount = 0;
  let compactUnnamedCount = 0;
  let steerUnnamedCount = 0;
  let toolCallCounts = new Map<string, number>();
  let thoughtIdCounts = new Map<string, number>();
  let planIdCounts = new Map<string, number>();
  let compactIdCounts = new Map<string, number>();
  let steerIdCounts = new Map<string, number>();

  const startTurn = (index: number, isUserTurn: boolean) => {
    const turnIndex = turns.length;
    const key = `t:${turnIndex}`;
    const turn: SessionTurn = {
      turnIndex,
      key,
      startIndex: index,
      endIndex: index,
      userMessageIndex: isUserTurn ? userMessageCount : null,
    };
    turns.push(turn);
    currentTurn = turn;
    assistantSegCount = 0;
    toolUnnamedCount = 0;
    thoughtUnnamedCount = 0;
    todoCount = 0;
    tasksCount = 0;
    planUnnamedCount = 0;
    compactUnnamedCount = 0;
    steerUnnamedCount = 0;
    toolCallCounts = new Map();
    thoughtIdCounts = new Map();
    planIdCounts = new Map();
    compactIdCounts = new Map();
    steerIdCounts = new Map();
    return turn;
  };

  for (let index = 0; index < timeline.length; index += 1) {
    const item = timeline[index];
    const entryPreviousUserTime = previousUserTime;

    if (item.type === "user_text") {
      userMessageCount += 1;
      previousUserTime = item.timestamp || "";
      userIndices.push(index);
      startTurn(index, true);
    } else if (item.type === "steer_user") {
      userMessageCount += 1;
      userIndices.push(index);
      if (!currentTurn) {
        startTurn(index, false);
      }
    } else if (!currentTurn) {
      startTurn(index, false);
    }

    const turn = currentTurn!;
    turn.endIndex = index + 1;

    if (item.type !== "steer_user" && "seq" in item && item.seq && !seqIndices.has(item.seq)) {
      seqIndices.set(item.seq, index);
    }

    let renderKey: string;
    if (item.type === "user_text") {
      renderKey = `${turn.key}:user`;
    } else if (item.type === "assistant_text") {
      renderKey = `${turn.key}:assistant:${assistantSegCount}`;
      assistantSegCount += 1;
    } else if (item.type === "tool") {
      const callId = item.toolCall?.callId || "";
      if (callId) {
        const occ = toolCallCounts.get(callId) || 0;
        toolCallCounts.set(callId, occ + 1);
        renderKey = `${turn.key}:tool:${callId}:${occ}`;
      } else {
        renderKey = `${turn.key}:tool:idx:${toolUnnamedCount}`;
        toolUnnamedCount += 1;
      }
    } else if (item.type === "thought") {
      const thoughtId = item.thoughtId || "";
      if (thoughtId) {
        const occ = thoughtIdCounts.get(thoughtId) || 0;
        thoughtIdCounts.set(thoughtId, occ + 1);
        renderKey = `${turn.key}:thought:${thoughtId}:${occ}`;
      } else {
        renderKey = `${turn.key}:thought:idx:${thoughtUnnamedCount}`;
        thoughtUnnamedCount += 1;
      }
    } else if (item.type === "todo") {
      renderKey = `${turn.key}:todo:${todoCount}`;
      todoCount += 1;
    } else if (item.type === "tasks") {
      renderKey = `${turn.key}:tasks:${tasksCount}`;
      tasksCount += 1;
    } else if (item.type === "plan") {
      const planId = item.planUpdate?.id || "";
      if (planId) {
        const occ = planIdCounts.get(planId) || 0;
        planIdCounts.set(planId, occ + 1);
        renderKey = `${turn.key}:plan:${planId}:${occ}`;
      } else {
        renderKey = `${turn.key}:plan:idx:${planUnnamedCount}`;
        planUnnamedCount += 1;
      }
    } else if (item.type === "compact") {
      const compactId = item.compactNotice?.id || "";
      if (compactId) {
        const occ = compactIdCounts.get(compactId) || 0;
        compactIdCounts.set(compactId, occ + 1);
        renderKey = `${turn.key}:compact:${compactId}:${occ}`;
      } else {
        renderKey = `${turn.key}:compact:idx:${compactUnnamedCount}`;
        compactUnnamedCount += 1;
      }
    } else if (item.type === "steer_user") {
      const steerId = item.steerId || "";
      if (steerId) {
        const occ = steerIdCounts.get(steerId) || 0;
        steerIdCounts.set(steerId, occ + 1);
        renderKey = `${turn.key}:steer:${steerId}:${occ}`;
      } else {
        renderKey = `${turn.key}:steer:idx:${steerUnnamedCount}`;
        steerUnnamedCount += 1;
      }
    } else {
      renderKey = `${turn.key}:item:${index}`;
    }

    entries.push({
      item,
      index,
      turnIndex: turn.turnIndex,
      turnKey: turn.key,
      renderKey,
      userIndex: userMessageCount,
      previousUserTime: entryPreviousUserTime,
    });
  }

  return { turns, entries, seqIndices, userIndices };
}

function findTurnContaining(turns: SessionTurn[], itemIndex: number): SessionTurn | null {
  let lo = 0;
  let hi = turns.length - 1;
  while (lo <= hi) {
    const mid = (lo + hi) >> 1;
    const turn = turns[mid];
    if (itemIndex < turn.startIndex) {
      hi = mid - 1;
    } else if (itemIndex >= turn.endIndex) {
      lo = mid + 1;
    } else {
      return turn;
    }
  }
  return null;
}

export function computeTailWindow(
  turns: SessionTurn[],
  totalItems: number,
  targetItems = WINDOW_TARGET_ITEMS,
  maxSnapItems = WINDOW_MAX_SNAP_ITEMS,
): TranscriptWindow {
  if (totalItems <= targetItems || turns.length === 0) {
    return { start: 0, end: totalItems, attachedToTail: true };
  }
  // Only snap to a turn boundary when the resulting window still meets
  // targetItems within maxSnapItems. Otherwise a small new turn right after a
  // huge agentic turn (> maxSnapItems) would collapse the window down to just
  // that single new turn instead of keeping targetItems of context.
  const fallbackStart = Math.max(0, totalItems - targetItems);
  let snappedStart: number | null = null;
  for (let i = turns.length - 1; i >= 0; i -= 1) {
    const candidateStart = turns[i].startIndex;
    const span = totalItems - candidateStart;
    if (span > maxSnapItems) {
      break;
    }
    if (span >= targetItems) {
      snappedStart = candidateStart;
      break;
    }
  }
  return {
    start: snappedStart ?? fallbackStart,
    end: totalItems,
    attachedToTail: true,
  };
}

export function computeEarlierWindowStart(
  turns: SessionTurn[],
  currentStart: number,
  batchItems = WINDOW_TARGET_ITEMS,
  maxBatchItems = WINDOW_MAX_SNAP_ITEMS,
): number {
  if (currentStart <= 0) {
    return 0;
  }
  const rawStart = Math.max(0, currentStart - batchItems);
  if (rawStart === 0) {
    return 0;
  }
  const containing = findTurnContaining(turns, rawStart);
  if (containing && currentStart - containing.startIndex <= maxBatchItems) {
    return containing.startIndex;
  }
  return rawStart;
}

export function computeNewerWindowEnd(
  turns: SessionTurn[],
  currentEnd: number,
  totalItems: number,
  batchItems = WINDOW_TARGET_ITEMS,
  maxBatchItems = WINDOW_MAX_SNAP_ITEMS,
): { end: number; attachedToTail: boolean } {
  if (currentEnd >= totalItems) {
    return { end: totalItems, attachedToTail: true };
  }
  const rawEnd = Math.min(totalItems, currentEnd + batchItems);
  if (rawEnd >= totalItems - 16) {
    return { end: totalItems, attachedToTail: true };
  }
  const containing = findTurnContaining(turns, rawEnd - 1);
  if (containing && containing.endIndex - currentEnd <= maxBatchItems) {
    const snapped = containing.endIndex;
    return {
      end: snapped >= totalItems - 16 ? totalItems : snapped,
      attachedToTail: snapped >= totalItems - 16,
    };
  }
  return { end: rawEnd, attachedToTail: rawEnd >= totalItems };
}

export function normalizeTranscriptWindow(
  window: TranscriptWindow,
  turns: SessionTurn[],
  totalItems: number,
): TranscriptWindow {
  if (totalItems <= 0) {
    return { start: 0, end: 0, attachedToTail: window.attachedToTail };
  }
  const start = Math.max(0, Math.min(window.start, totalItems));
  const end = Math.max(start, Math.min(window.end, totalItems));
  if (start >= end) {
    // The window fell completely past a shortened timeline (for example after
    // editing a message truncated the session). Re-anchor it to the new end
    // instead of leaving an empty slice.
    return window.attachedToTail
      ? computeTailWindow(turns, totalItems)
      : computeJumpWindow(turns, totalItems - 1, totalItems);
  }
  const attachedToTail = window.attachedToTail || end >= totalItems;
  return {
    start,
    end: attachedToTail ? totalItems : end,
    attachedToTail,
  };
}

export function computeJumpWindow(
  turns: SessionTurn[],
  targetIndex: number,
  totalItems: number,
): TranscriptWindow {
  if (totalItems <= WINDOW_TARGET_ITEMS) {
    return { start: 0, end: totalItems, attachedToTail: true };
  }
  const clampedTarget = Math.max(0, Math.min(totalItems - 1, targetIndex));
  let start = Math.max(0, clampedTarget - WINDOW_JUMP_BEFORE_ITEMS);
  const startTurn = findTurnContaining(turns, start);
  if (startTurn && clampedTarget - startTurn.startIndex <= WINDOW_JUMP_BEFORE_ITEMS + 36) {
    start = startTurn.startIndex;
  }
  let end = Math.min(totalItems, clampedTarget + WINDOW_JUMP_AFTER_ITEMS);
  const endTurn = findTurnContaining(turns, Math.max(0, end - 1));
  if (endTurn && endTurn.endIndex - clampedTarget <= WINDOW_JUMP_AFTER_ITEMS + 36) {
    end = endTurn.endIndex;
  }
  const attachedToTail = end >= totalItems - 16;
  if (attachedToTail) {
    end = totalItems;
  }
  return { start, end, attachedToTail };
}
