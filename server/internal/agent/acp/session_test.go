package acp

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	types "mindfs/server/internal/agent/types"

	acpsdk "github.com/coder/acp-go-sdk"
)

func TestSessionStateEmitSerializesHandlerInvocations(t *testing.T) {
	var state sessionState
	var active int32
	var overlaps int32
	state.setOnUpdate(func(SessionUpdate) {
		if atomic.AddInt32(&active, 1) > 1 {
			atomic.AddInt32(&overlaps, 1)
		}
		time.Sleep(time.Millisecond)
		atomic.AddInt32(&active, -1)
	})

	const goroutines = 8
	const updatesPerGoroutine = 25
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func() {
			defer wg.Done()
			for j := 0; j < updatesPerGoroutine; j++ {
				state.emit(SessionUpdate{Type: UpdateTypeToolCall})
			}
		}()
	}
	wg.Wait()

	if got := atomic.LoadInt32(&overlaps); got != 0 {
		t.Fatalf("handler invoked concurrently %d times", got)
	}
	if got := atomic.LoadInt32(&active); got != 0 {
		t.Fatalf("active handlers = %d after emit completed", got)
	}
}

func TestSessionStateEmitWithoutHandlerIsNoop(t *testing.T) {
	var state sessionState
	state.emit(SessionUpdate{Type: UpdateTypeToolCall})
}

func TestIsExpectedStreamCloseError(t *testing.T) {
	for _, err := range []error{nil, os.ErrClosed, io.ErrClosedPipe, &os.PathError{Op: "read", Path: "|0", Err: os.ErrClosed}} {
		if !isExpectedStreamCloseError(err) {
			t.Fatalf("error %v should be treated as an expected stream close", err)
		}
	}
	if isExpectedStreamCloseError(errors.New("unexpected read failure")) {
		t.Fatal("unexpected read failure was suppressed")
	}
}

func TestACPDSHTokenUsagePreservesPromptUsage(t *testing.T) {
	state := &sessionState{}
	firstRead, firstWrite := 4_000, 1_000
	first := state.tokenUsageForPrompt("dsh", &acpsdk.Usage{
		InputTokens:       5_500,
		OutputTokens:      500,
		CachedReadTokens:  &firstRead,
		CachedWriteTokens: &firstWrite,
	})
	if first == nil || first.InputTokens != 5_500 || first.OutputTokens != 500 {
		t.Fatalf("first usage = %#v", first)
	}

	secondRead, secondWrite := 12_000, 1_500
	second := state.tokenUsageForPrompt("dsh", &acpsdk.Usage{
		InputTokens:       14_000,
		OutputTokens:      1_600,
		CachedReadTokens:  &secondRead,
		CachedWriteTokens: &secondWrite,
	})
	if second == nil || second.InputTokens != 14_000 || second.OutputTokens != 1_600 {
		t.Fatalf("second usage = %#v", second)
	}
	if second.CacheReadTokens == nil || *second.CacheReadTokens != 12_000 {
		t.Fatalf("second cache read = %#v", second.CacheReadTokens)
	}
	if second.CacheWriteTokens == nil || *second.CacheWriteTokens != 1_500 {
		t.Fatalf("second cache write = %#v", second.CacheWriteTokens)
	}
}

func TestACPTokenUsageConvertsCumulativeCountersToTurnDelta(t *testing.T) {
	for _, agentName := range []string{"copilot", "unknown", "deepseek", ""} {
		t.Run(agentName, func(t *testing.T) {
			state := &sessionState{}
			firstRead, firstWrite := 4_000, 1_000
			first := state.tokenUsageForPrompt(agentName, &acpsdk.Usage{
				InputTokens:       5_500,
				OutputTokens:      500,
				CachedReadTokens:  &firstRead,
				CachedWriteTokens: &firstWrite,
			})
			if first == nil || first.InputTokens != 5_500 || first.OutputTokens != 500 {
				t.Fatalf("first usage = %#v", first)
			}

			secondRead, secondWrite := 12_000, 1_500
			second := state.tokenUsageForPrompt(agentName, &acpsdk.Usage{
				InputTokens:       14_000,
				OutputTokens:      1_600,
				CachedReadTokens:  &secondRead,
				CachedWriteTokens: &secondWrite,
			})
			if second == nil || second.InputTokens != 8_500 || second.OutputTokens != 1_100 {
				t.Fatalf("second usage = %#v", second)
			}
			if second.CacheReadTokens == nil || *second.CacheReadTokens != 8_000 {
				t.Fatalf("second cache read = %#v", second.CacheReadTokens)
			}
			if second.CacheWriteTokens == nil || *second.CacheWriteTokens != 500 {
				t.Fatalf("second cache write = %#v", second.CacheWriteTokens)
			}
		})
	}
}

func TestACPTokenUsageCounterResetAndMissingUsage(t *testing.T) {
	for _, agentName := range []string{"dsh", "copilot"} {
		t.Run(agentName, func(t *testing.T) {
			state := &sessionState{}
			state.tokenUsageForPrompt(agentName, &acpsdk.Usage{InputTokens: 1000, OutputTokens: 100})
			if got := state.tokenUsageForPrompt(agentName, nil); got != nil {
				t.Fatalf("missing usage = %#v", got)
			}
			got := state.tokenUsageForPrompt(agentName, &acpsdk.Usage{InputTokens: 500, OutputTokens: 50})
			if got == nil || got.InputTokens != 500 || got.OutputTokens != 50 {
				t.Fatalf("usage after counter reset = %#v", got)
			}
		})
	}
}

