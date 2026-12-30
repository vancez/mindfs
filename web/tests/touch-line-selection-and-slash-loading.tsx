import React, { useRef, useState } from "react";
import { createRoot } from "react-dom/client";
import { ActionBar } from "../src/components/ActionBar";
import { CodeViewer, type CodeLineRange } from "../src/components/CodeViewer";
import { GitDiffViewer } from "../src/components/GitDiffViewer";
import { AppShell } from "../src/layout/AppShell";
import { I18nProvider } from "../src/i18n";
import { bootstrapService } from "../src/services/bootstrap";
import { e2eeService } from "../src/services/e2ee";
import type { Session } from "../src/services/session";
import "../src/index.css";

bootstrapService.canUseProtectedAPI = () => true;
e2eeService.protectedFetch = (input, init) => fetch(input, init);
e2eeService.parseProtectedJSONResponse = (response) => response.json();

const SAMPLE_CODE = Array.from({ length: 60 }, (_, idx) => `const line${idx + 1} = ${idx + 1};`).join("\n");

const SAMPLE_DIFF = {
  path: "src/example.ts",
  status: "M",
  source: "worktree" as const,
  additions: 3,
  deletions: 1,
  content: [
    "@@ -1,5 +1,7 @@",
    " const a = 1;",
    "-const oldVal = 2;",
    "+const newVal = 2;",
    "+const extra = 3;",
    " const b = 4;",
    "+const c = 5;",
    " const d = 6;",
  ].join("\n"),
};

const READY_SESSION: Session = {
  key: "session-parent-1",
  root_id: "mindfs",
  type: "chat",
  agent: "claude",
  agent_session_id: "claude-real-id",
  name: "Parent Session",
  created_at: "2026-12-30T10:00:00Z",
  updated_at: "2026-12-30T10:00:00Z",
  exchanges: [],
};

function Fixture() {
  const mode = new URLSearchParams(window.location.search).get("view") || "code";
  const [codeRanges, setCodeRanges] = useState<CodeLineRange[]>([]);
  const [diffRanges, setDiffRanges] = useState<CodeLineRange[]>([]);
  const [leftOpen, setLeftOpen] = useState(false);
  const [attachedFileContexts, setAttachedFileContexts] = useState<
    Array<{ filePath: string; fileName: string }>
  >([]);
  const codeScrollRef = useRef<HTMLDivElement | null>(null);

  if (mode === "diff") {
    return (
      <I18nProvider>
        <div style={{ height: "100vh", display: "flex", flexDirection: "column" }}>
          <div data-testid="diff-ranges">{JSON.stringify(diffRanges)}</div>
          <GitDiffViewer
            diff={SAMPLE_DIFF}
            root="mindfs"
            selectedLineRanges={diffRanges}
            onLineSelectionChange={(selection) => setDiffRanges(selection?.lineRanges || [])}
          />
        </div>
      </I18nProvider>
    );
  }

  if (mode === "slash") {
    const attachOnRequest = new URLSearchParams(window.location.search).get("attachFile") === "1";
    return (
      <I18nProvider>
        <div
          data-onboarding="shell"
          style={{
            height: "100%",
            width: "100%",
            display: "flex",
            flexDirection: "column",
            justifyContent: "flex-end",
            background: "var(--content-bg)",
            paddingTop: "var(--mindfs-safe-area-top, 0px)",
            boxSizing: "border-box",
            overflow: "hidden",
          }}
        >
          <div style={{ flex: 1 }} />
          <ActionBar
            currentRootId="mindfs"
            currentSession={READY_SESSION}
            status="connected"
            attachedFileContexts={attachedFileContexts}
            onRequestFileContext={
              attachOnRequest
                ? () => {
                    setAttachedFileContexts([
                      { filePath: "src/example.ts", fileName: "example.ts" },
                    ]);
                  }
                : undefined
            }
            onNewSession={() => {}}
            onSelectProject={() => {}}
            onSelectSession={() => {}}
          />
        </div>
      </I18nProvider>
    );
  }

  return (
    <I18nProvider>
      <AppShell
        leftOpen={leftOpen}
        rightOpen={false}
        onOpenLeft={() => setLeftOpen(true)}
        onCloseLeft={() => setLeftOpen(false)}
        onOpenRight={() => {}}
        onCloseRight={() => {}}
        sidebar={<div data-testid="left-drawer">Sidebar</div>}
        rightSidebar={<div />}
        footer={<div />}
        main={
          <div style={{ height: "100vh", display: "flex", flexDirection: "column" }}>
            <div data-testid="drawer-state" data-left={leftOpen ? "open" : "closed"} />
            <div data-testid="code-ranges">{JSON.stringify(codeRanges)}</div>
            <div
              ref={codeScrollRef}
              data-testid="code-scroll"
              style={{ flex: 1, minHeight: 0, overflow: "auto" }}
            >
              <CodeViewer
                content={SAMPLE_CODE}
                ext="ts"
                selectedLineRanges={codeRanges}
                onLineRangesChange={setCodeRanges}
                scrollContainerRef={codeScrollRef}
              />
            </div>
          </div>
        }
      />
    </I18nProvider>
  );
}

createRoot(document.getElementById("root")!).render(<Fixture />);
