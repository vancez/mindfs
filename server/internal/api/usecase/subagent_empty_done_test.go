package usecase

import (
	"context"
	"testing"

	agenttypes "mindfs/server/internal/agent/types"
	rootfs "mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

func TestClaudeSubagentRouterBareEmptyChildDoneDoesNotCreateGhostSession(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := session.NewManager(root)
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "antigravity", Name: "parent"})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}

	var (
		created []*session.Session
		updates []agenttypes.Event
	)
	router := newClaudeSubagentRouter(subagentSessionInput{
		RootID:  root.ID,
		Parent:  parent,
		Agent:   "antigravity",
		Manager: manager,
		OnCreated: func(child *session.Session) {
			created = append(created, child)
		},
		OnUpdate: func(_ string, update agenttypes.Event) {
			updates = append(updates, update)
		},
	})

	consumed := router.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageDone,
		Data: agenttypes.MessageDone{
			ParentToolUseID: "subagent-child-missing",
			TaskID:          "child-missing",
		},
	})
	if !consumed {
		t.Fatal("bare empty child MessageDone was not consumed")
	}
	if len(created) != 0 {
		t.Fatalf("bare empty child MessageDone created ghost child: %#v", created)
	}
	sessions, err := manager.List(ctx, session.ListOptions{})
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if len(sessions) != 1 {
		t.Fatalf("ghost child session persisted, sessions=%d", len(sessions))
	}
	if len(updates) != 0 {
		t.Fatalf("bare empty child MessageDone emitted sub-session updates: %#v", updates)
	}
}

func TestClaudeSubagentRouterEmptyReusedChildDoneDoesNotPersistEmptyExchange(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := session.NewManager(root)
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "antigravity", Name: "parent"})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}

	var created []*session.Session
	r1 := newClaudeSubagentRouter(subagentSessionInput{
		RootID:  root.ID,
		Parent:  parent,
		Agent:   "antigravity",
		Manager: manager,
		OnCreated: func(child *session.Session) {
			created = append(created, child)
		},
	})
	if !r1.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageChunk,
		Data: agenttypes.MessageChunk{
			Content:         "First reply",
			ParentToolUseID: "call-1",
			TaskID:          "child-1",
		},
	}) {
		t.Fatal("first child chunk not consumed")
	}
	r1.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageDone,
		Data: agenttypes.MessageDone{
			ParentToolUseID: "call-1",
			TaskID:          "child-1",
		},
	})
	if len(created) != 1 {
		t.Fatalf("created = %d, want 1", len(created))
	}
	before, err := manager.Get(ctx, created[0].Key, 0)
	if err != nil {
		t.Fatalf("get child: %v", err)
	}
	countAgentExchanges := func(exchanges []session.Exchange) int {
		count := 0
		for _, exchange := range exchanges {
			if exchange.Role == "agent" {
				count++
			}
		}
		return count
	}
	beforeAgentExchanges := countAgentExchanges(before.Exchanges)

	var (
		turn2Created []*session.Session
		turn2Updates []agenttypes.Event
	)
	r2 := newClaudeSubagentRouter(subagentSessionInput{
		RootID:  root.ID,
		Parent:  parent,
		Agent:   "antigravity",
		Manager: manager,
		OnCreated: func(child *session.Session) {
			turn2Created = append(turn2Created, child)
		},
		OnUpdate: func(_ string, update agenttypes.Event) {
			turn2Updates = append(turn2Updates, update)
		},
	})
	if consumed := r2.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeToolCall,
		Data: agenttypes.ToolCall{
			CallID:  "call-2",
			Title:   "send_message",
			Status:  "running",
			Kind:    agenttypes.ToolKindOther,
			RawType: "send_message",
			Meta:    map[string]any{"taskId": "child-1", "prompt": "Second task"},
		},
	}); consumed {
		t.Fatal("parent send_message tool call should stay on parent")
	}
	if consumed := r2.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageDone,
		Data: agenttypes.MessageDone{
			ParentToolUseID: "call-2",
			TaskID:          "child-1",
		},
	}); !consumed {
		t.Fatal("empty reused child MessageDone not consumed")
	}
	if len(turn2Created) != 0 {
		t.Fatalf("empty reused child done created session: %#v", turn2Created)
	}
	_ = turn2Updates
	after, err := manager.Get(ctx, created[0].Key, 0)
	if err != nil {
		t.Fatalf("get child after: %v", err)
	}
	if got := countAgentExchanges(after.Exchanges); got != beforeAgentExchanges {
		t.Fatalf("agent exchanges changed from %d to %d after empty reused child done: %#v", beforeAgentExchanges, got, after.Exchanges)
	}
	for _, exchange := range after.Exchanges {
		if exchange.Role == "agent" && exchange.Content == "" {
			t.Fatalf("empty assistant exchange persisted: %#v", after.Exchanges)
		}
	}
}

