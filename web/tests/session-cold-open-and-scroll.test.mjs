import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import ts from "typescript";
import vm from "node:vm";

const sessionServicePath = path.resolve("src/services/session.ts");
const sessionServiceSrc = fs.readFileSync(sessionServicePath, "utf8");
const appSrc = fs.readFileSync(path.resolve("src/App.tsx"), "utf8");
const sessionViewerSrc = fs.readFileSync(
  path.resolve("src/components/SessionViewer.tsx"),
  "utf8",
);
const sessionReturnSrc = fs.readFileSync(
  path.resolve("src/services/sessionReturn.ts"),
  "utf8",
);

// Execute the compiled session.ts helpers with lightweight dependency stubs so
// cache sanitization and display-equivalence checks are verified behaviorally.
const compiledSessionService = ts.transpileModule(sessionServiceSrc, {
  compilerOptions: {
    module: ts.ModuleKind.CommonJS,
    target: ts.ScriptTarget.ES2020,
  },
}).outputText;

const sessionSandbox = {
  exports: {},
  module: { exports: {} },
  console,
  setTimeout,
  clearTimeout,
  URLSearchParams,
  require: (specifier) => {
    if (specifier.includes("e2ee")) {
      return {
        e2eeService: new Proxy(
          {
            isRequired: () => false,
            ensureSession: async () => {},
            encryptJSON: async (x) => x,
            decryptJSON: async (x) => x,
            subscribe: () => () => {},
          },
          {
            get: (target, prop) => (prop in target ? target[prop] : () => {}),
          },
        ),
      };
    }
    if (specifier.includes("bootstrap")) {
      return {
        bootstrapService: {
          snapshot: () => ({ phase: "ready" }),
          start: async () => ({ phase: "ready" }),
        },
      };
    }
    return new Proxy(
      {},
      {
        get: () => () => {},
      },
    );
  },
};
vm.runInNewContext(compiledSessionService, sessionSandbox, {
  filename: sessionServicePath,
});

const {
  sanitizeCachedSessionListPayload,
  sanitizeCachedMultiRootSessionGroups,
  isSessionDisplayEquivalent,
} = sessionSandbox.exports;

// Behavioral test 1: list cache sanitization strips stale pending/background_tasks
const cleanedList = sanitizeCachedSessionListPayload({
  items: [
    {
      key: "s1",
      type: "chat",
      name: "SVN session",
      created_at: "2026-12-30T03:00:00Z",
      updated_at: "2026-12-30T04:00:00Z",
      pending: true,
      background_tasks: [{ taskId: "bg-1" }],
    },
  ],
  pinnedItems: [
    {
      key: "s2",
      type: "chat",
      name: "Pinned",
      created_at: "2026-12-30T01:00:00Z",
      updated_at: "2026-12-30T02:00:00Z",
      pending: true,
      background_tasks: [{ taskId: "bg-2" }],
    },
  ],
  pinnedKeys: ["s2"],
  totalCount: 2,
});
assert.equal(cleanedList.items[0].pending, undefined);
assert.equal(cleanedList.items[0].background_tasks, undefined);
assert.equal(cleanedList.pinnedItems[0].pending, undefined);
assert.equal(cleanedList.pinnedItems[0].background_tasks, undefined);

const cleanedGroups = sanitizeCachedMultiRootSessionGroups([
  {
    rootId: "mindfs",
    rootName: "mindfs",
    latestSessionTime: "2026-12-30T04:00:00Z",
    items: [
      {
        key: "s1",
        type: "chat",
        name: "SVN session",
        created_at: "2026-12-30T03:00:00Z",
        updated_at: "2026-12-30T04:00:00Z",
        pending: true,
        background_tasks: [{ taskId: "bg-1" }],
      },
    ],
    pinnedItems: [],
    pinnedKeys: [],
    totalCount: 1,
  },
]);
assert.equal(cleanedGroups[0].items[0].pending, undefined);
assert.equal(cleanedGroups[0].items[0].background_tasks, undefined);

// Behavioral test 2: isSessionDisplayEquivalent avoids false positives & misses
const sharedExchanges = [
  { seq: 1, role: "user", content: "hello" },
  { seq: 2, role: "agent", content: "world" },
];
const sharedAux = { "2": [{ seq: 2, line: 0, thought: "plan" }] };
const baseSession = {
  key: "s1",
  type: "chat",
  name: "SVN session",
  created_at: "2026-12-30T03:00:00Z",
  updated_at: "2026-12-30T04:00:00Z",
  history_revision: 0,
  pending: false,
  exchanges: sharedExchanges,
  exchange_aux: sharedAux,
  related_files: [{ path: "web/src/App.tsx" }],
  context_window: { totalTokens: 1000, modelContextWindow: 100000 },
  background_tasks: [],
};
assert.equal(
  isSessionDisplayEquivalent(baseSession, { ...baseSession, pending: undefined }),
  true,
  "undefined pending and false pending should be display-equivalent",
);
assert.equal(
  isSessionDisplayEquivalent(baseSession, { ...baseSession, pending: true }),
  false,
  "pending true vs false must not be treated as equivalent",
);
assert.equal(
  isSessionDisplayEquivalent(baseSession, {
    ...baseSession,
    exchanges: [...sharedExchanges, { seq: 3, role: "user", content: "next" }],
  }),
  false,
  "new exchanges must not be treated as equivalent",
);
assert.equal(
  isSessionDisplayEquivalent(baseSession, {
    ...baseSession,
    related_files: [{ path: "web/src/App.tsx" }, { path: "web/src/services/session.ts" }],
  }),
  false,
  "changed related_files must not be treated as equivalent",
);
assert.equal(
  isSessionDisplayEquivalent(baseSession, {
    ...baseSession,
    context_window: { totalTokens: 2000, modelContextWindow: 100000 },
  }),
  false,
  "changed context_window must not be treated as equivalent",
);

