import { appURL } from "./base";
import { protectedJSON } from "./api";
import { getCachedGitDiff, setCachedGitDiff, type CachedGitDiffPayload } from "./file";

export type GitStatusCode = "M" | "A" | "D" | "R" | "??";

export type GitStatusItem = {
  path: string;
  display_path?: string;
  old_path?: string;
  status: GitStatusCode;
  staged?: boolean;
  additions: number;
  deletions: number;
  is_dir?: boolean;
  /** Worktree mtime in Unix milliseconds; server-side freshness marker. */
  mtime?: number;
};

export type GitStatusPayload = {
  available: boolean;
  branch?: string;
  dirty_count: number;
  items: GitStatusItem[];
};

export type GitDiffPayload = CachedGitDiffPayload & {
  path: string;
  display_path?: string;
  old_path?: string;
  status: GitStatusCode | string;
  additions: number;
  deletions: number;
  content: string;
  commit?: string;
  base_head?: string;
  target_head?: string;
  source?: "worktree" | "commit" | "commit_range";
  svn_status?: string;
  binary?: boolean;
  property_changes?: boolean;
  property_only?: boolean;
  base_revision?: string;
  target_revision?: string;
};

export type GitHistoryItem = {
  hash: string;
  message: string;
  commit_time: string;
  remote?: boolean;
};

export type GitHistoryPayload = {
  available: boolean;
  items: GitHistoryItem[];
  has_more: boolean;
  commit_missing?: boolean;
  remote_head?: string;
  head_commit?: string;
  removed_commits?: string[];
};

export type GitCommitFilesPayload = {
  commit: string;
  items: GitStatusItem[];
};

export type GitBranchItem = {
  name: string;
  current: boolean;
};

export type GitBranchesPayload = {
  current?: string;
  branches: GitBranchItem[];
};

export type GitWorktreeItem = {
  path: string;
  branch?: string;
  head?: string;
  current: boolean;
};

export type GitWorktreesPayload = {
  items: GitWorktreeItem[];
};

export type GitActionPayload = {
  output: string;
  status: GitStatusPayload;
};

function normalizeGitStatusPayload(payload: any): GitStatusPayload {
  return {
    available: payload?.available === true,
    branch: typeof payload?.branch === "string" ? payload.branch : undefined,
    dirty_count: Number(payload?.dirty_count) || 0,
    items: Array.isArray(payload?.items) ? payload.items as GitStatusItem[] : [],
  };
}

function normalizeGitActionPayload(payload: any): GitActionPayload {
  return {
    output: typeof payload?.output === "string" ? payload.output : "",
    status: normalizeGitStatusPayload(payload?.status || {}),
  };
}

export async function fetchGitStatus(rootId: string): Promise<GitStatusPayload> {
  const payload = await protectedJSON<any>(appURL("/api/git/status", new URLSearchParams({ root: rootId })));
  return normalizeGitStatusPayload(payload);
}

export async function fetchGitStatusByPath(path: string): Promise<GitStatusPayload> {
  const payload = await protectedJSON<any>(appURL("/api/git/status", new URLSearchParams({ path })));
  return normalizeGitStatusPayload(payload);
}

const DEFAULT_HISTORY_LIMIT = 10;
const DEFAULT_HISTORY_DELTA_LIMIT = 50;
const HISTORY_LIST_STORAGE_PREFIX = "mindfs.git.history.list:";
const COMMIT_FILES_STORAGE_PREFIX = "mindfs.git.history.files.v2:";
const COMMIT_DIFF_STORAGE_PREFIX = "mindfs.git.history.diff.v3:";

type GitHistoryCacheEntry = {
  items: GitHistoryItem[];
  hasMore: boolean;
  remoteHead?: string;
};

const gitHistoryListCache = new Map<string, GitHistoryCacheEntry>();
const gitHistoryInflight = new Map<string, Promise<GitHistoryPayload>>();
const gitCommitFilesCache = new Map<string, GitCommitFilesPayload>();
const gitCommitFilesInflight = new Map<string, Promise<GitCommitFilesPayload>>();
const gitCommitDiffCache = new Map<string, GitDiffPayload>();
const gitCommitDiffInflight = new Map<string, Promise<GitDiffPayload>>();

