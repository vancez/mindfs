package usecase

import (
	"context"
	"fmt"
	"mindfs/server/internal/agent"
	agenttypes "mindfs/server/internal/agent/types"
	rootfs "mindfs/server/internal/fs"
	"mindfs/server/internal/session"
	"testing"
	"time"
)

func TestValidateEditTarget(t *testing.T) {
	now := time.Now()
	s := &session.Session{Type: session.TypeChat, Exchanges: []session.Exchange{
		{Seq: 1, Role: "user", Content: "first", Timestamp: now},
		{Seq: 2, Role: "agent", Content: "reply", Timestamp: now},
		{Seq: 3, Role: "user", Content: "wrong", Timestamp: now},
	}}
	for _, tc := range []struct {
		seq   int
		text  string
		stamp time.Time
		valid bool
	}{
		{3, "wrong", now, true}, {0, "wrong", now, true}, {1, "first", now, false}, {3, "changed", now, false}, {3, "wrong", now.Add(time.Second), false},
	} {
		_, err := ValidateEditTarget(s, EditSessionMessageInput{Seq: tc.seq, OriginalContent: tc.text, OriginalTimestamp: tc.stamp})
		if (err == nil) != tc.valid {
			t.Fatalf("%+v: %v", tc, err)
		}
	}
	s.TaskID = "task"
	if _, err := ValidateEditTarget(s, EditSessionMessageInput{Seq: 3, OriginalContent: "wrong", OriginalTimestamp: now}); err != nil {
		t.Fatalf("open task chat rejected: %v", err)
	}
	s.ClosedAt = &now
	if _, err := ValidateEditTarget(s, EditSessionMessageInput{Seq: 3, OriginalContent: "wrong", OriginalTimestamp: now}); err == nil {
		t.Fatal("closed task session accepted")
	}
}

type editTestRegistry struct {
	*commandTestRegistry
	pool *agent.Pool
}

func (r *editTestRegistry) GetAgentPool() *agent.Pool { return r.pool }

func TestEditForkFailureKeepsOriginalHistory(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("edit", "edit", t.TempDir())
	m := session.NewManager(root)
	s, err := m.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	for i, text := range []string{"first", "answer", "wrong", "reply"} {
		role := "user"
		if i%2 == 1 {
			role = "agent"
		}
		if err := m.AddExchangeForAgent(ctx, s, role, text, "codex", "", "", ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.UpdateAgentState(ctx, s, "codex", 4, "old"); err != nil {
		t.Fatal(err)
	}
	pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "codex", Protocol: agent.ProtocolCodexSDK, Command: "unused"}}})
	defer pool.CloseAll()
	uc := Service{Registry: &editTestRegistry{commandTestRegistry: &commandTestRegistry{root: root, manager: m}, pool: pool}}
	target := s.Exchanges[2]
	_, _, err = uc.PrepareEditedSession(ctx, EditSessionMessageInput{RootID: root.ID, Key: s.Key, Seq: 3, OriginalContent: target.Content, OriginalTimestamp: target.Timestamp})
	if err == nil {
		t.Fatal("expected missing native fork resolver failure")
	}
	unchanged, _ := m.Get(ctx, s.Key, 0)
	binding, _ := m.FindAgentBinding(ctx, s.Key, "codex")
	if len(unchanged.Exchanges) != 4 || unchanged.HistoryRevision != 0 || binding == nil || binding.AgentSessionID != "old" {
		t.Fatal("failed preparation changed original history")
	}
	if _, err := m.ReplaceHistoryBefore(ctx, s.Key, target, nil); err != nil {
		t.Fatal(err)
	}
	// A stale sequence cursor needs the full prefix after an edit, even when
	// the server now has fewer messages than the client's previous cursor.
	full, err := uc.GetSession(ctx, GetSessionInput{RootID: root.ID, Key: s.Key, Seq: 4, HistoryRevision: 0})
	if err != nil || len(full.Exchanges) != 2 || full.HistoryRevision != 1 {
		t.Fatalf("stale cursor: %+v %v", full, err)
	}
	delta, err := uc.GetSession(ctx, GetSessionInput{RootID: root.ID, Key: s.Key, Seq: 2, HistoryRevision: 1})
	if err != nil || len(delta.Exchanges) != 0 {
		t.Fatalf("current cursor: %+v %v", delta, err)
	}
}

