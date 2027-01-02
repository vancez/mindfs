package usecase

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
	rootfs "mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

func TestOutOfTurnObserverSilentlyUpdatesSettledBackgroundToolCall(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("root-bg-tool", "root-bg-tool", t.TempDir())
	manager := session.NewManager(root)
	created, err := manager.Create(ctx, session.CreateInput{
		Type:  session.TypeChat,
		Agent: "antigravity",
		Name:  "Idle background session",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := manager.AddExchangeForAgent(ctx, created, "user", "start the dev server", "antigravity", "", "", ""); err != nil {
		t.Fatalf("seed user exchange: %v", err)
	}
	if err := manager.AddExchangeForAgent(ctx, created, "agent", "Started it in the background.", "antigravity", "", "", ""); err != nil {
		t.Fatalf("seed agent exchange: %v", err)
	}
	call := agenttypes.ToolCall{
		CallID:  "toolu-bg-1",
		Title:   "npm run dev",
		Status:  "in_progress",
		Kind:    agenttypes.ToolKindExecute,
		Content: []agenttypes.ToolCallContentItem{{Type: "text", Text: "$ npm run dev"}},
	}
	if err := manager.AddExchangeAux(ctx, created.Key, session.ExchangeAux{Seq: 2, Line: 0, ToolCall: &call}); err != nil {
		t.Fatalf("seed tool call aux: %v", err)
	}

	runtimeSess := &fakeUsecaseAgentSession{id: "agy-ext-1"}
	svc := &Service{Registry: uploadTestRegistry{root: root}}
	var started int
	var streamed []agenttypes.Event
	obs := svc.attachOutOfTurnObserver(outOfTurnConfig{
		RootID:         root.ID,
		SessionKey:     created.Key,
		Agent:          "antigravity",
		RootAbs:        root.RootPath,
		ManagedRootAbs: root.RootPath,
		Root:           root,
		Manager:        manager,
		Runtime:        runtimeSess,
		OnStart: func(OutOfTurnStart) {
			started++
		},
		OnUpdate: func(ev agenttypes.Event) {
			streamed = append(streamed, ev)
		},
	})
	defer deactivateOutOfTurnObserver(ctx, created.Key)
	obs.Start()

	runtimeSess.onUpdate(agenttypes.Event{
		Type: agenttypes.EventTypeToolUpdate,
		Data: agenttypes.ToolCall{
			CallID: "toolu-bg-1",
			Status: "completed",
			Kind:   agenttypes.ToolKindExecute,
			Content: []agenttypes.ToolCallContentItem{{
				Type: "text",
				Text: "$ npm run dev\nlistening on :3000",
			}},
		},
	})

	if started != 0 {
		t.Fatalf("settled background tool call must not start an out-of-turn run, started=%d", started)
	}
	if len(streamed) != 1 {
		t.Fatalf("streamed = %#v, want 1 silent tool update", streamed)
	}
	if streamed[0].Type != agenttypes.EventTypeToolUpdate || !streamed[0].Silent {
		t.Fatalf("streamed[0] = %#v, want silent tool_update", streamed[0])
	}
	full, err := manager.GetFullToolCall(ctx, created.Key, "toolu-bg-1")
	if err != nil {
		t.Fatalf("get full tool call: %v", err)
	}
	if full.Status != "completed" {
		t.Fatalf("status = %q, want completed", full.Status)
	}
	if len(full.Content) == 0 || !strings.Contains(full.Content[0].Text, "listening on :3000") {
		t.Fatalf("content = %#v, want final output persisted", full.Content)
	}
}

func TestOutOfTurnObserverPersistsAndStreamsBackgroundContinuation(t *testing.T) {
	root := rootfs.NewRootInfo("root-bg", "root-bg", t.TempDir())
	manager := session.NewManager(root)
	created, err := manager.Create(context.Background(), session.CreateInput{
		Type:  session.TypeChat,
		Agent: "claude",
		Model: "sonnet",
		Name:  "Background wait session",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := manager.AddExchangeForAgent(context.Background(), created, "user", "fix outputs", "claude", "", "max", ""); err != nil {
		t.Fatalf("seed user exchange: %v", err)
	}
	if err := manager.AddExchangeForAgent(context.Background(), created, "agent", "Waiting in background.", "claude", "", "max", ""); err != nil {
		t.Fatalf("seed agent exchange: %v", err)
	}

	runtimeSess := &fakeUsecaseAgentSession{id: "claude-ext-1"}
	svc := &Service{Registry: uploadTestRegistry{root: root}}

	var bgSnapshots [][]agenttypes.BackgroundTask
	var started []OutOfTurnStart
	var streamed []agenttypes.Event
	var doneErrs []error

	obs := svc.attachOutOfTurnObserver(outOfTurnConfig{
		RootID:         root.ID,
		SessionKey:     created.Key,
		Agent:          "claude",
		Model:          "sonnet",
		Effort:         "max",
		RootAbs:        root.RootPath,
		ManagedRootAbs: root.RootPath,
		Root:           root,
		Manager:        manager,
		Runtime:        runtimeSess,
		OnBackgroundTasks: func(tasks []agenttypes.BackgroundTask) {
			cp := append([]agenttypes.BackgroundTask(nil), tasks...)
			bgSnapshots = append(bgSnapshots, cp)
		},
		OnStart: func(start OutOfTurnStart) {
			started = append(started, start)
		},
		OnUpdate: func(ev agenttypes.Event) {
			streamed = append(streamed, ev)
		},
		OnDone: func(err error) {
			doneErrs = append(doneErrs, err)
		},
	})
	defer deactivateOutOfTurnObserver(context.Background(), created.Key)

	// Events arriving while paused (before the previous turn's session.done)
	// must be buffered and replayed in exact order once Start() is called.
	runtimeSess.onUpdate(agenttypes.Event{
		Type: agenttypes.EventTypeBackgroundTasks,
		Data: agenttypes.BackgroundTasksUpdate{Tasks: []agenttypes.BackgroundTask{}},
	})
	runtimeSess.onUpdate(agenttypes.Event{
		Type: agenttypes.EventTypeThoughtChunk,
		Data: agenttypes.ThoughtChunk{Content: "Background command finished."},
	})
	if len(started) != 0 || len(bgSnapshots) != 0 {
		t.Fatalf("expected observer to stay paused until Start(), started=%d bg=%d", len(started), len(bgSnapshots))
	}

	obs.Start()

	runtimeSess.onUpdate(agenttypes.Event{
		Type: agenttypes.EventTypeToolCall,
		Data: agenttypes.ToolCall{
			CallID: "call-migrate",
			Title:  "Migrate songs",
			Status: "running",
			Kind:   agenttypes.ToolKindExecute,
		},
	})
	runtimeSess.onUpdate(agenttypes.Event{
		Type: agenttypes.EventTypeToolUpdate,
		Data: agenttypes.ToolCall{
			CallID: "call-migrate",
			Title:  "Migrate songs",
			Status: "complete",
			Kind:   agenttypes.ToolKindExecute,
		},
	})
	runtimeSess.onUpdate(agenttypes.Event{
		Type: agenttypes.EventTypeMessageChunk,
		Data: agenttypes.MessageChunk{Content: "Fixed and restarted."},
	})
	runtimeSess.onUpdate(agenttypes.Event{
		Type: agenttypes.EventTypeMessageDone,
		Data: agenttypes.MessageDone{
			ContextWindow: agenttypes.ContextWindow{TotalTokens: 12000, ModelContextWindow: 200000},
			TokenUsage:    &agenttypes.TokenUsage{InputTokens: 12000, OutputTokens: 321},
		},
	})

	if len(bgSnapshots) != 1 || len(bgSnapshots[0]) != 0 {
		t.Fatalf("bgSnapshots = %#v, want 1 empty snapshot", bgSnapshots)
	}
	if len(started) != 1 || started[0].BaseExchangeSeq != 2 || started[0].SessionTitle != "Background wait session" {
		t.Fatalf("started = %#v", started)
	}
	if len(doneErrs) != 1 || doneErrs[0] != nil {
		t.Fatalf("doneErrs = %#v", doneErrs)
	}
	if len(streamed) < 4 {
		t.Fatalf("expected streamed events, got %#v", streamed)
	}

	loaded, err := manager.Get(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	if len(loaded.Exchanges) != 3 {
		t.Fatalf("exchanges len = %d, want 3 (no synthetic user exchange)", len(loaded.Exchanges))
	}
	cont := loaded.Exchanges[2]
	if cont.Role != "agent" || cont.Content != "Fixed and restarted." {
		t.Fatalf("continuation exchange = %#v", cont)
	}
	if cont.TokenUsage == nil || cont.TokenUsage.OutputTokens != 321 {
		t.Fatalf("continuation token usage = %#v", cont.TokenUsage)
	}
	auxMap, err := manager.GetExchangeAux(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatalf("load aux: %v", err)
	}
	aux := auxMap[3]
	if len(aux) < 2 {
		t.Fatalf("expected persisted thought + tool aux for seq 3, got %#v", aux)
	}
}

func TestOutOfTurnObserverPersistsPostCompactContextWindow(t *testing.T) {
	root := rootfs.NewRootInfo("root-compact", "root-compact", t.TempDir())
	manager := session.NewManager(root)
	created, err := manager.Create(context.Background(), session.CreateInput{
		Type:  session.TypeChat,
		Agent: "claude",
		Model: "sonnet",
		Name:  "Compacting session",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	runtimeSess := &fakeUsecaseAgentSession{id: "claude-compact-1"}
	svc := &Service{Registry: uploadTestRegistry{root: root}}
	obs := svc.attachOutOfTurnObserver(outOfTurnConfig{
		RootID:         root.ID,
		SessionKey:     created.Key,
		Agent:          "claude",
		Model:          "sonnet",
		RootAbs:        root.RootPath,
		ManagedRootAbs: root.RootPath,
		Root:           root,
		Manager:        manager,
		Runtime:        runtimeSess,
	})
	defer deactivateOutOfTurnObserver(context.Background(), created.Key)
	obs.Start()

	// A background continuation compacts and produces no visible output: the
	// post-compact size arrives via context_update and must still be persisted
	// even though the silent message_done carries no context window.
	runtimeSess.onUpdate(agenttypes.Event{Type: agenttypes.EventTypeTurnStart})
	runtimeSess.onUpdate(agenttypes.Event{
		Type: agenttypes.EventTypeContextUpdate,
		Data: agenttypes.ContextUpdate{ContextWindow: agenttypes.ContextWindow{TotalTokens: 11462, ModelContextWindow: 1000000}},
	})
	runtimeSess.onUpdate(agenttypes.Event{Type: agenttypes.EventTypeMessageDone, Data: agenttypes.MessageDone{}})

	loaded, err := manager.Get(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	if loaded.LastContextWindow.TotalTokens != 11462 || loaded.LastContextWindow.ModelContextWindow != 1000000 {
		t.Fatalf("LastContextWindow = %#v, want post-compact context", loaded.LastContextWindow)
	}
}

func TestOutOfTurnObserverAppliesSilentContextUpdateWithoutStartingRun(t *testing.T) {
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := session.NewManager(root)
	created, err := manager.Create(context.Background(), session.CreateInput{
		Type:  session.TypeChat,
		Agent: "claude",
		Model: "sonnet",
		Name:  "Breakdown session",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	runtimeSess := &fakeUsecaseAgentSession{id: "claude-breakdown-1"}
	svc := &Service{Registry: uploadTestRegistry{root: root}}
	started := 0
	var forwarded []agenttypes.Event
	obs := svc.attachOutOfTurnObserver(outOfTurnConfig{
		RootID:         root.ID,
		SessionKey:     created.Key,
		Agent:          "claude",
		Model:          "sonnet",
		RootAbs:        root.RootPath,
		ManagedRootAbs: root.RootPath,
		Root:           root,
		Manager:        manager,
		Runtime:        runtimeSess,
		OnStart: func(OutOfTurnStart) {
			started++
		},
		OnUpdate: func(ev agenttypes.Event) {
			forwarded = append(forwarded, ev)
		},
	})
	defer deactivateOutOfTurnObserver(context.Background(), created.Key)
	obs.Start()

	wantCW := agenttypes.ContextWindow{
		TotalTokens:        42000,
		ModelContextWindow: 200000,
		Breakdown: &agenttypes.ContextBreakdown{
			TotalTokens:          42000,
			ModelContextWindow:   200000,
			AutoCompactThreshold: 170000,
			Categories: []agenttypes.ContextBreakdownCategory{
				{Key: "system_prompt", Tokens: 2000},
				{Key: "tool_results", Tokens: 40000},
			},
		},
	}
	runtimeSess.onUpdate(agenttypes.Event{
		Type:   agenttypes.EventTypeContextUpdate,
		Silent: true,
		Data:   agenttypes.ContextUpdate{ContextWindow: wantCW},
	})

	if started != 0 {
		t.Fatalf("started = %d, want 0 (silent context update must not open a turn)", started)
	}
	if len(forwarded) != 1 || forwarded[0].Type != agenttypes.EventTypeContextUpdate || !forwarded[0].Silent {
		t.Fatalf("forwarded = %#v, want 1 silent context_update", forwarded)
	}
	loaded, err := manager.Get(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	if !loaded.LastContextWindow.Equal(wantCW) {
		t.Fatalf("LastContextWindow = %#v, want %#v", loaded.LastContextWindow, wantCW)
	}
}

type fakeBackgroundTrackedSession struct {
	fakeUsecaseAgentSession
}

func (*fakeBackgroundTrackedSession) HasBackgroundTasks() bool { return false }
func (*fakeBackgroundTrackedSession) BackgroundTasks() []agenttypes.BackgroundTask {
	return nil
}

func TestSupportsOutOfTurnObserverRequiresBackgroundTaskTracker(t *testing.T) {
	if supportsOutOfTurnObserver(nil) {
		t.Fatal("nil session must not support out-of-turn observer")
	}
	if supportsOutOfTurnObserver(&fakeUsecaseAgentSession{id: "acp-1"}) {
		t.Fatal("sessions without BackgroundTaskTracker (such as ACP) must not attach out-of-turn observer")
	}
	if !supportsOutOfTurnObserver(&fakeBackgroundTrackedSession{fakeUsecaseAgentSession: fakeUsecaseAgentSession{id: "claude-1"}}) {
		t.Fatal("sessions implementing BackgroundTaskTracker should support out-of-turn observer")
	}
}

func TestOutOfTurnObserverTurnStartTriggersPendingWithoutTimelineNoise(t *testing.T) {
	root := rootfs.NewRootInfo("root-ts", "root-ts", t.TempDir())
	manager := session.NewManager(root)
	created, err := manager.Create(context.Background(), session.CreateInput{
		Type:  session.TypeChat,
		Agent: "antigravity",
		Name:  "TurnStart handoff",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := manager.AddExchangeForAgent(context.Background(), created, "user", "run bg", "antigravity", "", "", ""); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if err := manager.AddExchangeForAgent(context.Background(), created, "agent", "started bg", "antigravity", "", "", ""); err != nil {
		t.Fatalf("seed agent: %v", err)
	}

	runtimeSess := &fakeUsecaseAgentSession{id: "agy-1"}
	svc := &Service{Registry: uploadTestRegistry{root: root}}

	var started []OutOfTurnStart
	var streamed []agenttypes.Event
	var doneCount int

	obs := svc.attachOutOfTurnObserver(outOfTurnConfig{
		RootID:         root.ID,
		SessionKey:     created.Key,
		Agent:          "antigravity",
		RootAbs:        root.RootPath,
		ManagedRootAbs: root.RootPath,
		Root:           root,
		Manager:        manager,
		Runtime:        runtimeSess,
		OnStart: func(start OutOfTurnStart) {
			started = append(started, start)
		},
		OnUpdate: func(ev agenttypes.Event) {
			streamed = append(streamed, ev)
		},
		OnDone: func(err error) {
			doneCount++
		},
	})
	defer deactivateOutOfTurnObserver(context.Background(), created.Key)
	obs.Start()

	// TurnStart alone must immediately trigger OnStart (blue breathing dot)
	// without emitting any timeline stream event.
	runtimeSess.onUpdate(agenttypes.Event{Type: agenttypes.EventTypeTurnStart})
	if len(started) != 1 || started[0].BaseExchangeSeq != 2 {
		t.Fatalf("expected immediate OnStart on TurnStart, got %#v", started)
	}
	if len(streamed) != 0 {
		t.Fatalf("expected no streamed timeline events for TurnStart, got %#v", streamed)
	}

	runtimeSess.onUpdate(agenttypes.Event{
		Type: agenttypes.EventTypeMessageChunk,
		Data: agenttypes.MessageChunk{Content: "Background job finished."},
	})
	runtimeSess.onUpdate(agenttypes.Event{
		Type: agenttypes.EventTypeMessageDone,
		Data: agenttypes.MessageDone{},
	})

	if len(started) != 1 || doneCount != 1 {
		t.Fatalf("expected 1 start and 1 done, got starts=%d done=%d", len(started), doneCount)
	}
	loaded, err := manager.Get(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	if len(loaded.Exchanges) != 3 || loaded.Exchanges[2].Content != "Background job finished." {
		t.Fatalf("unexpected exchanges: %#v", loaded.Exchanges)
	}
}

func TestOutOfTurnObserverEmptyTurnCallsSilentDoneWithoutPersisting(t *testing.T) {
	root := rootfs.NewRootInfo("root-empty", "root-empty", t.TempDir())
	manager := session.NewManager(root)
	created, err := manager.Create(context.Background(), session.CreateInput{
		Type:  session.TypeChat,
		Agent: "antigravity",
		Name:  "Silent empty out-of-turn",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := manager.AddExchangeForAgent(context.Background(), created, "user", "hi", "antigravity", "", "", ""); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if err := manager.AddExchangeForAgent(context.Background(), created, "agent", "hello", "antigravity", "", "", ""); err != nil {
		t.Fatalf("seed agent: %v", err)
	}

	runtimeSess := &fakeUsecaseAgentSession{id: "agy-empty"}
	svc := &Service{Registry: uploadTestRegistry{root: root}}

	var doneCount, silentDoneCount int
	obs := svc.attachOutOfTurnObserver(outOfTurnConfig{
		RootID:         root.ID,
		SessionKey:     created.Key,
		Agent:          "antigravity",
		RootAbs:        root.RootPath,
		ManagedRootAbs: root.RootPath,
		Root:           root,
		Manager:        manager,
		Runtime:        runtimeSess,
		OnDone: func(err error) {
			doneCount++
		},
		OnSilentDone: func() {
			silentDoneCount++
		},
	})
	defer deactivateOutOfTurnObserver(context.Background(), created.Key)
	obs.Start()

	runtimeSess.onUpdate(agenttypes.Event{Type: agenttypes.EventTypeTurnStart})
	runtimeSess.onUpdate(agenttypes.Event{
		Type: agenttypes.EventTypeMessageDone,
		Data: agenttypes.MessageDone{
			TokenUsage: &agenttypes.TokenUsage{InputTokens: 10, OutputTokens: 0},
		},
	})

	if doneCount != 0 || silentDoneCount != 1 {
		t.Fatalf("expected done=0 silentDone=1, got done=%d silentDone=%d", doneCount, silentDoneCount)
	}
	loaded, err := manager.Get(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	if len(loaded.Exchanges) != 2 {
		t.Fatalf("expected no empty exchange persisted, got %d exchanges: %#v", len(loaded.Exchanges), loaded.Exchanges)
	}
}

func TestOutOfTurnContinuationFoldsExistingToolUpdateWithoutDuplicateBlock(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("root-bg-dup", "root-bg-dup", t.TempDir())
	manager := session.NewManager(root)
	created, err := manager.Create(ctx, session.CreateInput{
		Type:  session.TypeChat,
		Agent: "antigravity",
		Name:  "Background subagent session",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := manager.AddExchangeForAgent(ctx, created, "user", "spawn two sleep workers", "antigravity", "", "", ""); err != nil {
		t.Fatalf("seed user exchange: %v", err)
	}
	if err := manager.AddExchangeForAgent(ctx, created, "agent", "Started both workers.", "antigravity", "", "", ""); err != nil {
		t.Fatalf("seed agent exchange: %v", err)
	}
	call := agenttypes.ToolCall{
		CallID:  "subagent-child-1",
		Title:   "Sleep Worker B",
		Status:  "in_progress",
		Kind:    agenttypes.ToolKindTask,
		RawType: "claude_task",
		Meta:    map[string]any{"taskId": "child-1"},
	}
	if err := manager.AddExchangeAux(ctx, created.Key, session.ExchangeAux{Seq: 2, Line: 0, ToolCall: &call}); err != nil {
		t.Fatalf("seed subagent card aux: %v", err)
	}

	runtimeSess := &fakeUsecaseAgentSession{id: "agy-ext-dup"}
	svc := &Service{Registry: uploadTestRegistry{root: root}}
	var started int
	var streamed []agenttypes.Event
	obs := svc.attachOutOfTurnObserver(outOfTurnConfig{
		RootID:         root.ID,
		SessionKey:     created.Key,
		Agent:          "antigravity",
		RootAbs:        root.RootPath,
		ManagedRootAbs: root.RootPath,
		Root:           root,
		Manager:        manager,
		Runtime:        runtimeSess,
		OnStart: func(OutOfTurnStart) {
			started++
		},
		OnUpdate: func(ev agenttypes.Event) {
			streamed = append(streamed, ev)
		},
	})
	defer deactivateOutOfTurnObserver(ctx, created.Key)
	obs.Start()

	// Subagent B finishes while the parent is already streaming its
	// continuation reply: the completion update must update the original card
	// instead of adding a second "Sleep Worker B" block to the new turn.
	runtimeSess.onUpdate(agenttypes.Event{
		Type: agenttypes.EventTypeMessageChunk,
		Data: agenttypes.MessageChunk{Content: "Sleep Worker B finished."},
	})
	runtimeSess.onUpdate(agenttypes.Event{
		Type: agenttypes.EventTypeToolUpdate,
		Data: agenttypes.ToolCall{
			CallID:  "subagent-child-1",
			Title:   "Sleep Worker B",
			Status:  "completed",
			Kind:    agenttypes.ToolKindTask,
			RawType: "claude_task",
			Meta:    map[string]any{"taskId": "child-1"},
		},
	})
	runtimeSess.onUpdate(agenttypes.Event{
		Type: agenttypes.EventTypeMessageDone,
		Data: agenttypes.MessageDone{},
	})

	if started != 1 {
		t.Fatalf("expected one continuation turn, started=%d", started)
	}
	full, err := manager.GetFullToolCall(ctx, created.Key, "subagent-child-1")
	if err != nil {
		t.Fatalf("get full tool call: %v", err)
	}
	if full.Status != "completed" {
		t.Fatalf("original card status = %q, want completed", full.Status)
	}

	loaded, err := manager.Get(ctx, created.Key, 0)
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	if len(loaded.Exchanges) != 3 {
		t.Fatalf("expected user + original agent + continuation agent exchanges, got %d: %#v", len(loaded.Exchanges), loaded.Exchanges)
	}
	auxBySeq, err := manager.GetExchangeAux(ctx, created.Key, 0)
	if err != nil {
		t.Fatalf("load aux: %v", err)
	}
	cardEntries := 0
	for seq, entries := range auxBySeq {
		for _, entry := range entries {
			if entry.ToolCall == nil || entry.ToolCall.CallID != "subagent-child-1" {
				continue
			}
			cardEntries++
			if seq != 2 {
				t.Fatalf("duplicate card aux persisted at seq %d, want only seq 2: %#v", seq, entry.ToolCall)
			}
		}
	}
	if cardEntries != 1 {
		t.Fatalf("expected exactly 1 persisted aux entry for the subagent card, got %d (%#v)", cardEntries, auxBySeq)
	}

	sawSilentUpdate, sawStreamUpdate := false, false
	for _, ev := range streamed {
		if ev.Type != agenttypes.EventTypeToolUpdate {
			continue
		}
		if ev.Silent {
			sawSilentUpdate = true
		} else {
			sawStreamUpdate = true
		}
	}
	if !sawSilentUpdate || sawStreamUpdate {
		t.Fatalf("expected folded tool update to be silent only, got %#v", streamed)
	}
}

func TestClaudeSubagentRouterReuseEmitsImmediateTurnStart(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("root-sub", "root-sub", t.TempDir())
	manager := session.NewManager(root)
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "antigravity", Name: "parent"})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}

	var created []*session.Session
	var subEvents []agenttypes.Event
	newRouter := func() *claudeSubagentRouter {
		return newClaudeSubagentRouter(subagentSessionInput{
			RootID:  root.ID,
			Parent:  parent,
			Agent:   "antigravity",
			Manager: manager,
			OnCreated: func(child *session.Session) {
				created = append(created, child)
			},
			OnUpdate: func(sessionKey string, update agenttypes.Event) {
				subEvents = append(subEvents, update)
			},
		})
	}

	// Turn 1: create and finish child subagent.
	r1 := newRouter()
	r1.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeToolCall,
		Data: agenttypes.ToolCall{
			CallID:  "call-1",
			Kind:    agenttypes.ToolKindTask,
			RawType: "claude_task",
			Meta:    map[string]any{"taskId": "child-cid-1", "prompt": "Initial task"},
		},
	})
	r1.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageChunk,
		Data: agenttypes.MessageChunk{Content: "Done 1", ParentToolUseID: "call-1", TaskID: "child-cid-1"},
	})
	r1.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageDone,
		Data: agenttypes.MessageDone{ParentToolUseID: "call-1", TaskID: "child-cid-1"},
	})
	r1.FinishAll()

	if len(created) != 1 {
		t.Fatalf("created = %d, want 1", len(created))
	}

	// Turn 2: fresh router dispatches send_message to existing child-cid-1.
	// TurnStart must fire immediately on send_message before any child tool/text arrives.
	subEvents = nil
	r2 := newRouter()
	r2.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeToolCall,
		Data: agenttypes.ToolCall{
			CallID:  "call-2",
			Title:   "send_message",
			Status:  "completed",
			Kind:    agenttypes.ToolKindOther,
			RawType: "send_message",
			Meta:    map[string]any{"taskId": "child-cid-1", "prompt": "Follow-up task"},
		},
	})
	if len(created) != 1 {
		t.Fatalf("created after reuse = %d, want 1", len(created))
	}
	if len(subEvents) != 1 || subEvents[0].Type != agenttypes.EventTypeTurnStart {
		t.Fatalf("expected immediate TurnStart on send_message reuse, got %#v", subEvents)
	}

	// Child finishes Turn 2; then a same-turn send_message reopens it with another TurnStart.
	r2.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageChunk,
		Data: agenttypes.MessageChunk{Content: "Done 2", ParentToolUseID: "call-2", TaskID: "child-cid-1"},
	})
	r2.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageDone,
		Data: agenttypes.MessageDone{ParentToolUseID: "call-2", TaskID: "child-cid-1"},
	})

	subEvents = nil
	r2.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeToolCall,
		Data: agenttypes.ToolCall{
			CallID:  "call-3",
			Title:   "send_message",
			Status:  "completed",
			Kind:    agenttypes.ToolKindOther,
			RawType: "send_message",
			Meta:    map[string]any{"taskId": "child-cid-1", "prompt": "Third task"},
		},
	})
	if len(subEvents) != 1 || subEvents[0].Type != agenttypes.EventTypeTurnStart {
		t.Fatalf("expected immediate TurnStart on same-turn reopen, got %#v", subEvents)
	}
	r2.FinishAll()
}

type fakeBgSubagentRuntime struct {
	fakeUsecaseAgentSession
	tasks []agenttypes.BackgroundTask
}

func (f *fakeBgSubagentRuntime) HasBackgroundTasks() bool { return len(f.tasks) > 0 }
func (f *fakeBgSubagentRuntime) BackgroundTasks() []agenttypes.BackgroundTask {
	return append([]agenttypes.BackgroundTask(nil), f.tasks...)
}

func TestBackgroundSubagentSurvivesParentTurnAndDoesNotReopenOnCompletedTaskUpdate(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("root-sleep-sub", "root-sleep-sub", t.TempDir())
	manager := session.NewManager(root)
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "antigravity", Name: "parent"})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}
	if err := manager.AddExchangeForAgent(ctx, parent, "user", "spawn sleep subagent", "antigravity", "", "", ""); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if err := manager.AddExchangeForAgent(ctx, parent, "agent", "dispatched", "antigravity", "", "", ""); err != nil {
		t.Fatalf("seed agent: %v", err)
	}

	rt := &fakeBgSubagentRuntime{
		fakeUsecaseAgentSession: fakeUsecaseAgentSession{id: "agy-parent"},
		tasks: []agenttypes.BackgroundTask{
			{
				TaskID:      "subagent:child-sleep-1",
				ToolUseID:   "call-sleep-1",
				TaskType:    "subagent",
				Description: "Sleep Test Subagent",
			},
		},
	}

	var turn1SubEvents []agenttypes.Event
	var created []*session.Session
	router := newClaudeSubagentRouter(subagentSessionInput{
		RootID:  root.ID,
		Parent:  parent,
		Agent:   "antigravity",
		Manager: manager,
		OnCreated: func(child *session.Session) {
			created = append(created, child)
		},
		OnUpdate: func(sessionKey string, update agenttypes.Event) {
			turn1SubEvents = append(turn1SubEvents, update)
		},
	})

	// Turn 1: parent spawns subagent and child starts Start-Sleep.
	router.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeToolCall,
		Data: agenttypes.ToolCall{
			CallID:  "call-sleep-1",
			Title:   "Sleep Test Subagent",
			Status:  "running",
			Kind:    agenttypes.ToolKindTask,
			RawType: "claude_task",
			Meta:    map[string]any{"taskId": "child-sleep-1", "prompt": "Sleep 10s"},
		},
	})
	router.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeToolCall,
		Data: agenttypes.ToolCall{
			CallID: "child-cmd-1",
			Title:  "Start-Sleep 10",
			Status: "running",
			Kind:   agenttypes.ToolKindExecute,
			Meta:   map[string]any{"parentToolUseId": "call-sleep-1", "taskId": "child-sleep-1"},
		},
	})
	if len(created) != 1 {
		t.Fatalf("created = %d, want 1", len(created))
	}

	// Parent Turn 1 finishes while child-sleep-1 is still running in BackgroundTasks.
	// FinishExcept must keep the child open (no premature MessageDone!).
	router.FinishExcept(activeBackgroundSubagentIDs(rt))
	for _, ev := range turn1SubEvents {
		if ev.Type == agenttypes.EventTypeMessageDone {
			t.Fatalf("unexpected premature MessageDone on active background subagent during Turn 1 end")
		}
	}

	// Hand off router to outOfTurnObserver.
	svc := &Service{Registry: uploadTestRegistry{root: root}}
	var parentStarts int
	var ootSubEvents []agenttypes.Event
	obs := svc.attachOutOfTurnObserver(outOfTurnConfig{
		RootID:           root.ID,
		SessionKey:       parent.Key,
		Agent:            "antigravity",
		RootAbs:          root.RootPath,
		ManagedRootAbs:   root.RootPath,
		Root:             root,
		Manager:          manager,
		Runtime:          rt,
		InitialSubagents: router,
		OnStart: func(OutOfTurnStart) {
			parentStarts++
		},
		OnSubSessionCreated: func(child *session.Session) {
			created = append(created, child)
		},
		OnSubSessionUpdate: func(sessionKey string, update agenttypes.Event) {
			ootSubEvents = append(ootSubEvents, update)
		},
	})
	defer deactivateOutOfTurnObserver(ctx, parent.Key)
	obs.Start()

	// 10s later: child finishes sleep, emits reply + MessageDone, and watchSubagent
	// emits parent's completed claude_task ToolUpdate.
	rt.onUpdate(agenttypes.Event{
		Type: agenttypes.EventTypeToolUpdate,
		Data: agenttypes.ToolCall{
			CallID: "child-cmd-1",
			Title:  "Start-Sleep 10",
			Status: "completed",
			Kind:   agenttypes.ToolKindExecute,
			Meta:   map[string]any{"parentToolUseId": "call-sleep-1", "taskId": "child-sleep-1"},
		},
	})
	rt.onUpdate(agenttypes.Event{
		Type: agenttypes.EventTypeMessageChunk,
		Data: agenttypes.MessageChunk{
			Content:         "Sleep completed.",
			ParentToolUseID: "call-sleep-1",
			TaskID:          "child-sleep-1",
		},
	})
	rt.onUpdate(agenttypes.Event{
		Type: agenttypes.EventTypeMessageDone,
		Data: agenttypes.MessageDone{
			ParentToolUseID: "call-sleep-1",
			TaskID:          "child-sleep-1",
		},
	})
	rt.onUpdate(agenttypes.Event{
		Type: agenttypes.EventTypeToolUpdate,
		Data: agenttypes.ToolCall{
			CallID:  "call-sleep-1",
			Title:   "Sleep Test Subagent",
			Status:  "completed",
			Kind:    agenttypes.ToolKindTask,
			RawType: "claude_task",
			Meta:    map[string]any{"parentToolUseId": "call-sleep-1", "taskId": "child-sleep-1"},
		},
	})

	if parentStarts != 0 {
		t.Fatalf("child completion & terminal task update must not start a parent out-of-turn run, got parentStarts=%d", parentStarts)
	}
	if len(ootSubEvents) == 0 || ootSubEvents[len(ootSubEvents)-1].Type != agenttypes.EventTypeMessageDone {
		t.Fatalf("expected child's last event to be MessageDone (never reopened by completed ToolUpdate), got %#v", ootSubEvents)
	}
	for _, ev := range ootSubEvents {
		if ev.Type == agenttypes.EventTypeTurnStart {
			t.Fatalf("unexpected TurnStart reopening completed child: %#v", ootSubEvents)
		}
	}

	loadedChild, err := manager.Get(ctx, created[0].Key, 0)
	if err != nil {
		t.Fatalf("reload child: %v", err)
	}
	if len(loadedChild.Exchanges) != 2 || loadedChild.Exchanges[1].Content != "Sleep completed." {
		t.Fatalf("expected single consolidated child turn (user + agent), got %#v", loadedChild.Exchanges)
	}
}

