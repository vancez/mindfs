package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/e2ee"
	"mindfs/server/internal/session"

	"github.com/gorilla/websocket"
)

func TestParseClientContext(t *testing.T) {
	payload := map[string]any{
		"context": map[string]any{
			"current_root": "ignored-by-payload",
			"selection": map[string]any{
				"file_path":  "docs/readme.md",
				"start_line": 1,
				"end_line":   3,
				"text":       "abc",
			},
		},
	}

	got := parseClientContext(payload, "mindfs")
	if got.CurrentRoot != "ignored-by-payload" {
		t.Fatalf("unexpected current root: %q", got.CurrentRoot)
	}
	if got.Selection == nil || got.Selection.Text != "abc" {
		t.Fatalf("unexpected selection: %#v", got.Selection)
	}

	got = parseClientContext(map[string]any{}, "fallback-root")
	if got.CurrentRoot != "fallback-root" {
		t.Fatalf("expected fallback root, got %q", got.CurrentRoot)
	}
}

func TestRegisterClientSupersedesPreviousConnection(t *testing.T) {
	hub := NewStreamHub(nil)
	first := &websocket.Conn{}
	second := &websocket.Conn{}

	if previous := hub.RegisterClient("client-1", first); previous != nil {
		t.Fatalf("first registration returned previous connection %p", previous)
	}
	hub.BindSessionClient("session-1", "client-1")
	if previous := hub.RegisterClient("client-1", second); previous != first {
		t.Fatalf("replacement returned %p, want %p", previous, first)
	}

	hub.UnregisterClient("client-1", first)
	if got := hub.clients["client-1"]; got != second {
		t.Fatalf("old connection unregistered replacement: got %p, want %p", got, second)
	}
	if _, ok := hub.connLocks[first]; ok {
		t.Fatal("old connection lock was not released")
	}
	if got := hub.GetSessionClientIDs("session-1", false); len(got) != 1 || got[0] != "client-1" {
		t.Fatalf("old connection removed replacement session binding: %#v", got)
	}

	hub.UnregisterClient("client-1", second)
	if got := hub.clients["client-1"]; got != nil {
		t.Fatalf("replacement connection still registered: %p", got)
	}
}

func TestAppendReplyEventPrefixesTruncatedSummary(t *testing.T) {
	hub := NewStreamHub(nil)

	hub.AppendReplyEvent("sess-1", StreamEvent{
		Type: "message_chunk",
		Data: agenttypes.MessageChunk{Content: strings.Repeat("前", 601) + "后"},
	})

	snapshot := hub.PendingSessionSnapshot("sess-1")
	if !strings.HasPrefix(snapshot.Summary, "...") {
		t.Fatalf("summary should start with ellipsis when truncated, got %q", snapshot.Summary)
	}
	if !strings.HasSuffix(snapshot.Summary, "后") {
		t.Fatalf("summary should keep the end of the content, got %q", snapshot.Summary)
	}
}

func TestAppendReplyEventResetsSummaryAfterAuxiliaryEvent(t *testing.T) {
	hub := NewStreamHub(nil)

	hub.AppendReplyEvent("sess-1", StreamEvent{
		Type: string(agenttypes.EventTypeMessageChunk),
		Data: agenttypes.MessageChunk{Content: "before aux"},
	})
	hub.AppendReplyEvent("sess-1", StreamEvent{
		Type: string(agenttypes.EventTypePlanUpdate),
		Data: agenttypes.PlanUpdate{Content: "- inspect"},
	})
	hub.AppendReplyEvent("sess-1", StreamEvent{
		Type: string(agenttypes.EventTypeMessageChunk),
		Data: agenttypes.MessageChunk{Content: "after aux"},
	})

	snapshot := hub.PendingSessionSnapshot("sess-1")
	if snapshot.Summary != "after aux" {
		t.Fatalf("summary = %q, want aux boundary to discard previous content", snapshot.Summary)
	}
}

func TestAppendReplyEventBuildsCompositeCursor(t *testing.T) {
	hub := NewStreamHub(nil)
	hub.SetPendingUserAt("root", "sess-1", "title", "codex", "", "", "", "", false, "prompt", time.Now(), 8)

	first := hub.AppendReplyEvent("sess-1", StreamEvent{
		Type: string(agenttypes.EventTypeMessageChunk),
		Data: agenttypes.MessageChunk{Content: "first"},
	})
	second := hub.AppendReplyEvent("sess-1", StreamEvent{
		Type: string(agenttypes.EventTypeMessageChunk),
		Data: agenttypes.MessageChunk{Content: "second"},
	})

	if first.EventCursor != "8:1" || second.EventCursor != "8:2" {
		t.Fatalf("event cursors = %q, %q; want 8:1, 8:2", first.EventCursor, second.EventCursor)
	}
}

func TestReplayPendingStartsAfterCompositeCursor(t *testing.T) {
	hub := NewStreamHub(nil)
	hub.SetPendingUserAt("root", "sess-1", "title", "codex", "", "", "", "", false, "prompt", time.Now(), 8)
	hub.AppendReplyEvent("sess-1", StreamEvent{Type: string(agenttypes.EventTypeMessageChunk), Data: agenttypes.MessageChunk{Content: "first"}})
	hub.AppendReplyEvent("sess-1", StreamEvent{Type: string(agenttypes.EventTypeMessageChunk), Data: agenttypes.MessageChunk{Content: "second"}})
	hub.AppendReplyEvent("sess-1", StreamEvent{Type: string(agenttypes.EventTypeMessageChunk), Data: agenttypes.MessageChunk{Content: "third"}})
	hub.replayStates[pendingClientKey("client", "sess-1")] = &ClientReplayState{
		Status:       ClientStreamStatusReplay,
		LastEventSeq: 2,
	}

	step := hub.collectReplayStep("client", "sess-1")
	if len(step.events) != 1 || step.events[0].EventCursor != "8:3" {
		t.Fatalf("replayed events = %#v; want only cursor 8:3", step.events)
	}
}

func TestCoalescedToolStreamAdvancesCursor(t *testing.T) {
	hub := NewStreamHub(nil)
	hub.SetPendingUserAt("root", "sess-1", "title", "", "", "", "", "", false, "command", time.Now(), 4)
	toolUpdate := func(text string) StreamEvent {
		return StreamEvent{
			Type: string(agenttypes.EventTypeToolUpdate),
			Data: agenttypes.ToolCall{
				CallID:  "call-1",
				Status:  "running",
				Meta:    map[string]any{"source": "userShell", "phase": "stream"},
				Content: []agenttypes.ToolCallContentItem{{Type: "text", Text: text}},
			},
		}
	}
	hub.AppendReplyEvent("sess-1", toolUpdate("hello "))
	hub.AppendReplyEvent("sess-1", toolUpdate("world"))
	hub.replayStates[pendingClientKey("client", "sess-1")] = &ClientReplayState{
		Status:       ClientStreamStatusReplay,
		LastEventSeq: 1,
	}

	step := hub.collectReplayStep("client", "sess-1")
	if len(step.events) != 1 || step.events[0].EventCursor != "4:2" {
		t.Fatalf("replayed events = %#v; want coalesced cursor 4:2", step.events)
	}
	tool, ok := step.events[0].Data.(agenttypes.ToolCall)
	if !ok || len(tool.Content) != 1 || tool.Content[0].Text != "hello world" {
		t.Fatalf("coalesced tool = %#v; want complete output", step.events[0].Data)
	}
}

