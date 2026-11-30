import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

// A brand-new draft must only ever bind to the session named by its
// `session.accepted`. Stream events from other, still-running sessions in the
// same project (typically one finishing while the draft is in flight) used to
// adopt the draft, which switched the main view to that older session and
// stripped the optimistic user exchange from the new session's cache.
const app = readFileSync(new URL("../src/App.tsx", import.meta.url), "utf8");

assert.doesNotMatch(
  app,
  /attach_pending_draft/,
  "stream events must not adopt an unrelated pending draft",
);
assert.doesNotMatch(
  app,
  /pendingDraftRef/,
  "the guess-based pending draft tracker should stay removed",
);

const streamStart = app.indexOf("const handleSessionStream = (payload: any) => {");
const streamEnd = app.indexOf("const handleSlashCommandStream", streamStart);
assert.ok(streamStart >= 0 && streamEnd > streamStart, "handleSessionStream should exist");
const streamHandler = app.slice(streamStart, streamEnd);
assert.match(
  streamHandler,
  /streamKey !== suppressedAutoBindKey && !boundKey/,
  "a stream must only auto-bind a root that has no bound session at all",
);
assert.doesNotMatch(
  streamHandler,
  /boundKey\.startsWith\("pending-"\)/,
  "a stream from an older session must not replace a pending draft binding",
);

const acceptedStart = app.indexOf('case "session.accepted": {');
const acceptedEnd = app.indexOf('case "session.error": {', acceptedStart);
assert.ok(acceptedStart >= 0 && acceptedEnd > acceptedStart, "session.accepted should exist");
const acceptedHandler = app.slice(acceptedStart, acceptedEnd);
assert.match(
  acceptedHandler,
  /!pending\.sessionKey && pending\.tempKey && acceptedSessionKey[\s\S]*?promotePendingSessionForRoot\([\s\S]*?pending\.tempKey,[\s\S]*?acceptedSessionKey/,
  "session.accepted should promote the draft to the exact key it was accepted as",
);

assert.match(
  app,
  /const draftSession = \{[\s\S]*?exchanges: \[userEx\]/,
  "the draft cache should carry the optimistic user exchange for promotion to move",
);

console.log("new session draft isolation passed");