func TestOutOfTurnFoldsReemittedToolCallIntoPersistedAux(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("root-fold-tc", "root-fold-tc", t.TempDir())
	manager := session.NewManager(root)
	created, err := manager.Create(ctx, session.CreateInput{
		Type:  session.TypeChat,
		Agent: "antigravity",
		Model: "gemini-4-neon",
		Name:  "Fold re-emitted tool call",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := manager.AddExchangeForAgent(ctx, created, "user", "run tests", "antigravity", "gemini-4-neon", "", ""); err != nil {
		t.Fatalf("add user exchange: %v", err)
	}
	if err := manager.AddExchangeForAgent(ctx, created, "agent", "running in background", "antigravity", "gemini-4-neon", "", ""); err != nil {
		t.Fatalf("add agent exchange: %v", err)
	}
	seedCall := agenttypes.ToolCall{
		CallID:  "call-bg-1",
		Title:   "run_command",
		Status:  "in_progress",
		Kind:    agenttypes.ToolKindExecute,
		RawType: "run_command",
	}
	if err := manager.AddExchangeAux(ctx, created.Key, session.ExchangeAux{
		Seq:      2,
		Line:     0,
		ToolCall: &seedCall,
	}); err != nil {
		t.Fatalf("seed aux: %v", err)
	}

	runtimeSess := &fakeUsecaseAgentSession{id: "agy-fold-1"}
	svc := &Service{Registry: uploadTestRegistry{root: root}}
	var started int
	var streamed []agenttypes.Event
	obs := svc.attachOutOfTurnObserver(outOfTurnConfig{
		RootID:         root.ID,
		SessionKey:     created.Key,
		Agent:          "antigravity",
		RootAbs:        root.RootPath,
		ManagedRootAbs: root.RootPath,
		Root:           root,
		Manager:        manager,
		Runtime:        runtimeSess,
		OnStart: func(OutOfTurnStart) {
			started++
		},
		OnUpdate: func(ev agenttypes.Event) {
			streamed = append(streamed, ev)
		},
	})
	defer deactivateOutOfTurnObserver(ctx, created.Key)
	obs.Start()

	// Simulate Antigravity re-emitting the completed background run_command as
	// EventTypeToolCall while idle (instead of EventTypeToolUpdate).
	runtimeSess.onUpdate(agenttypes.Event{
		Type: agenttypes.EventTypeToolCall,
		Data: agenttypes.ToolCall{
			CallID:     "call-bg-1",
			Title:      "go test ./...",
			Status:     "completed",
			Kind:       agenttypes.ToolKindExecute,
			RawType:    "run_command",
			DurationMs: 54000,
		},
	})

	if started != 0 {
		t.Fatalf("re-emitted background tool call must not start an out-of-turn run, started=%d", started)
	}
	if len(streamed) != 1 || streamed[0].Type != agenttypes.EventTypeToolUpdate || !streamed[0].Silent {
		t.Fatalf("streamed = %#v, want 1 silent EventTypeToolUpdate", streamed)
	}
	loaded, err := manager.Get(ctx, created.Key, 0)
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	if len(loaded.Exchanges) != 2 {
		t.Fatalf("exchanges = %d, want 2 (no phantom out-of-turn exchange)", len(loaded.Exchanges))
	}
	full, err := manager.GetFullToolCall(ctx, created.Key, "call-bg-1")
	if err != nil {
		t.Fatalf("get full tool call: %v", err)
	}
	if full.Title != "go test ./..." || full.Status != "completed" || full.DurationMs != 54000 {
		t.Fatalf("folded tool call = %#v, want completed go test ./...", full)
	}
}

func seedOutOfTurnRaceSession(t *testing.T, rootID string) (rootfs.RootInfo, *session.Manager, *session.Session) {
	t.Helper()
	ctx := context.Background()
	root := rootfs.NewRootInfo(rootID, rootID, t.TempDir())
	manager := session.NewManager(root)
	created, err := manager.Create(ctx, session.CreateInput{
		Type:  session.TypeChat,
		Agent: "claude",
		Model: "sonnet",
		Name:  "Concurrency session",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := manager.AddExchangeForAgent(ctx, created, "user", "run in background", "claude", "", "", ""); err != nil {
		t.Fatalf("seed user exchange: %v", err)
	}
	if err := manager.AddExchangeForAgent(ctx, created, "agent", "Started in background.", "claude", "", "", ""); err != nil {
		t.Fatalf("seed agent exchange: %v", err)
	}
	return root, manager, created
}

func waitObserverDeactivated(t *testing.T, sessionKey string) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		deactivateOutOfTurnObserver(context.Background(), sessionKey)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("deactivateOutOfTurnObserver hung waiting for run completion")
	}
}

func TestOutOfTurnObserverSerializesReplayAndLiveEvents(t *testing.T) {
	ctx := context.Background()
	root, manager, created := seedOutOfTurnRaceSession(t, "root-oot-replay")
	runtimeSess := &fakeUsecaseAgentSession{id: "claude-oot-replay"}
	svc := &Service{Registry: uploadTestRegistry{root: root}}

	emitEntered := make(chan struct{})
	releaseEmit := make(chan struct{})
	var blockOnce sync.Once
	var mu sync.Mutex
	var started int
	var doneCount int
	var streamed []string
	obs := svc.attachOutOfTurnObserver(outOfTurnConfig{
		RootID:         root.ID,
		SessionKey:     created.Key,
		Agent:          "claude",
		RootAbs:        root.RootPath,
		ManagedRootAbs: root.RootPath,
		Root:           root,
		Manager:        manager,
		Runtime:        runtimeSess,
		OnStart: func(OutOfTurnStart) {
			mu.Lock()
			started++
			mu.Unlock()
		},
		OnUpdate: func(ev agenttypes.Event) {
			if chunk, ok := ev.Data.(agenttypes.MessageChunk); ok {
				mu.Lock()
				streamed = append(streamed, chunk.Content)
				mu.Unlock()
			}
			blockOnce.Do(func() {
				close(emitEntered)
				<-releaseEmit
			})
		},
		OnDone: func(error) {
			mu.Lock()
			doneCount++
			mu.Unlock()
		},
	})

	// Buffered while paused: replay must process these in emission order.
	runtimeSess.onUpdate(agenttypes.Event{Type: agenttypes.EventTypeMessageChunk, Data: agenttypes.MessageChunk{Content: "A"}})
	runtimeSess.onUpdate(agenttypes.Event{Type: agenttypes.EventTypeMessageChunk, Data: agenttypes.MessageChunk{Content: "B"}})

	startDone := make(chan struct{})
	go func() {
		obs.Start()
		close(startDone)
	}()
	select {
	case <-emitEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("Start replay did not reach the first event")
	}

	// Live MessageDone arrives while replay is blocked inside the first chunk's
	// client emit. It must queue behind B and finish the same run exactly once.
	runtimeSess.onUpdate(agenttypes.Event{Type: agenttypes.EventTypeMessageDone, Data: agenttypes.MessageDone{}})
	close(releaseEmit)
	select {
	case <-startDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Start replay did not finish")
	}

	mu.Lock()
	startedCount, doneTotal := started, doneCount
	chunks := append([]string(nil), streamed...)
	mu.Unlock()
	if startedCount != 1 || doneTotal != 1 {
		t.Fatalf("expected exactly 1 run/done, got started=%d done=%d", startedCount, doneTotal)
	}
	if strings.Join(chunks, "") != "AB" {
		t.Fatalf("streamed chunks = %#v, want A then B on the same run", chunks)
	}
	loaded, err := manager.Get(ctx, created.Key, 0)
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	if len(loaded.Exchanges) != 3 || loaded.Exchanges[2].Content != "AB" {
		t.Fatalf("unexpected continuation exchanges: %#v", loaded.Exchanges)
	}
	waitObserverDeactivated(t, created.Key)
}

func TestOutOfTurnObserverFinishRunIdempotent(t *testing.T) {
	ctx := context.Background()
	root, manager, created := seedOutOfTurnRaceSession(t, "root-oot-idempotent")
	runtimeSess := &fakeUsecaseAgentSession{id: "claude-oot-idempotent"}
	svc := &Service{Registry: uploadTestRegistry{root: root}}

	var mu sync.Mutex
	var started, doneCount int
	obs := svc.attachOutOfTurnObserver(outOfTurnConfig{
		RootID:         root.ID,
		SessionKey:     created.Key,
		Agent:          "claude",
		RootAbs:        root.RootPath,
		ManagedRootAbs: root.RootPath,
		Root:           root,
		Manager:        manager,
		Runtime:        runtimeSess,
		OnStart: func(OutOfTurnStart) {
			mu.Lock()
			started++
			mu.Unlock()
		},
		OnDone: func(error) {
			mu.Lock()
			doneCount++
			mu.Unlock()
		},
	})
	obs.Start()
	runtimeSess.onUpdate(agenttypes.Event{Type: agenttypes.EventTypeMessageChunk, Data: agenttypes.MessageChunk{Content: "hello"}})

	obs.mu.Lock()
	run := obs.run
	obs.mu.Unlock()
	if run == nil {
		t.Fatal("expected active run")
	}
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			obs.finishRun(run)
		}()
	}
	wg.Wait()
	select {
	case <-run.done:
	default:
		t.Fatal("run completion channel was not closed")
	}

	// Duplicate MessageDone deliveries after completion must be ignored.
	runtimeSess.onUpdate(agenttypes.Event{Type: agenttypes.EventTypeMessageDone, Data: agenttypes.MessageDone{}})

	mu.Lock()
	startedCount, doneTotal := started, doneCount
	mu.Unlock()
	if startedCount != 1 || doneTotal != 1 {
		t.Fatalf("expected single start/done, got started=%d done=%d", startedCount, doneTotal)
	}
	loaded, err := manager.Get(ctx, created.Key, 0)
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	if len(loaded.Exchanges) != 3 || loaded.Exchanges[2].Content != "hello" {
		t.Fatalf("run must persist exactly once, got %#v", loaded.Exchanges)
	}
	waitObserverDeactivated(t, created.Key)
}

