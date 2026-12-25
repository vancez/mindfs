import assert from "node:assert/strict";
import fs from "node:fs";
import { fileURLToPath } from "node:url";
import { after, before, test } from "node:test";
import { createServer } from "vite";

const webRoot = fileURLToPath(new URL("../", import.meta.url));
const readSrc = (rel) =>
  fs.readFileSync(fileURLToPath(new URL(`../src/${rel}`, import.meta.url)), "utf8");

let server;
let steerMod;
let btwMod;
let streamMod;
let turnsMod;
let searchMod;

before(async () => {
  server = await createServer({
    root: webRoot,
    server: { middlewareMode: true },
    appType: "custom",
    logLevel: "error",
  });
  steerMod = await server.ssrLoadModule("/src/services/steer.ts");
  btwMod = await server.ssrLoadModule("/src/services/btw.ts");
  streamMod = await server.ssrLoadModule("/src/hooks/useSessionStream.ts");
  turnsMod = await server.ssrLoadModule("/src/components/sessionTurns.ts");
  searchMod = await server.ssrLoadModule("/src/components/sessionSearch.ts");
});

after(async () => {
  await server?.close();
});

test("resolveSupportsSteer honors server session/agent capabilities and disables command mode", () => {
  assert.equal(
    steerMod.resolveSupportsSteer({
      mode: "chat",
      agent: { name: "claude", supports_steer: true },
      session: { type: "chat" },
    }),
    true,
  );
  assert.equal(
    steerMod.resolveSupportsSteer({
      mode: "chat",
      agent: { name: "codex", supports_steer: true },
      session: { type: "chat", supports_steer: true },
    }),
    true,
  );
  // Runtime session downgrade (e.g. old Claude CLI without msg_lifecycle_v1) overrides agent capability.
  assert.equal(
    steerMod.resolveSupportsSteer({
      mode: "chat",
      agent: { name: "claude", supports_steer: true },
      session: { type: "chat", supports_steer: false },
    }),
    false,
  );
  // ACP reports supports_steer=false.
  assert.equal(
    steerMod.resolveSupportsSteer({
      mode: "chat",
      agent: { name: "acp-agent", protocol: "acp", supports_steer: false },
      session: { type: "chat", supports_steer: false },
    }),
    false,
  );
  // Command mode always disables steer.
  assert.equal(
    steerMod.resolveSupportsSteer({
      mode: "command",
      agent: { name: "claude", supports_steer: true },
      session: { type: "chat", supports_steer: true },
    }),
    false,
  );
});

test("resolveEmptyEnterAction branches cleanly for steer-capable vs non-steer agents and guards", () => {
  // Steer-capable + busy + empty draft + queued messages -> steer queue head (no interrupt).
  assert.equal(
    steerMod.resolveEmptyEnterAction({
      hasDraft: false,
      isPending: true,
      hasSessionKey: true,
      supportsSteer: true,
      queuedCount: 2,
    }),
    "steer_queue_head",
  );
  // Steer-capable + busy + empty draft + no queued messages -> safe no-op (never cancels).
  assert.equal(
    steerMod.resolveEmptyEnterAction({
      hasDraft: false,
      isPending: true,
      hasSessionKey: true,
      supportsSteer: true,
      queuedCount: 0,
    }),
    "noop",
  );
  // Non-steer (e.g. ACP) + busy + empty draft -> existing cancel/interrupt.
  assert.equal(
    steerMod.resolveEmptyEnterAction({
      hasDraft: false,
      isPending: true,
      hasSessionKey: true,
      supportsSteer: false,
      queuedCount: 0,
    }),
    "cancel",
  );
  assert.equal(
    steerMod.resolveEmptyEnterAction({
      hasDraft: false,
      isPending: true,
      hasSessionKey: true,
      supportsSteer: false,
      queuedCount: 3,
    }),
    "cancel",
  );
  // Guards: non-empty input, idle, IME composing, Shift+Enter, candidates open, /btw mode, no session.
  for (const overrides of [
    { hasDraft: true },
    { isPending: false },
    { isComposing: true },
    { shiftKey: true },
    { hasCandidates: true },
    { isBTWMode: true },
    { hasSessionKey: false },
  ]) {
    assert.equal(
      steerMod.resolveEmptyEnterAction({
        hasDraft: false,
        isPending: true,
        hasSessionKey: true,
        supportsSteer: true,
        queuedCount: 1,
        ...overrides,
      }),
      "none",
      `expected 'none' for ${JSON.stringify(overrides)}`,
    );
  }
});

