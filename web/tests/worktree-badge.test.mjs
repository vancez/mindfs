import assert from "node:assert/strict";
import { test } from "node:test";
import {
  normalizeWorktreePath,
  resolveSessionWorktreeBadge,
  worktreePathBasename,
} from "../src/services/sessionWorktree.ts";

test("normalizeWorktreePath normalizes Windows and POSIX separators, trailing slashes, and drive case", () => {
  assert.equal(normalizeWorktreePath("D:\\mindfs\\.worktree\\session-1221-01\\"), "d:/mindfs/.worktree/session-1221-01");
  assert.equal(normalizeWorktreePath("d:/mindfs/"), "d:/mindfs");
  assert.equal(normalizeWorktreePath("C:\\"), "c:/");
  assert.equal(normalizeWorktreePath("/Users/me/repo//"), "/Users/me/repo");
  assert.equal(normalizeWorktreePath("/"), "/");
  assert.equal(worktreePathBasename("D:\\mindfs\\.worktree\\session-1221-01\\"), "session-1221-01");
});

test("resolveSessionWorktreeBadge hides main root and current worktrees", () => {
  assert.equal(resolveSessionWorktreeBadge(null, { rootPath: "D:\\mindfs" }), null);
  assert.equal(
    resolveSessionWorktreeBadge(
      { root_id: "mindfs", path: "D:\\mindfs", branch: "main", current: true },
      { rootPath: "D:\\mindfs" },
    ),
    null,
  );
  assert.equal(
    resolveSessionWorktreeBadge(
      { root_id: "mindfs", path: "d:/mindfs/", branch: "main" },
      { rootPath: "D:\\mindfs" },
    ),
    null,
  );
  assert.equal(
    resolveSessionWorktreeBadge(
      { root_id: "mindfs", path: "/repo", branch: "main" },
      {
        worktreeItems: [{ path: "/repo", branch: "main", current: true }],
      },
    ),
    null,
  );
  // Before rootPath loads on initial refresh, cached items without `current` must not flash "main".
  assert.equal(
    resolveSessionWorktreeBadge({ root_id: "mindfs", path: "D:\\mindfs", branch: "main" }),
    null,
  );
  // When backend explicitly marks `current: false`, linked worktrees render immediately even before rootPath loads.
  const linkedWithoutRootPath = resolveSessionWorktreeBadge({
    root_id: "mindfs",
    path: "D:\\mindfs\\.worktree\\session-1221-01",
    branch: "session-1221-01",
    current: false,
  });
  assert.ok(linkedWithoutRootPath);
  assert.equal(linkedWithoutRootPath.label, "session-1221-01");
});

test("resolveSessionWorktreeBadge shows branch or directory name and live worktree branch", () => {
  const sameName = resolveSessionWorktreeBadge(
    {
      root_id: "mindfs",
      path: "D:\\mindfs\\.worktree\\session-1221-01",
      branch: "session-1221-01",
      head: "3bdd4a412345",
    },
    { rootPath: "D:\\mindfs" },
  );
  assert.ok(sameName);
  assert.equal(sameName.label, "session-1221-01");
  assert.equal(sameName.title, "worktree: session-1221-01 · D:\\mindfs\\.worktree\\session-1221-01");

  const customBranch = resolveSessionWorktreeBadge(
    {
      root_id: "mindfs",
      path: "D:\\mindfs\\.worktree\\session-1221-02",
      branch: "feat/worktree-badge",
    },
    { rootPath: "D:\\mindfs" },
  );
  assert.ok(customBranch);
  assert.equal(customBranch.label, "feat/worktree-badge");
  assert.equal(
    customBranch.title,
    "worktree: feat/worktree-badge (session-1221-02) · D:\\mindfs\\.worktree\\session-1221-02",
  );

  const detachedFallsBackToDir = resolveSessionWorktreeBadge(
    {
      root_id: "mindfs",
      path: "/repo/.worktree/task-12",
      head: "abcdef123456",
    },
    { rootPath: "/repo" },
  );
  assert.ok(detachedFallsBackToDir);
  assert.equal(detachedFallsBackToDir.label, "task-12");

  const liveOverride = resolveSessionWorktreeBadge(
    {
      root_id: "mindfs",
      path: "D:\\mindfs\\.worktree\\session-1221-01",
      branch: "old-branch",
    },
    {
      rootPath: "D:\\mindfs",
      worktreeItems: [
        {
          path: "d:/mindfs/.worktree/session-1221-01",
          branch: "renamed-branch",
          current: false,
        },
      ],
    },
  );
  assert.ok(liveOverride);
  assert.equal(liveOverride.label, "renamed-branch");
});