func TestOutOfTurnObserverConcurrentDuplicateMessageDone(t *testing.T) {
	ctx := context.Background()
	root, manager, created := seedOutOfTurnRaceSession(t, "root-oot-dup-done")
	runtimeSess := &fakeUsecaseAgentSession{id: "claude-oot-dup-done"}
	svc := &Service{Registry: uploadTestRegistry{root: root}}

	var mu sync.Mutex
	var started, doneCount int
	obs := svc.attachOutOfTurnObserver(outOfTurnConfig{
		RootID:         root.ID,
		SessionKey:     created.Key,
		Agent:          "claude",
		RootAbs:        root.RootPath,
		ManagedRootAbs: root.RootPath,
		Root:           root,
		Manager:        manager,
		Runtime:        runtimeSess,
		OnStart: func(OutOfTurnStart) {
			mu.Lock()
			started++
			mu.Unlock()
		},
		OnDone: func(error) {
			mu.Lock()
			doneCount++
			mu.Unlock()
		},
	})
	obs.Start()
	runtimeSess.onUpdate(agenttypes.Event{Type: agenttypes.EventTypeMessageChunk, Data: agenttypes.MessageChunk{Content: "payload"}})

	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			runtimeSess.onUpdate(agenttypes.Event{Type: agenttypes.EventTypeMessageDone, Data: agenttypes.MessageDone{}})
		}()
	}
	close(start)
	wg.Wait()

	mu.Lock()
	startedCount, doneTotal := started, doneCount
	mu.Unlock()
	if startedCount != 1 || doneTotal != 1 {
		t.Fatalf("expected single start/done, got started=%d done=%d", startedCount, doneTotal)
	}
	loaded, err := manager.Get(ctx, created.Key, 0)
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	if len(loaded.Exchanges) != 3 || loaded.Exchanges[2].Content != "payload" {
		t.Fatalf("duplicate MessageDone persisted extra exchanges: %#v", loaded.Exchanges)
	}
	waitObserverDeactivated(t, created.Key)
}

