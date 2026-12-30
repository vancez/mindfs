import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import ts from "typescript";
import vm from "node:vm";

const sourcePath = path.resolve("src/services/sessionListMerge.ts");
const source = fs.readFileSync(sourcePath, "utf8");
const compiled = ts.transpileModule(source, {
  compilerOptions: {
    module: ts.ModuleKind.CommonJS,
    target: ts.ScriptTarget.ES2020,
  },
}).outputText;

const sandbox = {
  exports: {},
  module: { exports: {} },
};
vm.runInNewContext(compiled, sandbox, { filename: sourcePath });

const {
  applyPendingToSessionGroups,
  applyPinnedSnapshotToSessions,
  applySessionPendingState,
  mergeSessionItems,
  sortSessionItems,
} = sandbox.exports;

const merged = mergeSessionItems(
  [
    {
      key: "old",
      session_key: "old",
      root_id: "root",
      updated_at: "2026-07-30T10:00:00.000Z",
    },
    {
      key: "new",
      session_key: "new",
      root_id: "root",
      updated_at: "2026-07-30T12:00:00.000Z",
    },
  ],
  [
    {
      key: "pin-a",
      session_key: "pin-a",
      root_id: "root",
      updated_at: "2026-07-30T09:00:00.000Z",
      pinned_at: "2026-07-30T12:30:00.000Z",
    },
    {
      key: "pin-b",
      session_key: "pin-b",
      root_id: "root",
      updated_at: "2026-07-30T11:00:00.000Z",
      pinned_at: "2026-07-30T12:45:00.000Z",
    },
  ],
);

assert.equal(JSON.stringify(merged.map((item) => item.key)), JSON.stringify(["pin-b", "pin-a", "new", "old"]));

const unpinned = applyPinnedSnapshotToSessions(merged, "root", ["pin-a"]);

assert.equal(unpinned.find((item) => item.key === "pin-b")?.pinned_at, undefined);
assert.equal(JSON.stringify(unpinned.map((item) => item.key)), JSON.stringify(["pin-a", "new", "pin-b", "old"]));

// A session that becomes active (pending event bumps updated_at in place)
// must move above other unpinned sessions without waiting for a list reload.
// Pinned sessions keep their pinned order.
const resorted = sortSessionItems(
  merged.map((item) =>
    item.key === "old"
      ? { ...item, pending: true, updated_at: "2026-07-30T13:00:00.000Z" }
      : item,
  ),
);

assert.equal(JSON.stringify(resorted.map((item) => item.key)), JSON.stringify(["pin-b", "pin-a", "old", "new"]));

// Stream chunks without an explicit turn-start updatedAt must only toggle the
// pending flag without bumping updated_at or reordering concurrent active
// sessions (avoiding flicker as interleaved chunks arrive).
const activeList = [
  {
    key: "sess-b",
    session_key: "sess-b",
    root_id: "root",
    pending: true,
    updated_at: "2026-07-30T12:01:00.000Z",
  },
  {
    key: "sess-a",
    session_key: "sess-a",
    root_id: "root",
    pending: false,
    updated_at: "2026-07-30T12:00:00.000Z",
  },
];
const markedA = applySessionPendingState(activeList, "sess-a", true);
assert.equal(JSON.stringify(markedA.map((item) => item.key)), JSON.stringify(["sess-b", "sess-a"]));
assert.equal(markedA[1].pending, true);
assert.equal(markedA[1].updated_at, "2026-07-30T12:00:00.000Z");

// Subsequent stream chunks on an already-pending session are a referential no-op.
const repeatedStreamChunk = applySessionPendingState(markedA, "sess-a", true);
assert.equal(repeatedStreamChunk, markedA);

// An explicit newer turn-start timestamp moves the session to the top.
const explicitTurnA = applySessionPendingState(markedA, "sess-a", true, "2026-07-30T12:05:00.000Z");
assert.equal(JSON.stringify(explicitTurnA.map((item) => item.key)), JSON.stringify(["sess-a", "sess-b"]));

// Multi-project groups stay stably ordered while sessions in different roots
// stream concurrently, and only reorder when a newer turn-start timestamp lands.
const initialGroups = [
  {
    rootId: "dir-a",
    latestSessionTime: "2026-07-30T12:00:00.000Z",
    sessions: [
      {
        key: "a1",
        session_key: "a1",
        root_id: "dir-a",
        pending: true,
        updated_at: "2026-07-30T12:00:00.000Z",
      },
    ],
  },
  {
    rootId: "dir-b",
    latestSessionTime: "2026-07-30T12:01:00.000Z",
    sessions: [
      {
        key: "b1",
        session_key: "b1",
        root_id: "dir-b",
        pending: true,
        updated_at: "2026-07-30T12:01:00.000Z",
      },
    ],
  },
];
const activityByKey = {
  "dir-a::a1": "2026-07-30T12:00:00.000Z",
  "dir-b::b1": "2026-07-30T12:01:00.000Z",
};
const pendingByKey = {
  "dir-a::a1": true,
  "dir-b::b1": true,
};
const orderedGroups1 = applyPendingToSessionGroups(initialGroups, {
  pendingByKey,
  activityAtByKey: activityByKey,
  makeKey: (rootId, key) => `${rootId}::${key}`,
});
assert.equal(JSON.stringify(orderedGroups1.map((g) => g.rootId)), JSON.stringify(["dir-b", "dir-a"]));

// Equal timestamps break ties deterministically by rootId.
const tiedGroups = applyPendingToSessionGroups(initialGroups, {
  pendingByKey,
  activityAtByKey: {
    "dir-a::a1": "2026-07-30T12:05:00.000Z",
    "dir-b::b1": "2026-07-30T12:05:00.000Z",
  },
  makeKey: (rootId, key) => `${rootId}::${key}`,
});
assert.equal(JSON.stringify(tiedGroups.map((g) => g.rootId)), JSON.stringify(["dir-a", "dir-b"]));

// Cold-start authoritative /api/replying-sessions snapshot must clear stale
// pending flags baked into cached groups even when pendingByKey has no prior
// entry for those sessions.
const authoritativeGroups = applyPendingToSessionGroups(initialGroups, {
  pendingByKey: { "dir-b::b1": true },
  authoritativePending: true,
  makeKey: (rootId, key) => `${rootId}::${key}`,
});
const dirA = authoritativeGroups.find((g) => g.rootId === "dir-a");
const dirB = authoritativeGroups.find((g) => g.rootId === "dir-b");
assert.equal(dirA?.sessions[0]?.pending, false);
assert.equal(dirB?.sessions[0]?.pending, true);