func TestACPUsageUpdateReplacesCurrentContextUsage(t *testing.T) {
	state := &sessionState{contextWindow: types.ContextWindow{
		TotalTokens:        1_911_735,
		ModelContextWindow: 512_000,
	}}

	if changed := state.setUsageUpdate(217_991, 512_000); !changed {
		t.Fatal("first usage update did not report a change")
	}
	got := state.getContextWindow()
	if got.TotalTokens != 217_991 || got.ModelContextWindow != 512_000 {
		t.Fatalf("context window after first update = %#v", got)
	}
	if !state.hasContextUsageUpdate() {
		t.Fatal("usage update was not marked authoritative")
	}
	if changed := state.setUsageUpdate(217_991, 512_000); changed {
		t.Fatal("unchanged usage update reported a change")
	}

	if changed := state.setUsageUpdate(220_104, 512_000); !changed {
		t.Fatal("second usage update did not report a change")
	}
	got = state.getContextWindow()
	if got.TotalTokens != 220_104 || got.ModelContextWindow != 512_000 {
		t.Fatalf("context window after second update = %#v", got)
	}
}

func TestCloseProcessesConcurrentlyDoesNotSerializeWaits(t *testing.T) {
	procs := []*Process{{agentName: "first"}, {agentName: "second"}}
	started := make(chan string, len(procs))
	release := make(chan struct{})
	done := make(chan struct{})
	go func() {
		closeProcessesConcurrently(procs, func(proc *Process) error {
			started <- proc.agentLabel()
			<-release
			return nil
		})
		close(done)
	}()

	seen := make(map[string]bool, len(procs))
	for range procs {
		select {
		case name := <-started:
			seen[name] = true
		case <-time.After(time.Second):
			t.Fatal("process closes were serialized")
		}
	}
	if !seen["first"] || !seen["second"] {
		t.Fatalf("started closes = %v", seen)
	}
	close(release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("concurrent process closes did not complete")
	}
}

func TestWrapSessionUpdateRecognizesPlan(t *testing.T) {
	update := wrapSessionUpdate("session-1", acpsdk.SessionUpdate{
		Plan: &acpsdk.SessionUpdatePlan{
			Entries: []acpsdk.PlanEntry{{Content: "Inspect files", Status: acpsdk.PlanEntryStatusPending}},
		},
	})
	if update.Type != UpdateTypePlan {
		t.Fatalf("update.Type = %q, want %q", update.Type, UpdateTypePlan)
	}
}

func TestMapModelStateUsesLegacyACPModels(t *testing.T) {
	models := mapModelState(&acpsdk.SessionModelState{
		CurrentModelId: acpsdk.ModelId("gpt-4.1"),
		AvailableModels: []acpsdk.ModelInfo{
			{
				ModelId:     acpsdk.ModelId("gpt-4.1"),
				Name:        "GPT-4.1",
				Description: acpsdk.Ptr("Fast model"),
			},
		},
	})
	if models.CurrentModelID != "gpt-4.1" {
		t.Fatalf("CurrentModelID = %q", models.CurrentModelID)
	}
	if len(models.Models) != 1 {
		t.Fatalf("Models = %#v", models.Models)
	}
	if got := models.Models[0]; got.ID != "gpt-4.1" || got.Name != "GPT-4.1" || got.Description != "Fast model" {
		t.Fatalf("model = %#v", got)
	}
}

func TestConvertEventMapsACPPlanToTodoUpdate(t *testing.T) {
	event := convertEvent(SessionUpdate{
		Type:      UpdateTypePlan,
		SessionID: "session-1",
		Raw: acpsdk.SessionUpdate{
			Plan: &acpsdk.SessionUpdatePlan{
				Entries: []acpsdk.PlanEntry{
					{Content: "Inspect files", Status: acpsdk.PlanEntryStatusPending},
					{Content: "Patch implementation", Status: acpsdk.PlanEntryStatusInProgress},
					{Content: "Run tests", Status: acpsdk.PlanEntryStatusCompleted},
				},
			},
		},
	})
	if event.Type != types.EventTypeTodoUpdate {
		t.Fatalf("event.Type = %q, want %q", event.Type, types.EventTypeTodoUpdate)
	}
	todo, ok := event.Data.(types.TodoUpdate)
	if !ok {
		t.Fatalf("event.Data = %T, want TodoUpdate", event.Data)
	}
	if len(todo.Items) != 3 {
		t.Fatalf("todo.Items = %#v, want 3 items", todo.Items)
	}
	if todo.Items[0].Content != "Inspect files" || todo.Items[0].Status != "pending" {
		t.Fatalf("todo.Items[0] = %#v", todo.Items[0])
	}
	if todo.Items[1].Content != "Patch implementation" || todo.Items[1].Status != "in_progress" {
		t.Fatalf("todo.Items[1] = %#v", todo.Items[1])
	}
	if todo.Items[2].Content != "Run tests" || todo.Items[2].Status != "completed" {
		t.Fatalf("todo.Items[2] = %#v", todo.Items[2])
	}
}