func TestPrepareEditedSessionAlignsNativeTurnsWithWakeupsAndSteer(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("edit", "edit", t.TempDir())
	m := session.NewManager(root)
	s, err := m.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "antigravity"})
	if err != nil {
		t.Fatal(err)
	}

	// Reproduce a session with 1 mid-turn steer (in turn 1) and 3 background-wakeup
	// turns split into two MindFS agent exchanges each:
	// MindFS has 11 agent exchanges before seq=20, while native has only 10 turns
	// (including the edited seq=20 turn). Forking must align to native turn 9.
	add := func(role, content string) int {
		if err := m.AddExchangeForAgent(ctx, s, role, content, "antigravity", "gemini-4-neon", "", "high"); err != nil {
			t.Fatal(err)
		}
		return s.Exchanges[len(s.Exchanges)-1].Seq
	}

	add("user", "design custom scheme")
	seq2 := add("agent", "plan before editing code")
	if err := m.AddExchangeAux(ctx, s.Key, session.ExchangeAux{
		Seq: seq2,
		SteerUser: &session.SteerUserAux{
			ID:        "steer-1",
			Content:   "do not edit code yet",
			Status:    "sent",
			Timestamp: time.Now(),
		},
	}); err != nil {
		t.Fatal(err)
	}
	add("user", "proceed with implementation")
	add("agent", "running tests in background")
	add("agent", "implementation and tests finished")
	add("user", "remove editor presets")
	add("agent", "re-running tests after removing presets")
	add("agent", "removed all editor presets")
	add("user", "how are spaces escaped")
	add("agent", "spaces become %20")
	add("user", "does it include file prefix")
	add("agent", "no file prefix is added")
	add("user", "show win/mac/linux examples")
	add("agent", "here are three OS scripts")
	add("user", "how to register scheme")
	add("agent", "registry, plist, and desktop file")
	add("user", "compact the popover layout")
	add("agent", "verifying compact layout tests")
	prevSeq := add("agent", "compact layout complete")
	targetSeq := add("user", "put scripts and docs in repo (typo)")
	replySeq := add("agent", "")
	if err := m.AddExchangeAux(ctx, s.Key, session.ExchangeAux{
		Seq: replySeq,
		ToolCall: &agenttypes.ToolCall{
			CallID: "call-tail",
			Title:  "run_command",
			Status: "completed",
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.UpdateAgentState(ctx, s, "antigravity", replySeq, "ag-conv-1"); err != nil {
		t.Fatal(err)
	}

	nativeExchanges := []agenttypes.ImportedExchange{
		{Role: "user", Content: "design custom scheme\n\n[REPLY_TIPS]"},
		{Role: "agent", Aux: []agenttypes.ImportedExchangeAux{{ToolCall: &agenttypes.ToolCall{CallID: "c1", Title: "read"}}}},
		{Role: "user", Content: "do not edit code yet"},
		{Role: "agent", Content: "plan before editing code"},
		{Role: "user", Content: "proceed with implementation\n\n[REPLY_TIPS]"},
		{Role: "agent", Content: "running tests in background\n\nimplementation and tests finished"},
		{Role: "user", Content: "remove editor presets\n\n[REPLY_TIPS]"},
		{Role: "agent", Content: "re-running tests after removing presets\n\nremoved all editor presets"},
		{Role: "user", Content: "how are spaces escaped"},
		{Role: "agent", Content: "spaces become %20"},
		{Role: "user", Content: "does it include file prefix"},
		{Role: "agent", Content: "no file prefix is added"},
		{Role: "user", Content: "show win/mac/linux examples"},
		{Role: "agent", Content: "here are three OS scripts"},
		{Role: "user", Content: "how to register scheme"},
		{Role: "agent", Content: "registry, plist, and desktop file"},
		{Role: "user", Content: "compact the popover layout\n\n[REPLY_TIPS]"},
		{Role: "agent", Content: "verifying compact layout tests\n\ncompact layout complete"},
		{Role: "user", Content: "put scripts and docs in repo (typo)\n\n[REPLY_TIPS]"},
		{Role: "agent", Aux: []agenttypes.ImportedExchangeAux{{ToolCall: &agenttypes.ToolCall{CallID: "call-tail", Title: "run_command"}}}},
	}

	pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{
		Name:     "antigravity",
		Protocol: agent.ProtocolAntigravityRPC,
		Command:  "unused",
	}}})
	defer pool.CloseAll()
	var capturedOpen agenttypes.OpenSessionInput
	pool.SetOpenSessionOverride(func(_ context.Context, _ agent.Protocol, _ agent.Definition, in agenttypes.OpenSessionInput) (agenttypes.Session, error) {
		capturedOpen = in
		return &mockBTWAgentSession{sessionID: "ag-conv-forked"}, nil
	})

	imp := &mockBTWImporter{
		agentName: "antigravity",
		importFn: func(_ context.Context, in agenttypes.ImportExternalSessionInput) (agenttypes.ImportedExternalSession, error) {
			if in.AgentSessionID != "ag-conv-1" {
				t.Fatalf("import agent_session_id = %q, want ag-conv-1", in.AgentSessionID)
			}
			return agenttypes.ImportedExternalSession{
				Agent:          "antigravity",
				AgentSessionID: "ag-conv-1",
				Exchanges:      nativeExchanges,
			}, nil
		},
		resolveFn: func(_ context.Context, in agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error) {
			if in.AgentTurnIndex > 10 {
				return agenttypes.ResolveForkPointOutput{}, fmt.Errorf("agent turn index %d out of range (have 10): %w", in.AgentTurnIndex, agenttypes.ErrForkPointTurnUnavailable)
			}
			if in.AgentTurnIndex != 9 {
				t.Fatalf("resolved AgentTurnIndex = %d, want 9", in.AgentTurnIndex)
			}
			return agenttypes.ResolveForkPointOutput{
				Kind:                 agenttypes.ForkPointAntigravityStep,
				AgentSessionID:       "ag-conv-1",
				AntigravityStepIndex: 190,
			}, nil
		},
	}

	uc := Service{Registry: &btwTestRegistry{
		commandTestRegistry: &commandTestRegistry{root: root, manager: m},
		pool:                pool,
		importers:           map[string]agenttypes.ExternalSessionImporter{"antigravity": imp},
	}}

	target := s.Exchanges[targetSeq-1]
	updated, editedTarget, err := uc.PrepareEditedSession(ctx, EditSessionMessageInput{
		RootID:            root.ID,
		Key:               s.Key,
		Seq:               target.Seq,
		OriginalContent:   target.Content,
		OriginalTimestamp: target.Timestamp,
	})
	if err != nil {
		t.Fatalf("PrepareEditedSession err: %v", err)
	}
	if editedTarget.Seq != targetSeq {
		t.Fatalf("editedTarget.Seq = %d, want %d", editedTarget.Seq, targetSeq)
	}
	if capturedOpen.ForkPoint.AntigravityStepIndex != 190 {
		t.Fatalf("fork step index = %d, want 190", capturedOpen.ForkPoint.AntigravityStepIndex)
	}
	if len(updated.Exchanges) != prevSeq {
		t.Fatalf("len(updated.Exchanges) = %d, want %d", len(updated.Exchanges), prevSeq)
	}
	binding, err := m.FindAgentBinding(ctx, s.Key, "antigravity")
	if err != nil || binding == nil {
		t.Fatalf("binding missing: %v %+v", err, binding)
	}
	if binding.AgentSessionID != "ag-conv-forked" || binding.AgentCtxSeq != prevSeq {
		t.Fatalf("unexpected binding: %+v", binding)
	}
}