func TestFreshReplayFoldsPendingTurnIntoBlockSnapshots(t *testing.T) {
	hub := NewStreamHub(nil)
	hub.SetPendingUserAt("root", "sess-1", "title", "codex", "", "", "", "", false, "prompt", time.Now(), 8)
	hub.AppendReplyEvent("sess-1", StreamEvent{Type: "message_chunk", Data: agenttypes.MessageChunk{Content: "Hel"}})
	hub.AppendReplyEvent("sess-1", StreamEvent{Type: "message_chunk", Data: agenttypes.MessageChunk{Content: "lo"}})
	hub.AppendReplyEvent("sess-1", StreamEvent{Type: "thought_chunk", Data: agenttypes.ThoughtChunk{ID: "t1", Content: "thi"}})
	hub.AppendReplyEvent("sess-1", StreamEvent{Type: "thought_chunk", Data: agenttypes.ThoughtChunk{ID: "t1", Content: "nking"}})
	hub.AppendReplyEvent("sess-1", StreamEvent{Type: "tool_call", Data: agenttypes.ToolCall{
		CallID:  "c1",
		Title:   "run",
		Status:  "running",
		Kind:    agenttypes.ToolKindExecute,
		Content: []agenttypes.ToolCallContentItem{{Type: "text", Text: "out"}},
	}})
	hub.AppendReplyEvent("sess-1", StreamEvent{Type: "tool_call_update", Data: agenttypes.ToolCall{
		CallID:  "c1",
		Status:  "complete",
		Content: []agenttypes.ToolCallContentItem{{Type: "text", Text: "final"}},
		Meta:    map[string]any{"exitCode": 0},
	}})
	hub.AppendReplyEvent("sess-1", StreamEvent{Type: "message_chunk", Data: agenttypes.MessageChunk{Content: "done"}})
	hub.AppendReplyEvent("sess-1", StreamEvent{Type: "todo_update", Data: agenttypes.TodoUpdate{Items: []agenttypes.TodoItem{{Content: "a", Status: "pending"}}}})
	hub.AppendReplyEvent("sess-1", StreamEvent{Type: "todo_update", Data: agenttypes.TodoUpdate{Items: []agenttypes.TodoItem{{Content: "b", Status: "complete"}}}})
	hub.AppendReplyEvent("sess-1", StreamEvent{Type: "plan_update", Data: agenttypes.PlanUpdate{ID: "p1", Content: "step 1", Delta: true}})
	hub.AppendReplyEvent("sess-1", StreamEvent{Type: "plan_update", Data: agenttypes.PlanUpdate{ID: "p1", Content: "\nstep 2", Delta: true}})
	hub.AppendReplyEvent("sess-1", StreamEvent{Type: "context_update", Data: agenttypes.ContextUpdate{ContextWindow: agenttypes.ContextWindow{TotalTokens: 10, ModelContextWindow: 100}}})
	hub.AppendReplyEvent("sess-1", StreamEvent{Type: "message_done", Data: agenttypes.MessageDone{ContextWindow: agenttypes.ContextWindow{TotalTokens: 20, ModelContextWindow: 100}}})
	hub.AppendReplyEvent("sess-1", StreamEvent{Type: "context_update", Data: agenttypes.ContextUpdate{ContextWindow: agenttypes.ContextWindow{TotalTokens: 30, ModelContextWindow: 100}}})

	hub.replayStates[pendingClientKey("client", "sess-1")] = &ClientReplayState{
		Status: ClientStreamStatusReplay,
	}
	step := hub.collectReplayStep("client", "sess-1")
	if len(step.events) != 9 {
		t.Fatalf("fresh replay emitted %d events, want 9 folded block snapshots: %#v", len(step.events), step.events)
	}
	wantCursors := []string{"8:2", "8:4", "8:6", "8:7", "8:9", "8:11", "8:12", "8:13", "8:14"}
	for i, want := range wantCursors {
		if step.events[i].EventCursor != want {
			t.Fatalf("event %d cursor = %q, want %q", i, step.events[i].EventCursor, want)
		}
	}
	text, ok := step.events[0].Data.(agenttypes.MessageChunk)
	if !ok || text.Content != "Hello" {
		t.Fatalf("folded text = %#v, want Hello", step.events[0].Data)
	}
	thought, ok := step.events[1].Data.(agenttypes.ThoughtChunk)
	if !ok || thought.ID != "t1" || thought.Content != "thinking" {
		t.Fatalf("folded thought = %#v, want thinking", step.events[1].Data)
	}
	tool, ok := step.events[2].Data.(agenttypes.ToolCall)
	if !ok || tool.Status != "complete" || tool.Title != "run" || tool.Kind != agenttypes.ToolKindExecute {
		t.Fatalf("folded tool = %#v, want completed card with merged fields", step.events[2].Data)
	}
	if len(tool.Content) != 1 || tool.Content[0].Text != "final" || tool.Meta["exitCode"] != 0 {
		t.Fatalf("folded tool content/meta = %#v, want latest content and merged meta", tool)
	}
	if todo, ok := step.events[4].Data.(agenttypes.TodoUpdate); !ok || len(todo.Items) != 1 || todo.Items[0].Content != "b" {
		t.Fatalf("folded todo = %#v, want latest snapshot", step.events[4].Data)
	}
	if plan, ok := step.events[5].Data.(agenttypes.PlanUpdate); !ok || !plan.Delta || plan.Content != "step 1\nstep 2" {
		t.Fatalf("folded plan = %#v, want accumulated delta", step.events[5].Data)
	}
	if done, ok := step.events[7].Data.(agenttypes.MessageDone); !ok || done.ContextWindow.TotalTokens != 20 {
		t.Fatalf("message_done = %#v, want preserved", step.events[7].Data)
	}
	if ctx, ok := step.events[8].Data.(agenttypes.ContextUpdate); !ok || ctx.ContextWindow.TotalTokens != 30 {
		t.Fatalf("folded context_update = %#v, want latest window", step.events[8].Data)
	}
	if next := hub.collectReplayStep("client", "sess-1"); !next.live {
		t.Fatalf("fresh replay did not switch to live after snapshot: %#v", next)
	}
}

func TestReplayAfterCursorFoldsRemainingDeltas(t *testing.T) {
	hub := NewStreamHub(nil)
	hub.SetPendingUserAt("root", "sess-1", "title", "codex", "", "", "", "", false, "prompt", time.Now(), 8)
	hub.AppendReplyEvent("sess-1", StreamEvent{Type: "message_chunk", Data: agenttypes.MessageChunk{Content: "first"}})
	hub.AppendReplyEvent("sess-1", StreamEvent{Type: "message_chunk", Data: agenttypes.MessageChunk{Content: "second"}})
	hub.AppendReplyEvent("sess-1", StreamEvent{Type: "message_chunk", Data: agenttypes.MessageChunk{Content: "third"}})
	hub.replayStates[pendingClientKey("client", "sess-1")] = &ClientReplayState{
		Status:       ClientStreamStatusReplay,
		LastEventSeq: 1,
	}

	step := hub.collectReplayStep("client", "sess-1")
	if len(step.events) != 1 {
		t.Fatalf("cursor replay emitted %d events, want one folded chunk: %#v", len(step.events), step.events)
	}
	if chunk, ok := step.events[0].Data.(agenttypes.MessageChunk); !ok || chunk.Content != "secondthird" || step.events[0].EventCursor != "8:3" {
		t.Fatalf("folded cursor chunk = %#v, want secondthird at cursor 8:3", step.events[0])
	}
	if next := hub.collectReplayStep("client", "sess-1"); !next.live {
		t.Fatalf("cursor replay did not switch to live after snapshot: %#v", next)
	}
}