func TestConvertEventPreservesACPHumanReadableToolTitle(t *testing.T) {
	event := convertEvent(SessionUpdate{
		Type:      UpdateTypeToolCall,
		SessionID: "session-1",
		Raw: acpsdk.SessionUpdate{
			ToolCall: &acpsdk.SessionUpdateToolCall{
				ToolCallId: "tool-1",
				Title:      "Run the test suite",
				Kind:       acpsdk.ToolKindExecute,
				Status:     acpsdk.ToolCallStatusInProgress,
			},
		},
	})
	toolCall, ok := event.Data.(types.ToolCall)
	if !ok {
		t.Fatalf("event.Data = %T, want ToolCall", event.Data)
	}
	if toolCall.Title != "Run the test suite" {
		t.Fatalf("title = %q, want ACP human-readable title", toolCall.Title)
	}
}

func TestConvertEventMapsACPPlanUpdateMarkdownAndFileToPlanUpdate(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  acpsdk.SessionUpdate
		want types.PlanUpdate
	}{
		{
			name: "markdown",
			raw: acpsdk.SessionUpdate{
				PlanUpdate: &acpsdk.SessionPlanUpdate{
					Plan: acpsdk.PlanUpdateContent{
						Markdown: &acpsdk.PlanUpdateContentMarkdown{
							Id:      "plan-1",
							Content: "## Plan\n\n- Step",
						},
					},
				},
			},
			want: types.PlanUpdate{ID: "plan-1", Content: "## Plan\n\n- Step"},
		},
		{
			name: "file",
			raw: acpsdk.SessionUpdate{
				PlanUpdate: &acpsdk.SessionPlanUpdate{
					Plan: acpsdk.PlanUpdateContent{
						File: &acpsdk.PlanUpdateContentFile{
							Id:  "plan-3",
							Uri: "file:///tmp/PLAN.md",
						},
					},
				},
			},
			want: types.PlanUpdate{ID: "plan-3", Content: "Plan file: file:///tmp/PLAN.md"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event := convertEvent(SessionUpdate{
				Type:      UpdateTypePlan,
				SessionID: "session-1",
				Raw:       tc.raw,
			})
			if event.Type != types.EventTypePlanUpdate {
				t.Fatalf("event.Type = %q, want %q", event.Type, types.EventTypePlanUpdate)
			}
			got, ok := event.Data.(types.PlanUpdate)
			if !ok {
				t.Fatalf("event.Data = %T, want PlanUpdate", event.Data)
			}
			if got != tc.want {
				t.Fatalf("plan = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestConvertEventMapsACPPlanUpdateItemsToTodoUpdate(t *testing.T) {
	event := convertEvent(SessionUpdate{
		Type:      UpdateTypePlan,
		SessionID: "session-1",
		Raw: acpsdk.SessionUpdate{
			PlanUpdate: &acpsdk.SessionPlanUpdate{
				Plan: acpsdk.PlanUpdateContent{
					Items: &acpsdk.PlanUpdateContentItems{
						Id: "plan-2",
						Entries: []acpsdk.PlanEntry{
							{Content: "Verify behavior", Status: acpsdk.PlanEntryStatusCompleted},
						},
					},
				},
			},
		},
	})
	if event.Type != types.EventTypeTodoUpdate {
		t.Fatalf("event.Type = %q, want %q", event.Type, types.EventTypeTodoUpdate)
	}
	todo, ok := event.Data.(types.TodoUpdate)
	if !ok {
		t.Fatalf("event.Data = %T, want TodoUpdate", event.Data)
	}
	if len(todo.Items) != 1 || todo.Items[0].Content != "Verify behavior" || todo.Items[0].Status != "completed" {
		t.Fatalf("todo = %#v", todo)
	}
}

func TestConvertEventSuppressesACPTodoWriteToolCards(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  acpsdk.SessionUpdate
		typ  UpdateType
	}{
		{
			name: "pending todowrite",
			typ:  UpdateTypeToolCall,
			raw: acpsdk.SessionUpdate{
				ToolCall: &acpsdk.SessionUpdateToolCall{
					ToolCallId: "call-1",
					Title:      "todowrite",
					Kind:       acpsdk.ToolKindOther,
					Status:     acpsdk.ToolCallStatusPending,
					RawInput:   map[string]any{},
				},
			},
		},
		{
			name: "complete todowrite",
			typ:  UpdateTypeToolUpdate,
			raw: acpsdk.SessionUpdate{
				ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
					ToolCallId: "call-1",
					Title:      acpsdk.Ptr("todowrite"),
					Kind:       acpsdk.Ptr(acpsdk.ToolKindOther),
					Status:     acpsdk.Ptr(acpsdk.ToolCallStatusCompleted),
					RawInput:   map[string]any{"todos": []any{map[string]any{"content": "Inspect", "status": "pending"}}},
				},
			},
		},
		{
			name: "summary todos",
			typ:  UpdateTypeToolUpdate,
			raw: acpsdk.SessionUpdate{
				ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
					ToolCallId: "call-1",
					Title:      acpsdk.Ptr("5 todos"),
					Kind:       acpsdk.Ptr(acpsdk.ToolKindOther),
					Status:     acpsdk.Ptr(acpsdk.ToolCallStatusCompleted),
					RawOutput:  map[string]any{"metadata": map[string]any{"todos": []any{map[string]any{"content": "Inspect", "status": "pending"}}}},
				},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event := convertEvent(SessionUpdate{
				Type:      tc.typ,
				SessionID: "session-1",
				Raw:       tc.raw,
			})
			if event.Type != "" {
				t.Fatalf("event = %#v, want suppressed empty event", event)
			}
		})
	}
}

func TestConvertEventMapsACPUpdateStepsToTodoUpdate(t *testing.T) {
	event := convertEvent(SessionUpdate{
		Type:      UpdateTypeToolCall,
		SessionID: "session-1",
		Raw: acpsdk.SessionUpdate{
			ToolCall: &acpsdk.SessionUpdateToolCall{
				ToolCallId: "call-steps-1",
				Title:      "Run update_steps",
				Kind:       acpsdk.ToolKindOther,
				Status:     acpsdk.ToolCallStatusCompleted,
				RawInput: map[string]any{
					"steps": []any{
						map[string]any{"title": "Implement diff builder", "status": "done"},
						map[string]any{"title": "Add unit tests", "status": "in_progress"},
						map[string]any{"title": "Verify output", "status": "pending"},
						map[string]any{"title": "Optional check", "status": "skipped"},
						map[string]any{"title": "Broken step", "status": "failed"},
					},
				},
			},
		},
	})
	if event.Type != types.EventTypeTodoUpdate {
		t.Fatalf("event.Type = %q, want %q", event.Type, types.EventTypeTodoUpdate)
	}
	todo, ok := event.Data.(types.TodoUpdate)
	if !ok {
		t.Fatalf("event.Data = %T, want TodoUpdate", event.Data)
	}
	want := []types.TodoItem{
		{Content: "Implement diff builder", Status: "completed"},
		{Content: "Add unit tests", Status: "in_progress"},
		{Content: "Verify output", Status: "pending"},
		{Content: "Optional check", Status: "skipped"},
		{Content: "Broken step", Status: "failed"},
	}
	if len(todo.Items) != len(want) {
		t.Fatalf("len(todo.Items) = %d, want %d (%#v)", len(todo.Items), len(want), todo.Items)
	}
	for i := range want {
		if todo.Items[i] != want[i] {
			t.Fatalf("todo.Items[%d] = %#v, want %#v", i, todo.Items[i], want[i])
		}
	}
}

func TestACPEventConverterSuppressesTrailingUpdateStepsAndTodoUpdates(t *testing.T) {
	var conv acpEventConverter

	// 1) update_steps sends steps on tool_call, then a bare completion tool_call_update without title/rawInput.
	first := conv.Convert(SessionUpdate{
		Type:      UpdateTypeToolCall,
		SessionID: "session-1",
		Raw: acpsdk.SessionUpdate{
			ToolCall: &acpsdk.SessionUpdateToolCall{
				ToolCallId: "call-1",
				Title:      "Run update_steps",
				Kind:       acpsdk.ToolKindOther,
				Status:     acpsdk.ToolCallStatusInProgress,
				RawInput: map[string]any{
					"steps": `[{"title":"Inspect code","status":"in_progress"}]`,
				},
			},
		},
	})
	if first.Type != types.EventTypeTodoUpdate {
		t.Fatalf("first.Type = %q, want %q", first.Type, types.EventTypeTodoUpdate)
	}
	bareComplete := conv.Convert(SessionUpdate{
		Type:      UpdateTypeToolUpdate,
		SessionID: "session-1",
		Raw: acpsdk.SessionUpdate{
			ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
				ToolCallId: "call-1",
				Status:     acpsdk.Ptr(acpsdk.ToolCallStatusCompleted),
				RawOutput:  "OK",
			},
		},
	})
	if bareComplete.Type != "" {
		t.Fatalf("bareComplete = %#v, want suppressed empty event", bareComplete)
	}

	// 2) update_steps starts with empty rawInput, then delivers steps on tool_call_update.
	pending := conv.Convert(SessionUpdate{
		Type:      UpdateTypeToolCall,
		SessionID: "session-1",
		Raw: acpsdk.SessionUpdate{
			ToolCall: &acpsdk.SessionUpdateToolCall{
				ToolCallId: "call-2",
				Title:      "Run update_steps",
				Kind:       acpsdk.ToolKindOther,
				Status:     acpsdk.ToolCallStatusPending,
			},
		},
	})
	if pending.Type != "" {
		t.Fatalf("pending = %#v, want suppressed empty event", pending)
	}
	delivered := conv.Convert(SessionUpdate{
		Type:      UpdateTypeToolUpdate,
		SessionID: "session-1",
		Raw: acpsdk.SessionUpdate{
			ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
				ToolCallId: "call-2",
				Status:     acpsdk.Ptr(acpsdk.ToolCallStatusCompleted),
				RawInput: map[string]any{
					"steps": []any{map[string]any{"title": "Finish task", "status": "done"}},
				},
			},
		},
	})
	if delivered.Type != types.EventTypeTodoUpdate {
		t.Fatalf("delivered.Type = %q, want %q", delivered.Type, types.EventTypeTodoUpdate)
	}
	todo, ok := delivered.Data.(types.TodoUpdate)
	if !ok || len(todo.Items) != 1 || todo.Items[0].Content != "Finish task" || todo.Items[0].Status != "completed" {
		t.Fatalf("delivered todo = %#v", delivered.Data)
	}
}