test("resolveQueueActionMode maps steer capability to queue action semantics", () => {
  assert.equal(steerMod.resolveQueueActionMode(true), "steer");
  assert.equal(steerMod.resolveQueueActionMode(false), "interrupt");
});

test("optimistic steer exchange lifecycle handles append, confirm, withdraw, and turn-end cleanup", () => {
  const initial = [
    { role: "user", content: "Start task", seq: 1 },
    { role: "assistant", content: "Working on step 1...", seq: 2 },
  ];

  // Append pending steer
  const withPending = steerMod.appendPendingSteerExchange(initial, {
    id: "pending-steer-1",
    content: "Actually use TypeScript",
    timestamp: "2026-01-01T00:00:01Z",
    queueId: "q-1",
    requestId: "req-1",
  });
  assert.equal(withPending.length, 3);
  assert.equal(withPending[2].role, "steer_user");
  assert.equal(withPending[2].steerUser.status, "pending");

  // Withdraw before server confirmation removes it cleanly
  const withdrawn = steerMod.removePendingSteerExchange(withPending, {
    requestId: "req-1",
  });
  assert.equal(withdrawn.length, 2);

  // Confirm replaces pending steer in place with server id/line/status=sent
  const confirmed = steerMod.confirmSteerExchange(
    withPending,
    {
      id: "srv-steer-1",
      content: "Actually use TypeScript",
      status: "sent",
      timestamp: "2026-01-01T00:00:02Z",
      seq: 2,
      line: 1,
    },
    "req-1",
  );
  assert.equal(confirmed.length, 3);
  assert.equal(confirmed[2].steerUser.id, "srv-steer-1");
  assert.equal(confirmed[2].steerUser.status, "sent");
  assert.equal(confirmed[2].steerUser.line, 1);

  // Duplicate stream/accept confirmation with same server id is idempotent
  const deduped = steerMod.confirmSteerExchange(confirmed, {
    id: "srv-steer-1",
    content: "Actually use TypeScript",
    status: "sent",
    timestamp: "2026-01-01T00:00:02Z",
    seq: 2,
    line: 1,
  });
  assert.equal(deduped.length, 3);

  // Clearing allPending on session.done keeps confirmed steers and drops only unconfirmed ones
  const withSecondPending = steerMod.appendPendingSteerExchange(confirmed, {
    id: "pending-steer-2",
    content: "Never confirmed",
    timestamp: "2026-01-01T00:00:03Z",
    requestId: "req-2",
  });
  const afterDone = steerMod.removePendingSteerExchange(withSecondPending, {
    allPending: true,
  });
  assert.equal(afterDone.length, 3);
  assert.equal(afterDone[2].steerUser.id, "srv-steer-1");
});

