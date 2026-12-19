import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { after, before, test } from "node:test";
import { createServer } from "vite";

let server;
let mod;

before(async () => {
  server = await createServer({
    root: fileURLToPath(new URL("../", import.meta.url)),
    server: { middlewareMode: true },
    appType: "custom",
    logLevel: "error",
  });
  mod = await server.ssrLoadModule("/src/components/sessionTurns.ts");
});

after(async () => {
  await server?.close();
});

test("turn renderKeys stay identical across live streaming and persisted completion re-sync", () => {
  // Live streaming: transient role:"thought" and role:"tool" exchanges shift
  // exchange indices compared to the persisted exchange_aux layout.
  const liveTimeline = [
    { id: "user:0:ts::a", type: "user_text", content: "hi", seq: 1, persisted: true },
    { id: "assistant:1:0", type: "assistant_text", content: "hello", seq: 2, persisted: true },
    { id: "user:2:ts::b", type: "user_text", content: "run check", pendingAck: false, seq: 3, persisted: false },
    { id: "thought:3:th-1", type: "thought", content: "thinking", thoughtId: "th-1" },
    { id: "tool:4:call-1", type: "tool", toolCall: { callId: "call-1", kind: "read", status: "running" } },
    { id: "assistant:5:0", type: "assistant_text", content: "done", seq: 4, persisted: false },
  ];
  const persistedTimeline = [
    { id: "user:0:ts::a", type: "user_text", content: "hi", seq: 1, persisted: true },
    { id: "assistant:1:0", type: "assistant_text", content: "hello", seq: 2, persisted: true },
    { id: "user:2:ts::b", type: "user_text", content: "run check", seq: 3, persisted: true },
    { id: "thought:3:th-1", type: "thought", content: "thinking", thoughtId: "th-1" },
    { id: "tool:3:call-1", type: "tool", toolCall: { callId: "call-1", kind: "read", status: "complete" } },
    { id: "assistant:3:2", type: "assistant_text", content: "done", seq: 4, persisted: true },
  ];

  const liveModel = mod.buildTurnTimeline(liveTimeline);
  const persistedModel = mod.buildTurnTimeline(persistedTimeline);

  assert.deepEqual(
    liveModel.entries.map((entry) => entry.renderKey),
    persistedModel.entries.map((entry) => entry.renderKey),
  );
});

test("duplicate callIds across turns receive distinct renderKeys", () => {
  const timeline = [
    { id: "u1", type: "user_text", content: "turn 1", seq: 1 },
    { id: "t1", type: "tool", toolCall: { callId: "dup-call", kind: "execute", status: "running" } },
    { id: "u2", type: "user_text", content: "turn 2", seq: 3 },
    { id: "t2", type: "tool", toolCall: { callId: "dup-call", kind: "execute", status: "complete" } },
  ];
  const model = mod.buildTurnTimeline(timeline);
  const toolKeys = model.entries
    .filter((entry) => entry.item.type === "tool")
    .map((entry) => entry.renderKey);
  assert.equal(toolKeys.length, 2);
  assert.notEqual(toolKeys[0], toolKeys[1]);
});

test("windowing bounds long sessions and snaps cleanly to turn boundaries", () => {
  const timeline = [];
  for (let i = 0; i < 100; i += 1) {
    timeline.push({ id: `u-${i}`, type: "user_text", content: `Q ${i}`, seq: i * 2 + 1 });
    timeline.push({ id: `a-${i}`, type: "assistant_text", content: `A ${i}`, seq: i * 2 + 2 });
  }
  const model = mod.buildTurnTimeline(timeline);
  const tail = mod.computeTailWindow(model.turns, timeline.length);
  assert.equal(tail.end, 200);
  assert.equal(tail.attachedToTail, true);
  assert.ok(tail.end - tail.start >= 80 && tail.end - tail.start <= 120);
  assert.equal(timeline[tail.start].type, "user_text");

  const earlierStart = mod.computeEarlierWindowStart(model.turns, tail.start);
  assert.ok(earlierStart < tail.start);
  assert.equal(timeline[earlierStart].type, "user_text");

  const jump = mod.computeJumpWindow(model.turns, 4, timeline.length);
  assert.equal(jump.attachedToTail, false);
  assert.ok(jump.start <= 4 && jump.end > 4);
  assert.ok(jump.end < timeline.length);

  const newer = mod.computeNewerWindowEnd(model.turns, jump.end, timeline.length);
  assert.ok(newer.end > jump.end);
});