func TestReplayAfterCursorFoldsBacklogPerBlock(t *testing.T) {
	hub := NewStreamHub(nil)
	hub.SetPendingUserAt("root", "sess-1", "title", "codex", "", "", "", "", false, "prompt", time.Now(), 8)
	hub.AppendReplyEvent("sess-1", StreamEvent{Type: "message_chunk", Data: agenttypes.MessageChunk{Content: "ab"}})
	hub.AppendReplyEvent("sess-1", StreamEvent{Type: "message_chunk", Data: agenttypes.MessageChunk{Content: "cd"}})
	hub.AppendReplyEvent("sess-1", StreamEvent{Type: "thought_chunk", Data: agenttypes.ThoughtChunk{ID: "t1", Content: "th"}})
	hub.AppendReplyEvent("sess-1", StreamEvent{Type: "thought_chunk", Data: agenttypes.ThoughtChunk{ID: "t1", Content: "ink"}})
	hub.AppendReplyEvent("sess-1", StreamEvent{Type: "tool_call", Data: agenttypes.ToolCall{CallID: "c1", Title: "run", Status: "running"}})
	hub.AppendReplyEvent("sess-1", StreamEvent{Type: "tool_call_update", Data: agenttypes.ToolCall{CallID: "c1", Status: "complete"}})
	// A client that saw the first chunk before disconnecting resumes from it.
	hub.replayStates[pendingClientKey("client", "sess-1")] = &ClientReplayState{
		Status:       ClientStreamStatusReplay,
		LastEventSeq: 1,
	}

	step := hub.collectReplayStep("client", "sess-1")
	if len(step.events) != 3 {
		t.Fatalf("cursor replay emitted %d events, want 3 folded blocks: %#v", len(step.events), step.events)
	}
	if chunk, ok := step.events[0].Data.(agenttypes.MessageChunk); !ok || chunk.Content != "cd" || step.events[0].EventCursor != "8:2" {
		t.Fatalf("folded text suffix = %#v, want cd at cursor 8:2", step.events[0])
	}
	if thought, ok := step.events[1].Data.(agenttypes.ThoughtChunk); !ok || thought.ID != "t1" || thought.Content != "think" || step.events[1].EventCursor != "8:4" {
		t.Fatalf("folded thought = %#v, want think at cursor 8:4", step.events[1])
	}
	if tool, ok := step.events[2].Data.(agenttypes.ToolCall); !ok || tool.CallID != "c1" || tool.Status != "complete" || step.events[2].EventCursor != "8:6" {
		t.Fatalf("folded tool = %#v, want complete c1 at cursor 8:6", step.events[2])
	}
	if next := hub.collectReplayStep("client", "sess-1"); !next.live {
		t.Fatalf("cursor replay did not switch to live after snapshot: %#v", next)
	}
}

func TestFoldReplayEventsMirrorsClientMergeRules(t *testing.T) {
	raw := []StreamEvent{
		{Type: "tool_call", EventCursor: "1:1", Data: agenttypes.ToolCall{
			CallID: "c1", Title: "run", Status: "running", Kind: agenttypes.ToolKindExecute,
		}},
		{Type: "tool_call_update", EventCursor: "1:2", Data: agenttypes.ToolCall{
			CallID:  "c1",
			Status:  "complete",
			Content: []agenttypes.ToolCallContentItem{{Type: "text", Text: "out"}},
			Meta:    map[string]any{"a": 1},
		}},
		{Type: "tool_call_update", EventCursor: "1:3", Data: agenttypes.ToolCall{
			CallID: "c1", Status: "running", Meta: map[string]any{"b": 2},
		}},
		{Type: "message_chunk", EventCursor: "1:4", Data: agenttypes.MessageChunk{Content: "x", TaskID: "task-a"}},
		{Type: "message_chunk", EventCursor: "1:5", Data: agenttypes.MessageChunk{Content: "y", TaskID: "task-b"}},
		{Type: "thought_chunk", EventCursor: "1:6", Data: agenttypes.ThoughtChunk{ID: "t", Content: "abc"}},
		{Type: "thought_chunk", EventCursor: "1:7", Data: agenttypes.ThoughtChunk{ID: "t", Content: "abcd"}},
		{Type: "plan_update", EventCursor: "1:8", Data: agenttypes.PlanUpdate{ID: "p", Content: "a", Delta: true}},
		{Type: "plan_update", EventCursor: "1:9", Data: agenttypes.PlanUpdate{ID: "p", Content: "b"}},
	}

	folded := foldReplayEvents(raw)
	if len(folded) != 5 {
		t.Fatalf("folded %d events, want 5: %#v", len(folded), folded)
	}
	tool, ok := folded[0].Data.(agenttypes.ToolCall)
	if !ok {
		t.Fatalf("folded tool = %#v", folded[0].Data)
	}
	if tool.Status != "complete" {
		t.Fatalf("terminal tool status = %q, want complete to survive a late running update", tool.Status)
	}
	if tool.Title != "run" || tool.Kind != agenttypes.ToolKindExecute {
		t.Fatalf("tool title/kind = %q/%q, want preserved", tool.Title, tool.Kind)
	}
	if len(tool.Content) != 1 || tool.Content[0].Text != "out" || tool.Meta["a"] != 1 || tool.Meta["b"] != 2 {
		t.Fatalf("tool content/meta = %#v, want latest content and merged meta", tool)
	}
	if folded[0].EventCursor != "1:3" {
		t.Fatalf("folded tool cursor = %q, want 1:3", folded[0].EventCursor)
	}
	if first, ok := folded[1].Data.(agenttypes.MessageChunk); !ok || first.Content != "x" || first.TaskID != "task-a" {
		t.Fatalf("attribution boundary chunk = %#v", folded[1].Data)
	}
	if second, ok := folded[2].Data.(agenttypes.MessageChunk); !ok || second.Content != "y" || second.TaskID != "task-b" {
		t.Fatalf("attribution boundary chunk = %#v", folded[2].Data)
	}
	if thought, ok := folded[3].Data.(agenttypes.ThoughtChunk); !ok || thought.Content != "abcd" {
		t.Fatalf("cumulative thought = %#v, want abcd without duplication", folded[3].Data)
	}
	if plan, ok := folded[4].Data.(agenttypes.PlanUpdate); !ok || plan.Content != "b" || plan.Delta {
		t.Fatalf("plan replace after delta = %#v, want content b with delta cleared", folded[4].Data)
	}
}

func TestFoldReplayEventsConcatenatesThoughtChunksWithoutID(t *testing.T) {
	raw := []StreamEvent{
		{Type: "thought_chunk", EventCursor: "1:1", Data: agenttypes.ThoughtChunk{Content: "to"}},
		{Type: "thought_chunk", EventCursor: "1:2", Data: agenttypes.ThoughtChunk{Content: " to"}},
	}
	folded := foldReplayEvents(raw)
	if len(folded) != 1 {
		t.Fatalf("folded %d events, want 1: %#v", len(folded), folded)
	}
	thought, ok := folded[0].Data.(agenttypes.ThoughtChunk)
	if !ok || thought.Content != "to to" || thought.ID != "" {
		t.Fatalf("folded thought = %#v, want direct concatenation to to", folded[0].Data)
	}
	if folded[0].EventCursor != "1:2" {
		t.Fatalf("folded cursor = %q, want 1:2", folded[0].EventCursor)
	}

	withID := []StreamEvent{
		{Type: "thought_chunk", EventCursor: "2:1", Data: agenttypes.ThoughtChunk{ID: "t", Content: "a"}},
		{Type: "thought_chunk", EventCursor: "2:2", Data: agenttypes.ThoughtChunk{ID: "t", Content: "ab"}},
		{Type: "thought_chunk", EventCursor: "2:3", Data: agenttypes.ThoughtChunk{Content: " to"}},
	}
	folded = foldReplayEvents(withID)
	if len(folded) != 1 {
		t.Fatalf("folded %d events, want 1: %#v", len(folded), folded)
	}
	thought, ok = folded[0].Data.(agenttypes.ThoughtChunk)
	if !ok || thought.ID != "t" || thought.Content != "ab to" {
		t.Fatalf("folded thought = %#v, want id t with content ab to", folded[0].Data)
	}
}

func TestSessionMessageContextHasNoDeadlineWithoutAppContext(t *testing.T) {
	handler := &WSHandler{}

	ctx, cancel := handler.sessionMessageContext()
	defer cancel()

	if _, ok := ctx.Deadline(); ok {
		t.Fatal("session message context unexpectedly has a deadline")
	}
}

func TestSessionMessageContextUsesAgentPoolLifecycle(t *testing.T) {
	pool := agent.NewPool(agent.Config{})
	defer pool.CloseAll()

	handler := &WSHandler{AppContext: &AppContext{Agents: pool}}
	ctx, cancel := handler.sessionMessageContext()
	defer cancel()

	if _, ok := ctx.Deadline(); ok {
		t.Fatal("session message context unexpectedly has a deadline")
	}
	pool.CloseAll()
	select {
	case <-ctx.Done():
	default:
		t.Fatal("expected session message context to be canceled when agent pool closes")
	}
}