func TestACPEventConverterFallbacksForRawOutputAndRawInput(t *testing.T) {
	var conv acpEventConverter

	// Search tool without content preserves rawInput in meta["input"].
	searchEv := conv.Convert(SessionUpdate{
		Type:      UpdateTypeToolCall,
		SessionID: "session-1",
		Raw: acpsdk.SessionUpdate{
			ToolCall: &acpsdk.SessionUpdateToolCall{
				ToolCallId: "call-search",
				Title:      `"acp" on Web`,
				Kind:       acpsdk.ToolKindSearch,
				Status:     acpsdk.ToolCallStatusCompleted,
				RawInput:   map[string]any{"query": "acp"},
			},
		},
	})
	searchCall, ok := searchEv.Data.(types.ToolCall)
	if !ok {
		t.Fatalf("searchEv.Data = %T, want ToolCall", searchEv.Data)
	}
	if input, _ := searchCall.Meta["input"].(string); !strings.Contains(input, `"query": "acp"`) {
		t.Fatalf("searchCall.Meta = %#v, want formatted query input", searchCall.Meta)
	}

	// Tool with rawOutput and no content surfaces rawOutput as text content.
	otherEv := conv.Convert(SessionUpdate{
		Type:      UpdateTypeToolUpdate,
		SessionID: "session-1",
		Raw: acpsdk.SessionUpdate{
			ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
				ToolCallId: "call-other",
				Title:      acpsdk.Ptr("Run custom_tool"),
				Kind:       acpsdk.Ptr(acpsdk.ToolKindOther),
				Status:     acpsdk.Ptr(acpsdk.ToolCallStatusCompleted),
				RawOutput:  map[string]any{"ok": true, "count": 2},
			},
		},
	})
	otherCall, ok := otherEv.Data.(types.ToolCall)
	if !ok || len(otherCall.Content) != 1 || !strings.Contains(otherCall.Content[0].Text, `"count": 2`) {
		t.Fatalf("otherCall = %#v, want fenced JSON content from rawOutput", otherCall)
	}

	// Edit tool that already emitted diff content must not have content overwritten by rawOutput on update.
	editStart := conv.Convert(SessionUpdate{
		Type:      UpdateTypeToolCall,
		SessionID: "session-1",
		Raw: acpsdk.SessionUpdate{
			ToolCall: &acpsdk.SessionUpdateToolCall{
				ToolCallId: "call-edit",
				Title:      "Edit app.go",
				Kind:       acpsdk.ToolKindEdit,
				Status:     acpsdk.ToolCallStatusInProgress,
				RawInput:   map[string]any{"Path": "app.go", "Replacement": "huge"},
				Content:    []acpsdk.ToolCallContent{acpsdk.ToolDiffContent("app.go", "a\nb\n", "a\nc\n")},
			},
		},
	})
	editStartCall := editStart.Data.(types.ToolCall)
	if len(editStartCall.Meta) != 0 {
		t.Fatalf("editStartCall.Meta = %#v, want nil for edit tool", editStartCall.Meta)
	}
	editDone := conv.Convert(SessionUpdate{
		Type:      UpdateTypeToolUpdate,
		SessionID: "session-1",
		Raw: acpsdk.SessionUpdate{
			ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
				ToolCallId: "call-edit",
				Status:     acpsdk.Ptr(acpsdk.ToolCallStatusCompleted),
				RawOutput:  "OK",
			},
		},
	})
	editDoneCall := editDone.Data.(types.ToolCall)
	if len(editDoneCall.Content) != 0 {
		t.Fatalf("editDoneCall.Content = %#v, want empty so prior diff content is preserved", editDoneCall.Content)
	}
}

