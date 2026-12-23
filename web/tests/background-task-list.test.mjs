import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { after, before, test } from "node:test";
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { createServer } from "vite";

let server;
let SessionViewer;
let I18nProvider;

before(async () => {
  server = await createServer({
    root: fileURLToPath(new URL("../", import.meta.url)),
    server: { middlewareMode: true },
    appType: "custom",
    logLevel: "error",
  });
  ({ SessionViewer } = await server.ssrLoadModule("/src/components/SessionViewer.tsx"));
  ({ I18nProvider } = await server.ssrLoadModule("/src/i18n/index.tsx"));
});

after(async () => {
  await server?.close();
});

function renderViewer(backgroundTasks, extraSession = {}) {
  return renderToStaticMarkup(
    React.createElement(
      I18nProvider,
      null,
      React.createElement(SessionViewer, {
        rootId: "mindfs",
        session: {
          key: "bg-session",
          type: "chat",
          exchanges: [
            { seq: 1, role: "user", content: "run the dev server", timestamp: "2026-12-20T00:00:00Z" },
            { seq: 2, role: "agent", content: "Started it.", timestamp: "2026-12-20T00:00:01Z" },
          ],
          exchange_aux: {
            "2": [
              {
                seq: 2,
                line: 0,
                toolcall: {
                  callId: "toolu-bg-1",
                  kind: "execute",
                  status: "in_progress",
                  title: "npm run dev",
                  content: [{ type: "text", text: "$ npm run dev" }],
                },
              },
            ],
          },
          background_tasks: backgroundTasks,
          ...extraSession,
        },
      }),
    ),
  );
}

test("single background task also collapses into an expandable toggle", () => {
  const html = renderViewer([
    {
      taskId: "bg-1",
      toolUseId: "toolu-bg-1",
      taskType: "run_command",
      description: "Dev server",
    },
  ]);
  assert.match(html, /data-mindfs-background-running="1"/);
  assert.match(html, /data-mindfs-background-toggle="1"/);
  assert.match(html, /Dev server/);
  assert.doesNotMatch(html, /data-mindfs-background-task="1"/);
  assert.doesNotMatch(html, /data-mindfs-background-list="1"/);
});

test("multiple background tasks collapse into an expandable toggle", () => {
  const html = renderViewer([
    {
      taskId: "bg-1",
      toolUseId: "toolu-bg-1",
      taskType: "run_command",
      description: "Dev server",
    },
    {
      taskId: "bg-2",
      taskType: "local_bash",
      description: "Sleep 15",
    },
  ]);
  assert.match(html, /data-mindfs-background-running="1"/);
  assert.match(html, /data-mindfs-background-toggle="1"/);
  assert.doesNotMatch(html, /data-mindfs-background-list="1"/);
  assert.doesNotMatch(html, /data-mindfs-background-task="1"/);
});

test("subagent itself is hidden from the background task notice", () => {
  const html = renderViewer([
    {
      taskId: "subagent:child-1",
      toolUseId: "subagent-child-1",
      taskType: "subagent",
      description: "Sleep Worker A",
    },
    {
      taskId: "agent-2",
      toolUseId: "tool-agent-2",
      taskType: "local_agent",
      description: "Code Researcher",
    },
  ]);
  assert.doesNotMatch(html, /data-mindfs-background-running="1"/);
  assert.doesNotMatch(html, /Sleep Worker A/);
  assert.doesNotMatch(html, /Code Researcher/);
});

test("background commands run by a subagent render in the expandable dock", () => {
  const html = renderViewer([
    {
      taskId: "subagent-tool:call-child-bg",
      toolUseId: "call-child-bg",
      taskType: "local_bash",
      description: "Sleep 15",
      parentToolUseId: "tool-agent-1",
      subagentTaskId: "agent-1",
      subagentDescription: "Sleep Worker A",
    },
  ]);
  assert.match(html, /data-mindfs-background-running="1"/);
  assert.match(html, /data-mindfs-background-toggle="1"/);
  assert.match(html, /Sleep Worker A/);
  assert.match(html, /Sleep 15/);
  assert.doesNotMatch(html, /data-mindfs-background-task="1"/);
  assert.doesNotMatch(html, /data-mindfs-background-list="1"/);
});

test("mixed subagent-owned and command tasks stay expandable", () => {
  const html = renderViewer([
    {
      taskId: "bg-child-1",
      toolUseId: "call-child-bg",
      taskType: "local_bash",
      description: "Sleep 15",
      parentToolUseId: "tool-agent-1",
      subagentTaskId: "agent-1",
      subagentDescription: "Sleep Worker A",
    },
    {
      taskId: "bg-2",
      taskType: "local_bash",
      description: "Sleep 20",
    },
  ]);
  assert.match(html, /data-mindfs-background-running="1"/);
  assert.match(html, /data-mindfs-background-toggle="1"/);
  assert.doesNotMatch(html, /data-mindfs-background-list="1"/);
  assert.doesNotMatch(html, /data-mindfs-background-task="1"/);
});

test("background task dock stays visible while the session is replying", () => {
  const html = renderViewer(
    [
      {
        taskId: "bg-1",
        toolUseId: "toolu-bg-1",
        taskType: "run_command",
        description: "Dev server",
      },
    ],
    { pending: true },
  );
  assert.match(html, /data-mindfs-background-running="1"/);
  assert.match(html, /data-mindfs-background-toggle="1"/);
  assert.match(html, /Dev server/);
});