function canUseStorage(): boolean {
  return typeof window !== "undefined" && !!window.localStorage;
}

function readStorageJSON<T>(key: string): T | null {
  if (!canUseStorage()) return null;
  try {
    const raw = window.localStorage.getItem(key);
    return raw ? JSON.parse(raw) as T : null;
  } catch {
    return null;
  }
}

function writeStorageJSON(key: string, value: unknown): void {
  if (!canUseStorage()) return;
  try {
    window.localStorage.setItem(key, JSON.stringify(value));
  } catch {}
}

function removeStorageByPrefix(prefix: string): void {
  if (!canUseStorage()) return;
  for (const key of Array.from({ length: window.localStorage.length }, (_, index) => window.localStorage.key(index)).filter(Boolean) as string[]) {
    if (key.startsWith(prefix)) {
      window.localStorage.removeItem(key);
    }
  }
}

function historyListStorageKey(rootId: string): string {
  return `${HISTORY_LIST_STORAGE_PREFIX}${encodeURIComponent(rootId)}`;
}

function commitFilesStorageKey(rootId: string, commit: string): string {
  return `${COMMIT_FILES_STORAGE_PREFIX}${encodeURIComponent(rootId)}:${encodeURIComponent(commit)}`;
}

function commitDiffStorageKey(rootId: string, commit: string, oldPath: string, path: string): string {
  return `${COMMIT_DIFF_STORAGE_PREFIX}${encodeURIComponent(rootId)}:${encodeURIComponent(commit)}:${encodeURIComponent(oldPath)}:${encodeURIComponent(path)}`;
}

function getHistoryCacheEntry(rootId: string): GitHistoryCacheEntry | null {
  const cached = gitHistoryListCache.get(rootId);
  if (cached) {
    return cached;
  }
  const persisted = readStorageJSON<GitHistoryCacheEntry>(historyListStorageKey(rootId));
  if (persisted && Array.isArray(persisted.items)) {
    const normalized = {
      items: persisted.items.filter((item) => !!item?.hash),
      hasMore: persisted.hasMore === true,
      remoteHead: typeof persisted.remoteHead === "string" ? persisted.remoteHead : undefined,
    };
    normalized.items = applyRemoteHead(normalized.items, normalized.remoteHead);
    gitHistoryListCache.set(rootId, normalized);
    return normalized;
  }
  return null;
}

function setHistoryCacheEntry(rootId: string, entry: GitHistoryCacheEntry): void {
  gitHistoryListCache.set(rootId, entry);
  writeStorageJSON(historyListStorageKey(rootId), entry);
}

function normalizeGitHistoryPayload(payload: any): GitHistoryPayload {
  return {
    available: payload?.available === true,
    items: Array.isArray(payload?.items)
      ? payload.items
          .map((item: any) => ({
            hash: typeof item?.hash === "string" ? item.hash : "",
            message: typeof item?.message === "string" ? item.message : "",
            commit_time: typeof item?.commit_time === "string" ? item.commit_time : "",
            remote: item?.remote === true,
          }))
          .filter((item: GitHistoryItem) => !!item.hash)
      : [],
    has_more: payload?.has_more === true,
    commit_missing: payload?.commit_missing === true,
    remote_head: typeof payload?.remote_head === "string" ? payload.remote_head : undefined,
    head_commit: typeof payload?.head_commit === "string" ? payload.head_commit : undefined,
    removed_commits: Array.isArray(payload?.removed_commits)
      ? payload.removed_commits.filter((hash: unknown): hash is string => typeof hash === "string" && hash.length > 0)
      : undefined,
  };
}

export function areGitStatusPayloadsEqual(
  left: GitStatusPayload | null | undefined,
  right: GitStatusPayload | null | undefined,
): boolean {
  if (left === right) return true;
  if (!left || !right) return false;
  if (
    left.available !== right.available ||
    (left.branch || "") !== (right.branch || "") ||
    left.dirty_count !== right.dirty_count ||
    left.items.length !== right.items.length
  ) {
    return false;
  }
  for (let i = 0; i < left.items.length; i += 1) {
    const a = left.items[i];
    const b = right.items[i];
    if (
      a.path !== b.path ||
      (a.display_path || "") !== (b.display_path || "") ||
      (a.old_path || "") !== (b.old_path || "") ||
      a.status !== b.status ||
      (a.staged === true) !== (b.staged === true) ||
      a.additions !== b.additions ||
      a.deletions !== b.deletions ||
      (a.is_dir === true) !== (b.is_dir === true) ||
      (a.mtime || 0) !== (b.mtime || 0)
    ) {
      return false;
    }
  }
  return true;
}

