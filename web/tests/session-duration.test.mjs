import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import ts from "typescript";
import vm from "node:vm";

const sourcePath = path.resolve("src/services/sessionDuration.ts");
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

const { formatSessionDuration, formatBlockDurationMs } = sandbox.exports;

assert.equal(
  formatSessionDuration("2026-07-29T10:00:00.000Z", "2026-07-29T10:00:33.000Z"),
  "(33s)",
);
assert.equal(
  formatSessionDuration("2026-07-29T10:00:00.000Z", "2026-07-29T10:01:39.000Z"),
  "(99s)",
);
assert.equal(
  formatSessionDuration("2026-07-29T10:00:00.000Z", "2026-07-29T10:01:40.000Z"),
  "(100s)",
);
assert.equal(
  formatSessionDuration("2026-07-29T10:00:00.000Z", "2026-07-29T10:01:41.000Z"),
  "(1m)",
);
assert.equal(
  formatSessionDuration("2026-07-29T10:00:00.000Z", "2026-07-29T10:11:59.000Z"),
  "(11m)",
);
assert.equal(formatSessionDuration("", "2026-07-29T10:00:33.000Z"), "");
assert.equal(formatSessionDuration("bad", "2026-07-29T10:00:33.000Z"), "");
assert.equal(
  formatSessionDuration("2026-07-29T10:00:33.000Z", "2026-07-29T10:00:00.000Z"),
  "",
);
assert.equal(
  formatSessionDuration("2026-07-29T10:00:00.000Z", "2026-07-29T10:00:00.999Z"),
  "",
);

assert.equal(
  formatSessionDuration("2026-07-29T10:02:00.000Z", "2026-07-29T10:02:45.000Z"),
  "(45s)",
);

// Block durations: only show strictly > 1s.
assert.equal(formatBlockDurationMs(undefined), "");
assert.equal(formatBlockDurationMs(0), "");
assert.equal(formatBlockDurationMs(999), "");
assert.equal(formatBlockDurationMs(1000), "");
assert.equal(formatBlockDurationMs(1001), "1.0s");
assert.equal(formatBlockDurationMs(1250), "1.3s");
assert.equal(formatBlockDurationMs(12400), "12.4s");
assert.equal(formatBlockDurationMs(60000), "1m");
assert.equal(formatBlockDurationMs(65400), "1m 5s");
assert.equal(formatBlockDurationMs(59990), "60.0s");
assert.equal(formatBlockDurationMs(119600), "2m");

// Live mode ticks whole seconds and also hides <= 1s.
assert.equal(formatBlockDurationMs(999, { live: true }), "");
assert.equal(formatBlockDurationMs(1000, { live: true }), "");
assert.equal(formatBlockDurationMs(1001, { live: true }), "1s");
assert.equal(formatBlockDurationMs(4999, { live: true }), "4s");
assert.equal(formatBlockDurationMs(60000, { live: true }), "1m");
assert.equal(formatBlockDurationMs(65999, { live: true }), "1m 5s");