test("buildBaseTimeline & buildTurnTimeline include steer_user ordered by aux.line in jump list with stable renderKeys", () => {
  // Persisted session with steer_user aux inserted at line 1 inside assistant reply
  const persistedExchanges = [
    { seq: 1, role: "user", content: "Initial question", timestamp: "2026-01-01T00:00:00Z" },
    {
      seq: 2,
      role: "assistant",
      content: "Part one line\nPart two line after steer",
      timestamp: "2026-01-01T00:00:05Z",
    },
    { seq: 3, role: "user", content: "Second turn", timestamp: "2026-01-01T00:00:10Z" },
    { seq: 4, role: "assistant", content: "Second reply", timestamp: "2026-01-01T00:00:12Z" },
  ];
  const persistedAux = {
    "2": [
      {
        seq: 2,
        line: 1,
        steer_user: {
          id: "steer-abc",
          content: "Please also cover edge cases",
          status: "sent",
          timestamp: "2026-01-01T00:00:02Z",
        },
      },
    ],
  };

  const persistedTimeline = streamMod.buildBaseTimeline(persistedExchanges, persistedAux);
  assert.deepEqual(
    persistedTimeline.map((item) => item.type),
    ["user_text", "assistant_text", "steer_user", "assistant_text", "user_text", "assistant_text"],
  );
  assert.equal(persistedTimeline[1].content, "Part one line");
  assert.equal(persistedTimeline[2].content, "Please also cover edge cases");
  assert.equal(persistedTimeline[2].status, "sent");
  assert.equal(persistedTimeline[3].content, "Part two line after steer");

  // Turn model includes steer_user in userIndices without creating an extra turn
  const persistedModel = turnsMod.buildTurnTimeline(persistedTimeline);
  assert.equal(persistedModel.turns.length, 2);
  assert.equal(persistedModel.userIndices.length, 3);
  assert.deepEqual(persistedModel.userIndices, [0, 2, 4]);
  assert.equal(persistedModel.entries[0].userIndex, 1);
  assert.equal(persistedModel.entries[2].userIndex, 2);
  assert.equal(persistedModel.entries[4].userIndex, 3);

  // Live streaming representation produces the same renderKey for the steer_user item
  const liveExchanges = [
    { seq: 1, role: "user", content: "Initial question", timestamp: "2026-01-01T00:00:00Z" },
    { role: "assistant", content: "Part one line", timestamp: "2026-01-01T00:00:01Z" },
    {
      role: "steer_user",
      content: "Please also cover edge cases",
      timestamp: "2026-01-01T00:00:02Z",
      steerUser: {
        id: "steer-abc",
        content: "Please also cover edge cases",
        status: "sent",
        timestamp: "2026-01-01T00:00:02Z",
      },
    },
    { role: "assistant", content: "Part two line after steer", timestamp: "2026-01-01T00:00:05Z" },
  ];
  const liveTimeline = streamMod.buildBaseTimeline(liveExchanges, {});
  const liveModel = turnsMod.buildTurnTimeline(liveTimeline);
  const liveSteerEntry = liveModel.entries.find((e) => e.item.type === "steer_user");
  const persistedSteerEntry = persistedModel.entries.find((e) => e.item.type === "steer_user");
  assert.ok(liveSteerEntry && persistedSteerEntry);
  assert.equal(liveSteerEntry.renderKey, persistedSteerEntry.renderKey);

  // Session search indexes steer_user content
  const fields = searchMod.collectSessionSearchFields(persistedTimeline[2]);
  assert.equal(fields.length, 1);
  assert.equal(fields[0].text, "Please also cover edge cases");
});