// 1. IndexedDB session-list caches must strip transient pending/background_tasks
// on both save AND read so already-persisted stale entries on iOS PWA are healed.
assert.match(
  sessionServiceSrc,
  /function toPersistentSessionListItem[\s\S]*?pending:\s*undefined[\s\S]*?background_tasks:\s*undefined/,
  "list cache sanitizer should strip pending and background_tasks",
);
assert.match(
  sessionServiceSrc,
  /export async function getCachedSessionList[\s\S]*?sanitizeCachedSessionListPayload\(cached\)/,
  "getCachedSessionList should sanitize existing persisted records on read",
);
assert.match(
  sessionServiceSrc,
  /export function saveCachedSessionList[\s\S]*?sanitizeCachedSessionListPayload\(payload\)/,
  "saveCachedSessionList should sanitize records before persisting",
);
assert.match(
  sessionServiceSrc,
  /export async function getCachedMultiRootSessionList[\s\S]*?sanitizeCachedMultiRootSessionGroups\(cached\)/,
  "getCachedMultiRootSessionList should sanitize existing persisted records on read",
);
assert.match(
  sessionServiceSrc,
  /export function saveCachedMultiRootSessionList[\s\S]*?sanitizeCachedMultiRootSessionGroups\(groups\)/,
  "saveCachedMultiRootSessionList should sanitize records before persisting",
);

// 2. Unchanged cold-open session sync must preserve history references and skip
// redundant cache writes / re-renders in App.tsx.
assert.match(
  sessionServiceSrc,
  /export function isSessionDisplayEquivalent\(/,
  "session service should export isSessionDisplayEquivalent",
);
assert.match(
  sessionServiceSrc,
  /const canReuseBaseHistory =[\s\S]*?if \(shouldPersist\) \{\s*await saveCachedSession\(rootId, persistedSession\);\s*\}/,
  "syncSession should avoid redundant IndexedDB writes when session is unchanged",
);
assert.match(
  appSrc,
  /const unchanged =\s*!!cachedBeforeSync &&\s*isSessionDisplayEquivalent\(cachedBeforeSync, nextSession\);[\s\S]*?if \(!unchanged\) \{[\s\S]*?bumpCacheVersion\(\);/,
  "restoreActiveSession should skip bumpCacheVersion when server snapshot matches cached session",
);
assert.match(
  appSrc,
  /if \(\s*!appliedSnapshot \|\|\s*!isSessionDisplayEquivalent\(appliedSnapshot, restored\)\s*\) \{\s*applySession\(restored, \{ writeCache: false \}\);/,
  "handleSelectSession should skip redundant applySession when restored snapshot matches persisted cache",
);
assert.match(
  appSrc,
  /applyPendingToMultiProjectGroups\(groups, next, \{\s*authoritativePending: true,\s*\}\)/,
  "refreshMultiProjectReplyingSessions should apply /api/replying-sessions as an authoritative snapshot",
);

// 3. Auto-scroll to bottom on normal replies AND follow-up/steer replies.
assert.match(
  sessionReturnSrc,
  /jumpToLatest\?:\s*\(behavior\?:\s*ScrollBehavior\)\s*=>\s*void;/,
  "SessionViewportController should expose jumpToLatest",
);
assert.match(
  sessionViewerSrc,
  /\(item\.type === "user_text" && item\.pendingAck\) \|\|\s*\(item\.type === "steer_user" && item\.status === "pending"\)/,
  "SessionViewer should auto-scroll to tail for both user replies and pending steer follow-ups",
);
assert.match(
  sessionViewerSrc,
  /viewportControllerRef\.current = \{[\s\S]*?jumpToLatest:\s*\(behavior:\s*ScrollBehavior = "auto"\) =>/,
  "SessionViewer should expose jumpToLatest on viewportControllerRef",
);
assert.match(
  appSrc,
  /const scrollSessionViewerToLatest = useCallback\([\s\S]*?mainSessionViewportRef\.current\?\.jumpToLatest\?\.\("auto"\)[\s\S]*?drawerSessionViewportRef\.current\?\.jumpToLatest\?\.\("auto"\)/,
  "App should provide scrollSessionViewerToLatest helper for both main and drawer viewers",
);
assert.match(
  appSrc,
  /if \(sendSessionKey\) \{\s*scrollSessionViewerToLatest\(activeRoot, sendSessionKey\);\s*\}/,
  "handleSendMessage should scroll to bottom on reply and queued follow-up sends",
);
assert.match(
  appSrc,
  /markSessionPending\(activeRoot, sessionKey, now\);\s*scrollSessionViewerToLatest\(activeRoot, sessionKey\);/,
  "handleSendQueuedMessageNow should scroll to bottom on immediate follow-up/steer sends",
);

console.log("session cold-open cache & reply auto-scroll tests passed");