func TestSessionRuntimeRootPathUsesRelatedWorktree(t *testing.T) {
	current := &session.Session{
		Source: "worktree",
		RelatedWorktree: &session.RelatedWorktree{
			Path: "  /tmp/project-worktree  ",
		},
	}
	if got := sessionRuntimeRootPath(current); got != "/tmp/project-worktree" {
		t.Fatalf("sessionRuntimeRootPath() = %q, want %q", got, "/tmp/project-worktree")
	}
	if got := sessionRuntimeRootPath(&session.Session{}); got != "" {
		t.Fatalf("sessionRuntimeRootPath() without worktree = %q, want empty", got)
	}
	relatedOnly := &session.Session{
		RelatedWorktree: &session.RelatedWorktree{Path: "/tmp/observed-worktree"},
	}
	if got := sessionRuntimeRootPath(relatedOnly); got != "" {
		t.Fatalf("sessionRuntimeRootPath() for incidental relation = %q, want empty", got)
	}
}

func TestTurnUpdateTrackerWaitIdleWaitsForSettleWindow(t *testing.T) {
	tracker := newTurnUpdateTracker()
	tracker.Begin()
	done := make(chan bool, 1)
	go func() {
		done <- tracker.WaitIdle(context.Background(), 30*time.Millisecond, 500*time.Millisecond)
	}()

	select {
	case <-done:
		t.Fatal("WaitIdle returned while update was in-flight")
	case <-time.After(20 * time.Millisecond):
	}

	tracker.End()
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("WaitIdle returned false after update finished")
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("WaitIdle did not return after settle window")
	}
}

func TestTurnUpdateTrackerWaitIdleTimesOutWhenUpdateNeverEnds(t *testing.T) {
	tracker := newTurnUpdateTracker()
	tracker.Begin()

	if tracker.WaitIdle(context.Background(), 10*time.Millisecond, 30*time.Millisecond) {
		t.Fatal("expected WaitIdle to time out while update remains in-flight")
	}
}

func TestStreamHubFrozenQueueBlocksAutomaticPopUntilUnfrozen(t *testing.T) {
	hub := NewStreamHub(nil)
	rootID := "root"
	sessionKey := "session"

	hub.EnqueueSessionMessage(rootID, sessionKey, "Session", QueuedUserMessage{
		ID: "first",
		PendingUserMessage: PendingUserMessage{
			Content:   "first message",
			Timestamp: time.Now().UTC(),
		},
	})
	hub.EnqueueSessionMessage(rootID, sessionKey, "Session", QueuedUserMessage{
		ID: "second",
		PendingUserMessage: PendingUserMessage{
			Content:   "second message",
			Timestamp: time.Now().UTC(),
		},
	})

	frozenQueue, frozen := hub.FreezeQueuedSessionMessages(sessionKey)
	if !frozen {
		t.Fatal("expected queue freeze to succeed")
	}
	if len(frozenQueue) != 2 {
		t.Fatalf("expected frozen queue snapshot to contain 2 items, got %d", len(frozenQueue))
	}
	if _, queue, ok := hub.PopQueuedSessionMessage(sessionKey, ""); ok {
		t.Fatal("expected frozen queue to block automatic pop")
	} else if len(queue) != 2 {
		t.Fatalf("expected frozen queue to remain intact, got %d items", len(queue))
	}

	queue, ok := hub.PromoteQueuedSessionMessage(sessionKey, "second")
	if !ok {
		t.Fatal("expected promote to succeed")
	}
	if len(queue) != 2 || queue[0].ID != "second" {
		t.Fatalf("expected promoted item at queue head, got %#v", queue)
	}

	item, queue, ok := hub.PopQueuedSessionMessage(sessionKey, "")
	if !ok {
		t.Fatal("expected promoted queue to be unfrozen")
	}
	if item.ID != "second" {
		t.Fatalf("expected promoted item to pop first, got %q", item.ID)
	}
	if len(queue) != 1 || queue[0].ID != "first" {
		t.Fatalf("expected remaining queue to contain first item, got %#v", queue)
	}
}

func TestStreamHubUnfreezeQueueAllowsAutomaticPop(t *testing.T) {
	hub := NewStreamHub(nil)
	sessionKey := "session"
	hub.EnqueueSessionMessage("root", sessionKey, "Session", QueuedUserMessage{
		ID: "first",
		PendingUserMessage: PendingUserMessage{
			Content:   "first message",
			Timestamp: time.Now().UTC(),
		},
	})
	_, frozen := hub.FreezeQueuedSessionMessages(sessionKey)
	if !frozen {
		t.Fatal("expected queue freeze to succeed")
	}

	unfrozenQueue, changed := hub.UnfreezeQueuedSessionMessages(sessionKey)
	if !changed {
		t.Fatal("expected queue unfreeze to report changed")
	}
	if len(unfrozenQueue) != 1 {
		t.Fatalf("expected unfreeze queue snapshot to contain 1 item, got %d", len(unfrozenQueue))
	}
	item, queue, ok := hub.PopQueuedSessionMessage(sessionKey, "")
	if !ok {
		t.Fatal("expected automatic pop after unfreeze")
	}
	if item.ID != "first" {
		t.Fatalf("expected first item, got %q", item.ID)
	}
	if len(queue) != 0 {
		t.Fatalf("expected empty queue, got %#v", queue)
	}
}