test("BTW helpers parse source JSON, command syntax, agent support, and anchor grouping", () => {
  const btwSourceJson = JSON.stringify({
    type: "btw",
    session_key: "parent-1",
    agent: "claude",
    anchor: { seq: 4, agent_turn_index: 1, quote: "quoted snippet" },
  });
  const parsed = btwMod.parseBTWSource(btwSourceJson);
  assert.equal(parsed?.type, "btw");
  assert.equal(parsed?.anchor?.seq, 4);
  assert.equal(parsed?.anchor?.quote, "quoted snippet");

  assert.equal(btwMod.isBTWSession({ source: btwSourceJson }), true);
  assert.equal(btwMod.isBTWSession({ source_type: "btw" }), true);
  assert.equal(btwMod.isBTWSession({ source: JSON.stringify({ type: "fork" }) }), false);
  assert.equal(btwMod.isBTWSession({ source_type: "subagent" }), false);

  assert.equal(btwMod.isBTWAgentSupported("claude"), true);
  assert.equal(btwMod.isBTWAgentSupported("codex"), true);
  assert.equal(btwMod.isBTWAgentSupported("antigravity"), true);
  assert.equal(btwMod.isBTWAgentSupported("acp-custom", "acp"), false);
  assert.equal(btwMod.isBTWAgentSupported(""), false);

  assert.deepEqual(btwMod.parseBTWCommand("/btw"), { isBTW: true, question: "" });
  assert.deepEqual(btwMod.parseBTWCommand("/btw what does foo() do?"), {
    isBTW: true,
    question: "what does foo() do?",
  });
  assert.deepEqual(btwMod.parseBTWCommand("/btwx not btw"), { isBTW: false, question: "" });
  assert.deepEqual(btwMod.parseBTWCommand("normal message"), { isBTW: false, question: "" });

  assert.equal(btwMod.buildBTWCandidate("bt", "Side question")?.value, "/btw");
  assert.equal(btwMod.buildBTWCandidate("xyz", "Side question"), null);

  // Anchor grouping maps multi-segment assistant seq to its last segment and falls back cleanly
  const timeline = [
    { type: "user_text", seq: 1, persisted: true },
    { type: "assistant_text", seq: 2, persisted: true },
    { type: "steer_user", seq: 2, persisted: true },
    { type: "assistant_text", seq: 2, persisted: true },
    { type: "user_text", seq: 3, persisted: true },
    { type: "assistant_text", seq: 4, persisted: true },
  ];
  const btwItems = [
    {
      session: { key: "btw-a", source: JSON.stringify({ type: "btw", anchor: { seq: 2 } }) },
      pending: false,
      exchange_count: 2,
      last_question: "Q1",
      last_answer: "A1",
    },
    {
      session: { key: "btw-b", source: JSON.stringify({ type: "btw", anchor: { seq: 99 } }) },
      pending: true,
      exchange_count: 1,
      last_question: "Q2",
      last_answer: "",
    },
  ];
  const grouped = btwMod.groupBTWItemsByAnchor(btwItems, timeline);
  assert.equal(grouped.get(3)?.[0]?.session.key, "btw-a");
  assert.equal(grouped.get(5)?.[0]?.session.key, "btw-b");
});

test("UI regression checks: no interrupt button on steer-capable agents, jump list & BTW badges wired", () => {
  const actionBarSrc = readSrc("components/ActionBar.tsx");
  const sessionViewerSrc = readSrc("components/SessionViewer.tsx");
  const sessionListSrc = readSrc("components/SessionList.tsx");

  // ActionBar hides stop button & Escape cancel when supportsSteer is true
  assert.match(actionBarSrc, /const showCancel = !supportsSteer &&/);
  assert.match(actionBarSrc, /if \(isMobile \|\| !showCancel\)/);
  assert.match(actionBarSrc, /action\.queueSteerNow/);
  assert.match(actionBarSrc, /data-queue-action=\{queueActionMode\}/);
  assert.match(actionBarSrc, /data-btw-mode-pill="1"/);

  // SessionViewer jump list includes steer_user and renders steer bubble with withdraw for pending
  assert.match(sessionViewerSrc, /item\.type === "user_text" \|\| item\.type === "steer_user"/);
  assert.match(sessionViewerSrc, /data-steer-user="1"/);
  assert.match(sessionViewerSrc, /data-steer-withdraw="1"/);
  assert.match(sessionViewerSrc, /data-btw-anchor-action="1"/);

  // SessionList renders BTW badge and disables detach while BTW is pending
  assert.match(sessionListSrc, /data-session-btw-badge="1"/);
  assert.match(sessionListSrc, /disabled=\{isBTWSess && !!session\.pending\}/);
});
