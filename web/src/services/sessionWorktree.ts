import type { RelatedWorktree } from "./session";

export type WorktreeLookupItem = {
  path: string;
  branch?: string;
  head?: string;
  current?: boolean;
};

export type WorktreeBadgeInfo = {
  label: string;
  path: string;
  dirName: string;
  branch: string;
  title: string;
};

export function normalizeWorktreePath(value?: string | null): string {
  const trimmed = String(value || "").trim();
  if (!trimmed) {
    return "";
  }
  const slashed = trimmed.replace(/\\/g, "/").replace(/\/+/g, "/");
  const isWindowsDrive = /^[a-zA-Z]:(\/|$)/.test(slashed);
  const withoutTrailing =
    slashed === "/"
      ? "/"
      : isWindowsDrive && /^[a-zA-Z]:\/?$/.test(slashed)
        ? `${slashed.slice(0, 2)}/`
        : slashed.replace(/\/+$/, "");
  return isWindowsDrive ? withoutTrailing.toLowerCase() : withoutTrailing;
}

export function worktreePathBasename(value?: string | null): string {
  const trimmed = String(value || "").trim().replace(/[\\/]+$/, "");
  if (!trimmed) {
    return "";
  }
  const segments = trimmed.split(/[\\/]/).filter(Boolean);
  return segments[segments.length - 1] || trimmed;
}

export function resolveSessionWorktreeBadge(
  worktree?: RelatedWorktree | null,
  options?: {
    rootPath?: string | null;
    worktreeItems?: ReadonlyArray<WorktreeLookupItem> | null;
  },
): WorktreeBadgeInfo | null {
  const rawPath = String(worktree?.path || "").trim();
  if (!worktree || !rawPath) {
    return null;
  }
  if (worktree.current === true) {
    return null;
  }
  const normalizedPath = normalizeWorktreePath(rawPath);
  const normalizedRootPath = normalizeWorktreePath(options?.rootPath);
  if (normalizedRootPath && normalizedPath === normalizedRootPath) {
    return null;
  }

  const matchedItem = options?.worktreeItems?.find(
    (item) => normalizeWorktreePath(item.path) === normalizedPath,
  );
  if (matchedItem?.current === true) {
    return null;
  }
  // Avoid flashing the main repo branch (e.g. "main") before rootPath or
  // worktree metadata has loaded when cached session data omits `current`.
  if (worktree.current !== false && !normalizedRootPath && !matchedItem) {
    return null;
  }

  const branch = String(matchedItem?.branch || worktree.branch || "").trim();
  const head = String(matchedItem?.head || worktree.head || "").trim();
  const dirName = worktreePathBasename(rawPath);
  const label = branch || dirName || head.slice(0, 8) || rawPath;
  const title =
    dirName && dirName !== label
      ? `worktree: ${label} (${dirName}) · ${rawPath}`
      : `worktree: ${label} · ${rawPath}`;

  return {
    label,
    path: rawPath,
    dirName,
    branch,
    title,
  };
}
