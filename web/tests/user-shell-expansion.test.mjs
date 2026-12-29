import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { after, before, test } from "node:test";
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { createServer } from "vite";

let server;
let SessionViewer;
let ToolCallCard;
let I18nProvider;
let sessionService;
let bootstrapService;

before(async () => {
  server = await createServer({
    root: fileURLToPath(new URL("../", import.meta.url)),
    server: { middlewareMode: true },
    appType: "custom",
    logLevel: "error",
  });
  ({ SessionViewer } = await server.ssrLoadModule("/src/components/SessionViewer.tsx"));
  ({ ToolCallCard } = await server.ssrLoadModule("/src/components/stream/ToolCallCard.tsx"));
  ({ I18nProvider } = await server.ssrLoadModule("/src/i18n/index.tsx"));
  ({ sessionService } = await server.ssrLoadModule("/src/services/session.ts"));
  ({ bootstrapService } = await server.ssrLoadModule("/src/services/bootstrap.ts"));
});

after(async () => {
  await server?.close();
});

test("SessionViewer only default-expands recent and running userShell cards", () => {
  const exchanges = [];
  const exchange_aux = {};
  for (let i = 1; i <= 6; i += 1) {
    const userSeq = i * 2 - 1;
    const agentSeq = i * 2;
    exchanges.push(
      { seq: userSeq, role: "user", content: `cmd ${i}`, timestamp: `2026-12-20T00:0${i}:00Z` },
      { seq: agentSeq, role: "agent", content: "", timestamp: `2026-12-20T00:0${i}:01Z` },
    );
    exchange_aux[String(agentSeq)] = [
      {
        seq: agentSeq,
        line: 0,
        toolcall: {
          callId: `cmd-${i}`,
          kind: "execute",
          status: i === 2 ? "running" : "success",
          title: `cmd ${i}`,
          meta: { source: "userShell", command: `cmd ${i}`, phase: i === 2 ? "stream" : "final" },
          content: [{ type: "text", text: `SHELL_OUT_${i}` }],
        },
      },
    ];
  }

  const html = renderToStaticMarkup(
    React.createElement(
      I18nProvider,
      null,
      React.createElement(SessionViewer, {
        rootId: "mindfs",
        session: {
          key: "cmd-session",
          type: "command",
          exchanges,
          exchange_aux,
        },
      }),
    ),
  );

  // Older completed cards (1, 2, 3) stay collapsed by default.
  assert.doesNotMatch(html, /SHELL_OUT_1/);
  assert.doesNotMatch(html, /SHELL_OUT_2/);
  assert.doesNotMatch(html, /SHELL_OUT_3/);
  // Latest 3 completed cards (4, 5, 6) are expanded by default.
  assert.match(html, /SHELL_OUT_4/);
  assert.match(html, /SHELL_OUT_5/);
  assert.match(html, /SHELL_OUT_6/);
  const expandedAnsiBoxes = html.match(/class="mindfs-ansi-output"/g) || [];
  assert.equal(expandedAnsiBoxes.length, 3);
  // Only SessionViewer's own single <style> block exists; none are injected per ToolCallCard.
  const styleTags = html.match(/<style>/gi) || [];
  assert.equal(styleTags.length, 1);
  // Only SessionViewer's outer transcript scroller keeps -webkit-overflow-scrolling; ToolCallCard containers do not.
  const touchScrollers = html.match(/-webkit-overflow-scrolling/gi) || [];
  assert.equal(touchScrollers.length, 1);
});

test("ToolCallCard renders userShell output without inline style tags", () => {
  const html = renderToStaticMarkup(
    React.createElement(
      I18nProvider,
      null,
      React.createElement(ToolCallCard, {
        kind: "execute",
        title: "echo hi",
        callId: "cmd-1",
        status: "success",
        meta: { source: "userShell", command: "echo hi" },
        content: [{ type: "text", text: "HELLO_SHELL" }],
        defaultExpanded: true,
      }),
    ),
  );

  assert.match(html, /HELLO_SHELL/);
  assert.doesNotMatch(html, /<style>/i);
  assert.doesNotMatch(html, /-webkit-overflow-scrolling/i);
});

test("ToolCallCard renders empty state cleanly for completed userShell without output", () => {
  const html = renderToStaticMarkup(
    React.createElement(
      I18nProvider,
      null,
      React.createElement(ToolCallCard, {
        kind: "execute",
        title: "rm dist/*",
        callId: "cmd-empty",
        status: "success",
        meta: { source: "userShell", command: "rm dist/*" },
        content: [{ type: "text", text: "\n" }],
        defaultExpanded: true,
      }),
    ),
  );

  assert.doesNotMatch(html, /mindfs-ansi-output/);
  assert.doesNotMatch(html, /<style>/i);
});

test("ToolCallCard renders running userShell with empty output as AnsiOutput instead of load failure", () => {
  const html = renderToStaticMarkup(
    React.createElement(
      I18nProvider,
      null,
      React.createElement(ToolCallCard, {
        kind: "execute",
        title: "sleep 1",
        callId: "cmd-running",
        status: "running",
        rootId: "mindfs",
        sessionKey: "cmd-session",
        meta: { source: "userShell", phase: "start", command: "sleep 1" },
        defaultExpanded: true,
      }),
    ),
  );

  assert.match(html, /mindfs-ansi-output/);
  assert.doesNotMatch(html, /加载失败|Load failed|加载中|Loading/i);
});

test("sessionService.getToolCall rethrows api_not_ready instead of collapsing it to null", async () => {
  const originalReady = bootstrapService.canUseProtectedAPI;
  const originalSnapshot = bootstrapService.snapshot;
  bootstrapService.canUseProtectedAPI = () => false;
  bootstrapService.snapshot = () => ({
    phase: "idle",
    relayStatus: null,
    e2ee: { required: false, unlocked: false, secretPresent: false, nodeId: "" },
    error: "",
  });
  try {
    await assert.rejects(
      () => sessionService.getToolCall("mindfs", "sess-1", "call-1"),
      (err) => err instanceof Error && err.message === "api_not_ready",
    );
  } finally {
    bootstrapService.canUseProtectedAPI = originalReady;
    bootstrapService.snapshot = originalSnapshot;
  }
});