func TestOutOfTurnObserverDeactivateWaitsForActiveRunAndDropsTrailingEvents(t *testing.T) {
	ctx := context.Background()
	root, manager, created := seedOutOfTurnRaceSession(t, "root-oot-deactivate")
	runtimeSess := &fakeUsecaseAgentSession{id: "claude-oot-deactivate"}
	svc := &Service{Registry: uploadTestRegistry{root: root}}

	var mu sync.Mutex
	var started, doneCount int
	obs := svc.attachOutOfTurnObserver(outOfTurnConfig{
		RootID:         root.ID,
		SessionKey:     created.Key,
		Agent:          "claude",
		RootAbs:        root.RootPath,
		ManagedRootAbs: root.RootPath,
		Root:           root,
		Manager:        manager,
		Runtime:        runtimeSess,
		OnStart: func(OutOfTurnStart) {
			mu.Lock()
			started++
			mu.Unlock()
		},
		OnDone: func(error) {
			mu.Lock()
			doneCount++
			mu.Unlock()
		},
	})
	obs.Start()
	runtimeSess.onUpdate(agenttypes.Event{Type: agenttypes.EventTypeMessageChunk, Data: agenttypes.MessageChunk{Content: "partial"}})

	deactivated := make(chan struct{})
	go func() {
		deactivateOutOfTurnObserver(context.Background(), created.Key)
		close(deactivated)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		obs.mu.Lock()
		marked := obs.deactivated
		obs.mu.Unlock()
		if marked {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("deactivate did not mark observer")
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case <-deactivated:
		t.Fatal("deactivate returned while the out-of-turn run was still active")
	default:
	}

	runtimeSess.onUpdate(agenttypes.Event{Type: agenttypes.EventTypeMessageDone, Data: agenttypes.MessageDone{}})
	select {
	case <-deactivated:
	case <-time.After(2 * time.Second):
		t.Fatal("deactivate did not return after active run completed")
	}

	// A trailing event delivered after deactivation must not open a phantom run.
	runtimeSess.onUpdate(agenttypes.Event{Type: agenttypes.EventTypeMessageChunk, Data: agenttypes.MessageChunk{Content: "late"}})
	mu.Lock()
	startedCount, doneTotal := started, doneCount
	mu.Unlock()
	if startedCount != 1 || doneTotal != 1 {
		t.Fatalf("trailing event opened a phantom run: started=%d done=%d", startedCount, doneTotal)
	}
	loaded, err := manager.Get(ctx, created.Key, 0)
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	if len(loaded.Exchanges) != 3 || loaded.Exchanges[2].Content != "partial" {
		t.Fatalf("unexpected exchanges after trailing event: %#v", loaded.Exchanges)
	}
}

func TestOutOfTurnSilentContextUpdatePreservesBreakdownOnPostReplyIncrement(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("root-silent-cw-preserve", "root-silent-cw-preserve", t.TempDir())
	manager := session.NewManager(root)
	created, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "antigravity", Name: "agy"})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	initial := agenttypes.ContextWindow{
		TotalTokens:        497026,
		ModelContextWindow: 512000,
		Breakdown: &agenttypes.ContextBreakdown{
			TotalTokens:        497026,
			ModelContextWindow: 512000,
			Categories: []agenttypes.ContextBreakdownCategory{
				{Key: "system_prompt", Tokens: 12000},
				{Key: "tool_results", Tokens: 485026},
			},
		},
	}
	if err := manager.UpdateLastContextWindow(ctx, created, initial); err != nil {
		t.Fatalf("seed breakdown: %v", err)
	}

	runtimeSess := &fakeUsecaseAgentSession{id: "agy-preserve-1"}
	svc := &Service{Registry: uploadTestRegistry{root: root}}
	var forwarded []agenttypes.Event
	obs := svc.attachOutOfTurnObserver(outOfTurnConfig{
		RootID:         root.ID,
		SessionKey:     created.Key,
		Agent:          "antigravity",
		RootAbs:        root.RootPath,
		ManagedRootAbs: root.RootPath,
		Root:           root,
		Manager:        manager,
		Runtime:        runtimeSess,
		OnUpdate: func(ev agenttypes.Event) {
			forwarded = append(forwarded, ev)
		},
	})
	defer deactivateOutOfTurnObserver(ctx, created.Key)
	obs.Start()

	runtimeSess.onUpdate(agenttypes.Event{
		Type: agenttypes.EventTypeContextUpdate,
		Data: agenttypes.ContextUpdate{
			ContextWindow: agenttypes.ContextWindow{
				TotalTokens:        498207,
				ModelContextWindow: 512000,
			},
		},
	})

	loaded, err := manager.Get(ctx, created.Key, 0)
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	if loaded.LastContextWindow.TotalTokens != 498207 {
		t.Fatalf("TotalTokens = %d, want 498207", loaded.LastContextWindow.TotalTokens)
	}
	if !loaded.LastContextWindow.Breakdown.Equal(initial.Breakdown) {
		t.Fatalf("persisted Breakdown wiped: got %#v, want %#v", loaded.LastContextWindow.Breakdown, initial.Breakdown)
	}
	if len(forwarded) != 1 {
		t.Fatalf("forwarded len = %d, want 1", len(forwarded))
	}
	gotCW := forwarded[0].Data.(agenttypes.ContextUpdate).ContextWindow
	if !gotCW.Breakdown.Equal(initial.Breakdown) {
		t.Fatalf("forwarded silent ContextUpdate lost Breakdown: %#v", gotCW)
	}
}