func TestPrepareEditedSessionSkipsEmptyAgentTurnBeforeTarget(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("edit", "edit", t.TempDir())
	m := session.NewManager(root)
	s, err := m.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "antigravity"})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct{ role, text string }{
		{"user", "first prompt"},
		{"agent", "first reply"},
		{"user", "cancelled prompt"},
		{"agent", ""},
		{"user", "latest prompt to edit"},
	} {
		if err := m.AddExchangeForAgent(ctx, s, item.role, item.text, "antigravity", "", "", ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.UpdateAgentState(ctx, s, "antigravity", 2, "ag-conv-empty"); err != nil {
		t.Fatal(err)
	}

	pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{
		Name:     "antigravity",
		Protocol: agent.ProtocolAntigravityRPC,
		Command:  "unused",
	}}})
	defer pool.CloseAll()
	pool.SetOpenSessionOverride(func(_ context.Context, _ agent.Protocol, _ agent.Definition, _ agenttypes.OpenSessionInput) (agenttypes.Session, error) {
		return &mockBTWAgentSession{sessionID: "ag-conv-forked"}, nil
	})

	imp := &mockBTWImporter{
		agentName: "antigravity",
		importFn: func(_ context.Context, _ agenttypes.ImportExternalSessionInput) (agenttypes.ImportedExternalSession, error) {
			return agenttypes.ImportedExternalSession{
				Agent:          "antigravity",
				AgentSessionID: "ag-conv-empty",
				Exchanges: []agenttypes.ImportedExchange{
					{Role: "user", Content: "first prompt"},
					{Role: "agent", Content: "first reply"},
				},
			}, nil
		},
		resolveFn: func(_ context.Context, in agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error) {
			if in.AgentTurnIndex != 1 {
				t.Fatalf("AgentTurnIndex = %d, want 1", in.AgentTurnIndex)
			}
			return agenttypes.ResolveForkPointOutput{
				Kind:                 agenttypes.ForkPointAntigravityStep,
				AgentSessionID:       "ag-conv-empty",
				AntigravityStepIndex: 1,
			}, nil
		},
	}

	uc := Service{Registry: &btwTestRegistry{
		commandTestRegistry: &commandTestRegistry{root: root, manager: m},
		pool:                pool,
		importers:           map[string]agenttypes.ExternalSessionImporter{"antigravity": imp},
	}}

	target := s.Exchanges[4]
	if _, _, err := uc.PrepareEditedSession(ctx, EditSessionMessageInput{
		RootID:            root.ID,
		Key:               s.Key,
		Seq:               target.Seq,
		OriginalContent:   target.Content,
		OriginalTimestamp: target.Timestamp,
	}); err != nil {
		t.Fatalf("PrepareEditedSession err: %v", err)
	}
	binding, err := m.FindAgentBinding(ctx, s.Key, "antigravity")
	if err != nil || binding == nil || binding.AgentCtxSeq != 2 {
		t.Fatalf("unexpected binding: %v %+v", err, binding)
	}
}

