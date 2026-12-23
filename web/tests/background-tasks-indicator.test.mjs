import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const app = readFileSync(new URL("../src/App.tsx", import.meta.url), "utf8");
assert.match(
  app,
  /case "session\.background_tasks\.updated":/,
  "App should handle live session.background_tasks.updated events",
);
assert.match(
  app,
  /case "session\.tool_call\.updated":/,
  "App should handle out-of-band session.tool_call.updated events",
);
assert.match(
  app,
  /last\.persisted !== true &&\s*!\(typeof \(last as any\)\.seq === "number" && \(last as any\)\.seq > 0\)/,
  "out-of-turn assistant chunks must not merge into a previously persisted assistant exchange",
);

const list = readFileSync(
  new URL("../src/components/SessionList.tsx", import.meta.url),
  "utf8",
);
assert.match(
  list,
  /data-mindfs-session-background="1"/,
  "SessionList should render a distinct background-running indicator",
);

const header = readFileSync(
  new URL("../src/components/SessionHeader.tsx", import.meta.url),
  "utf8",
);
assert.match(
  header,
  /data-mindfs-header-background="1"/,
  "SessionHeader should render a background-running badge",
);

const viewer = readFileSync(
  new URL("../src/components/SessionViewer.tsx", import.meta.url),
  "utf8",
);
assert.match(
  viewer,
  /data-mindfs-background-running="1"/,
  "SessionViewer should render a bottom background-running notice",
);
assert.match(
  viewer,
  /data-mindfs-background-task="1"/,
  "SessionViewer should render each background task as a locatable row",
);
assert.match(
  viewer,
  /data-mindfs-background-toggle="1"/,
  "SessionViewer should render an expand toggle for multiple background tasks",
);
assert.match(
  viewer,
  /data-mindfs-located-call=/,
  "SessionViewer should highlight the located background task card",
);
assert.match(
  viewer,
  /data-mindfs-background-task-type=/,
  "SessionViewer should label background tasks with their type (e.g. subagent)",
);
assert.match(
  viewer,
  /onOpenSubagentBackgroundTask/,
  "SessionViewer should open the subagent session for subagent-owned background tasks",
);
assert.match(
  viewer,
  /reconciledToolCalls/,
  "SessionViewer should reconcile stale running tool cards against the server",
);
assert.match(
  app,
  /baseSession: cachedBeforeSync/,
  "restoreActiveSession must sync from the in-memory session base so silent tool updates are not reverted",
);

for (const locale of ["zh-CN", "en-US"]) {
  const source = readFileSync(
    new URL(`../src/i18n/locales/${locale}.ts`, import.meta.url),
    "utf8",
  );
  assert.match(source, /"sessionList\.backgroundRunning":/);
  assert.match(source, /"sessionList\.backgroundRunningCount":/);
  assert.match(source, /"session\.backgroundRunning":/);
  assert.match(source, /"session\.backgroundRunningDetail":/);
  assert.match(source, /"session\.backgroundTaskLocate":/);
  assert.match(source, /"session\.backgroundTasksExpand":/);
  assert.match(source, /"session\.backgroundTasksCollapse":/);
}

console.log("background tasks indicator guard passed");
