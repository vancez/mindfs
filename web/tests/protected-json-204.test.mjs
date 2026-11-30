import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { after, before, test } from "node:test";
import { createServer } from "vite";

let server;
let api;
let bootstrap;
let e2ee;

before(async () => {
  server = await createServer({
    root: fileURLToPath(new URL("../", import.meta.url)),
    server: { middlewareMode: true },
    appType: "custom",
    logLevel: "error",
  });
  api = await server.ssrLoadModule("/src/services/api.ts");
  bootstrap = await server.ssrLoadModule("/src/services/bootstrap.ts");
  e2ee = await server.ssrLoadModule("/src/services/e2ee.ts");
});

after(async () => {
  await server?.close();
});

async function withProtectedFetch(fakeFetch, run) {
  const originalReady = bootstrap.bootstrapService.canUseProtectedAPI;
  const originalFetch = e2ee.e2eeService.protectedFetch;
  bootstrap.bootstrapService.canUseProtectedAPI = () => true;
  e2ee.e2eeService.protectedFetch = fakeFetch;
  try {
    return await run();
  } finally {
    bootstrap.bootstrapService.canUseProtectedAPI = originalReady;
    e2ee.e2eeService.protectedFetch = originalFetch;
  }
}

test("protectedJSON resolves empty 204 delete responses to undefined", async () => {
  const result = await withProtectedFetch(
    async () => new Response(null, { status: 204 }),
    () => api.protectedJSON("http://localhost/api/tasks/task-1", { method: "DELETE" }),
  );
  assert.equal(result, undefined);
});

test("protectedJSON still parses JSON response bodies", async () => {
  const result = await withProtectedFetch(
    async () => new Response(JSON.stringify({ ok: true }), {
      status: 200,
      headers: { "content-type": "application/json" },
    }),
    () => api.protectedJSON("http://localhost/api/tasks/task-1"),
  );
  assert.deepEqual(result, { ok: true });
});