func TestPrepareEditedSessionAlignsInsideBTWSession(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("edit", "edit", t.TempDir())
	m := session.NewManager(root)
	s, err := m.Create(ctx, session.CreateInput{
		Type:   session.TypeChat,
		Agent:  "antigravity",
		Source: `{"type":"btw","session_key":"parent-1","agent":"antigravity","agent_session_id":"ag-parent"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct{ role, text string }{
		{"user", "btw q1"},
		{"agent", "btw a1"},
		{"user", "btw q2 typo"},
		{"agent", "btw a2"},
	} {
		if err := m.AddExchangeForAgent(ctx, s, item.role, item.text, "antigravity", "", "", ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.UpdateAgentState(ctx, s, "antigravity", 4, "ag-btw-1"); err != nil {
		t.Fatal(err)
	}

	pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{
		Name:     "antigravity",
		Protocol: agent.ProtocolAntigravityRPC,
		Command:  "unused",
	}}})
	defer pool.CloseAll()
	pool.SetOpenSessionOverride(func(_ context.Context, _ agent.Protocol, _ agent.Definition, _ agenttypes.OpenSessionInput) (agenttypes.Session, error) {
		return &mockBTWAgentSession{sessionID: "ag-btw-forked"}, nil
	})

	imp := &mockBTWImporter{
		agentName: "antigravity",
		importFn: func(_ context.Context, _ agenttypes.ImportExternalSessionInput) (agenttypes.ImportedExternalSession, error) {
			return agenttypes.ImportedExternalSession{
				Agent:          "antigravity",
				AgentSessionID: "ag-btw-1",
				Exchanges: []agenttypes.ImportedExchange{
					{Role: "user", Content: "parent q1"},
					{Role: "agent", Content: "parent a1"},
					{Role: "user", Content: "parent q2"},
					{Role: "agent", Content: "parent a2"},
					{Role: "user", Content: "btw q1"},
					{Role: "agent", Content: "btw a1"},
					{Role: "user", Content: "btw q2 typo"},
					{Role: "agent", Content: "btw a2"},
				},
			}, nil
		},
		resolveFn: func(_ context.Context, in agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error) {
			if in.AgentTurnIndex != 3 {
				t.Fatalf("AgentTurnIndex = %d, want 3 (after parent turns 1..2 and btw turn 3)", in.AgentTurnIndex)
			}
			return agenttypes.ResolveForkPointOutput{
				Kind:                 agenttypes.ForkPointAntigravityStep,
				AgentSessionID:       "ag-btw-1",
				AntigravityStepIndex: 5,
			}, nil
		},
	}

	uc := Service{Registry: &btwTestRegistry{
		commandTestRegistry: &commandTestRegistry{root: root, manager: m},
		pool:                pool,
		importers:           map[string]agenttypes.ExternalSessionImporter{"antigravity": imp},
	}}

	target := s.Exchanges[2]
	if _, _, err := uc.PrepareEditedSession(ctx, EditSessionMessageInput{
		RootID:            root.ID,
		Key:               s.Key,
		Seq:               target.Seq,
		OriginalContent:   target.Content,
		OriginalTimestamp: target.Timestamp,
	}); err != nil {
		t.Fatalf("PrepareEditedSession err: %v", err)
	}
}

func TestForkSessionAlignsNativeTurnsWithWakeupsAndSteer(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("fork", "fork", t.TempDir())
	m := session.NewManager(root)
	s, err := m.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "antigravity"})
	if err != nil {
		t.Fatal(err)
	}
	add := func(role, text string) int {
		if err := m.AddExchangeForAgent(ctx, s, role, text, "antigravity", "gemini-4-neon", "", "high"); err != nil {
			t.Fatal(err)
		}
		return s.Exchanges[len(s.Exchanges)-1].Seq
	}
	add("user", "turn 1")
	seq2 := add("agent", "turn 1 reply after steer")
	if err := m.AddExchangeAux(ctx, s.Key, session.ExchangeAux{
		Seq: seq2,
		SteerUser: &session.SteerUserAux{
			ID:        "steer-1",
			Content:   "steer 1",
			Status:    "sent",
			Timestamp: time.Now(),
		},
	}); err != nil {
		t.Fatal(err)
	}
	add("user", "turn 2")
	wakeupFirstSeq := add("agent", "running tests")
	wakeupSecondSeq := add("agent", "tests passed")
	if err := m.UpdateAgentState(ctx, s, "antigravity", wakeupSecondSeq, "ag-fork-src"); err != nil {
		t.Fatal(err)
	}

	nativeExchanges := []agenttypes.ImportedExchange{
		{Role: "user", Content: "turn 1"},
		{Role: "agent", Aux: []agenttypes.ImportedExchangeAux{{ToolCall: &agenttypes.ToolCall{CallID: "c1", Title: "read"}}}},
		{Role: "user", Content: "steer 1"},
		{Role: "agent", Content: "turn 1 reply after steer"},
		{Role: "user", Content: "turn 2"},
		{Role: "agent", Content: "running tests\n\ntests passed"},
	}

	pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{
		Name:     "antigravity",
		Protocol: agent.ProtocolAntigravityRPC,
		Command:  "unused",
	}}})
	defer pool.CloseAll()
	pool.SetOpenSessionOverride(func(_ context.Context, _ agent.Protocol, _ agent.Definition, _ agenttypes.OpenSessionInput) (agenttypes.Session, error) {
		return &mockBTWAgentSession{sessionID: "ag-fork-dst"}, nil
	})

	for _, forkSeq := range []int{wakeupFirstSeq, wakeupSecondSeq} {
		imp := &mockBTWImporter{
			agentName: "antigravity",
			importFn: func(_ context.Context, _ agenttypes.ImportExternalSessionInput) (agenttypes.ImportedExternalSession, error) {
				return agenttypes.ImportedExternalSession{
					Agent:          "antigravity",
					AgentSessionID: "ag-fork-src",
					Exchanges:      nativeExchanges,
				}, nil
			},
			resolveFn: func(_ context.Context, in agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error) {
				if in.AgentTurnIndex != 3 {
					t.Fatalf("forkSeq=%d resolved AgentTurnIndex = %d, want 3", forkSeq, in.AgentTurnIndex)
				}
				return agenttypes.ResolveForkPointOutput{
					Kind:                 agenttypes.ForkPointAntigravityStep,
					AgentSessionID:       "ag-fork-src",
					AntigravityStepIndex: 11,
				}, nil
			},
		}
		uc := Service{Registry: &btwTestRegistry{
			commandTestRegistry: &commandTestRegistry{root: root, manager: m},
			pool:                pool,
			importers:           map[string]agenttypes.ExternalSessionImporter{"antigravity": imp},
		}}
		out, err := uc.ForkSession(ctx, ForkSessionInput{RootID: root.ID, Key: s.Key, Seq: forkSeq})
		if err != nil {
			t.Fatalf("ForkSession(seq=%d) err: %v", forkSeq, err)
		}
		if out.Session == nil || len(out.Session.Exchanges) != forkSeq {
			t.Fatalf("ForkSession(seq=%d) unexpected output: %+v", forkSeq, out.Session)
		}
	}
}
