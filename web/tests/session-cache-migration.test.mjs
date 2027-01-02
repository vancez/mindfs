import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

// Cached sessions created before the summary-style tool title backfill must be
// re-fetched once; otherwise completed turns keep their old aux titles in the
// browser cache and cards appear to change title when expanded.
const service = readFileSync(
  new URL("../src/services/session.ts", import.meta.url),
  "utf8",
);

assert.match(
  service,
  /const SESSION_CACHE_VERSION = 5;/,
  "the session cache version should invalidate pre-summary-title caches",
);
assert.match(
  service,
  /oldVersion < SESSION_CACHE_VERSION[\s\S]*?deleteObjectStore\(SESSION_CACHE_STORE\)/,
  "upgrading the session cache version should drop the stale session store",
);

console.log("session cache migration guard passed");