export function areGitHistoryPayloadsEqual(
  left: GitHistoryPayload | null | undefined,
  right: GitHistoryPayload | null | undefined,
): boolean {
  if (left === right) return true;
  if (!left || !right) return false;
  if (
    left.available !== right.available ||
    left.has_more !== right.has_more ||
    (left.remote_head || "") !== (right.remote_head || "") ||
    left.items.length !== right.items.length
  ) {
    return false;
  }
  for (let i = 0; i < left.items.length; i += 1) {
    const a = left.items[i];
    const b = right.items[i];
    if (
      a.hash !== b.hash ||
      a.message !== b.message ||
      a.commit_time !== b.commit_time ||
      (a.remote === true) !== (b.remote === true)
    ) {
      return false;
    }
  }
  return true;
}

function purgeRemovedCommitCaches(rootId: string, hashes: string[]): void {
  if (!hashes.length) return;
  const prefix = `${rootId}:`;
  for (const hash of hashes) {
    const fileKey = `${prefix}${hash}`;
    gitCommitFilesCache.delete(fileKey);
    gitCommitFilesInflight.delete(fileKey);
    if (canUseStorage()) {
      window.localStorage.removeItem(commitFilesStorageKey(rootId, hash));
    }
    const diffPrefix = `${prefix}${hash}:`;
    for (const key of Array.from(gitCommitDiffCache.keys())) {
      if (key.startsWith(diffPrefix)) {
        gitCommitDiffCache.delete(key);
      }
    }
    for (const key of Array.from(gitCommitDiffInflight.keys())) {
      if (key.startsWith(diffPrefix)) {
        gitCommitDiffInflight.delete(key);
      }
    }
    removeStorageByPrefix(
      `${COMMIT_DIFF_STORAGE_PREFIX}${encodeURIComponent(rootId)}:${encodeURIComponent(hash)}:`,
    );
  }
}

function applyGitHistoryDelta(
  existing: GitHistoryCacheEntry,
  delta: GitHistoryPayload,
): { entry: GitHistoryCacheEntry; changed: boolean; valid: boolean } {
  const removedHashes = delta.removed_commits || [];
  const removedSet = new Set(removedHashes);
  const addedItems = delta.items || [];
  const addedHashes = new Set(addedItems.map((item) => item.hash));

  const remaining = removedSet.size > 0
    ? existing.items.filter((item) => !removedSet.has(item.hash))
    : existing.items.slice();
  const merged = addedItems.length > 0
    ? [...addedItems, ...remaining.filter((item) => !addedHashes.has(item.hash))]
    : remaining;

  const remoteHead = delta.remote_head || existing.remoteHead;
  const nextItems = applyRemoteHead(merged, remoteHead);

  if (typeof delta.head_commit === "string") {
    const expectedHead = delta.head_commit;
    if (expectedHead === "") {
      if (nextItems.length !== 0) {
        return { entry: existing, changed: false, valid: false };
      }
    } else if (nextItems.length === 0 || nextItems[0].hash !== expectedHead) {
      return { entry: existing, changed: false, valid: false };
    }
  }

  const nextEntry: GitHistoryCacheEntry = {
    items: nextItems,
    hasMore: existing.hasMore,
    remoteHead,
  };
  const changed = !areGitHistoryPayloadsEqual(
    {
      available: true,
      items: existing.items,
      has_more: existing.hasMore,
      remote_head: existing.remoteHead,
    },
    {
      available: true,
      items: nextEntry.items,
      has_more: nextEntry.hasMore,
      remote_head: nextEntry.remoteHead,
    },
  );
  return { entry: nextEntry, changed, valid: true };
}

function applyRemoteHead(items: GitHistoryItem[], remoteHead?: string): GitHistoryItem[] {
  if (!remoteHead) {
    return items;
  }
  const remoteHeadIndex = items.findIndex((item) => item.hash === remoteHead);
  if (remoteHeadIndex < 0) {
    return items;
  }
  return items.map((item, index) => (
    index >= remoteHeadIndex ? { ...item, remote: true } : item
  ));
}

