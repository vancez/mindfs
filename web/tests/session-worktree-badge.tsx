import React, { useState } from "react";
import { createRoot } from "react-dom/client";
import "../src/index.css";
import { I18nProvider } from "../src/i18n";
import { MultiProjectSessionList, SessionList, type ProjectSessionGroup, type SessionItem } from "../src/components/SessionList";
import { SessionHeader } from "../src/components/SessionHeader";
import { resolveSessionWorktreeBadge } from "../src/services/sessionWorktree";

const ROOT_PATH = "D:\\mindfs";
const WT_A_PATH = "D:\\mindfs\\.worktree\\session-1221-01";
const WT_B_PATH = "D:\\mindfs\\.worktree\\task-5";

const SESSIONS: SessionItem[] = [
  {
    key: "main-plain",
    session_key: "main-plain",
    root_id: "mindfs",
    name: "Main plain session",
    updated_at: "2026-12-21T10:00:00Z",
  },
  {
    key: "main-edited",
    session_key: "main-edited",
    root_id: "mindfs",
    name: "Main edited session",
    updated_at: "2026-12-21T10:01:00Z",
    related_worktree: {
      root_id: "mindfs",
      path: "d:/mindfs/",
      branch: "main",
    },
  },
  {
    key: "wt-session",
    session_key: "wt-session",
    root_id: "mindfs",
    source: "worktree",
    name: "Worktree session",
    updated_at: "2026-12-21T10:02:00Z",
    related_worktree: {
      root_id: "mindfs",
      path: WT_A_PATH,
      branch: "session-1221-01",
    },
  },
  {
    key: "wt-task",
    session_key: "wt-task",
    root_id: "mindfs",
    task_id: "task-5",
    name: "Task worktree session",
    updated_at: "2026-12-21T10:03:00Z",
    related_worktree: {
      root_id: "mindfs",
      path: WT_B_PATH,
      branch: "feat/badge-ui",
    },
  },
];

const GROUPS: ProjectSessionGroup[] = [
  {
    rootId: "mindfs",
    rootName: "mindfs",
    totalCount: SESSIONS.length,
    sessions: SESSIONS,
  },
];

function Fixture() {
  const mode = new URLSearchParams(location.search).get("mode") || "single";
  const [clickedWorktree, setClickedWorktree] = useState("");
  const activeSession = SESSIONS[3];
  const headerBadge = resolveSessionWorktreeBadge(activeSession.related_worktree, {
    rootPath: ROOT_PATH,
  });

  return (
    <I18nProvider>
      <div style={{ display: "flex", flexDirection: "column", height: "100vh", width: "360px" }}>
        <SessionHeader
          title={activeSession.name || ""}
          sessionKey={activeSession.key}
          rootId="mindfs"
          worktree={headerBadge}
          onWorktreeClick={(path) => setClickedWorktree(path)}
        />
        <output data-testid="clicked-worktree">{clickedWorktree}</output>
        {mode === "grouped" || mode === "flat" ? (
          <MultiProjectSessionList
            groups={GROUPS}
            viewMode={mode}
            selectedKey="wt-session"
            selectedRootId="mindfs"
            rootPathsById={{ mindfs: ROOT_PATH }}
          />
        ) : (
          <SessionList
            sessions={SESSIONS}
            selectedKey="wt-session"
            rootPath={ROOT_PATH}
            rootPathsById={{ mindfs: ROOT_PATH }}
          />
        )}
      </div>
    </I18nProvider>
  );
}

createRoot(document.getElementById("root")!).render(<Fixture />);
