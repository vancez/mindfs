package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/preferences"
	"mindfs/server/internal/session"
)

func TestExternalSessionDeltaAfterCtxSeqSkipsCopiedPrefix(t *testing.T) {
	exchanges := []agenttypes.ImportedExchange{
		{Role: "user", Content: "u1"},
		{Role: "agent", Content: "a1"},
		{Role: "user", Content: "u2"},
		{Role: "agent", Content: "a2"},
	}
	delta := externalSessionDeltaAfterCtxSeq(exchanges, 2)
	if len(delta) != 2 {
		t.Fatalf("len(delta) = %d, want 2", len(delta))
	}
	if delta[0].Content != "u2" || delta[1].Content != "a2" {
		t.Fatalf("delta = %#v", delta)
	}
}

func TestExternalSessionDeltaAfterCtxSeqReturnsEmptyWhenFullySynced(t *testing.T) {
	exchanges := []agenttypes.ImportedExchange{
		{Role: "user", Content: "u1"},
		{Role: "agent", Content: "a1"},
	}
	if delta := externalSessionDeltaAfterCtxSeq(exchanges, 2); len(delta) != 0 {
		t.Fatalf("delta = %#v, want empty", delta)
	}
}

func TestSyncExternalSessionDeltaFastDoesNotApplyCtxSeqToFilteredImport(t *testing.T) {
	root := fs.NewRootInfo("root", "Root", t.TempDir())
	manager := session.NewManager(root)
	created, err := manager.Create(context.Background(), session.CreateInput{
		Type:  session.TypeChat,
		Agent: "codex",
		Name:  "Imported",
	})
	if err != nil {
		t.Fatal(err)
	}
	lastTimestamp := time.Date(2026, 6, 27, 10, 0, 0, 0, time.UTC)
	if err := manager.AddExchangeForAgentAt(context.Background(), created, "user", "old", "codex", "", "", "", lastTimestamp); err != nil {
		t.Fatal(err)
	}
	current, err := manager.Get(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.UpdateAgentState(context.Background(), current, "codex", 10, "external-1"); err != nil {
		t.Fatal(err)
	}
	importer := &syncDeltaTestImporter{
		exchanges: []agenttypes.ImportedExchange{
			{Role: "user", Content: "new user", Timestamp: lastTimestamp.Add(time.Minute)},
			{Role: "agent", Content: "new agent", Timestamp: lastTimestamp.Add(2 * time.Minute)},
		},
	}
	svc := &Service{Registry: &syncDeltaTestRegistry{
		root:     root,
		manager:  manager,
		importer: importer,
	}}
	out, err := svc.SyncExternalSessionDelta(context.Background(), SyncExternalSessionDeltaInput{
		RootID: root.ID,
		Key:    created.Key,
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.ImportedCount != 2 {
		t.Fatalf("ImportedCount = %d, want 2", out.ImportedCount)
	}
	if importer.input.AfterTimestamp.IsZero() {
		t.Fatal("AfterTimestamp is zero, want fast sync to pass last timestamp")
	}
	latest, err := manager.Get(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(latest.Exchanges) != 3 {
		t.Fatalf("len(exchanges) = %d, want 3", len(latest.Exchanges))
	}
	if got := latest.Exchanges[1].Content; got != "new user" {
		t.Fatalf("exchange[1] = %q, want new user", got)
	}
	if got := latest.Exchanges[2].Content; got != "new agent" {
		t.Fatalf("exchange[2] = %q, want new agent", got)
	}
}

func TestSyncExternalSessionDeltaSkipsLiveSubagentChild(t *testing.T) {
	ctx := context.Background()
	root := fs.NewRootInfo("root", "Root", t.TempDir())
	manager := session.NewManager(root)
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "antigravity", Name: "parent"})
	if err != nil {
		t.Fatal(err)
	}
	child, err := manager.Create(ctx, session.CreateInput{
		Type:             session.TypeChat,
		ParentSessionKey: parent.Key,
		ParentToolCallID: "subagent-child-1",
		Agent:            "antigravity",
		Name:             "Sleeper Agent 1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.AddExchangeForAgentAt(ctx, child, "user", "initial prompt", "antigravity", "", "", "", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	markLiveSubagentChild(child.Key)
	if err := manager.UpsertAgentBinding(ctx, session.AgentBinding{
		SessionKey:     child.Key,
		Agent:          "antigravity",
		AgentSessionID: "child-1",
	}); err != nil {
		t.Fatal(err)
	}
	importer := &syncDeltaTestImporter{
		exchanges: []agenttypes.ImportedExchange{
			{Role: "agent", Content: "Both sleeps completed", Timestamp: time.Now().UTC().Add(time.Second)},
		},
	}
	svc := &Service{Registry: &syncDeltaTestRegistry{
		root:     root,
		manager:  manager,
		importer: importer,
	}}
	out, err := svc.SyncExternalSessionDelta(ctx, SyncExternalSessionDeltaInput{
		RootID: root.ID,
		Key:    child.Key,
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.ImportedCount != 0 {
		t.Fatalf("ImportedCount = %d, want 0 for live subagent child", out.ImportedCount)
	}
	latest, err := manager.Get(ctx, child.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(latest.Exchanges) != 1 || latest.Exchanges[0].Content != "initial prompt" {
		t.Fatalf("live child exchanges changed: %#v", latest.Exchanges)
	}
}

func TestImportExternalSessionOnlyPersistsSelectedAuxKinds(t *testing.T) {
	root := fs.NewRootInfo("root", "Root", t.TempDir())
	manager := session.NewManager(root)
	importer := &syncDeltaTestImporter{
		exchanges: []agenttypes.ImportedExchange{
			{Role: "user", Content: "inspect"},
			{
				Role:    "agent",
				Content: "done",
				Aux: []agenttypes.ImportedExchangeAux{{
					Line: 0,
					ToolCall: &agenttypes.ToolCall{
						CallID:  "read-1",
						Title:   "read README",
						Status:  "complete",
						Kind:    agenttypes.ToolKindRead,
						RawType: "tool_use",
						Meta:    map[string]any{"output": "contents"},
					},
				}, {
					Line: 0,
					ToolCall: &agenttypes.ToolCall{
						CallID: "execute-1",
						Title:  "go test ./...",
						Status: "complete",
						Kind:   agenttypes.ToolKindExecute,
					},
				}, {
					Line: 0,
					ToolCall: &agenttypes.ToolCall{
						CallID: "edit-1",
						Title:  "main.go",
						Status: "complete",
						Kind:   agenttypes.ToolKindEdit,
					},
				}, {
					Line: 0,
					ToolCall: &agenttypes.ToolCall{
						CallID: "plan-1",
						Title:  "update plan",
						Status: "complete",
						Kind:   agenttypes.ToolKindThink,
					},
				}, {
					Line: 0,
					ToolCall: &agenttypes.ToolCall{
						CallID: "ask-1",
						Title:  "ask user",
						Status: "complete",
						Kind:   agenttypes.ToolKindAskUser,
					},
				}, {
					Line: 0,
					ToolCall: &agenttypes.ToolCall{
						CallID: "web-1",
						Title:  "DeepSeek Harness ACP",
						Status: "complete",
						Kind:   agenttypes.ToolKindWebSearch,
					},
				}, {
					Line: 0,
					ToolCall: &agenttypes.ToolCall{
						CallID: "other-1",
						Title:  "view_image",
						Status: "complete",
						Kind:   agenttypes.ToolKindOther,
					},
				}},
			},
		},
	}
	svc := &Service{Registry: &syncDeltaTestRegistry{
		root:     root,
		manager:  manager,
		importer: importer,
	}}

	out, err := svc.ImportExternalSession(context.Background(), ImportExternalSessionInput{
		RootID:         root.ID,
		Agent:          "codex",
		AgentSessionID: "external-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	executeCall, err := manager.GetFullToolCall(context.Background(), out.SessionKey, "execute-1")
	if err != nil {
		t.Fatal(err)
	}
	if executeCall.Kind != agenttypes.ToolKindExecute {
		t.Fatalf("execute tool call = %#v", executeCall)
	}
	editCall, err := manager.GetFullToolCall(context.Background(), out.SessionKey, "edit-1")
	if err != nil {
		t.Fatal(err)
	}
	if editCall.Kind != agenttypes.ToolKindEdit {
		t.Fatalf("edit tool call = %#v", editCall)
	}
	planCall, err := manager.GetFullToolCall(context.Background(), out.SessionKey, "plan-1")
	if err != nil {
		t.Fatal(err)
	}
	if planCall.Kind != agenttypes.ToolKindThink {
		t.Fatalf("plan tool call = %#v", planCall)
	}
	askCall, err := manager.GetFullToolCall(context.Background(), out.SessionKey, "ask-1")
	if err != nil {
		t.Fatal(err)
	}
	if askCall.Kind != agenttypes.ToolKindAskUser {
		t.Fatalf("ask-user tool call = %#v", askCall)
	}
	webCall, err := manager.GetFullToolCall(context.Background(), out.SessionKey, "web-1")
	if err != nil {
		t.Fatal(err)
	}
	if webCall.Kind != agenttypes.ToolKindWebSearch {
		t.Fatalf("web tool call = %#v", webCall)
	}
	otherCall, err := manager.GetFullToolCall(context.Background(), out.SessionKey, "other-1")
	if err != nil {
		t.Fatal(err)
	}
	if otherCall.Kind != agenttypes.ToolKindOther {
		t.Fatalf("other tool call = %#v", otherCall)
	}
	if _, err := manager.GetFullToolCall(context.Background(), out.SessionKey, "read-1"); err == nil {
		t.Fatal("read tool call was persisted, want it filtered")
	}
}

func TestImportExternalSessionCreatesNativeSubagentSession(t *testing.T) {
	ctx := context.Background()
	root := fs.NewRootInfo("root", "Root", t.TempDir())
	manager := session.NewManager(root)
	importer := &syncDeltaTestImporter{
		exchanges: []agenttypes.ImportedExchange{{Role: "user", Content: "delegate"}},
		subagents: []agenttypes.ImportedSubagentSession{{
			AgentSessionID:   "child-agent-1",
			ParentToolCallID: "spawn-1",
			Title:            "Investigate tests",
			Cursor:           agenttypes.ExternalSessionCursor{SourcePath: "/agent/child.jsonl", Offset: 100, ModTimeUnixNano: 123},
			Exchanges: []agenttypes.ImportedExchange{
				{Role: "user", Content: "inspect tests"},
				{Role: "agent", Content: "done"},
			},
		}},
	}
	svc := &Service{Registry: &syncDeltaTestRegistry{root: root, manager: manager, importer: importer}}
	out, err := svc.ImportExternalSession(ctx, ImportExternalSessionInput{
		RootID: root.ID, Agent: "codex", AgentSessionID: "parent-agent",
	})
	if err != nil {
		t.Fatal(err)
	}
	binding, err := manager.FindAgentBindingByAgentSession(ctx, "codex", "child-agent-1")
	if err != nil {
		t.Fatal(err)
	}
	if binding == nil {
		t.Fatal("subagent binding not created")
	}
	child, err := manager.Get(ctx, binding.SessionKey, 0)
	if err != nil {
		t.Fatal(err)
	}
	if child.ParentSessionKey != out.SessionKey || child.ParentToolCallID != "spawn-1" {
		t.Fatalf("subagent parent = (%q, %q), want (%q, spawn-1)", child.ParentSessionKey, child.ParentToolCallID, out.SessionKey)
	}
	if child.Name != "Investigate tests" || len(child.Exchanges) != 2 {
		t.Fatalf("subagent = %#v", child)
	}
	if binding.ExternalCursor() != importer.subagents[0].Cursor {
		t.Fatalf("child cursor not persisted: %+v", binding)
	}
	importer.subagents[0].Unchanged = true
	importer.subagents[0].Exchanges = nil
	parent, err := manager.Get(ctx, out.SessionKey, 0)
	if err != nil {
		t.Fatal(err)
	}
	count, err := syncImportedSubagentSessions(ctx, manager, parent, "codex", importer.subagents)
	if err != nil || count != 0 {
		t.Fatalf("unchanged child sync: count=%d err=%v", count, err)
	}
	latest, err := manager.Get(ctx, child.Key, 0)
	if err != nil || len(latest.Exchanges) != 2 {
		t.Fatalf("unchanged child history: %+v %v", latest, err)
	}
}

func TestSyncImportedSubagentSessionsAdoptsLiveChild(t *testing.T) {
	ctx := context.Background()
	root := fs.NewRootInfo("root", "Root", t.TempDir())
	manager := session.NewManager(root)
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "parent"})
	if err != nil {
		t.Fatal(err)
	}
	child, err := manager.Create(ctx, session.CreateInput{
		Type:             session.TypeChat,
		ParentSessionKey: parent.Key,
		ParentToolCallID: "tool-1",
		Agent:            "claude",
		Name:             "live child",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.AddExchangeForAgent(ctx, child, "user", "do work", "claude", "default", "medium", "off"); err != nil {
		t.Fatal(err)
	}
	if err := manager.AddExchangeForAgent(ctx, child, "agent", "done", "claude", "default", "medium", "off"); err != nil {
		t.Fatal(err)
	}
	// Production overwrites the router binding with the synthetic runtime id
	// when the live reply finishes.
	if err := manager.UpdateAgentState(ctx, child, "claude", 2, "tool-1"); err != nil {
		t.Fatal(err)
	}

	item := agenttypes.ImportedSubagentSession{
		AgentSessionID:   "claude-subagent:agent-1",
		ParentToolCallID: "tool-1",
		Title:            "live child",
		Cursor:           agenttypes.ExternalSessionCursor{SourcePath: "/agent/child.jsonl", Offset: 10, ModTimeUnixNano: 20},
		Exchanges: []agenttypes.ImportedExchange{
			{Role: "user", Content: "do work"},
			{Role: "agent", Content: "done"},
		},
	}
	count, err := syncImportedSubagentSessions(ctx, manager, parent, "claude", []agenttypes.ImportedSubagentSession{item})
	if err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("importedCount = %d, want 0 for adopted live child", count)
	}
	children, err := manager.List(ctx, session.ListOptions{ParentSessionKey: parent.Key})
	if err != nil {
		t.Fatal(err)
	}
	if len(children) != 1 || children[0].Key != child.Key {
		t.Fatalf("children = %#v, want the single live child", children)
	}
	binding, err := manager.FindAgentBindingByAgentSession(ctx, "claude", "claude-subagent:agent-1")
	if err != nil {
		t.Fatal(err)
	}
	if binding == nil || binding.SessionKey != child.Key {
		t.Fatalf("binding = %#v, want live child re-bound to the external id", binding)
	}
	latest, err := manager.Get(ctx, child.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(latest.Exchanges) != 2 || latest.Exchanges[0].Role != "user" || latest.Exchanges[1].Content != "done" {
		t.Fatalf("adopted exchanges = %#v", latest.Exchanges)
	}

	item.Unchanged = true
	item.Exchanges = nil
	count, err = syncImportedSubagentSessions(ctx, manager, parent, "claude", []agenttypes.ImportedSubagentSession{item})
	if err != nil || count != 0 {
		t.Fatalf("unchanged adopted sync: count=%d err=%v", count, err)
	}
	latest, err = manager.Get(ctx, child.Key, 0)
	if err != nil || len(latest.Exchanges) != 2 {
		t.Fatalf("unchanged adopted history: %+v %v", latest, err)
	}
}

func TestImportExternalSessionPersistsPlanAux(t *testing.T) {
	ctx := context.Background()
	root := fs.NewRootInfo("root", "Root", t.TempDir())
	manager := session.NewManager(root)
	importer := &syncDeltaTestImporter{
		exchanges: []agenttypes.ImportedExchange{{
			Role: "agent",
			Aux: []agenttypes.ImportedExchangeAux{{
				Plan: &agenttypes.PlanUpdate{Content: "# Plan\n\n- Step"},
			}},
		}},
	}
	svc := &Service{Registry: &syncDeltaTestRegistry{root: root, manager: manager, importer: importer}}
	out, err := svc.ImportExternalSession(ctx, ImportExternalSessionInput{
		RootID: root.ID, Agent: "codex", AgentSessionID: "external-plan",
	})
	if err != nil {
		t.Fatal(err)
	}
	aux, err := manager.GetExchangeAux(ctx, out.SessionKey, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(aux[1]) != 1 || aux[1][0].Plan == nil || aux[1][0].Plan.Content != "# Plan\n\n- Step" {
		t.Fatalf("persisted aux = %#v", aux)
	}
}

type syncDeltaTestImporter struct {
	input     agenttypes.ImportExternalSessionInput
	calls     int
	exchanges []agenttypes.ImportedExchange
	subagents []agenttypes.ImportedSubagentSession
}

func (i *syncDeltaTestImporter) AgentName() string { return "codex" }

func (i *syncDeltaTestImporter) ListExternalSessions(context.Context, agenttypes.ListExternalSessionsInput) (agenttypes.ListExternalSessionsResult, error) {
	return agenttypes.ListExternalSessionsResult{}, nil
}

func (i *syncDeltaTestImporter) ImportExternalSession(_ context.Context, in agenttypes.ImportExternalSessionInput) (agenttypes.ImportedExternalSession, error) {
	i.calls++
	i.input = in
	return agenttypes.ImportedExternalSession{
		Agent:          i.AgentName(),
		AgentSessionID: in.AgentSessionID,
		Cwd:            in.RootPath,
		Exchanges:      i.exchanges,
		Subagents:      i.subagents,
	}, nil
}

type syncDeltaTestRegistry struct {
	root     fs.RootInfo
	manager  *session.Manager
	importer agenttypes.ExternalSessionImporter
}

func (r *syncDeltaTestRegistry) GetRoot(rootID string) (fs.RootInfo, error) {
	if rootID != r.root.ID {
		return fs.RootInfo{}, errors.New("root not found")
	}
	return r.root, nil
}

func (r *syncDeltaTestRegistry) GetSessionManager(string) (*session.Manager, error) {
	return r.manager, nil
}

func (r *syncDeltaTestRegistry) UpsertRoot(string) (fs.RootInfo, error) {
	return fs.RootInfo{}, errors.New("not implemented")
}

func (r *syncDeltaTestRegistry) RemoveRoot(string) (fs.RootInfo, error) {
	return fs.RootInfo{}, errors.New("not implemented")
}

func (r *syncDeltaTestRegistry) RenameRoot(string, string, string) (fs.RootInfo, error) {
	return fs.RootInfo{}, errors.New("not implemented")
}

func (r *syncDeltaTestRegistry) ListRoots() []fs.RootInfo { return nil }

func (r *syncDeltaTestRegistry) GetAgentPool() *agent.Pool { return nil }

func (r *syncDeltaTestRegistry) GetPreferences() *preferences.Store { return nil }

func (r *syncDeltaTestRegistry) GetExternalSessionImporter(string) (agenttypes.ExternalSessionImporter, error) {
	return r.importer, nil
}

func (r *syncDeltaTestRegistry) GetProber() *agent.Prober { return nil }

func (r *syncDeltaTestRegistry) GetCandidateRegistry() *CandidateRegistry { return nil }

func (r *syncDeltaTestRegistry) GetFileWatcher(string, *session.Manager) (*fs.SharedFileWatcher, error) {
	return nil, nil
}

func (r *syncDeltaTestRegistry) ReleaseFileWatcher(string, string) {}

func TestSyncExternalSessionDeltaSkipsActiveTurn(t *testing.T) {
	ctx := context.Background()
	root := fs.NewRootInfo("root", "Root", t.TempDir())
	manager := session.NewManager(root)
	created, err := manager.Create(ctx, session.CreateInput{
		Type:  session.TypeChat,
		Agent: "codex",
		Name:  "Active out-of-turn session",
	})
	if err != nil {
		t.Fatal(err)
	}
	lastTimestamp := time.Date(2026, 6, 27, 10, 0, 0, 0, time.UTC)
	if err := manager.AddExchangeForAgentAt(ctx, created, "user", "existing", "codex", "", "", "", lastTimestamp); err != nil {
		t.Fatal(err)
	}
	current, err := manager.Get(ctx, created.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.UpdateAgentState(ctx, current, "codex", 1, "external-1"); err != nil {
		t.Fatal(err)
	}
	importer := &syncDeltaTestImporter{
		exchanges: []agenttypes.ImportedExchange{
			{Role: "user", Content: "existing", Timestamp: lastTimestamp},
			{
				Role:      "agent",
				Content:   "half streamed reply",
				Timestamp: lastTimestamp.Add(time.Minute),
				Aux: []agenttypes.ImportedExchangeAux{{
					Line: 0,
					ToolCall: &agenttypes.ToolCall{
						CallID: "call-partial",
						Title:  "partial tool",
						Status: "running",
						Kind:   agenttypes.ToolKindExecute,
					},
				}},
			},
		},
	}
	svc := &Service{Registry: &syncDeltaTestRegistry{
		root:     root,
		manager:  manager,
		importer: importer,
	}}

	// Out-of-turn continuations register an active turn without setting a
	// pending user exchange; neither fast nor full sync may import mid-turn.
	registerActiveTurn(root.ID, created.Key, func() {})
	defer unregisterActiveTurn(root.ID, created.Key)
	for _, full := range []bool{false, true} {
		out, err := svc.SyncExternalSessionDelta(ctx, SyncExternalSessionDeltaInput{
			RootID: root.ID,
			Key:    created.Key,
			Full:   full,
		})
		if err != nil {
			t.Fatalf("full=%v sync err: %v", full, err)
		}
		if out.ImportedCount != 0 {
			t.Fatalf("full=%v ImportedCount = %d, want 0 during active turn", full, out.ImportedCount)
		}
		latest, err := manager.Get(ctx, created.Key, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(latest.Exchanges) != 1 || latest.Exchanges[0].Content != "existing" {
			t.Fatalf("full=%v mid-turn exchanges = %#v, want only existing", full, latest.Exchanges)
		}
	}
	if importer.calls != 0 {
		t.Fatalf("importer called %d times during active turn, want 0", importer.calls)
	}

	unregisterActiveTurn(root.ID, created.Key)
	out, err := svc.SyncExternalSessionDelta(ctx, SyncExternalSessionDeltaInput{
		RootID: root.ID,
		Key:    created.Key,
		Full:   true,
	})
	if err != nil {
		t.Fatalf("post-turn sync err: %v", err)
	}
	if out.ImportedCount != 1 {
		t.Fatalf("post-turn ImportedCount = %d, want 1", out.ImportedCount)
	}
	latest, err := manager.Get(ctx, created.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(latest.Exchanges) != 2 || latest.Exchanges[1].Content != "half streamed reply" || latest.Exchanges[1].Seq != 2 {
		t.Fatalf("post-turn exchanges = %#v, want reply at seq 2", latest.Exchanges)
	}
	aux, err := manager.GetExchangeAux(ctx, created.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(aux[2]) != 1 || aux[2][0].ToolCall == nil || aux[2][0].ToolCall.CallID != "call-partial" {
		t.Fatalf("aux = %#v, want tool call attached to seq 2", aux)
	}
}

func TestSyncImportedSubagentSessionsSkipsLiveChildMidTurnImports(t *testing.T) {
	ctx := context.Background()
	root := fs.NewRootInfo("root", "Root", t.TempDir())
	manager := session.NewManager(root)
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "parent"})
	if err != nil {
		t.Fatal(err)
	}
	child, err := manager.Create(ctx, session.CreateInput{
		Type:             session.TypeChat,
		ParentSessionKey: parent.Key,
		ParentToolCallID: "tool-1",
		Agent:            "claude",
		Name:             "live child",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.AddExchangeForAgent(ctx, child, "user", "do work", "claude", "default", "medium", "off"); err != nil {
		t.Fatal(err)
	}
	markLiveSubagentChild(child.Key)
	// The live router creates the durable binding before the first turn ends.
	if err := manager.UpsertAgentBinding(ctx, session.AgentBinding{
		SessionKey:     child.Key,
		Agent:          "claude",
		AgentSessionID: "claude-subagent:agent-1",
	}); err != nil {
		t.Fatal(err)
	}
	item := agenttypes.ImportedSubagentSession{
		AgentSessionID:   "claude-subagent:agent-1",
		ParentToolCallID: "tool-1",
		Title:            "live child",
		Cursor:           agenttypes.ExternalSessionCursor{SourcePath: "/agent/child.jsonl", Offset: 10, ModTimeUnixNano: 20},
		Exchanges: []agenttypes.ImportedExchange{
			{Role: "user", Content: "do work"},
			{Role: "agent", Content: "", Aux: []agenttypes.ImportedExchangeAux{{
				ToolCall: &agenttypes.ToolCall{CallID: "call-child-bash", Kind: agenttypes.ToolKindExecute},
			}}},
		},
	}
	count, err := syncImportedSubagentSessions(ctx, manager, parent, "claude", []agenttypes.ImportedSubagentSession{item})
	if err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("mid-turn live import count = %d, want 0", count)
	}
	latest, err := manager.Get(ctx, child.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(latest.Exchanges) != 1 || latest.Exchanges[0].Content != "do work" {
		t.Fatalf("mid-turn live child exchanges = %#v, want only seeded prompt", latest.Exchanges)
	}

	// Live turn finishes and persists its reply; the aligned transcript delta
	// must not append duplicates either.
	if err := manager.AddExchangeForAgent(ctx, latest, "agent", "done", "claude", "default", "medium", "off"); err != nil {
		t.Fatal(err)
	}
	latest, err = manager.Get(ctx, child.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.UpdateAgentState(ctx, latest, "claude", len(latest.Exchanges), "claude-subagent:agent-1"); err != nil {
		t.Fatal(err)
	}
	item.Cursor = agenttypes.ExternalSessionCursor{SourcePath: "/agent/child.jsonl", Offset: 25, ModTimeUnixNano: 30}
	item.Exchanges = []agenttypes.ImportedExchange{
		{Role: "user", Content: "do work"},
		{Role: "agent", Content: "done"},
	}
	count, err = syncImportedSubagentSessions(ctx, manager, parent, "claude", []agenttypes.ImportedSubagentSession{item})
	if err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("post-finish live import count = %d, want 0", count)
	}
	latest, err = manager.Get(ctx, child.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(latest.Exchanges) != 2 || latest.Exchanges[0].Content != "do work" || latest.Exchanges[1].Content != "done" {
		t.Fatalf("final live child exchanges = %#v", latest.Exchanges)
	}
}

func TestImportExternalSessionPersistsImportedThoughtsOnSubagents(t *testing.T) {
	ctx := context.Background()
	root := fs.NewRootInfo("root", "Root", t.TempDir())
	manager := session.NewManager(root)
	importer := &syncDeltaTestImporter{
		exchanges: []agenttypes.ImportedExchange{
			{Role: "user", Content: "delegate"},
			{Role: "agent", Content: "finished"},
		},
		subagents: []agenttypes.ImportedSubagentSession{{
			AgentSessionID:   "claude-subagent:child-1",
			ParentToolCallID: "tool-agent-1",
			Title:            "Explore",
			Exchanges: []agenttypes.ImportedExchange{
				{Role: "user", Content: "inspect"},
				{
					Role:    "agent",
					Content: "found it",
					Aux: []agenttypes.ImportedExchangeAux{
						{Line: 0, Thought: "Check the importer first."},
						{
							Line: 0,
							ToolCall: &agenttypes.ToolCall{
								CallID: "exec-1",
								Title:  "ls",
								Status: "complete",
								Kind:   agenttypes.ToolKindExecute,
							},
						},
					},
				},
			},
		}},
	}
	svc := &Service{Registry: &syncDeltaTestRegistry{
		root:     root,
		manager:  manager,
		importer: importer,
	}}
	out, err := svc.ImportExternalSession(ctx, ImportExternalSessionInput{
		RootID:         root.ID,
		Agent:          "claude",
		AgentSessionID: "parent-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	children, err := manager.List(ctx, session.ListOptions{ParentSessionKey: out.SessionKey})
	if err != nil || len(children) != 1 {
		t.Fatalf("children = %#v err=%v, want 1", children, err)
	}
	loaded, err := manager.Get(ctx, children[0].Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	auxBySeq, err := manager.GetExchangeAux(ctx, children[0].Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	auxItems := auxBySeq[loaded.Exchanges[1].Seq]
	if len(auxItems) != 2 {
		t.Fatalf("aux items = %#v, want 2", auxItems)
	}
	if auxItems[0].Thought != "Check the importer first." || auxItems[0].ThoughtID == "" || auxItems[0].Line != 0 {
		t.Fatalf("aux[0] = %#v, want imported thought", auxItems[0])
	}
	if auxItems[1].ToolCall == nil || auxItems[1].ToolCall.CallID != "exec-1" {
		t.Fatalf("aux[1] = %#v, want execute tool call", auxItems[1])
	}
}