function mergeHistoryItems(existing: GitHistoryItem[], next: GitHistoryItem[]): GitHistoryItem[] {
  const seen = new Set(existing.map((item) => item.hash));
  const merged = existing.slice();
  next.forEach((item) => {
    if (!seen.has(item.hash)) {
      seen.add(item.hash);
      merged.push(item);
    }
  });
  return merged;
}

export function getCachedGitHistory(rootId: string): GitHistoryPayload | null {
  const cached = getHistoryCacheEntry(rootId);
  if (!cached) {
    return null;
  }
  return {
    available: true,
    items: cached.items.slice(),
    has_more: cached.hasMore,
    remote_head: cached.remoteHead,
  };
}

export function getCachedGitHistoryHead(rootId: string, limit = DEFAULT_HISTORY_LIMIT): GitHistoryPayload | null {
  const cached = getHistoryCacheEntry(rootId);
  if (!cached) {
    return null;
  }
  return {
    available: true,
    items: cached.items.slice(0, limit),
    has_more: cached.items.length > limit || cached.hasMore,
    remote_head: cached.remoteHead,
  };
}

export function clearGitHistoryCache(rootId?: string): void {
  if (rootId) {
    gitHistoryListCache.delete(rootId);
    if (canUseStorage()) {
      window.localStorage.removeItem(historyListStorageKey(rootId));
    }
    removeStorageByPrefix(`${COMMIT_FILES_STORAGE_PREFIX}${encodeURIComponent(rootId)}:`);
    removeStorageByPrefix(`${COMMIT_DIFF_STORAGE_PREFIX}${encodeURIComponent(rootId)}:`);
  } else {
    gitHistoryListCache.clear();
    removeStorageByPrefix(HISTORY_LIST_STORAGE_PREFIX);
    removeStorageByPrefix(COMMIT_FILES_STORAGE_PREFIX);
    removeStorageByPrefix(COMMIT_DIFF_STORAGE_PREFIX);
  }
  const clearMap = (cache: Map<string, unknown>) => {
    for (const key of Array.from(cache.keys())) {
      if (!rootId || key.startsWith(`${rootId}:`)) {
        cache.delete(key);
      }
    }
  };
  clearMap(gitHistoryInflight as Map<string, unknown>);
  clearMap(gitCommitFilesCache as Map<string, unknown>);
  clearMap(gitCommitFilesInflight as Map<string, unknown>);
  clearMap(gitCommitDiffCache as Map<string, unknown>);
  clearMap(gitCommitDiffInflight as Map<string, unknown>);
}