func TestStreamHubSetPendingUserAtUsesProvidedTimestamp(t *testing.T) {
	hub := NewStreamHub(nil)
	want := time.Date(2026, 7, 29, 10, 0, 0, int(456*time.Millisecond), time.UTC)

	pending := hub.SetPendingUserAt("root", "session", "Session", "codex", "gpt-test", "", "", "", false, "hello", want)

	if pending == nil {
		t.Fatal("SetPendingUserAt returned nil")
	}
	if !pending.Timestamp.Equal(want) {
		t.Fatalf("pending timestamp = %s, want %s", pending.Timestamp.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
	}
	exchange := hub.GetPendingUserExchange("session")
	if exchange == nil {
		t.Fatal("pending exchange is nil")
	}
	if !exchange.Timestamp.Equal(want) {
		t.Fatalf("exchange timestamp = %s, want %s", exchange.Timestamp.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
	}
}

func TestReserveRequestKeepsOriginalTimestamp(t *testing.T) {
	handler := &WSHandler{}
	req := WSRequest{
		ID:      "request-1",
		Type:    "session.message",
		Payload: map[string]any{"root_id": "root-1", "session_key": "sess-1"},
	}

	first, firstReserved := handler.reserveRequest("client-1", req)
	time.Sleep(time.Millisecond)
	second, secondReserved := handler.reserveRequest("client-1", req)

	if !firstReserved {
		t.Fatal("first request was not reserved")
	}
	if secondReserved {
		t.Fatal("duplicate request was reserved again")
	}
	if !second.at.Equal(first.at) {
		t.Fatalf("duplicate timestamp = %s, want %s", second.at.Format(time.RFC3339Nano), first.at.Format(time.RFC3339Nano))
	}
}

func TestReserveRequestScopesDedupByClientTypeAndSession(t *testing.T) {
	handler := &WSHandler{}
	base := WSRequest{
		ID:      "same-id",
		Type:    "session.cancel",
		Payload: map[string]any{"root_id": "root-1", "session_key": "sess-a"},
	}
	if _, reserved := handler.reserveRequest("client-1", base); !reserved {
		t.Fatal("first request was not reserved")
	}
	if _, reserved := handler.reserveRequest("client-1", base); reserved {
		t.Fatal("identical replay was reserved twice")
	}
	otherSession := WSRequest{
		ID:      "same-id",
		Type:    "session.cancel",
		Payload: map[string]any{"root_id": "root-1", "session_key": "sess-b"},
	}
	if _, reserved := handler.reserveRequest("client-1", otherSession); !reserved {
		t.Fatal("same id for another session must be allowed")
	}
	if _, reserved := handler.reserveRequest("client-2", base); !reserved {
		t.Fatal("same id for another client must be allowed")
	}
	otherType := WSRequest{
		ID:      "same-id",
		Type:    "session.queue.remove",
		Payload: base.Payload,
	}
	if _, reserved := handler.reserveRequest("client-1", otherType); !reserved {
		t.Fatal("same id for another request type must be allowed")
	}
}

func TestReleaseRequestAllowsRetryAndKeepsWinner(t *testing.T) {
	handler := &WSHandler{}
	req := WSRequest{
		ID:      "retry-1",
		Type:    "session.cancel",
		Payload: map[string]any{"root_id": "root-1", "session_key": "sess-a"},
	}
	reservation, reserved := handler.reserveRequest("client-1", req)
	if !reserved {
		t.Fatal("first request was not reserved")
	}
	handler.releaseRequest(reservation)
	if _, retryReserved := handler.reserveRequest("client-1", req); !retryReserved {
		t.Fatal("released request was not retryable")
	}
	duplicate, duplicateReserved := handler.reserveRequest("client-1", req)
	if duplicateReserved {
		t.Fatal("identical request after retry was reserved twice")
	}
	handler.releaseRequest(duplicate)
	if _, stillReserved := handler.reserveRequest("client-1", req); stillReserved {
		t.Fatal("releasing a duplicate reservation removed the winner")
	}
}

func requestReserved(handler *WSHandler, clientID string, req WSRequest) bool {
	handler.requestMu.Lock()
	defer handler.requestMu.Unlock()
	_, exists := handler.requests[clientRequestKey(clientID, req)]
	return exists
}

func TestWSHandlerFailedRequestsReleaseReservation(t *testing.T) {
	cases := []struct {
		name string
		call func(*WSHandler, WSRequest)
		req  WSRequest
	}{
		{
			name: "cancel",
			req: WSRequest{
				ID:      "fail-cancel",
				Type:    "session.cancel",
				Payload: map[string]any{"root_id": "missing-root", "session_key": "missing-session"},
			},
			call: func(h *WSHandler, req WSRequest) {
				h.handleSessionCancel(context.Background(), nil, "client-1", req)
			},
		},
		{
			name: "answer_question",
			req: WSRequest{
				ID:   "fail-answer",
				Type: "session.answer_question",
				Payload: map[string]any{
					"root_id":     "missing-root",
					"session_key": "missing-session",
					"tool_use_id": "tool-1",
					"answers":     map[string]any{"q": "a"},
				},
			},
			call: func(h *WSHandler, req WSRequest) {
				h.handleSessionAnswerQuestion(context.Background(), nil, "client-1", req)
			},
		},
		{
			name: "plan_mode",
			req: WSRequest{
				ID:      "fail-plan",
				Type:    "session.plan_mode.set",
				Payload: map[string]any{"root_id": "missing-root", "session_key": "missing-session", "enabled": true},
			},
			call: func(h *WSHandler, req WSRequest) {
				h.handleSessionPlanModeSet(context.Background(), nil, "client-1", req)
			},
		},
		{
			name: "queue_send_now",
			req: WSRequest{
				ID:      "fail-send-now",
				Type:    "session.queue.send_now",
				Payload: map[string]any{"root_id": "missing-root", "session_key": "missing-session", "queue_id": "missing-queue"},
			},
			call: func(h *WSHandler, req WSRequest) {
				h.handleSessionQueueSendNow(context.Background(), nil, "client-1", req)
			},
		},
		{
			name: "message",
			req: WSRequest{
				ID:   "fail-message",
				Type: "session.message",
				Payload: map[string]any{
					"root_id": "missing-root",
					"content": "hello",
					"type":    "chat",
					"agent":   "codex",
				},
			},
			call: func(h *WSHandler, req WSRequest) {
				h.handleSessionMessage(context.Background(), nil, "client-1", req)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler := &WSHandler{AppContext: &AppContext{}}
			tc.call(handler, tc.req)
			if requestReserved(handler, "client-1", tc.req) {
				t.Fatal("failed request left a reservation behind")
			}
			if _, reserved := handler.reserveRequest("client-1", tc.req); !reserved {
				t.Fatal("retry after failure was treated as a duplicate")
			}
		})
	}
}

func TestWSHandlerCancelSameRequestIDDifferentSessions(t *testing.T) {
	app, rootID, _, _ := newE2EETestApp(t)
	handler := &WSHandler{AppContext: app}
	hub := app.GetSessionStreamHub()
	sessions := []string{"transient-a", "transient-b"}
	for _, key := range sessions {
		hub.EnqueueSessionMessage(rootID, key, "title", QueuedUserMessage{
			ID:                 "queued-" + key,
			PendingUserMessage: PendingUserMessage{Content: "queued"},
		})
	}
	const requestID = "cancel-same-millisecond"
	for _, key := range sessions {
		handler.handleSessionCancel(context.Background(), nil, "client-1", WSRequest{
			ID:      requestID,
			Type:    "session.cancel",
			Payload: map[string]any{"root_id": rootID, "session_key": key},
		})
	}
	for _, key := range sessions {
		_, queue, frozen := hub.queueSnapshot(key)
		if len(queue) != 1 || !frozen {
			t.Fatalf("session %s cancel was skipped: queue=%#v frozen=%v", key, queue, frozen)
		}
	}
}

func TestWSHandlerSessionReadySameRequestIDBindsAndReplaysEachSession(t *testing.T) {
	app := &AppContext{}
	handler := &WSHandler{AppContext: app}
	hub := app.GetSessionStreamHub()
	hub.RegisterClient("client-1", &websocket.Conn{})
	const requestID = "ready-same-millisecond"
	sessions := []string{"sess-a", "sess-b"}
	for _, key := range sessions {
		handler.handleSessionReady("client-1", WSRequest{
			ID:      requestID,
			Type:    "session.ready",
			Payload: map[string]any{"root_id": "root-1", "session_key": key},
		})
	}
	for _, key := range sessions {
		if ids := hub.GetSessionClientIDs(key, false); len(ids) != 1 || ids[0] != "client-1" {
			t.Fatalf("session %s was not bound to client: %#v", key, ids)
		}
		hub.mu.Lock()
		replay := hub.replayStates[pendingClientKey("client-1", key)]
		hub.mu.Unlock()
		if replay == nil {
			t.Fatalf("session %s did not start replay", key)
		}
	}
}

func TestRequireWSProofAcceptsValidProof(t *testing.T) {
	clientID := "web-test"
	key := []byte("0123456789abcdef0123456789abcdef")
	manager := e2ee.NewManager(e2ee.Config{
		Enabled:       true,
		NodeID:        "node",
		PairingSecret: "secret",
	})
	if _, err := manager.OpenSessionForClient(clientID, e2ee.DerivedKey{Transport: key}); err != nil {
		t.Fatalf("OpenSessionForClient: %v", err)
	}
	handler := &WSHandler{AppContext: &AppContext{E2EE: manager}}
	ts := time.Now().UTC().Format(time.RFC3339)
	nonce := "MDEyMzQ1Njc4OWFiY2RlZg"
	proofPath := "/ws?client_id=" + url.QueryEscape(clientID)
	proof := e2ee.BuildRequestProof(key, http.MethodGet, proofPath, ts, nonce, clientID)
	req := httptest.NewRequest(http.MethodGet, proofPath+"&"+wsTSQuery+"="+url.QueryEscape(ts)+"&"+wsNonceQuery+"="+url.QueryEscape(nonce)+"&"+wsProofQuery+"="+url.QueryEscape(proof), nil)

	ctx, err := handler.verifyWSProof(req, clientID)
	if err != nil {
		t.Fatalf("verifyWSProof() error = %v", err)
	}
	if ctx.ConnectionNonce != nonce {
		t.Fatalf("connection context = %#v, want nonce %q", ctx, nonce)
	}
	if err := handler.requireWSProof(req, clientID); err == nil {
		t.Fatal("expected replayed nonce to be rejected")
	}
}

func TestRequireWSProofRejectsMissingNonceWhenE2EEEnabled(t *testing.T) {
	clientID := "web-test"
	key := []byte("0123456789abcdef0123456789abcdef")
	manager := e2ee.NewManager(e2ee.Config{
		Enabled:       true,
		NodeID:        "node",
		PairingSecret: "secret",
	})
	if _, err := manager.OpenSessionForClient(clientID, e2ee.DerivedKey{Transport: key}); err != nil {
		t.Fatalf("OpenSessionForClient: %v", err)
	}
	handler := &WSHandler{AppContext: &AppContext{E2EE: manager}}
	ts := time.Now().UTC().Format(time.RFC3339)
	nonce := "MDEyMzQ1Njc4OWFiY2RlZg"
	proofPath := "/ws?client_id=" + url.QueryEscape(clientID)
	proof := e2ee.BuildRequestProof(key, http.MethodGet, proofPath, ts, nonce, clientID)
	req := httptest.NewRequest(http.MethodGet, proofPath+"&"+wsTSQuery+"="+url.QueryEscape(ts)+"&"+wsProofQuery+"="+url.QueryEscape(proof), nil)

	if err := handler.requireWSProof(req, clientID); err == nil {
		t.Fatal("expected missing nonce to be rejected")
	}
}

func TestRequireWSProofRejectsMissingProofWhenE2EEEnabled(t *testing.T) {
	clientID := "web-test"
	manager := e2ee.NewManager(e2ee.Config{
		Enabled:       true,
		NodeID:        "node",
		PairingSecret: "secret",
	})
	handler := &WSHandler{AppContext: &AppContext{E2EE: manager}}
	req := httptest.NewRequest(http.MethodGet, "/ws?client_id="+url.QueryEscape(clientID), nil)

	if err := handler.requireWSProof(req, clientID); err == nil {
		t.Fatal("expected missing proof to be rejected")
	}
}

func TestWSProofPathExcludesProofQueryParams(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/ws?client_id=web-test&e2ee_ts=now&e2ee_nonce=nonce&e2ee_proof=proof", nil)

	if got, want := wsProofPath(req), "/ws?client_id=web-test"; got != want {
		t.Fatalf("wsProofPath() = %q, want %q", got, want)
	}
}

func TestUpdateToEventContextUpdate(t *testing.T) {
	window := agenttypes.ContextWindow{TotalTokens: 120, ModelContextWindow: 200_000}
	event := updateToEvent(agenttypes.Event{
		Type: agenttypes.EventTypeContextUpdate,
		Data: agenttypes.ContextUpdate{ContextWindow: window},
	})
	if event == nil || event.Type != "context_update" {
		t.Fatalf("event = %#v, want context_update", event)
	}
	update, ok := event.Data.(agenttypes.ContextUpdate)
	if !ok || update.ContextWindow != window {
		t.Fatalf("event data = %#v, want context window %#v", event.Data, window)
	}
}

func TestUpdateToEventTaskUpdate(t *testing.T) {
	snapshot := agenttypes.TaskListUpdate{Items: []agenttypes.TaskItem{
		{ID: "7", Subject: "Check git", Status: "running"},
	}}
	event := updateToEvent(agenttypes.Event{
		Type: agenttypes.EventTypeTaskUpdate,
		Data: snapshot,
	})
	if event == nil || event.Type != "task_update" {
		t.Fatalf("event = %#v, want task_update", event)
	}
	update, ok := event.Data.(agenttypes.TaskListUpdate)
	if !ok || len(update.Items) != 1 || update.Items[0].ID != "7" {
		t.Fatalf("event data = %#v, want task snapshot", event.Data)
	}
}

func TestStreamHubSessionPendingTracksReplyState(t *testing.T) {
	hub := NewStreamHub(nil)
	if hub.SessionPending("sess-1") {
		t.Fatal("empty session reported pending")
	}
	hub.SetPendingReply("root", "sess-1", "Bash")
	if !hub.SessionPending("sess-1") {
		t.Fatal("replying session was not reported pending")
	}
	hub.ClearSessionPending("sess-1")
	if hub.SessionPending("sess-1") {
		t.Fatal("completed session was still reported pending")
	}
}

func TestStreamHubTracksFocusedClients(t *testing.T) {
	hub := NewStreamHub(nil)
	conn := &websocket.Conn{}
	hub.RegisterClient("web-focused", conn)

	if hub.HasFocusedClient() {
		t.Fatal("hub reported a focused client before any focus update")
	}
	hub.SetClientFocused("web-focused", true)
	if !hub.HasFocusedClient() {
		t.Fatal("focused client was not detected")
	}
	hub.SetClientFocused("web-focused", false)
	if hub.HasFocusedClient() {
		t.Fatal("unfocused client was still detected")
	}

	hub.SetClientFocused("web-focused", true)
	hub.UnregisterClient("web-focused", conn)
	if hub.HasFocusedClient() {
		t.Fatal("focus state survived client disconnect")
	}

	hub.SetClientFocused("web-missing", true)
	if hub.HasFocusedClient() {
		t.Fatal("focus state without a connected client was detected")
	}
}

func TestWSClientFocusUpdatesHub(t *testing.T) {
	app := &AppContext{}
	handler := &WSHandler{AppContext: app}
	conn := &websocket.Conn{}
	app.GetSessionStreamHub().RegisterClient("web-1", conn)

	handler.handleClientFocus("web-1", WSRequest{Payload: map[string]any{"focused": true}})
	if !app.hasFocusedClient() {
		t.Fatal("focused client was not recorded")
	}
	handler.handleClientFocus("web-1", WSRequest{Payload: map[string]any{"focused": false}})
	if app.hasFocusedClient() {
		t.Fatal("unfocused client was still recorded")
	}
}

func TestStreamHubDecryptWSMessageEnforcesSequence(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	hub := NewStreamHub(nil)
	conn := &websocket.Conn{}
	const connectionNonce = "conn-nonce-a"
	hub.RegisterClient("client-1", conn, e2ee.WSConnectionContext{
		ConnectionNonce: connectionNonce,
	})
	payload := []byte(`{"type":"client.focus","payload":{"focused":true}}`)
	aad := func(sequence uint64) []byte {
		return e2ee.WSAAD(e2ee.WSFrameClientToServer, connectionNonce, sequence)
	}

	first, err := e2ee.SealBytes(key, aad(0), payload)
	if err != nil {
		t.Fatal(err)
	}
	got, err := hub.DecryptWSMessage(conn, key, first)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(payload) {
		t.Fatalf("payload = %q", got)
	}
	if _, err := hub.DecryptWSMessage(conn, key, first); err == nil {
		t.Fatal("expected the replayed frame to be rejected")
	}

	second, err := e2ee.SealBytes(key, aad(1), payload)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hub.DecryptWSMessage(conn, key, second); err != nil {
		t.Fatal(err)
	}

	outOfOrder, err := e2ee.SealBytes(key, aad(3), payload)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hub.DecryptWSMessage(conn, key, outOfOrder); err == nil {
		t.Fatal("expected an out-of-order frame to be rejected")
	}
}

func TestStreamHubDecryptWSMessageRejectsFramesFromOtherConnection(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	hub := NewStreamHub(nil)
	connA := &websocket.Conn{}
	connB := &websocket.Conn{}
	hub.RegisterClient("client-a", connA, e2ee.WSConnectionContext{
		ConnectionNonce: "conn-nonce-a",
	})
	hub.RegisterClient("client-b", connB, e2ee.WSConnectionContext{
		ConnectionNonce: "conn-nonce-b",
	})
	payload := []byte(`{"type":"client.focus","payload":{"focused":true}}`)
	frame, err := e2ee.SealBytes(
		key,
		e2ee.WSAAD(e2ee.WSFrameClientToServer, "conn-nonce-a", 0),
		payload,
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hub.DecryptWSMessage(connB, key, frame); err == nil {
		t.Fatal("expected a frame captured from another connection to be rejected")
	}
	if got, err := hub.DecryptWSMessage(connA, key, frame); err != nil {
		t.Fatal(err)
	} else if string(got) != string(payload) {
		t.Fatalf("payload = %q", got)
	}
}

func TestStreamHubWriteJSONSequencesFrames(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	manager := e2ee.NewManager(e2ee.Config{Enabled: true, NodeID: "node", PairingSecret: "secret"})
	if _, err := manager.OpenSessionForClient("client-1", e2ee.DerivedKey{Transport: key}); err != nil {
		t.Fatal(err)
	}
	hub := NewStreamHub(manager)
	serverConnCh := make(chan *websocket.Conn, 1)
	release := make(chan struct{})
	const connectionNonce = "conn-nonce-1"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		hub.RegisterClient("client-1", conn, e2ee.WSConnectionContext{
			ConnectionNonce: connectionNonce,
		})
		serverConnCh <- conn
		<-release
		hub.UnregisterClient("client-1", conn)
		conn.Close()
	}))
	defer srv.Close()

	dialURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	clientConn, _, err := websocket.DefaultDialer.Dial(dialURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer clientConn.Close()
	serverConn := <-serverConnCh

	first := WSResponse{Type: "test.first", Payload: map[string]any{"n": 1}}
	second := WSResponse{Type: "test.second", Payload: map[string]any{"n": 2, "text": strings.Repeat("compressible ", 100)}}
	if err := hub.WriteJSON("client-1", serverConn, first); err != nil {
		t.Fatal(err)
	}
	msgType, firstPacket, err := clientConn.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	if msgType != websocket.BinaryMessage {
		t.Fatalf("first frame type = %d, want BinaryMessage", msgType)
	}
	if _, err := e2ee.OpenBytes(key, e2ee.WSAAD(e2ee.WSFrameServerToClient, "conn-nonce-other", 0), firstPacket, maxJSONRequestBytes); err == nil {
		t.Fatal("expected a frame bound to another connection nonce to be rejected")
	}
	firstPlaintext, err := e2ee.OpenBytes(key, e2ee.WSAAD(e2ee.WSFrameServerToClient, connectionNonce, 0), firstPacket, maxJSONRequestBytes)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(firstPlaintext), `"test.first"`) {
		t.Fatalf("first frame = %s", firstPlaintext)
	}
	if err := hub.WriteJSON("client-1", serverConn, second); err != nil {
		t.Fatal(err)
	}
	msgType, secondPacket, err := clientConn.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	if msgType != websocket.BinaryMessage {
		t.Fatalf("second frame type = %d, want BinaryMessage", msgType)
	}
	secondPlaintext, err := e2ee.OpenBytes(key, e2ee.WSAAD(e2ee.WSFrameServerToClient, connectionNonce, 1), secondPacket, maxJSONRequestBytes)
	if err != nil {
		t.Fatal(err)
	}
	if len(secondPacket) >= len(secondPlaintext)/3 {
		t.Fatalf("expected compressed WS frame: wire=%d plain=%d", len(secondPacket), len(secondPlaintext))
	}
	if !strings.Contains(string(secondPlaintext), `"test.second"`) {
		t.Fatalf("second frame = %s", secondPlaintext)
	}
	if _, err := e2ee.OpenBytes(key, e2ee.WSAAD(e2ee.WSFrameServerToClient, connectionNonce, 0), secondPacket, maxJSONRequestBytes); err == nil {
		t.Fatal("expected a replayed sequence to be rejected")
	}
	close(release)
}