func TestConvertEventPreservesToolCallUpdateStatuses(t *testing.T) {
	var conv acpEventConverter
	cases := []struct {
		name   string
		status *acpsdk.ToolCallStatus
		want   string
	}{
		{name: "pending", status: acpsdk.Ptr(acpsdk.ToolCallStatusPending), want: "pending"},
		{name: "in_progress", status: acpsdk.Ptr(acpsdk.ToolCallStatusInProgress), want: "in_progress"},
		{name: "completed", status: acpsdk.Ptr(acpsdk.ToolCallStatusCompleted), want: "complete"},
		{name: "failed", status: acpsdk.Ptr(acpsdk.ToolCallStatusFailed), want: "failed"},
		{name: "nil defaults to complete", status: nil, want: "complete"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev := conv.Convert(SessionUpdate{
				Type:      UpdateTypeToolUpdate,
				SessionID: "session-1",
				Raw: acpsdk.SessionUpdate{
					ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
						ToolCallId: "call-exec",
						Kind:       acpsdk.Ptr(acpsdk.ToolKindExecute),
						Status:     tc.status,
					},
				},
			})
			got, ok := ev.Data.(types.ToolCall)
			if !ok {
				t.Fatalf("ev.Data = %T, want ToolCall", ev.Data)
			}
			if got.Status != tc.want {
				t.Fatalf("status = %q, want %q", got.Status, tc.want)
			}
		})
	}
}

