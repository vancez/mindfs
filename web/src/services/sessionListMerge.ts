export type PinAwareSessionItem = {
  key?: string;
  session_key?: string;
  root_id?: string;
  updated_at?: string;
  pinned_at?: string | null;
};

function sessionKey(item: PinAwareSessionItem): string {
  return String(item.key || item.session_key || "");
}

function timeValue(value: string | null | undefined): number {
  return Date.parse(String(value || "")) || 0;
}

function validActivityTimestamp(value?: string | null): string | undefined {
  if (typeof value !== "string" || !value || Number.isNaN(Date.parse(value))) {
    return undefined;
  }
  return value;
}

// Session activity timestamps can arrive from local optimistic updates and from
// server broadcasts in either order; never let an older timestamp move an
// already-bumped session back down the sidebar list.
export function laterActivityTimestamp(current: unknown, incoming?: string): string {
  const currentValue = String(current || "");
  const validIncoming = validActivityTimestamp(incoming);
  if (!validIncoming) {
    return currentValue;
  }
  const currentTime = Date.parse(currentValue) || 0;
  const incomingTime = Date.parse(validIncoming) || 0;
  if (incomingTime > currentTime) {
    return validIncoming;
  }
  return currentValue || validIncoming;
}

export function applySessionPendingState<
  T extends PinAwareSessionItem & { pending?: boolean },
>(
  items: T[],
  targetKey: string,
  pending: boolean,
  updatedAt?: string,
): T[] {
  const activityAt = validActivityTimestamp(updatedAt);
  let changed = false;
  let timestampChanged = false;
  const next = items.map((item) => {
    if (sessionKey(item) !== targetKey) {
      return item;
    }
    const nextUpdatedAt = activityAt
      ? laterActivityTimestamp(item.updated_at, activityAt)
      : item.updated_at;
    const nextPending = pending;
    if (Boolean(item.pending) === nextPending && nextUpdatedAt === item.updated_at) {
      return item;
    }
    changed = true;
    if (nextUpdatedAt !== item.updated_at) {
      timestampChanged = true;
    }
    return {
      ...item,
      pending: nextPending,
      updated_at: nextUpdatedAt,
    };
  });
  if (!changed) {
    return items;
  }
  return timestampChanged ? sortSessionItems(next) : next;
}

export function applyPendingToSessionGroups<
  S extends PinAwareSessionItem & { pending?: boolean; background_tasks?: unknown },
  G extends { rootId: string; latestSessionTime?: string; sessions: S[] },
>(
  groups: G[],
  options: {
    pendingByKey: Record<string, boolean>;
    activityAtByKey?: Record<string, string>;
    backgroundTasksByKey?: Record<string, unknown>;
    authoritativePending?: boolean;
    makeKey: (rootId: string, key: string) => string;
  },
): G[] {
  const {
    pendingByKey,
    activityAtByKey,
    backgroundTasksByKey,
    authoritativePending = false,
    makeKey,
  } = options;
  const withSessions = groups.map((group) => {
    let latest = timeValue(group.latestSessionTime);
    const sessions = sortSessionItems(
      group.sessions.map((session) => {
        const key = makeKey(group.rootId, sessionKey(session));
        const override = pendingByKey[key];
        const bgOverride = backgroundTasksByKey?.[key];
        const activityAt = activityAtByKey?.[key];
        const baseTime = timeValue(session.updated_at);
        const activityTime = timeValue(activityAt);
        const nextUpdatedAt =
          activityTime > baseTime ? activityAt : session.updated_at;
        latest = Math.max(latest, timeValue(nextUpdatedAt));
        return {
          ...session,
          // Server-reported pending covers sessions whose stream events only
          // reach clients bound to them (for example subagent children).
          // Local state is authoritative once received: an explicit false (or
          // a complete /api/replying-sessions snapshot) must clear any stale
          // pending flag baked into an earlier list response.
          pending:
            typeof override === "boolean"
              ? override
              : authoritativePending
                ? false
                : !!session.pending,
          background_tasks:
            bgOverride !== undefined
              ? bgOverride
              : session.background_tasks,
          updated_at: nextUpdatedAt,
        };
      }),
    );
    return { group: { ...group, sessions }, latest };
  });
  return withSessions
    .sort(
      (left, right) =>
        right.latest - left.latest ||
        left.group.rootId.localeCompare(right.group.rootId),
    )
    .map((entry) => entry.group);
}

export function mergeSessionItems<T extends PinAwareSessionItem>(
  current: T[],
  incoming: T[],
): T[] {
  const byKey = new Map<string, T>();
  for (const item of current) {
    const key = sessionKey(item);
    if (key) {
      byKey.set(key, item);
    }
  }
  for (const item of incoming) {
    const key = sessionKey(item);
    if (!key) {
      continue;
    }
    byKey.set(key, { ...(byKey.get(key) || ({} as T)), ...item });
  }
  return Array.from(byKey.values()).sort(compareSessionItems);
}

export function sortSessionItems<T extends PinAwareSessionItem>(items: T[]): T[] {
  return items.slice().sort(compareSessionItems);
}

export function applyPinnedSnapshotToSessions<T extends PinAwareSessionItem>(
  items: T[],
  rootId: string,
  pinnedKeys: string[],
): T[] {
  const pinned = new Set(pinnedKeys.map((key) => String(key || "").trim()).filter(Boolean));
  const next = items.map((item) => {
    if (String(item.root_id || "") !== rootId) {
      return item;
    }
    const key = sessionKey(item);
    if (!key || pinned.has(key) || !item.pinned_at) {
      return item;
    }
    const copy = { ...item };
    delete copy.pinned_at;
    return copy;
  });
  return next.sort(compareSessionItems);
}

function compareSessionItems(left: PinAwareSessionItem, right: PinAwareSessionItem): number {
  const leftPinned = timeValue(left.pinned_at);
  const rightPinned = timeValue(right.pinned_at);
  if (leftPinned || rightPinned) {
    if (leftPinned !== rightPinned) {
      return rightPinned - leftPinned;
    }
  }
  const leftUpdated = timeValue(left.updated_at);
  const rightUpdated = timeValue(right.updated_at);
  if (leftUpdated !== rightUpdated) {
    return rightUpdated - leftUpdated;
  }
  return sessionKey(left).localeCompare(sessionKey(right));
}
