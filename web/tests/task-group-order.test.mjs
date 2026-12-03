import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import test from "node:test";
import ts from "typescript";
import vm from "node:vm";

const sourcePath = path.resolve("src/services/taskGroupOrder.ts");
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

const { selectSessionTaskGroups } = sandbox.exports;

function makeGroup(id, sessionKey, createdAt, updatedAt = createdAt) {
  return {
    id,
    root_id: "root-1",
    session_key: sessionKey,
    title: id,
    project_context: "",
    published: true,
    plan_version: 1,
    status: "active",
    block_reason: "",
    ...(createdAt !== undefined ? { created_at: createdAt } : {}),
    updated_at: updatedAt,
  };
}

test("selectSessionTaskGroups filters by session and places latest created group first", () => {
  const input = [
    makeGroup("g-old", "session-1", "2026-12-03T10:00:00Z", "2026-12-03T10:20:00Z"),
    makeGroup("g-other", "session-2", "2026-12-03T10:30:00Z"),
    makeGroup("g-mid", "session-1", "2026-12-03T10:05:00Z", "2026-12-03T10:06:00Z"),
    makeGroup("g-new", "session-1", "2026-12-03T10:10:00Z", "2026-12-03T10:10:00Z"),
  ];
  const before = input.map((item) => item.id);

  const ordered = selectSessionTaskGroups(input, "session-1");

  assert.deepEqual(
    ordered.map((item) => item.id),
    ["g-new", "g-mid", "g-old"],
  );
  assert.deepEqual(
    input.map((item) => item.id),
    before,
    "input array must not be mutated",
  );
});

test("selectSessionTaskGroups handles whole seconds and RFC3339Nano sub-millisecond timestamps", () => {
  const input = [
    makeGroup("g-whole", "session-1", "2026-12-03T10:00:00Z"),
    makeGroup("g-frac", "session-1", "2026-12-03T10:00:00.1Z"),
    makeGroup("g-nano-1", "session-1", "2026-12-03T10:00:00.100001Z"),
    makeGroup("g-nano-2", "session-1", "2026-12-03T10:00:00.100002Z"),
  ];

  const ordered = selectSessionTaskGroups(input, "session-1");

  assert.deepEqual(
    ordered.map((item) => item.id),
    ["g-nano-2", "g-nano-1", "g-frac", "g-whole"],
  );
});

test("selectSessionTaskGroups falls back to updated_at and reverse API order when timestamps are missing or tied", () => {
  const withoutCreatedAt = [
    makeGroup("g-1", "session-1", undefined, "2026-12-03T10:00:00Z"),
    makeGroup("g-2", "session-1", undefined, "2026-12-03T10:05:00Z"),
  ];
  assert.deepEqual(
    selectSessionTaskGroups(withoutCreatedAt, "session-1").map((item) => item.id),
    ["g-2", "g-1"],
  );

  const tiedTimestamps = [
    makeGroup("g-first", "session-1", "2026-12-03T10:00:00Z", "2026-12-03T10:00:00Z"),
    makeGroup("g-second", "session-1", "2026-12-03T10:00:00Z", "2026-12-03T10:00:00Z"),
  ];
  assert.deepEqual(
    selectSessionTaskGroups(tiedTimestamps, "session-1").map((item) => item.id),
    ["g-second", "g-first"],
  );
});