func TestConvertEventMapsACPAskQuestionToolCall(t *testing.T) {
	var conv acpEventConverter
	rawInput := map[string]any{
		"questions": []any{
			map[string]any{
				"question":        "Pick a rule set",
				"is_multi_select": false,
				"options":         []any{"(Recommended) Three cards", "Four players"},
			},
			map[string]any{
				"question": "Pick an agent",
				"options":  []any{"Antigravity", "Claude"},
			},
		},
	}
	ev := conv.Convert(SessionUpdate{
		Type:      UpdateTypeToolCall,
		SessionID: "session-1",
		Raw: acpsdk.SessionUpdate{
			ToolCall: &acpsdk.SessionUpdateToolCall{
				ToolCallId: "call-ask",
				Title:      "Run ask_question",
				Kind:       acpsdk.ToolKindOther,
				Status:     acpsdk.ToolCallStatusPending,
				RawInput:   rawInput,
			},
		},
	})
	if ev.Type != types.EventTypeToolCall {
		t.Fatalf("ev.Type = %q, want %q", ev.Type, types.EventTypeToolCall)
	}
	call, ok := ev.Data.(types.ToolCall)
	if !ok {
		t.Fatalf("ev.Data = %T, want ToolCall", ev.Data)
	}
	if call.Kind != types.ToolKindAskUser || call.Status != "pending" {
		t.Fatalf("call = %#v, want pending ask_user", call)
	}
	questions, _ := call.Meta["questions"].([]types.AskUserQuestionItem)
	if len(questions) != 2 || questions[0].Question != "Pick a rule set" {
		t.Fatalf("questions = %#v", call.Meta["questions"])
	}
	if len(questions[0].Options) != 2 || questions[0].Options[0].Label != "(Recommended) Three cards" {
		t.Fatalf("options = %#v, want string options normalized", questions[0].Options)
	}

	// The agent completes its internal tool right away; the update must still
	// keep the card pending and carry the questions it learned earlier.
	upd := conv.Convert(SessionUpdate{
		Type:      UpdateTypeToolUpdate,
		SessionID: "session-1",
		Raw: acpsdk.SessionUpdate{
			ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
				ToolCallId: "call-ask",
				Title:      acpsdk.Ptr("Run ask_question"),
				Kind:       acpsdk.Ptr(acpsdk.ToolKindOther),
				Status:     acpsdk.Ptr(acpsdk.ToolCallStatusCompleted),
			},
		},
	})
	if upd.Type != types.EventTypeToolUpdate {
		t.Fatalf("upd.Type = %q, want %q", upd.Type, types.EventTypeToolUpdate)
	}
	updated, ok := upd.Data.(types.ToolCall)
	if !ok || updated.Kind != types.ToolKindAskUser || updated.Status != "pending" {
		t.Fatalf("updated = %#v, want pending ask_user", upd.Data)
	}
	updatedQuestions, _ := updated.Meta["questions"].([]types.AskUserQuestionItem)
	if len(updatedQuestions) != 2 {
		t.Fatalf("updated questions = %#v, want tracked questions", updated.Meta["questions"])
	}
}

func TestConvertEventKeepsStructuredToolsWithQuestions(t *testing.T) {
	var conv acpEventConverter
	ev := conv.Convert(SessionUpdate{
		Type:      UpdateTypeToolCall,
		SessionID: "session-1",
		Raw: acpsdk.SessionUpdate{
			ToolCall: &acpsdk.SessionUpdateToolCall{
				ToolCallId: "call-read",
				Title:      "Read file",
				Kind:       acpsdk.ToolKindRead,
				Status:     acpsdk.ToolCallStatusPending,
				RawInput:   map[string]any{"questions": []any{map[string]any{"question": "Not a prompt"}}},
			},
		},
	})
	call, ok := ev.Data.(types.ToolCall)
	if !ok {
		t.Fatalf("ev.Data = %T, want ToolCall", ev.Data)
	}
	if call.Kind != types.ToolKindRead {
		t.Fatalf("call.Kind = %q, want read tool untouched", call.Kind)
	}
}

func TestSessionAnswerQuestionMarksAnsweredAsk(t *testing.T) {
	var sess session
	err := sess.AnswerQuestion(context.Background(), types.AskUserAnswer{
		ToolUseID: "call-ask",
		Answers:   map[string]string{"q_0": "A"},
	})
	if !errors.Is(err, types.ErrAskUserUnsupported) {
		t.Fatalf("AnswerQuestion err = %v, want ErrAskUserUnsupported", err)
	}
	if !sess.isAskAnswered("call-ask") {
		t.Fatal("answered ask not tracked; re-emission would resurrect the question")
	}
	if sess.isAskAnswered("call-other") {
		t.Fatal("unrelated call tracked as answered")
	}
}

