import type { TaskGroup } from "./tasks";

function timestampNanoseconds(value: string | undefined): bigint | null {
  const raw = String(value || "").trim();
  if (!raw) return null;
  const match = raw.match(
    /^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.(\d+))?(Z|[+-]\d{2}:\d{2})$/,
  );
  if (match) {
    const ms = Date.parse(`${match[1]}${match[3]}`);
    if (!Number.isFinite(ms)) return null;
    const fraction = (match[2] || "").slice(0, 9).padEnd(9, "0");
    return BigInt(ms) * 1_000_000n + BigInt(fraction);
  }
  const ms = Date.parse(raw);
  return Number.isFinite(ms) ? BigInt(ms) * 1_000_000n : null;
}

export function selectSessionTaskGroups(
  items: TaskGroup[],
  sessionKey: string,
): TaskGroup[] {
  return items
    .filter((item) => item.session_key === sessionKey)
    .map((group, index) => ({
      group,
      index,
      createdAt: timestampNanoseconds(group.created_at),
      updatedAt: timestampNanoseconds(group.updated_at),
    }))
    .sort((a, b) => {
      const aTime = a.createdAt ?? a.updatedAt;
      const bTime = b.createdAt ?? b.updatedAt;
      if (aTime !== null && bTime !== null && aTime !== bTime) {
        return bTime > aTime ? 1 : -1;
      }
      if ((aTime !== null) !== (bTime !== null)) {
        return bTime !== null ? 1 : -1;
      }
      if (a.updatedAt !== null && b.updatedAt !== null && a.updatedAt !== b.updatedAt) {
        return b.updatedAt > a.updatedAt ? 1 : -1;
      }
      return b.index - a.index;
    })
    .map((entry) => entry.group);
}
