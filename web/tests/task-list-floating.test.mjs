import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { after, before, test } from "node:test";
import { createServer } from "vite";

let server;
let resolveLatestTaskList;

before(async () => {
  server = await createServer({
    root: fileURLToPath(new URL("../", import.meta.url)),
    server: { middlewareMode: true },
    appType: "custom",
    logLevel: "error",
  });
  ({ resolveLatestTaskList } = await server.ssrLoadModule("/src/hooks/useSessionStream.ts"));
});

after(async () => {
  await server?.close();
});

test("resolveLatestTaskList maps streaming todo updates into floating task items", () => {
  const result = resolveLatestTaskList(
    [
      { role: "user", seq: 1, content: "show steps" },
      {
        role: "todo",
        todoUpdate: {
          items: [
            { content: "Read session", status: "completed" },
            { content: "Check commits", activeForm: "Checking commits", status: "in_progress" },
            { content: "Skip smoke check", status: "skipped" },
            { content: "Handle failure", status: "failed" },
          ],
        },
      },
    ],
    {},
  );

  assert.deepEqual(result, {
    items: [
      { id: "1", subject: "Read session", status: "completed" },
      { id: "2", subject: "Check commits", activeForm: "Checking commits", status: "in_progress" },
      { id: "3", subject: "Skip smoke check", status: "skipped" },
      { id: "4", subject: "Handle failure", status: "failed" },
    ],
  });
});

test("resolveLatestTaskList reads latest persisted aux.todo by line number", () => {
  const result = resolveLatestTaskList(
    [
      { role: "user", seq: 1, content: "run" },
      { role: "agent", seq: 2, content: "done" },
    ],
    {
      2: [
        {
          line: 1,
          todo: {
            items: [{ content: "Step 1", status: "in_progress" }],
          },
        },
        {
          line: 4,
          todo: {
            items: [
              { content: "Step 1", status: "completed" },
              { content: "Step 2", status: "skipped" },
            ],
          },
        },
      ],
    },
  );

  assert.deepEqual(result, {
    items: [
      { id: "1", subject: "Step 1", status: "completed" },
      { id: "2", subject: "Step 2", status: "skipped" },
    ],
  });
});

test("resolveLatestTaskList lets later todo or tasks updates supersede earlier ones", () => {
  const todoWins = resolveLatestTaskList(
    [
      { role: "agent", seq: 2, content: "claude turn" },
      { role: "agent", seq: 4, content: "acp turn" },
    ],
    {
      2: [
        {
          line: 2,
          tasks: {
            items: [{ id: "1", subject: "Claude task", status: "completed" }],
          },
        },
      ],
      4: [
        {
          line: 1,
          todo: {
            items: [{ content: "ACP step", status: "in_progress" }],
          },
        },
      ],
    },
  );
  assert.deepEqual(todoWins, {
    items: [{ id: "1", subject: "ACP step", status: "in_progress" }],
  });

  const tasksWin = resolveLatestTaskList(
    [
      { role: "agent", seq: 2, content: "acp turn" },
      {
        role: "tasks",
        tasksUpdate: {
          items: [{ id: "7", subject: "Later Claude task", status: "pending" }],
        },
      },
    ],
    {
      2: [
        {
          line: 1,
          todo: {
            items: [{ content: "ACP step", status: "completed" }],
          },
        },
      ],
    },
  );
  assert.deepEqual(tasksWin, {
    items: [{ id: "7", subject: "Later Claude task", status: "pending" }],
  });
});

test("resolveLatestTaskList clears floating list on explicit empty todo update", () => {
  const result = resolveLatestTaskList(
    [
      { role: "agent", seq: 2, content: "turn 1" },
      { role: "todo", todoUpdate: { items: [] } },
    ],
    {
      2: [
        {
          line: 1,
          todo: {
            items: [{ content: "Old step", status: "completed" }],
          },
        },
      ],
    },
  );
  assert.deepEqual(result, { items: [] });
});
