import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { build } from "esbuild";

// buildGitDiffCacheSignature decides whether a cached worktree diff is reused.
// Editing a file again often keeps the same +N/-M line stats, so the signature
// must also include the server-reported worktree mtime (and staged state).
const bundle = await build({
  entryPoints: [fileURLToPath(new URL("../src/services/git.ts", import.meta.url))],
  bundle: true, write: false, format: "esm", platform: "node",
  plugins: [{
    name: "transport",
    setup(builder) {
      builder.onResolve({ filter: /^\.\/(base|api|file)$/ }, args => ({ path: args.path, namespace: "transport" }));
      builder.onLoad({ filter: /.*/, namespace: "transport" }, args => ({
        contents: args.path === "./base"
          ? 'export const appURL = (path, params) => params ? `${path}?${params}` : path;'
          : args.path === "./api"
            ? 'export const protectedJSON = async (url) => globalThis.__mockProtectedJSON ? globalThis.__mockProtectedJSON(url) : {};'
            : 'export const getCachedGitDiff = async () => null;\nexport const setCachedGitDiff = async () => {};',
      }));
    },
  }],
});
const { buildGitDiffCacheSignature, fetchGitCommitFiles, clearGitHistoryCache } = await import(
  `data:text/javascript;base64,${Buffer.from(bundle.outputFiles[0].text).toString("base64")}`
);

const login = {
  path: "miniprogram/miniprogram/pages/login/login.ts",
  status: "M",
  additions: 2,
  deletions: 0,
  staged: false,
  mtime: 1_765_600_000_000,
};

assert.equal(buildGitDiffCacheSignature(login), buildGitDiffCacheSignature({ ...login }));
assert.equal(buildGitDiffCacheSignature(null), "");

assert.notEqual(
  buildGitDiffCacheSignature(login),
  buildGitDiffCacheSignature({ ...login, mtime: login.mtime + 1 }),
  "a re-edited file with identical stats must not reuse the old diff",
);

assert.notEqual(
  buildGitDiffCacheSignature(login),
  buildGitDiffCacheSignature({ ...login, staged: true }),
  "staged and unstaged diffs with identical stats must not share a cache entry",
);

assert.notEqual(
  buildGitDiffCacheSignature(login),
  buildGitDiffCacheSignature({ ...login, old_path: "miniprogram/pages/login.ts" }),
  "renames must not share a cache entry",
);

// Stale empty commit file entries persisted under older storage keys (or empty
// results) must not poison subsequent fetches for merge commits.
const store = new Map([
  ["mindfs.git.history.files:mindfs:15e3a8f", JSON.stringify({ commit: "15e3a8f", items: [] })],
  ["mindfs.git.history.files.v2:mindfs:15e3a8f", JSON.stringify({ commit: "15e3a8f", items: [] })],
]);
globalThis.window = {
  localStorage: {
    get length() { return store.size; },
    key(index) { return Array.from(store.keys())[index] ?? null; },
    getItem(k) { return store.has(k) ? store.get(k) : null; },
    setItem(k, v) { store.set(k, String(v)); },
    removeItem(k) { store.delete(k); },
  },
};
let requests = 0;
globalThis.__mockProtectedJSON = async () => {
  requests += 1;
  return {
    commit: "15e3a8f",
    items: [{ path: "agents.json", status: "M", additions: 2, deletions: 3 }],
  };
};
clearGitHistoryCache("other-root");
const result = await fetchGitCommitFiles("mindfs", "15e3a8f");
assert.equal(requests, 1, "stale empty persisted cache must trigger a fresh fetch");
assert.equal(result.items.length, 1);
assert.equal(result.items[0].path, "agents.json");

// Subsequent call for the same non-empty commit hits cache without re-fetching.
const cached = await fetchGitCommitFiles("mindfs", "15e3a8f");
assert.equal(requests, 1, "non-empty commit files should be served from cache");
assert.equal(cached.items.length, 1);