func TestReopenedSessionSuppressesAnsweredAskReEmission(t *testing.T) {
	state := &sessionState{ID: "session-1"}
	proc := &Process{
		sessions:     map[string]*sessionState{"agent-session": state},
		sessionsByID: map[string]*sessionState{"session-1": state},
	}
	reopened := newSession(OpenOptions{
		SessionKey:            "agent-session",
		InitialAnsweredAskIDs: []string{"call-ask"},
	}, proc)
	var events []types.Event
	reopened.OnUpdate(func(event types.Event) {
		events = append(events, event)
	})

	askInput := map[string]any{
		"questions": []any{map[string]any{"question": "Pick a rule set"}},
	}
	state.emit(SessionUpdate{
		Type:      UpdateTypeToolCall,
		SessionID: "session-1",
		Raw: acpsdk.SessionUpdate{
			ToolCall: &acpsdk.SessionUpdateToolCall{
				ToolCallId: "call-ask",
				Title:      "Run ask_question",
				Kind:       acpsdk.ToolKindOther,
				Status:     acpsdk.ToolCallStatusPending,
				RawInput:   askInput,
			},
		},
	})
	state.emit(SessionUpdate{
		Type:      UpdateTypeToolUpdate,
		SessionID: "session-1",
		Raw: acpsdk.SessionUpdate{
			ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
				ToolCallId: "call-ask",
				Title:      acpsdk.Ptr("Run ask_question"),
				Kind:       acpsdk.Ptr(acpsdk.ToolKindOther),
				Status:     acpsdk.Ptr(acpsdk.ToolCallStatusCompleted),
			},
		},
	})
	if len(events) != 0 {
		t.Fatalf("re-emitted answered ask produced events: %#v", events)
	}

	state.emit(SessionUpdate{
		Type:      UpdateTypeToolCall,
		SessionID: "session-1",
		Raw: acpsdk.SessionUpdate{
			ToolCall: &acpsdk.SessionUpdateToolCall{
				ToolCallId: "call-new",
				Title:      "Run ask_question",
				Kind:       acpsdk.ToolKindOther,
				Status:     acpsdk.ToolCallStatusPending,
				RawInput:   askInput,
			},
		},
	})
	if len(events) != 1 || events[0].Type != types.EventTypeToolCall {
		t.Fatalf("new ask events = %#v, want one tool call", events)
	}
	call, ok := events[0].Data.(types.ToolCall)
	if !ok || call.CallID != "call-new" || call.Kind != types.ToolKindAskUser {
		t.Fatalf("new ask call = %#v", events[0].Data)
	}
}

func TestMapModelConfigOptionsPopulatesThoughtLevelEfforts(t *testing.T) {
	modelCategory := acpsdk.SessionConfigOptionCategoryModel
	thoughtCategory := acpsdk.SessionConfigOptionCategoryThoughtLevel
	modelOpts := acpsdk.SessionConfigSelectOptions{
		Ungrouped: &acpsdk.SessionConfigSelectOptionsUngrouped{
			{Value: "gemini-4-neon", Name: "Gemini Neon"},
			{Value: "gemini-4-carbon", Name: "Gemini Carbon"},
		},
	}
	thoughtOpts := acpsdk.SessionConfigSelectOptions{
		Ungrouped: &acpsdk.SessionConfigSelectOptionsUngrouped{
			{Value: "low", Name: "Low"},
			{Value: "medium", Name: "Medium"},
			{Value: "high", Name: "High"},
			{Value: "xhigh", Name: "Extra High"},
			{Value: "high", Name: "Duplicate High"},
		},
	}
	list := mapModelConfigOptions([]acpsdk.SessionConfigOption{
		{
			Select: &acpsdk.SessionConfigOptionSelect{
				Id:           "model",
				Category:     &modelCategory,
				CurrentValue: "gemini-4-neon",
				Options:      modelOpts,
			},
		},
		{
			Select: &acpsdk.SessionConfigOptionSelect{
				Id:           "thought_level",
				Category:     &thoughtCategory,
				CurrentValue: "high",
				Options:      thoughtOpts,
			},
		},
	})
	if list.CurrentModelID != "gemini-4-neon" || len(list.Models) != 2 {
		t.Fatalf("models = %#v", list)
	}
	wantEfforts := []string{"low", "medium", "high", "xhigh"}
	for _, model := range list.Models {
		if !model.SupportEffort {
			t.Fatalf("model %s SupportEffort = false, want true", model.ID)
		}
		if len(model.Efforts) != len(wantEfforts) {
			t.Fatalf("model %s Efforts = %v, want %v", model.ID, model.Efforts, wantEfforts)
		}
		for i, want := range wantEfforts {
			if model.Efforts[i] != want {
				t.Fatalf("model %s Efforts[%d] = %q, want %q", model.ID, i, model.Efforts[i], want)
			}
		}
	}
}

func makeTestACPConfigOptions(currentModel string, modelIDs []string, thoughtCurrent string, thoughtValues []string) []acpsdk.SessionConfigOption {
	modelCategory := acpsdk.SessionConfigOptionCategoryModel
	modelSelectOpts := make(acpsdk.SessionConfigSelectOptionsUngrouped, 0, len(modelIDs))
	for _, id := range modelIDs {
		modelSelectOpts = append(modelSelectOpts, acpsdk.SessionConfigSelectOption{
			Value: acpsdk.SessionConfigValueId(id),
			Name:  id,
		})
	}
	options := []acpsdk.SessionConfigOption{
		{
			Select: &acpsdk.SessionConfigOptionSelect{
				Id:           "model",
				Category:     &modelCategory,
				CurrentValue: acpsdk.SessionConfigValueId(currentModel),
				Options:      acpsdk.SessionConfigSelectOptions{Ungrouped: &modelSelectOpts},
			},
		},
	}
	if len(thoughtValues) > 0 {
		thoughtCategory := acpsdk.SessionConfigOptionCategoryThoughtLevel
		thoughtSelectOpts := make(acpsdk.SessionConfigSelectOptionsUngrouped, 0, len(thoughtValues))
		for _, val := range thoughtValues {
			thoughtSelectOpts = append(thoughtSelectOpts, acpsdk.SessionConfigSelectOption{
				Value: acpsdk.SessionConfigValueId(val),
				Name:  val,
			})
		}
		options = append(options, acpsdk.SessionConfigOption{
			Select: &acpsdk.SessionConfigOptionSelect{
				Id:           "thought_level",
				Category:     &thoughtCategory,
				CurrentValue: acpsdk.SessionConfigValueId(thoughtCurrent),
				Options:      acpsdk.SessionConfigSelectOptions{Ungrouped: &thoughtSelectOpts},
			},
		})
	}
	return options
}

