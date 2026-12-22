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

for (const locale of ["zh-CN", "en-US"]) {
  const source = readFileSync(
    new URL(`../src/i18n/locales/${locale}.ts`, import.meta.url),
    "utf8",
  );
  assert.match(source, /"sessionList\.backgroundRunning":/);
  assert.match(source, /"sessionList\.backgroundRunningCount":/);
  assert.match(source, /"session\.backgroundRunning":/);
  assert.match(source, /"session\.backgroundRunningDetail":/);
}

console.log("background tasks indicator guard passed");