func TestClaudeSubagentRouterEmptyMessageChunkDoesNotCreateGhostSession(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := session.NewManager(root)
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "antigravity", Name: "parent"})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}
	var (
		created []*session.Session
		updates []agenttypes.Event
	)
	router := newClaudeSubagentRouter(subagentSessionInput{
		RootID:    root.ID,
		Parent:    parent,
		Agent:     "antigravity",
		Manager:   manager,
		OnCreated: func(child *session.Session) { created = append(created, child) },
		OnUpdate:  func(_ string, update agenttypes.Event) { updates = append(updates, update) },
	})
	if consumed := router.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageChunk,
		Data: agenttypes.MessageChunk{Content: "", ParentToolUseID: "subagent-empty-chunk", TaskID: "child-empty-chunk"},
	}); !consumed {
		t.Fatal("empty child MessageChunk was not consumed")
	}
	if len(created) != 0 || len(updates) != 0 {
		t.Fatalf("empty MessageChunk created=%#v updates=%#v", created, updates)
	}
	sessions, err := manager.List(ctx, session.ListOptions{})
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if len(sessions) != 1 {
		t.Fatalf("ghost child session persisted from empty MessageChunk, sessions=%d", len(sessions))
	}
}

func TestAttachBackgroundSessionUpdatesUsageOnlyAndWhitespaceThought(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := session.NewManager(root)
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "antigravity", Name: "parent"})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}
	child, err := manager.Create(ctx, session.CreateInput{
		Type:             session.TypeChat,
		ParentSessionKey: parent.Key,
		ParentToolCallID: "subagent-usage-only",
		Agent:            "antigravity",
		Name:             "usage-child",
	})
	if err != nil {
		t.Fatalf("create child: %v", err)
	}
	var updates []agenttypes.Event
	runtime := &fakeUsecaseAgentSession{id: "usage-child-runtime"}
	finish := attachBackgroundSessionUpdates(ctx, subagentSessionInput{
		RootID:  root.ID,
		Parent:  parent,
		Agent:   "antigravity",
		Manager: manager,
		OnUpdate: func(_ string, update agenttypes.Event) {
			updates = append(updates, update)
		},
	}, child, runtime)

	runtime.emit(agenttypes.Event{
		Type: agenttypes.EventTypeContextUpdate,
		Data: agenttypes.ContextUpdate{
			ContextWindow: agenttypes.ContextWindow{TotalTokens: 111, ModelContextWindow: 1000},
			TokenUsage:    &agenttypes.TokenUsage{InputTokens: 5, OutputTokens: 3},
		},
	})
	runtime.emit(agenttypes.Event{
		Type: agenttypes.EventTypeThoughtChunk,
		Data: agenttypes.ThoughtChunk{Content: "   \n\t "},
	})
	runtime.emit(agenttypes.Event{
		Type: agenttypes.EventTypeMessageDone,
		Data: agenttypes.MessageDone{},
	})
	finish()

	loaded, err := manager.Get(ctx, child.Key, 0)
	if err != nil {
		t.Fatalf("get child: %v", err)
	}
	if len(loaded.Exchanges) != 0 {
		t.Fatalf("usage-only/whitespace turn persisted exchanges: %#v", loaded.Exchanges)
	}
	if loaded.LastContextWindow.TotalTokens != 111 || loaded.LastContextWindow.ModelContextWindow != 1000 {
		t.Fatalf("LastContextWindow = %#v, want usage metadata updated", loaded.LastContextWindow)
	}
	doneCount := 0
	for _, update := range updates {
		if update.Type == agenttypes.EventTypeMessageDone {
			done := update.Data.(agenttypes.MessageDone)
			doneCount++
			if done.ContextWindow.TotalTokens != 111 {
				t.Fatalf("done context window = %#v, want 111", done.ContextWindow)
			}
		}
	}
	if doneCount != 1 {
		t.Fatalf("MessageDone updates = %d, want 1 (no duplicate on cleanup)", doneCount)
	}
}
