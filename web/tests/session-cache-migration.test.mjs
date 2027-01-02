import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

// Cached sessions created before settled background tool-call updates persisted
// their durationMs to IndexedDB must be re-fetched once so cards display their
// durations without needing to expand.
const service = readFileSync(
  new URL("../src/services/session.ts", import.meta.url),
  "utf8",
);

assert.match(
  service,
  /const SESSION_CACHE_VERSION = 6;/,
  "the session cache version should invalidate stale background-tool caches",
);
assert.match(
  service,
  /oldVersion < SESSION_CACHE_VERSION[\s\S]*?deleteObjectStore\(SESSION_CACHE_STORE\)/,
  "upgrading the session cache version should drop the stale session store",
);

console.log("session cache migration guard passed");