export async function fetchGitHistory(
  rootId: string,
  options?: { beforeCommit?: string; afterCommit?: string; limit?: number; force?: boolean },
): Promise<GitHistoryPayload> {
  const beforeCommit = options?.beforeCommit || "";
  const afterCommit = options?.afterCommit || "";
  const limit = options?.limit || (afterCommit ? DEFAULT_HISTORY_DELTA_LIMIT : DEFAULT_HISTORY_LIMIT);
  const cached = getHistoryCacheEntry(rootId);
  if (!options?.force && !beforeCommit && !afterCommit && cached) {
    return {
      available: true,
      items: cached.items.slice(0, limit),
      has_more: cached.items.length > limit || cached.hasMore,
      remote_head: cached.remoteHead,
    };
  }
  if (!options?.force && beforeCommit && cached) {
    const index = cached.items.findIndex((item) => item.hash === beforeCommit);
    if (index >= 0) {
      const cachedPage = cached.items.slice(index + 1, index + 1 + limit);
      if (cachedPage.length > 0 || !cached.hasMore) {
        return { available: true, items: cachedPage, has_more: cached.hasMore, remote_head: cached.remoteHead };
      }
    }
  }

  const key = `${rootId}:${beforeCommit}:${afterCommit}:${limit}`;
  const inflight = gitHistoryInflight.get(key);
  if (inflight) {
    return inflight;
  }
  const promise = protectedJSON<any>(
    appURL(
      "/api/git/history",
      new URLSearchParams({
        root: rootId,
        limit: String(limit),
        ...(beforeCommit ? { before_commit: beforeCommit } : {}),
        ...(afterCommit ? { after_commit: afterCommit } : {}),
      }),
    ),
  ).then((payload) => {
    const normalized = normalizeGitHistoryPayload(payload);
    if (normalized.commit_missing) {
      clearGitHistoryCache(rootId);
      return normalized;
    }
    const existing = getHistoryCacheEntry(rootId);
    if (!normalized.available) {
      return normalized;
    }
    if (!beforeCommit && !afterCommit) {
      const remoteHead = normalized.remote_head;
      setHistoryCacheEntry(rootId, {
        items: applyRemoteHead(normalized.items.slice(), remoteHead),
        hasMore: normalized.has_more,
        remoteHead,
      });
    } else if (beforeCommit) {
      const remoteHead = normalized.remote_head || existing?.remoteHead;
      setHistoryCacheEntry(rootId, {
        items: applyRemoteHead(mergeHistoryItems(existing?.items || [], normalized.items), remoteHead),
        hasMore: normalized.has_more,
        remoteHead,
      });
    } else if (afterCommit) {
      // afterCommit returns both newly added commits (afterCommit..HEAD) and
      // rolled-back/rewritten commits (HEAD..afterCommit) along with head_commit
      // and remote_head. Apply the incremental/decremental delta in place so
      // loaded older history and scroll position stay intact.
      if (existing) {
        const applied = applyGitHistoryDelta(existing, normalized);
        if (!applied.valid) {
          clearGitHistoryCache(rootId);
          return {
            ...normalized,
            commit_missing: true,
            items: [],
          };
        }
        if (applied.changed) {
          setHistoryCacheEntry(rootId, applied.entry);
        }
        if (normalized.removed_commits && normalized.removed_commits.length > 0) {
          purgeRemovedCommitCaches(rootId, normalized.removed_commits);
        }
      }
    }
    return {
      ...normalized,
      items: applyRemoteHead(normalized.items, normalized.remote_head),
    };
  }).finally(() => {
    gitHistoryInflight.delete(key);
  });
  gitHistoryInflight.set(key, promise);
  return promise;
}

export async function fetchGitCommitFiles(rootId: string, commit: string): Promise<GitCommitFilesPayload> {
  const key = `${rootId}:${commit}`;
  const cached = gitCommitFilesCache.get(key);
  if (cached) {
    return cached;
  }
  const persisted = readStorageJSON<GitCommitFilesPayload>(commitFilesStorageKey(rootId, commit));
  if (persisted && Array.isArray(persisted.items) && persisted.items.length > 0) {
    gitCommitFilesCache.set(key, persisted);
    return persisted;
  }
  const inflight = gitCommitFilesInflight.get(key);
  if (inflight) {
    return inflight;
  }
  const promise = protectedJSON<any>(
    appURL("/api/git/commit/files", new URLSearchParams({ root: rootId, commit })),
  ).then((payload) => {
    const normalized = {
      commit: typeof payload?.commit === "string" ? payload.commit : commit,
      items: Array.isArray(payload?.items) ? payload.items as GitStatusItem[] : [],
    };
    gitCommitFilesCache.set(key, normalized);
    if (normalized.items.length > 0) {
      writeStorageJSON(commitFilesStorageKey(rootId, commit), normalized);
    }
    return normalized;
  }).finally(() => {
    gitCommitFilesInflight.delete(key);
  });
  gitCommitFilesInflight.set(key, promise);
  return promise;
}

export async function fetchGitBranches(rootId: string): Promise<GitBranchesPayload> {
  const payload = await protectedJSON<any>(appURL("/api/git/branches", new URLSearchParams({ root: rootId })));
  return {
    current: typeof payload?.current === "string" ? payload.current : undefined,
    branches: Array.isArray(payload?.branches)
      ? payload.branches
          .map((item: any) => ({
            name: typeof item?.name === "string" ? item.name : "",
            current: item?.current === true,
          }))
          .filter((item: GitBranchItem) => !!item.name)
      : [],
  };
}

export async function checkoutGitBranch(rootId: string, branch: string): Promise<GitStatusPayload> {
  const payload = await protectedJSON<any>(appURL("/api/git/checkout"), {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ root: rootId, branch }),
  });
  return normalizeGitStatusPayload(payload?.status || {});
}

