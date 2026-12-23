import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { buildTurnTimeline } from "../src/components/sessionTurns.ts";
import {
  findAnchoredTimelineIndex,
  resolveRestoredTranscriptWindow,
} from "../src/services/sessionReturn.ts";

function makeLongTimeline(turnCount) {
  const items = [];
  for (let turn = 0; turn < turnCount; turn += 1) {
    items.push({
      id: `u-${turn}`,
      type: "user_text",
      content: `User message turn ${turn}`,
      seq: turn * 2 + 1,
    });
    items.push({
      id: `t-${turn}`,
      type: "tool",
      toolCall: {
        callId: `call-${turn}`,
        kind: "read",
        status: "complete",
      },
      seq: turn * 2 + 2,
    });
    items.push({
      id: `a-${turn}`,
      type: "assistant_text",
      content: `Assistant answer for turn ${turn} with [file](file:///D:/mindfs/README.md)`,
      seq: turn * 2 + 2,
    });
  }
  return items;
}

test("restores detached mid-transcript window in a long session without jumping to tail", () => {
  const timeline = makeLongTimeline(80); // 240 items
  const model = buildTurnTimeline(timeline);
  const anchorEntry = model.entries[62]; // turn 20 assistant reply
  const snapshot = {
    sessionId: "mindfs:s1",
    window: { start: 30, end: 110, attachedToTail: false },
    scrollTop: -4200,
    isFollowing: false,
    holdAboveBottom: false,
    intentionalPause: true,
    anchor: {
      renderKey: anchorEntry.renderKey,
      index: anchorEntry.index,
      callId: "",
      thoughtId: "",
      itemType: anchorEntry.item.type,
      contentHint: anchorEntry.item.content.slice(0, 80),
      top: 120,
      scrollTop: -4200,
      clientHeight: 700,
    },
    capturedAt: Date.now(),
  };

  const restored = resolveRestoredTranscriptWindow(snapshot, model, timeline.length);
  assert.deepEqual(restored, {
    start: 30,
    end: 110,
    attachedToTail: false,
  });
});

test("re-centers window on anchor if timeline shifted while reading a file", () => {
  const timeline = makeLongTimeline(100); // 300 items
  const model = buildTurnTimeline(timeline);
  // Suppose the anchored tool call is now at index 181, outside saved [30, 110).
  const snapshot = {
    sessionId: "mindfs:s1",
    window: { start: 30, end: 110, attachedToTail: false },
    scrollTop: -3000,
    isFollowing: false,
    holdAboveBottom: false,
    intentionalPause: true,
    anchor: {
      renderKey: "stale-key",
      index: 61,
      callId: "call-60",
      thoughtId: "",
      itemType: "tool",
      contentHint: "",
      top: 90,
      scrollTop: -3000,
      clientHeight: 700,
    },
    capturedAt: Date.now(),
  };

  assert.equal(findAnchoredTimelineIndex(snapshot.anchor, model), 181);
  const restored = resolveRestoredTranscriptWindow(snapshot, model, timeline.length);
  assert.ok(restored.start <= 181 && 181 < restored.end, "restored window must include shifted anchor");
});

test("live-tail readers return to the latest tail window including new turns", () => {
  const timeline = makeLongTimeline(90); // 270 items
  const model = buildTurnTimeline(timeline);
  const snapshot = {
    sessionId: "mindfs:s1",
    window: { start: 180, end: 240, attachedToTail: true },
    scrollTop: 0,
    isFollowing: true,
    holdAboveBottom: false,
    intentionalPause: false,
    anchor: null,
    capturedAt: Date.now(),
  };

  const restored = resolveRestoredTranscriptWindow(snapshot, model, timeline.length);
  assert.equal(restored.attachedToTail, true);
  assert.equal(restored.end, timeline.length);
});

test("in-app session return never uses history.pushState and keeps header layout non-overlapping", () => {
  const app = readFileSync(new URL("../src/App.tsx", import.meta.url), "utf8");
  const fileViewer = readFileSync(new URL("../src/components/FileViewer.tsx", import.meta.url), "utf8");
  const gitDiffViewer = readFileSync(new URL("../src/components/GitDiffViewer.tsx", import.meta.url), "utf8");
  const defaultListView = readFileSync(new URL("../src/components/DefaultListView.tsx", import.meta.url), "utf8");

  assert.doesNotMatch(app, /history\.pushState/, "must not push browser history entries that trigger iOS PWA edge-back gestures");
  assert.match(fileViewer, /BackToSessionButton/);
  assert.match(gitDiffViewer, /BackToSessionButton/);
  assert.match(defaultListView, /BackToSessionButton/);
});

test("consumed viewport restores are cleared for both main and drawer viewers", () => {
  const app = readFileSync(new URL("../src/App.tsx", import.meta.url), "utf8");
  assert.match(
    app,
    /setPendingMainSessionRestore\(\(current\) =>\s*current && current\.nonce === nonce \? null : current,?\s*\)/,
    "applying the main restore should clear pendingMainSessionRestore",
  );
  assert.match(
    app,
    /setPendingDrawerSessionRestore\(\(current\) =>\s*current && current\.nonce === nonce \? null : current,?\s*\)/,
    "applying the drawer restore should clear pendingDrawerSessionRestore",
  );
  assert.match(
    app,
    /pendingViewportRestore=\{pendingMainSessionRestore\}\s*onViewportRestoreApplied=\{handleMainSessionRestoreApplied\}/,
    "the main SessionViewer must report the applied restore",
  );
  assert.match(
    app,
    /pendingViewportRestore=\{pendingDrawerSessionRestore\}\s*onViewportRestoreApplied=\{handleDrawerSessionRestoreApplied\}/,
    "the drawer SessionViewer must report the applied restore",
  );
});
