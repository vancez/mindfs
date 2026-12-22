package usecase

import (
	"context"
	"testing"

	agenttypes "mindfs/server/internal/agent/types"
	rootfs "mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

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