func TestE2EEOpenRequiresCurrentProtocolVersion(t *testing.T) {
	const secret = "test-secret"
	const nodeID = "node"
	_, clientPub, err := e2ee.GenerateECDHKeypair()
	if err != nil {
		t.Fatal(err)
	}
	clientNonce := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef"))

	open := func(t *testing.T, clientID string, requested int, proof string) (*httptest.ResponseRecorder, *e2ee.Manager) {
		t.Helper()
		manager := e2ee.NewManager(e2ee.Config{Enabled: true, NodeID: nodeID, PairingSecret: secret})
		handler := &HTTPHandler{AppContext: &AppContext{E2EE: manager}}
		body, err := json.Marshal(map[string]any{
			"client_id":     clientID,
			"node_id":       nodeID,
			"client_eph_pk": clientPub,
			"client_nonce":  clientNonce,
			"proof":         proof,
			"proto_version": requested,
		})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/e2ee/open", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		handler.handleE2EEOpen(rec, req)
		return rec, manager
	}
	decode := func(t *testing.T, rec *httptest.ResponseRecorder) (string, string, string, int) {
		t.Helper()
		var resp struct {
			NodeEphPK    string `json:"node_eph_pk"`
			ServerNonce  string `json:"server_nonce"`
			ServerProof  string `json:"server_proof"`
			ProtoVersion int    `json:"proto_version"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode open response: %v (%s)", err, rec.Body.String())
		}
		return resp.NodeEphPK, resp.ServerNonce, resp.ServerProof, resp.ProtoVersion
	}

	rec, manager := open(t, "client-v3", e2ee.ProtocolVersion, e2ee.BuildOpenProof(secret, nodeID, clientPub, clientNonce, e2ee.ProtocolVersion))
	if rec.Code != http.StatusOK {
		t.Fatalf("v3 open status = %d, body = %s", rec.Code, rec.Body.String())
	}
	nodeEphPK, serverNonce, serverProof, protoVersion := decode(t, rec)
	if protoVersion != e2ee.ProtocolVersion {
		t.Fatalf("protocol = %d, want %d", protoVersion, e2ee.ProtocolVersion)
	}
	if want := e2ee.BuildAcceptProof(secret, nodeID, clientPub, nodeEphPK, clientNonce, serverNonce, e2ee.ProtocolVersion); serverProof != want {
		t.Fatalf("server proof = %q, want %q", serverProof, want)
	}
	if sess, sessErr := manager.SessionForClient("client-v3"); sessErr != nil || sess == nil {
		t.Fatalf("v3 session = %#v, %v", sess, sessErr)
	}

	for _, staleVersion := range []int{0, 1, 2, e2ee.ProtocolVersion + 1} {
		rec, _ = open(t, "client-stale", staleVersion, e2ee.BuildOpenProof(secret, nodeID, clientPub, clientNonce, staleVersion))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "e2ee_proto_version_unsupported") {
			t.Fatalf("stale version %d = %d %s", staleVersion, rec.Code, rec.Body.String())
		}
	}

	rec, _ = open(t, "client-bad-proof", e2ee.ProtocolVersion, "invalid-proof")
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "e2ee_proof_invalid") {
		t.Fatalf("bad proof = %d %s", rec.Code, rec.Body.String())
	}
}

func TestHandleE2EEOpenRateLimitsPerIPOnlyOnAuthFailure(t *testing.T) {
	const secret = "test-secret"
	const nodeID = "node"
	_, clientPub, err := e2ee.GenerateECDHKeypair()
	if err != nil {
		t.Fatal(err)
	}
	clientNonce := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef"))
	validProof := e2ee.BuildOpenProof(secret, nodeID, clientPub, clientNonce, e2ee.ProtocolVersion)

	manager := e2ee.NewManager(e2ee.Config{Enabled: true, NodeID: nodeID, PairingSecret: secret})
	handler := &HTTPHandler{AppContext: &AppContext{E2EE: manager}}

	sendOpen := func(clientID, remoteAddr, proof string) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(map[string]any{
			"client_id":     clientID,
			"node_id":       nodeID,
			"client_eph_pk": clientPub,
			"client_nonce":  clientNonce,
			"proof":         proof,
			"proto_version": e2ee.ProtocolVersion,
		})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/e2ee/open", bytes.NewReader(body))
		req.RemoteAddr = remoteAddr
		rec := httptest.NewRecorder()
		handler.handleE2EEOpen(rec, req)
		return rec
	}

	// Multiple valid opens from the same IP and different IPs within 3s must all succeed.
	for _, tc := range []struct {
		clientID string
		remote   string
	}{
		{"web-1", "192.168.0.50:50001"},
		{"web-2", "192.168.0.50:50002"},
		{"web-3", "192.168.0.102:50003"},
	} {
		rec := sendOpen(tc.clientID, tc.remote, validProof)
		if rec.Code != http.StatusOK {
			t.Fatalf("valid open %s (%s) status = %d, body = %s", tc.clientID, tc.remote, rec.Code, rec.Body.String())
		}
	}

	// A failed proof from IP A should rate-limit IP A, but NOT block IP B.
	rec := sendOpen("bad-a", "192.168.0.10:40001", "wrong-proof")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("bad proof status = %d, want 403", rec.Code)
	}
	rec = sendOpen("retry-a", "192.168.0.10:40002", validProof)
	if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), "e2ee_rate_limited") {
		t.Fatalf("rate-limited IP A status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Fatalf("expected Retry-After header on 429 response")
	}

	rec = sendOpen("good-b", "192.168.0.20:40001", validProof)
	if rec.Code != http.StatusOK {
		t.Fatalf("unrelated IP B status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
}

func TestPairingLimiterPerIPCooldownAndConcurrency(t *testing.T) {
	var l pairingLimiter
	now := time.Unix(1_700_000_000, 0)

	// Concurrency cap still applies globally.
	for i := 0; i < pairingMaxInFlight; i++ {
		if ok, _ := l.begin("10.0.0.1", now); !ok {
			t.Fatalf("slot %d rejected unexpectedly", i)
		}
	}
	if ok, delay := l.begin("10.0.0.2", now); ok || delay < time.Second {
		t.Fatalf("expected global in-flight cap, got ok=%v delay=%v", ok, delay)
	}
	for i := 0; i < pairingMaxInFlight; i++ {
		l.finish("10.0.0.1", false, now)
	}

	// Auth failure sets per-IP cooldown that expires after pairingInterval.
	if ok, _ := l.begin("10.0.0.1", now); !ok {
		t.Fatal("expected begin to succeed")
	}
	l.finish("10.0.0.1", true, now)

	if ok, delay := l.begin("10.0.0.1", now.Add(time.Second)); ok || delay != 2*time.Second {
		t.Fatalf("expected 2s remaining cooldown, got ok=%v delay=%v", ok, delay)
	}
	if ok, _ := l.begin("10.0.0.2", now.Add(time.Second)); !ok {
		t.Fatal("different IP should not be blocked")
	}
	l.finish("10.0.0.2", false, now.Add(time.Second))

	if ok, _ := l.begin("10.0.0.1", now.Add(pairingInterval)); !ok {
		t.Fatal("expected IP to be unblocked after pairingInterval")
	}
	l.finish("10.0.0.1", false, now.Add(pairingInterval))
}

func TestWSServeHTTPRejectsFrameReplayedAcrossConnections(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	manager := e2ee.NewManager(e2ee.Config{Enabled: true, NodeID: "node", PairingSecret: "secret"})
	clientID := "web-replay"
	if _, err := manager.OpenSessionForClient(clientID, e2ee.DerivedKey{Transport: key}); err != nil {
		t.Fatal(err)
	}
	app := &AppContext{E2EE: manager}
	handler := &WSHandler{AppContext: app}
	srv := httptest.NewServer(handler)
	defer srv.Close()

	dial := func(t *testing.T, nonce string) *websocket.Conn {
		t.Helper()
		ts := time.Now().UTC().Format(time.RFC3339)
		proofPath := "/ws?client_id=" + url.QueryEscape(clientID)
		proof := e2ee.BuildRequestProof(key, http.MethodGet, proofPath, ts, nonce, clientID)
		params := url.Values{
			"client_id":  {clientID},
			"e2ee_ts":    {ts},
			"e2ee_nonce": {nonce},
			"e2ee_proof": {proof},
		}
		dialURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?" + params.Encode()
		conn, _, err := websocket.DefaultDialer.Dial(dialURL, nil)
		if err != nil {
			t.Fatalf("dial websocket: %v", err)
		}
		return conn
	}

	const nonce1 = "AAAAAAAAAAAAAAAAAAAAAA"
	const nonce2 = "BBBBBBBBBBBBBBBBBBBBBB"
	conn1 := dial(t, nonce1)
	captured, err := e2ee.SealBytes(
		key,
		e2ee.WSAAD(e2ee.WSFrameClientToServer, nonce1, 0),
		[]byte(`{"type":"client.focus","payload":{"focused":true}}`),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn1.WriteMessage(websocket.BinaryMessage, captured); err != nil {
		t.Fatal(err)
	}
	hub := app.GetSessionStreamHub()
	deadline := time.Now().Add(2 * time.Second)
	for !hub.HasFocusedClient() {
		if time.Now().After(deadline) {
			t.Fatal("server did not process the first connection frame")
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = conn1.Close()

	conn2 := dial(t, nonce2)
	defer conn2.Close()
	if err := conn2.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := conn2.WriteMessage(websocket.BinaryMessage, captured); err != nil {
		t.Fatal(err)
	}
	var resp WSResponse
	if err := conn2.ReadJSON(&resp); err != nil {
		t.Fatalf("read replay response: %v", err)
	}
	if resp.Type != "e2ee.error" {
		t.Fatalf("replay response type = %q, want e2ee.error", resp.Type)
	}

	const nonce3 = "CCCCCCCCCCCCCCCCCCCCCC"
	conn3 := dial(t, nonce3)
	defer conn3.Close()
	if err := conn3.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	ping, err := e2ee.SealBytes(
		key,
		e2ee.WSAAD(e2ee.WSFrameClientToServer, nonce3, 0),
		[]byte(`{"type":"ping","id":"ping-1"}`),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn3.WriteMessage(websocket.BinaryMessage, ping); err != nil {
		t.Fatal(err)
	}
	msgType, pongPacket, err := conn3.ReadMessage()
	if err != nil {
		t.Fatalf("read pong frame: %v", err)
	}
	if msgType != websocket.BinaryMessage {
		t.Fatalf("pong message type = %d, want BinaryMessage", msgType)
	}
	pongPlaintext, err := e2ee.OpenBytes(
		key,
		e2ee.WSAAD(e2ee.WSFrameServerToClient, nonce3, 0),
		pongPacket,
		maxJSONRequestBytes,
	)
	if err != nil {
		t.Fatalf("decrypt pong: %v", err)
	}
	if !strings.Contains(string(pongPlaintext), `"pong"`) {
		t.Fatalf("pong frame = %s", pongPlaintext)
	}
}

func TestWSHandlerDedupesReplayedQueueRemove(t *testing.T) {
	app := &AppContext{}
	handler := &WSHandler{AppContext: app}
	hub := app.GetSessionStreamHub()
	queued := QueuedUserMessage{
		ID:                 "queue-1",
		PendingUserMessage: PendingUserMessage{Content: "first"},
	}
	hub.EnqueueSessionMessage("root-1", "sess-1", "title", queued)
	req := WSRequest{
		ID:   "remove-1",
		Type: "session.queue.remove",
		Payload: map[string]any{
			"root_id":     "root-1",
			"session_key": "sess-1",
			"queue_id":    "queue-1",
		},
	}
	handler.handleSessionQueueRemove(context.Background(), nil, "client-1", req)
	if _, queue, _ := hub.queueSnapshot("sess-1"); len(queue) != 0 {
		t.Fatalf("first remove left queue = %#v", queue)
	}
	hub.EnqueueSessionMessage("root-1", "sess-1", "title", queued)
	handler.handleSessionQueueRemove(context.Background(), nil, "client-1", req)
	if _, queue, _ := hub.queueSnapshot("sess-1"); len(queue) != 1 || queue[0].ID != "queue-1" {
		t.Fatalf("replayed remove mutated queue = %#v, want queue-1 preserved", queue)
	}
}
