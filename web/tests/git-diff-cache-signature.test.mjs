import assert from "node:assert/strict";
import { build } from "esbuild";

// buildGitDiffCacheSignature decides whether a cached worktree diff is reused.
// Editing a file again often keeps the same +N/-M line stats, so the signature
// must also include the server-reported worktree mtime (and staged state).
const bundle = await build({
  entryPoints: [new URL("../src/services/git.ts", import.meta.url).pathname],
  bundle: true, write: false, format: "esm", platform: "node",
  plugins: [{
    name: "transport",
    setup(builder) {
      builder.onResolve({ filter: /^\.\/(base|api|file)$/ }, args => ({ path: args.path, namespace: "transport" }));
      builder.onLoad({ filter: /.*/, namespace: "transport" }, args => ({
        contents: args.path === "./base"
          ? 'export const appURL = (path) => path;'
          : args.path === "./api"
            ? 'export const protectedJSON = async () => ({});'
            : 'export const getCachedGitDiff = async () => null;\nexport const setCachedGitDiff = async () => {};',
      }));
    },
  }],
});
const { buildGitDiffCacheSignature } = await import(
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