func TestFoldPersistedToolUpdateReturnsDerivedDurationInSilentEvent(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("root", "root", t.TempDir())
	manager := session.NewManager(root)
	created, err := manager.Create(ctx, session.CreateInput{
		Type:  session.TypeChat,
		Agent: "antigravity",
		Name:  "bg-duration",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := manager.AddExchangeForAgent(ctx, created, "user", "提交推送", "antigravity", "gemini-4-neon", "", ""); err != nil {
		t.Fatalf("add user: %v", err)
	}
	if err := manager.AddExchangeForAgent(ctx, created, "agent", "已提交，正在推送。", "antigravity", "gemini-4-neon", "", ""); err != nil {
		t.Fatalf("add agent: %v", err)
	}
	startedAt := time.Now().Add(-15 * time.Second).UnixMilli()
	if err := manager.AddExchangeAux(ctx, created.Key, session.ExchangeAux{
		Seq:  2,
		Line: 0,
		ToolCall: &agenttypes.ToolCall{
			CallID:    "call-bg-dur-1",
			Title:     "Stage, commit, and push hardening changes",
			Status:    "running",
			Kind:      agenttypes.ToolKindExecute,
			RawType:   "run_command",
			StartedAt: startedAt,
		},
	}); err != nil {
		t.Fatalf("seed aux: %v", err)
	}

	// Simulate an active follow-up turn receiving the background command's completion
	// without native DurationMs: foldPersistedToolUpdate must return the merged
	// ToolCall carrying both preserved StartedAt and derived DurationMs.
	merged, folded := foldPersistedToolUpdate(ctx, manager, created.Key, agenttypes.ToolCall{
		CallID:  "call-bg-dur-1",
		Title:   "Stage, commit, and push hardening changes",
		Status:  "completed",
		Kind:    agenttypes.ToolKindExecute,
		RawType: "run_command",
	})
	if !folded {
		t.Fatal("foldPersistedToolUpdate = false, want true")
	}
	if merged.StartedAt != startedAt {
		t.Fatalf("merged.StartedAt = %d, want %d", merged.StartedAt, startedAt)
	}
	if merged.DurationMs < 10_000 {
		t.Fatalf("merged.DurationMs = %d, want >= 10000ms derived from StartedAt", merged.DurationMs)
	}

	// Also verify the idle observer path forwards the merged StartedAt & DurationMs.
	startedAt2 := time.Now().Add(-12 * time.Second).UnixMilli()
	if err := manager.AddExchangeAux(ctx, created.Key, session.ExchangeAux{
		Seq:  2,
		Line: 0,
		ToolCall: &agenttypes.ToolCall{
			CallID:    "call-bg-dur-2",
			Title:     "go test ./...",
			Status:    "running",
			Kind:      agenttypes.ToolKindExecute,
			RawType:   "run_command",
			StartedAt: startedAt2,
		},
	}); err != nil {
		t.Fatalf("seed second aux: %v", err)
	}
	runtimeSess := &fakeUsecaseAgentSession{id: "agy-bg-dur"}
	svc := &Service{Registry: uploadTestRegistry{root: root}}
	var streamed []agenttypes.Event
	obs := svc.attachOutOfTurnObserver(outOfTurnConfig{
		RootID:         root.ID,
		SessionKey:     created.Key,
		Agent:          "antigravity",
		RootAbs:        root.RootPath,
		ManagedRootAbs: root.RootPath,
		Root:           root,
		Manager:        manager,
		Runtime:        runtimeSess,
		OnUpdate: func(ev agenttypes.Event) {
			streamed = append(streamed, ev)
		},
	})
	defer deactivateOutOfTurnObserver(ctx, created.Key)
	obs.Start()

	runtimeSess.onUpdate(agenttypes.Event{
		Type: agenttypes.EventTypeToolCall,
		Data: agenttypes.ToolCall{
			CallID:  "call-bg-dur-2",
			Title:   "go test ./...",
			Status:  "completed",
			Kind:    agenttypes.ToolKindExecute,
			RawType: "run_command",
		},
	})

	if len(streamed) != 1 || !streamed[0].Silent || streamed[0].Type != agenttypes.EventTypeToolUpdate {
		t.Fatalf("streamed = %#v, want 1 silent EventTypeToolUpdate", streamed)
	}
	gotTool, ok := streamed[0].Data.(agenttypes.ToolCall)
	if !ok {
		t.Fatalf("streamed[0].Data = %T, want agenttypes.ToolCall", streamed[0].Data)
	}
	if gotTool.StartedAt != startedAt2 || gotTool.DurationMs < 8_000 {
		t.Fatalf("forwarded silent tool call = %+v, want StartedAt=%d and derived DurationMs>=8000", gotTool, startedAt2)
	}
}