export async function pullGit(rootId: string): Promise<GitActionPayload> {
  const payload = await protectedJSON<any>(appURL("/api/git/pull"), {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ root: rootId }),
  });
  return normalizeGitActionPayload(payload);
}

export async function pushGit(rootId: string): Promise<GitActionPayload> {
  const payload = await protectedJSON<any>(appURL("/api/git/push"), {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ root: rootId }),
  });
  return normalizeGitActionPayload(payload);
}

export async function commitGit(rootId: string, message: string): Promise<GitActionPayload> {
  const payload = await protectedJSON<any>(appURL("/api/git/commit"), {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ root: rootId, message }),
  });
  return normalizeGitActionPayload(payload);
}

export async function stageGitItem(rootId: string, item: Pick<GitStatusItem, "path">): Promise<GitActionPayload> {
  const payload = await protectedJSON<any>(appURL("/api/git/stage"), {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ root: rootId, path: item.path }),
  });
  return normalizeGitActionPayload(payload);
}

export async function unstageGitItem(rootId: string, item: Pick<GitStatusItem, "path">): Promise<GitActionPayload> {
  const payload = await protectedJSON<any>(appURL("/api/git/unstage"), {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ root: rootId, path: item.path }),
  });
  return normalizeGitActionPayload(payload);
}

export async function discardGitItem(rootId: string, item: Pick<GitStatusItem, "path" | "status">): Promise<GitActionPayload> {
  const payload = await protectedJSON<any>(appURL("/api/git/discard"), {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ root: rootId, path: item.path, status: item.status }),
  });
  return normalizeGitActionPayload(payload);
}

export async function fetchGitWorktrees(rootId: string): Promise<GitWorktreesPayload> {
  const payload = await protectedJSON<any>(appURL("/api/git/worktrees", new URLSearchParams({ root: rootId })));
  return {
    items: Array.isArray(payload?.items)
      ? payload.items
          .map((item: any) => ({
            path: typeof item?.path === "string" ? item.path : "",
            branch: typeof item?.branch === "string" ? item.branch : undefined,
            head: typeof item?.head === "string" ? item.head : undefined,
            current: item?.current === true,
          }))
          .filter((item: GitWorktreeItem) => !!item.path)
      : [],
  };
}

export async function createGitWorktree(input: {
  rootId: string;
  parentPath: string;
  name: string;
  branchMode: "new" | "existing";
  branch?: string;
}): Promise<any> {
  return protectedJSON<any>(appURL("/api/git/worktrees"), {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      root: input.rootId,
      parent_path: input.parentPath,
      name: input.name,
      branch_mode: input.branchMode,
      branch: input.branch || "",
    }),
  });
}

export async function removeGitWorktree(rootId: string): Promise<any> {
  return protectedJSON<any>(appURL("/api/git/worktrees"), {
    method: "DELETE",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ root: rootId }),
  });
}

export function buildGitDiffCacheSignature(item?: Partial<GitStatusItem> | null): string {
  if (!item) {
    return "";
  }
  // Line stats alone are not unique: editing the file again often keeps the
  // same +N/-M, which used to reuse the diff of the previous file content.
  return [
    item.status || "",
    item.old_path || "",
    item.staged === true ? "1" : "0",
    Number(item.additions) || 0,
    Number(item.deletions) || 0,
    Number(item.mtime) || 0,
  ].join(":");
}

export async function fetchGitDiff(
  rootId: string,
  path: string,
  options?: { cacheSignature?: string; repoPath?: string },
): Promise<GitDiffPayload> {
  const cacheSignature = options?.cacheSignature || "";
  const repoPath = String(options?.repoPath || "").trim();
  if (!repoPath) {
    const cached = await getCachedGitDiff(rootId, path, cacheSignature);
    if (cached) {
      return cached as GitDiffPayload;
    }
  }

  const params = new URLSearchParams({ root: rootId, path });
  if (repoPath) {
    params.set("repo_path", repoPath);
  }
  const payload = await protectedJSON<any>(appURL("/api/git/diff", params));
  const diff = {
    path: typeof payload?.path === "string" ? payload.path : path,
    display_path: typeof payload?.display_path === "string" ? payload.display_path : undefined,
    old_path: typeof payload?.old_path === "string" ? payload.old_path : undefined,
    status: typeof payload?.status === "string" ? payload.status : "M",
    additions: Number(payload?.additions) || 0,
    deletions: Number(payload?.deletions) || 0,
    content: typeof payload?.content === "string" ? payload.content : "",
    file_meta: Array.isArray(payload?.file_meta) ? payload.file_meta : [],
    source: "worktree" as const,
  };
  if (!repoPath) {
    await setCachedGitDiff(rootId, path, diff, cacheSignature);
  }
  return diff;
}

