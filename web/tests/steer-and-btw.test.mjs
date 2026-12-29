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
let overlayLayoutMod;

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
  overlayLayoutMod = await server.ssrLoadModule("/src/services/overlayLayout.ts");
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
  // Non-steer (e.g. ACP) + busy + empty draft: never interrupts without queued messages;
  // when queued messages exist, sends/interrupts head queued message.
  assert.equal(
    steerMod.resolveEmptyEnterAction({
      hasDraft: false,
      isPending: true,
      hasSessionKey: true,
      supportsSteer: false,
      queuedCount: 0,
    }),
    "noop",
  );
  assert.equal(
    steerMod.resolveEmptyEnterAction({
      hasDraft: false,
      isPending: true,
      hasSessionKey: true,
      supportsSteer: false,
      queuedCount: 3,
    }),
    "send_queue_head",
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

test("prependQueuedMessagesToDraft prepends queued messages with newlines and avoids trailing newline on empty draft", () => {
  assert.equal(steerMod.prependQueuedMessagesToDraft(["first"], ""), "first");
  assert.equal(steerMod.prependQueuedMessagesToDraft(["first", "second"], ""), "first\nsecond");
  assert.equal(steerMod.prependQueuedMessagesToDraft(["first", "second"], "   "), "first\nsecond");
  assert.equal(steerMod.prependQueuedMessagesToDraft(["first"], "draft"), "first\ndraft");
  assert.equal(
    steerMod.prependQueuedMessagesToDraft(["first", "second"], "draft line"),
    "first\nsecond\ndraft line",
  );
  assert.equal(steerMod.prependQueuedMessagesToDraft([], "draft"), "draft");
  assert.equal(steerMod.prependQueuedMessagesToDraft([], ""), "");
});

test("resolveEscapeAction preserves single-press priority and forcefully interrupts on double-press", () => {
  // Single press priority: queue edit -> candidates -> BTW -> restore queue -> arm double-escape
  assert.deepEqual(
    steerMod.resolveEscapeAction({
      isDoublePress: false,
      canCancelSession: true,
      isEditingQueue: true,
      hasCandidates: true,
      isBTWMode: true,
      hasQueuedMessages: true,
    }),
    { kind: "cancel_queue_edit", recordTimestamp: true },
  );
  assert.deepEqual(
    steerMod.resolveEscapeAction({
      isDoublePress: false,
      canCancelSession: true,
      isEditingQueue: false,
      hasCandidates: true,
      isBTWMode: true,
      hasQueuedMessages: true,
    }),
    { kind: "close_candidates", recordTimestamp: true },
  );
  assert.deepEqual(
    steerMod.resolveEscapeAction({
      isDoublePress: false,
      canCancelSession: true,
      isEditingQueue: false,
      hasCandidates: false,
      isBTWMode: true,
      hasQueuedMessages: true,
    }),
    { kind: "exit_btw", recordTimestamp: true },
  );
  assert.deepEqual(
    steerMod.resolveEscapeAction({
      isDoublePress: false,
      canCancelSession: true,
      isEditingQueue: false,
      hasCandidates: false,
      isBTWMode: false,
      hasQueuedMessages: true,
    }),
    { kind: "restore_queue", recordTimestamp: true },
  );
  assert.deepEqual(
    steerMod.resolveEscapeAction({
      isDoublePress: false,
      canCancelSession: true,
      isEditingQueue: false,
      hasCandidates: false,
      isBTWMode: false,
      hasQueuedMessages: false,
    }),
    { kind: "arm_double_escape", recordTimestamp: true },
  );

  // Double press while session is pending interrupts everything including BTW mode and remaining queue
  assert.deepEqual(
    steerMod.resolveEscapeAction({
      isDoublePress: true,
      canCancelSession: true,
      isEditingQueue: false,
      hasCandidates: false,
      isBTWMode: true,
      hasQueuedMessages: true,
    }),
    {
      kind: "interrupt",
      cancelQueueEdit: false,
      closeCandidates: false,
      exitBTW: true,
      restoreQueue: true,
      recordTimestamp: false,
    },
  );
  assert.deepEqual(
    steerMod.resolveEscapeAction({
      isDoublePress: true,
      canCancelSession: true,
      isEditingQueue: false,
      hasCandidates: false,
      isBTWMode: false,
      hasQueuedMessages: false,
    }),
    {
      kind: "interrupt",
      cancelQueueEdit: false,
      closeCandidates: false,
      exitBTW: false,
      restoreQueue: false,
      recordTimestamp: false,
    },
  );

  // Double press when session cannot be cancelled falls back to normal single-press handling
  assert.deepEqual(
    steerMod.resolveEscapeAction({
      isDoublePress: true,
      canCancelSession: false,
      isEditingQueue: false,
      hasCandidates: false,
      isBTWMode: true,
      hasQueuedMessages: true,
    }),
    { kind: "exit_btw", recordTimestamp: true },
  );
});

test("resolveQueueActionMode maps steer capability and pending state to queue action semantics", () => {
  assert.equal(steerMod.resolveQueueActionMode(true), "steer");
  assert.equal(steerMod.resolveQueueActionMode(true, true), "steer");
  assert.equal(steerMod.resolveQueueActionMode(true, false), "interrupt");
  assert.equal(steerMod.resolveQueueActionMode(false), "interrupt");
  assert.equal(steerMod.resolveQueueActionMode(false, true), "interrupt");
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

  // Confirm matches pending steer by queueId when server uses queue item ID as steer.id
  const withQueuePending = steerMod.appendPendingSteerExchange(initial, {
    id: "queue-send-now-9",
    content: "Queued steer item",
    timestamp: "2026-01-01T00:00:01Z",
    queueId: "q-item-42",
    requestId: "queue-send-now-9",
  });
  const confirmedByQueueId = steerMod.confirmSteerExchange(withQueuePending, {
    id: "q-item-42",
    content: "Queued steer item (slightly normalized)",
    status: "sent",
    timestamp: "2026-01-01T00:00:02Z",
    seq: 2,
    line: 2,
  });
  assert.equal(confirmedByQueueId.length, 3);
  assert.equal(confirmedByQueueId[2].steerUser.id, "q-item-42");
  assert.equal(confirmedByQueueId[2].steerUser.status, "sent");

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
  assert.equal(btwMod.isBTWAgentSupported("custom-claude", "claude-sdk"), true);
  assert.equal(btwMod.isBTWAgentSupported("custom-codex", "codex-sdk"), true);
  assert.equal(btwMod.isBTWAgentSupported("custom-ag", "antigravity-rpc"), true);
  assert.equal(btwMod.isBTWAgentSupported("acp-custom", "acp"), false);
  assert.equal(btwMod.isBTWAgentSupported("claude", "acp"), false);
  assert.equal(btwMod.isBTWAgentSupported("unknown", "custom-proto"), false);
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

test("BTW cache merge and user_message dedup prevent duplicate bubbles and streaming clobber", () => {
  // Go RFC3339Nano vs JS ISO ms timestamps within 15s dedup cleanly for BTW sessions
  const existing = [
    {
      role: "user",
      content: "Explain this regex",
      timestamp: "2026-12-25T06:00:00.123Z",
    },
  ];
  assert.equal(
    btwMod.findDuplicateUserExchangeIndex(
      existing,
      {
        role: "user",
        content: "Explain this regex",
        timestamp: "2026-12-25T06:00:00.456789123Z",
      },
      { isBTW: true },
    ),
    0,
  );
  // Non-BTW without pending_ack requires exact match
  assert.equal(
    btwMod.findDuplicateUserExchangeIndex(
      existing,
      {
        role: "user",
        content: "Explain this regex",
        timestamp: "2026-12-25T06:00:00.456789123Z",
      },
      { isBTW: false },
    ),
    -1,
  );

  // tailOrPendingOnly prevents suppressing a repeated follow-up within 15s after an assistant reply
  const completedTurn = [
    {
      role: "user",
      content: "Explain this regex",
      timestamp: "2026-12-25T06:00:00.123Z",
      pending_ack: false,
    },
    {
      role: "assistant",
      content: "It matches ISO dates.",
      timestamp: "2026-12-25T06:00:01.000Z",
    },
  ];
  assert.equal(
    btwMod.findDuplicateUserExchangeIndex(
      completedTurn,
      {
        role: "user",
        content: "Explain this regex",
        timestamp: "2026-12-25T06:00:03.000Z",
        pending_ack: true,
      },
      { isBTW: true, tailOrPendingOnly: true },
    ),
    -1,
  );
  // Still deduplicates if the matching user exchange is at the tail (already echoed via WS)
  assert.equal(
    btwMod.findDuplicateUserExchangeIndex(
      [
        ...completedTurn,
        {
          role: "user",
          content: "Explain this regex",
          timestamp: "2026-12-25T06:00:03.100Z",
          pending_ack: false,
        },
      ],
      {
        role: "user",
        content: "Explain this regex",
        timestamp: "2026-12-25T06:00:03.000Z",
        pending_ack: true,
      },
      { isBTW: true, tailOrPendingOnly: true },
    ),
    2,
  );
  // Incoming session.user_message for a repeated BTW question within 15s must not overwrite
  // an earlier persisted user exchange, while still matching a pending_ack tail bubble
  assert.equal(
    btwMod.findDuplicateUserExchangeIndex(
      completedTurn,
      {
        role: "user",
        seq: 3,
        content: "Explain this regex",
        timestamp: "2026-12-25T06:00:04.123456789Z",
      },
      { isBTW: true, tailOrPendingOnly: true },
    ),
    -1,
  );
  assert.equal(
    btwMod.findDuplicateUserExchangeIndex(
      [
        ...completedTurn,
        {
          role: "user",
          content: "Explain this regex",
          timestamp: "2026-12-25T06:00:04.000Z",
          pending_ack: true,
        },
      ],
      {
        role: "user",
        seq: 3,
        content: "Explain this regex",
        timestamp: "2026-12-25T06:00:04.123456789Z",
      },
      { isBTW: true, tailOrPendingOnly: true },
    ),
    2,
  );

  // Race: session.user_message + streaming assistant chunk arrive before createBTWSession resolves
  const alreadyStreamed = {
    key: "btw-1",
    root_id: "r1",
    type: "chat",
    name: "Explain",
    created_at: "2026-12-25T06:00:00.100Z",
    updated_at: "2026-12-25T06:00:01.000Z",
    pending: true,
    exchanges: [
      { role: "user", content: "Explain this regex", timestamp: "2026-12-25T06:00:00.150Z" },
      { role: "assistant", content: "It matches ISO dates...", timestamp: "2026-12-25T06:00:01.000Z" },
    ],
  };
  const merged = btwMod.mergeBTWCreatedSession(
    alreadyStreamed,
    {
      key: "btw-1",
      type: "chat",
      agent: "claude",
      source: JSON.stringify({ type: "btw", anchor: { seq: 2 } }),
      source_type: "btw",
      created_at: "2026-12-25T06:00:00.100Z",
      updated_at: "2026-12-25T06:00:00.100Z",
      exchanges: [],
    },
    {
      rootId: "r1",
      parentKey: "parent-1",
      btwSessionKey: "btw-1",
      question: "Explain this regex",
      now: "2026-12-25T06:00:01.200Z",
    },
  );
  assert.equal(merged.exchanges.length, 2);
  assert.equal(merged.exchanges[0].content, "Explain this regex");
  assert.equal(merged.exchanges[1].content, "It matches ISO dates...");
  assert.equal(merged.agent, "claude");
  assert.equal(merged.source_type, "btw");

  // Early error before createBTWSession resolves: existing.pending === false with no assistant reply must stay false
  const erroredBeforeCreate = {
    key: "btw-err",
    root_id: "r1",
    type: "chat",
    name: "Failed",
    created_at: "2026-12-25T06:00:00.100Z",
    updated_at: "2026-12-25T06:00:00.500Z",
    pending: false,
    exchanges: [
      { role: "user", content: "Will fail", timestamp: "2026-12-25T06:00:00.150Z" },
    ],
  };
  const mergedErrored = btwMod.mergeBTWCreatedSession(
    erroredBeforeCreate,
    {
      key: "btw-err",
      type: "chat",
      agent: "claude",
      source: JSON.stringify({ type: "btw", anchor: { seq: 2 } }),
      source_type: "btw",
      created_at: "2026-12-25T06:00:00.100Z",
      updated_at: "2026-12-25T06:00:00.100Z",
      exchanges: [],
    },
    {
      rootId: "r1",
      parentKey: "parent-1",
      btwSessionKey: "btw-err",
      question: "Will fail",
      now: "2026-12-25T06:00:00.600Z",
    },
  );
  assert.equal(mergedErrored.pending, false);
});

test("UI regression checks: standalone stop button, double-Esc queue restore, overlay wrap-reverse & BTW badges wired", () => {
  const actionBarSrc = readSrc("components/ActionBar.tsx");
  const sessionViewerSrc = readSrc("components/SessionViewer.tsx");
  const sessionListSrc = readSrc("components/SessionList.tsx");
  const sessionServiceSrc = readSrc("services/session.ts");
  const appSrc = readSrc("App.tsx");
  const btwDrawerSrc = readSrc("components/BTWDrawer.tsx");

  // ActionBar uses double-Esc + queue restore (deduplicating bubbled events), removes stop button from send slot,
  // and lets quota/status wrap independently above left pills while staying right-aligned
  assert.doesNotMatch(actionBarSrc, /const showCancel =/);
  assert.match(actionBarSrc, /lastHandledEscapeEventRef\.current === event/);
  assert.match(actionBarSrc, /resolveEscapeAction\(/);
  assert.match(actionBarSrc, /prependQueuedMessagesToDraft\(/);
  assert.match(actionBarSrc, /emptyEnterAction === "steer_queue_head" \|\| emptyEnterAction === "send_queue_head"/);
  assert.match(actionBarSrc, /resolveOverlayQuotaFirst\(/);
  assert.match(actionBarSrc, /data-actionbar-overlay="1"[\s\S]{0,400}justifyContent: "flex-end"[\s\S]{0,120}flexWrap: "wrap-reverse"/);
  assert.match(actionBarSrc, /data-actionbar-overlay-left="1"[\s\S]{0,250}marginRight: "auto"/);
  assert.match(actionBarSrc, /data-actionbar-overlay-status="1"[\s\S]{0,120}order: overlayQuotaFirst \? 2 : 1/);
  assert.match(actionBarSrc, /data-actionbar-overlay-quota="1"[\s\S]{0,120}order: overlayQuotaFirst \? 1 : 2/);
  assert.match(actionBarSrc, /action\.queueSteerNow/);
  assert.match(actionBarSrc, /data-queue-action=\{queueActionMode\}/);
  assert.match(actionBarSrc, /data-btw-mode-pill="1"/);
  // Queue action mode respects currentSession.pending
  assert.match(actionBarSrc, /resolveQueueActionMode\(\s*supportsSteer,\s*!!currentSession\?\.pending/);
  // Failed /btw send preserves draft & BTW mode; attachments & unready session report clear errors
  assert.match(actionBarSrc, /const ok = await onSendBTW\?\./);
  assert.match(actionBarSrc, /if \(ok !== false\)/);
  assert.match(actionBarSrc, /btw\.errorAttachmentsUnsupported/);
  assert.match(actionBarSrc, /btw\.errorSessionRequired/);

  // SessionViewer places standalone stop button immediately to the left of userMessageSummaries (jump list) with hover styling
  assert.match(
    sessionViewerSrc,
    /data-mindfs-task-list="1"[\s\S]*?data-mindfs-stop-session="1"[\s\S]*?data-mindfs-user-summary="1"/,
  );
  assert.match(sessionViewerSrc, /\[data-mindfs-stop-session="1"\]:not\(:disabled\):hover/);
  assert.match(sessionViewerSrc, /prev\.onCancelCurrentTurn === next\.onCancelCurrentTurn/);
  assert.match(appSrc, /onCancelCurrentTurn=\{handleCancelCurrentTurn\}/);

  // BTWDrawer preserves follow-up draft on failure
  assert.match(btwDrawerSrc, /const ok = await onSendFollowUp\(/);
  assert.match(btwDrawerSrc, /if \(ok !== false\)/);
  // BTWDrawer supports PC width resize and click-outside-to-close backdrop
  assert.match(btwDrawerSrc, /data-btw-drawer-resize="1"/);
  assert.match(btwDrawerSrc, /data-btw-drawer-backdrop="1"/);
  assert.match(btwDrawerSrc, /onClick=\{onClose\}/);

  // SessionService HTTP fallback cancels timer without unhandled rejection & accepts duplicate session.accepted
  assert.match(sessionServiceSrc, /this\.cancelBTWCreateRequest\(requestId\);/);
  assert.match(sessionServiceSrc, /type === "session\.accepted" && this\.btwCreateRequests\.has\(requestId\)/);

  // App.tsx uses stable memo props (EMPTY_BTW_ITEMS, stable callbacks) and clears source on detach
  assert.match(appSrc, /const EMPTY_BTW_ITEMS: BTWSessionListItem\[\] = \[\];/);
  assert.match(appSrc, /onStartBTWFromMessage=\{handleStartBTWFromMessage\}/);
  assert.match(appSrc, /onMergeBTWToMain=\{handleMergeBTWToMainAction\}/);
  assert.match(appSrc, /source: nextSource,\s*source_type: nextSourceType,/);
  // App.tsx captures BTW rollback snapshot synchronously from ref, clears pending_ack on accepted,
  // uses tailOrPendingOnly for follow-up & session.user_message dedup, and cleans btwItemsByParent on remote detach
  assert.match(appSrc, /for \(const items of Object\.values\(btwItemsByParentRef\.current\)\)/);
  assert.match(appSrc, /tailOrPendingOnly: true/);
  assert.match(
    appSrc,
    /case "session\.user_message":[\s\S]*?findDuplicateUserExchangeIndex\(\s*prevExchanges,\s*exchange,\s*\{\s*isBTW: isBTWSession\(cached\) \|\| isBTWSession\(sessionMeta\),\s*tailOrPendingOnly: true,\s*\},?\s*\)/,
  );
  assert.match(appSrc, /pendingFollowUp\.optimisticContent[\s\S]*?pending_ack: false/);
  assert.match(appSrc, /const explicitlyDetachedFromBTW =/);

  // SessionViewer jump list includes steer_user and renders steer bubble with withdraw for pending
  assert.match(sessionViewerSrc, /item\.type === "user_text" \|\| item\.type === "steer_user"/);
  assert.match(sessionViewerSrc, /data-steer-user="1"/);
  assert.match(sessionViewerSrc, /data-steer-withdraw="1"/);
  // steered bubbles render uploaded image attachments instead of stripping them away
  assert.match(sessionViewerSrc, /const steerImageAttachments = extractUploadAttachments\(item\.content \|\| ""\)\.filter/);
  assert.match(sessionViewerSrc, /steerImageAttachments\.map\(\(attachment\) =>/);
  assert.match(sessionViewerSrc, /data-btw-anchor-action="1"/);

  // session.accepted reports the server's queue decision so a send at the
  // turn boundary keeps its user bubble (or drops a false optimistic one)
  assert.match(appSrc, /queueSend: isQueueSend/);
  assert.match(appSrc, /serverQueued === false[\s\S]{0,200}pending\.queueSend === true/);
  assert.match(appSrc, /dropOptimisticUser =[\s\S]{0,120}serverQueued === true && pending\.queueSend === false/);

  // SessionList renders BTW badge and disables detach while BTW is pending
  assert.match(sessionListSrc, /data-session-btw-badge="1"/);
  assert.match(sessionListSrc, /disabled=\{isBTWSess && !!session\.pending\}/);
});

test("resolveOverlayQuotaFirst keeps status before quota on single line and places quota on bottom row when wrapping on mobile", () => {
  const { resolveOverlayQuotaFirst } = overlayLayoutMod;

  // Desktop always keeps status before quota
  assert.equal(
    resolveOverlayQuotaFirst({
      isMobile: false,
      containerWidth: 359,
      leftWidth: 0,
      statusWidth: 250,
      quotaWidth: 185,
    }),
    false,
  );

  // Mobile single-line (e.g. reply in progress with only context pill, no token pill):
  // status stays left of quota -> [16% 83K/512K] [572 MB] [5h 23% · 周 80%]
  assert.equal(
    resolveOverlayQuotaFirst({
      isMobile: true,
      containerWidth: 359,
      leftWidth: 0,
      statusWidth: 98,
      quotaWidth: 185,
    }),
    false,
  );

  // Mobile single-line with left pill (e.g. Claude with Plan + context + memory):
  // stays [Plan] ... [16% 83K/512K] [572 MB]
  assert.equal(
    resolveOverlayQuotaFirst({
      isMobile: true,
      containerWidth: 359,
      leftWidth: 56,
      statusWidth: 98,
      quotaWidth: 58,
    }),
    false,
  );

  // Mobile multi-line without left pill (reply finished with context + token pill):
  // quota stays on bottom row, status wraps to upper row
  assert.equal(
    resolveOverlayQuotaFirst({
      isMobile: true,
      containerWidth: 359,
      leftWidth: 0,
      statusWidth: 250,
      quotaWidth: 185,
    }),
    true,
  );

  // Mobile multi-line with task group / BTW on left:
  // left and quota share bottom row (no empty right row), status wraps above
  assert.equal(
    resolveOverlayQuotaFirst({
      isMobile: true,
      containerWidth: 359,
      leftWidth: 90,
      statusWidth: 98,
      quotaWidth: 185,
    }),
    true,
  );
  assert.equal(
    resolveOverlayQuotaFirst({
      isMobile: true,
      containerWidth: 359,
      leftWidth: 90,
      statusWidth: 250,
      quotaWidth: 185,
    }),
    true,
  );

  // Mobile when left alone is wide and status + quota can sit together on the upper row:
  // keep status before quota so upper row reads [status] [quota]
  assert.equal(
    resolveOverlayQuotaFirst({
      isMobile: true,
      containerWidth: 359,
      leftWidth: 280,
      statusWidth: 98,
      quotaWidth: 185,
    }),
    false,
  );

  // Internally wrapped status or quota still triggers quota-first on mobile
  assert.equal(
    resolveOverlayQuotaFirst({
      isMobile: true,
      containerWidth: 300,
      leftWidth: 0,
      statusWidth: 240,
      quotaWidth: 50,
      statusWrapped: true,
    }),
    true,
  );
});