func TestProbeModelThoughtLevelsVariesPerModelAndRestoresInitial(t *testing.T) {
	allModels := []string{"gemini-4-neon", "gemini-4-carbon", "gemini-pro-orchestrator-neon", "claude-opus-5-5"}
	perModelEfforts := map[string][]string{
		"gemini-4-neon":                {"low", "medium", "high", "xhigh"},
		"gemini-4-carbon":              {"low", "medium", "high"},
		"gemini-pro-orchestrator-neon": nil,
		"claude-opus-5-5":              {"low", "medium", "high"},
	}
	initialOptions := makeTestACPConfigOptions("gemini-4-neon", allModels, "high", perModelEfforts["gemini-4-neon"])
	initialList := mapModelConfigOptions(initialOptions)

	var calls []string
	probed, restored := probeModelThoughtLevels(context.Background(), initialOptions, initialList, func(_ context.Context, modelID string) ([]acpsdk.SessionConfigOption, error) {
		calls = append(calls, modelID)
		efforts := perModelEfforts[modelID]
		currentEffort := ""
		if len(efforts) > 0 {
			currentEffort = efforts[len(efforts)-1]
		}
		return makeTestACPConfigOptions(modelID, allModels, currentEffort, efforts), nil
	})

	if len(calls) != 4 || calls[len(calls)-1] != "gemini-4-neon" {
		t.Fatalf("selectModel calls = %v, want 3 other models + restore gemini-4-neon", calls)
	}
	if got := configOptionCurrentValue(restored, acpsdk.SessionConfigOptionCategoryModel); got != "gemini-4-neon" {
		t.Fatalf("restored model = %q, want gemini-4-neon", got)
	}
	for _, model := range probed.Models {
		want := perModelEfforts[model.ID]
		wantSupport := len(want) > 0
		if model.SupportEffort != wantSupport {
			t.Fatalf("model %s SupportEffort = %v, want %v", model.ID, model.SupportEffort, wantSupport)
		}
		if len(model.Efforts) != len(want) {
			t.Fatalf("model %s Efforts = %v, want %v", model.ID, model.Efforts, want)
		}
		for i := range want {
			if model.Efforts[i] != want[i] {
				t.Fatalf("model %s Efforts[%d] = %q, want %q", model.ID, i, model.Efforts[i], want[i])
			}
		}
	}
}

func TestProbeModelThoughtLevelsDiscoversWhenInitialHasNoneAndStopsEarlyWhenUnsupported(t *testing.T) {
	t.Run("discovers thought_level when initial model omits it", func(t *testing.T) {
		allModels := []string{"orchestrator", "gemini-4-neon", "gemini-4-carbon"}
		initialOptions := makeTestACPConfigOptions("orchestrator", allModels, "", nil)
		initialList := mapModelConfigOptions(initialOptions)

		probed, _ := probeModelThoughtLevels(context.Background(), initialOptions, initialList, func(_ context.Context, modelID string) ([]acpsdk.SessionConfigOption, error) {
			switch modelID {
			case "gemini-4-neon":
				return makeTestACPConfigOptions(modelID, allModels, "high", []string{"low", "high", "xhigh"}), nil
			case "gemini-4-carbon":
				return makeTestACPConfigOptions(modelID, allModels, "high", []string{"low", "high"}), nil
			default:
				return makeTestACPConfigOptions(modelID, allModels, "", nil), nil
			}
		})
		if probed.Models[0].SupportEffort {
			t.Fatal("orchestrator should not support effort")
		}
		if !probed.Models[1].SupportEffort || len(probed.Models[1].Efforts) != 3 {
			t.Fatalf("gemini-4-neon = %#v", probed.Models[1])
		}
		if !probed.Models[2].SupportEffort || len(probed.Models[2].Efforts) != 2 {
			t.Fatalf("gemini-4-carbon = %#v", probed.Models[2])
		}
	})

	t.Run("stops early when agent exposes no thought_level", func(t *testing.T) {
		allModels := []string{"m1", "m2", "m3", "m4", "m5"}
		initialOptions := makeTestACPConfigOptions("m1", allModels, "", nil)
		initialList := mapModelConfigOptions(initialOptions)

		var calls []string
		_, restored := probeModelThoughtLevels(context.Background(), initialOptions, initialList, func(_ context.Context, modelID string) ([]acpsdk.SessionConfigOption, error) {
			calls = append(calls, modelID)
			return makeTestACPConfigOptions(modelID, allModels, "", nil), nil
		})
		// 2 discovery samples + 1 restore call
		if len(calls) != 3 || calls[2] != "m1" {
			t.Fatalf("calls = %v, want 2 samples + restore m1", calls)
		}
		if got := configOptionCurrentValue(restored, acpsdk.SessionConfigOptionCategoryModel); got != "m1" {
			t.Fatalf("restored model = %q, want m1", got)
		}
	})
}