export async function fetchGitCommitDiff(
  rootId: string,
  commit: string,
  item: Pick<GitStatusItem, "path" | "old_path" | "status" | "additions" | "deletions">,
): Promise<GitDiffPayload> {
  const path = item.path;
  const key = `${rootId}:${commit}:${item.old_path || ""}:${path}`;
  const cached = gitCommitDiffCache.get(key);
  if (cached) {
    return cached;
  }
  const persisted = readStorageJSON<GitDiffPayload>(commitDiffStorageKey(rootId, commit, item.old_path || "", path));
  const expectsContent = (Number(item.additions) || 0) > 0 || (Number(item.deletions) || 0) > 0;
  if (persisted && typeof persisted.content === "string" && (!expectsContent || persisted.content.length > 0)) {
    gitCommitDiffCache.set(key, persisted);
    return persisted;
  }
  const inflight = gitCommitDiffInflight.get(key);
  if (inflight) {
    return inflight;
  }
  const promise = protectedJSON<any>(
    appURL("/api/git/commit/diff", new URLSearchParams({ root: rootId, commit, path })),
  ).then((payload) => {
    const diff = {
    path: typeof payload?.path === "string" ? payload.path : path,
    display_path: typeof payload?.display_path === "string" ? payload.display_path : undefined,
    old_path: typeof payload?.old_path === "string" ? payload.old_path : item.old_path,
      status: typeof payload?.status === "string" ? payload.status : item.status,
      additions: Number(payload?.additions) || Number(item.additions) || 0,
      deletions: Number(payload?.deletions) || Number(item.deletions) || 0,
      content: typeof payload?.content === "string" ? payload.content : "",
      file_meta: Array.isArray(payload?.file_meta) ? payload.file_meta : [],
      commit,
      source: "commit" as const,
    };
    gitCommitDiffCache.set(key, diff);
    if (!expectsContent || diff.content.length > 0) {
      writeStorageJSON(commitDiffStorageKey(rootId, commit, item.old_path || "", path), diff);
    }
    return diff;
  }).finally(() => {
    gitCommitDiffInflight.delete(key);
  });
  gitCommitDiffInflight.set(key, promise);
  return promise;
}

export async function fetchGitRelatedFileDiff(
  rootId: string,
  file: { path: string; head?: string; repo_path?: string; repo_kind?: string },
): Promise<GitDiffPayload> {
  const path = file.path;
  const head = file.head || "";
  const params = new URLSearchParams({ root: rootId, path });
  if (head) {
    params.set("head", head);
  }
  if (file.repo_path) {
    params.set("repo_path", file.repo_path);
  }
  if (file.repo_kind) {
    params.set("repo_kind", file.repo_kind);
  }
  const payload = await protectedJSON<any>(appURL("/api/git/related-file/diff", params));
  return {
    path: typeof payload?.path === "string" ? payload.path : path,
    display_path: typeof payload?.display_path === "string" ? payload.display_path : undefined,
    old_path: typeof payload?.old_path === "string" ? payload.old_path : undefined,
    status: typeof payload?.status === "string" ? payload.status : "M",
    additions: Number(payload?.additions) || 0,
    deletions: Number(payload?.deletions) || 0,
    content: typeof payload?.content === "string" ? payload.content : "",
    file_meta: Array.isArray(payload?.file_meta) ? payload.file_meta : [],
    base_head: typeof payload?.base_head === "string" ? payload.base_head : head,
    target_head: typeof payload?.target_head === "string" ? payload.target_head : undefined,
    source: payload?.source === "commit_range" ? "commit_range" : "worktree",
  };
}
