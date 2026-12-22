package claude

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	claudeagent "github.com/roasbeef/claude-agent-sdk-go"

	"mindfs/server/internal/agent/types"
)

func TestClaudeModelInfoSupportsEffortWithoutModelNameWhitelist(t *testing.T) {
	want := []string{"low", "medium", "high", "xhigh", "max"}
	got := claudeModelInfo(claudeagent.ModelInfo{
		Value:       "custom-provider-model",
		DisplayName: "Custom Model",
	})
	if !got.SupportEffort {
		t.Fatal("custom model should support CLI effort selection")
	}
	if !reflect.DeepEqual(got.Efforts, want) {
		t.Fatalf("custom model efforts = %v, want %v", got.Efforts, want)
	}
}

func TestClaudeTokenUsageIncludesCacheReadAndCreationInLogicalInput(t *testing.T) {
	got := claudeTokenUsage(claudeagent.ResultMessage{
		Usage: &claudeagent.NonNullableUsage{
			InputTokens:              50,
			OutputTokens:             1_100,
			CacheReadInputTokens:     10_000,
			CacheCreationInputTokens: 2_350,
		},
	})
	if got == nil || got.InputTokens != 12_400 || got.OutputTokens != 1_100 {
		t.Fatalf("usage = %#v", got)
	}
	if got.CacheReadTokens == nil || *got.CacheReadTokens != 10_000 {
		t.Fatalf("cache read = %#v", got.CacheReadTokens)
	}
	if got.CacheWriteTokens == nil || *got.CacheWriteTokens != 2_350 {
		t.Fatalf("cache write = %#v", got.CacheWriteTokens)
	}
}

func TestAppendClaudeDeveloperInstructionsUsesCLIAppendSystemPrompt(t *testing.T) {
	options := claudeagent.DefaultOptions()
	for _, apply := range appendClaudeDeveloperInstructions(nil, "render markdown") {
		apply(&options)
	}
	if options.SystemPrompt != "" {
		t.Fatalf("custom system prompt = %q, want empty", options.SystemPrompt)
	}
	value, ok := options.ExtraArgs["append-system-prompt"]
	if !ok || value == nil || *value != "render markdown" {
		t.Fatalf("append-system-prompt extra arg = %#v", value)
	}
}

func TestClaudeCompactBoundaryEmitsCompactNotice(t *testing.T) {
	var got types.Event
	s := &session{sessionID: "claude-session", onUpdate: func(event types.Event) { got = event }}

	s.handleCompactBoundaryMessage(claudeagent.CompactBoundaryMessage{
		UUID:      "compact-1",
		SessionID: "claude-session",
		CompactMetadata: claudeagent.CompactMetadata{
			Trigger:   "auto",
			PreTokens: 1200,
		},
	})

	if got.Type != types.EventTypeCompact {
		t.Fatalf("event type = %q, want compact", got.Type)
	}
	notice, ok := got.Data.(types.CompactNotice)
	if !ok {
		t.Fatalf("event data = %T, want CompactNotice", got.Data)
	}
	if notice.ID != "compact-1" || notice.Status != "auto" || !strings.Contains(notice.Summary, "1200") {
		t.Fatalf("notice = %#v", notice)
	}
}

func TestClaudeAuthStatusEmitsToolUpdate(t *testing.T) {
	var got types.Event
	s := &session{sessionID: "claude-session", onUpdate: func(event types.Event) { got = event }}

	s.handleAuthStatusMessage(claudeagent.AuthStatusMessage{
		UUID:             "auth-1",
		IsAuthenticating: true,
		Output:           []string{"open browser"},
	})

	if got.Type != types.EventTypeToolUpdate {
		t.Fatalf("event type = %q, want tool update", got.Type)
	}
	toolCall, ok := got.Data.(types.ToolCall)
	if !ok {
		t.Fatalf("event data = %T, want ToolCall", got.Data)
	}
	if toolCall.RawType != "auth_status" || toolCall.Status != "running" {
		t.Fatalf("toolCall = %#v", toolCall)
	}
}

func TestClaudePlainStreamEventFallsBackToMessageChunk(t *testing.T) {
	var got types.Event
	s := &session{sessionID: "claude-session", onUpdate: func(event types.Event) { got = event }}

	s.handleStreamEvent(claudeagent.StreamEvent{Type: "stream_event", Event: "delta", Delta: "hello"})

	if got.Type != types.EventTypeMessageChunk {
		t.Fatalf("event type = %q, want message chunk", got.Type)
	}
	chunk, ok := got.Data.(types.MessageChunk)
	if !ok || chunk.Content != "hello" {
		t.Fatalf("chunk = %#v", got.Data)
	}
}

func TestClaudePartialInputJSONDeltaIsKnownNonDisplayEvent(t *testing.T) {
	raw := json.RawMessage(`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"具"}}`)

	textDelta, thinkingDelta := extractDeltas(raw)
	if textDelta != "" || thinkingDelta != "" {
		t.Fatalf("extractDeltas = %q, %q; want no display deltas", textDelta, thinkingDelta)
	}
	if !isKnownNonDisplayPartialEvent(raw) {
		t.Fatalf("input_json_delta should be recognized as non-display partial event")
	}
}

func TestClaudeThinkingTokensMessageUpdatesSessionIDOnly(t *testing.T) {
	events := make([]types.Event, 0, 1)
	s := &session{onUpdate: func(event types.Event) {
		events = append(events, event)
	}}

	msg := claudeagent.ThinkingTokensMessage{
		Type:                 "system",
		Subtype:              "thinking_tokens",
		EstimatedTokens:      43,
		EstimatedTokensDelta: 2,
		SessionID:            "claude-session",
	}
	s.updateSessionID(msg)

	if s.SessionID() != "claude-session" {
		t.Fatalf("session id = %q, want claude-session", s.SessionID())
	}
	if len(events) != 0 {
		t.Fatalf("events = %#v, want none", events)
	}
}

func TestClaudeTaskNotificationEmitsTerminalTaskUpdate(t *testing.T) {
	events := make([]types.Event, 0, 1)
	s := &session{sessionID: "claude-session", onUpdate: func(event types.Event) {
		events = append(events, event)
	}}
	s.trackTaskInfo("task-1", claudeTaskInfo{ToolUseID: "tool-1", TaskType: "local_agent"})

	s.handleTaskNotificationMessage(claudeagent.TaskNotificationMessage{
		Subtype:    "task_notification",
		TaskID:     "task-1",
		ToolUseID:  "tool-1",
		Status:     claudeagent.TaskNotificationStatusCompleted,
		OutputFile: "/tmp/claude-task-output.md",
		Summary:    "subagent finished",
	})

	if len(events) != 1 {
		t.Fatalf("events = %#v, want one terminal update", events)
	}
	if events[0].Type != types.EventTypeToolUpdate {
		t.Fatalf("event type = %q, want tool update", events[0].Type)
	}
	toolCall, ok := events[0].Data.(types.ToolCall)
	if !ok {
		t.Fatalf("event data = %T, want ToolCall", events[0].Data)
	}
	if toolCall.CallID != "tool-1" || toolCall.Status != "complete" {
		t.Fatalf("toolCall = %#v, want terminal update for original tool call", toolCall)
	}
	if toolCall.Meta["subtype"] != "task_notification" || toolCall.Meta["summary"] != "subagent finished" {
		t.Fatalf("meta = %#v, want notification metadata", toolCall.Meta)
	}
}

func TestClaudeTaskNotificationResultDoesNotCompletePendingPrompt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		origin *claudeagent.MessageOrigin
	}{
		{name: "human", origin: &claudeagent.MessageOrigin{Kind: claudeagent.MessageOriginKindHuman}},
		{name: "legacy result without origin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var events []types.Event
			s := &session{onUpdate: func(event types.Event) {
				events = append(events, event)
			}}
			waiter := make(chan error, 1)
			s.enqueueTurn(waiter)

			// Claude can send this immediately after resuming a session,
			// before it processes the prompt already waiting for a result.
			msg, err := claudeagent.ParseMessage([]byte(`{
				"type":"result","subtype":"success","result":"",
				"origin":{"kind":"task-notification"},
				"usage":{"input_tokens":0,"output_tokens":0}
			}`))
			if err != nil {
				t.Fatal(err)
			}
			s.handleResultMessage(msg.(claudeagent.ResultMessage), nil)
			if len(events) != 0 {
				t.Fatalf("task notification result emitted events: %#v", events)
			}
			select {
			case err := <-waiter:
				t.Fatalf("task notification completed the pending prompt: %v", err)
			default:
			}

			s.handleResultMessage(claudeagent.ResultMessage{
				Subtype: "success",
				Origin:  tc.origin,
				Result:  "Reply to the pending prompt",
				Usage:   &claudeagent.NonNullableUsage{InputTokens: 15, OutputTokens: 7},
			}, nil)
			select {
			case err := <-waiter:
				if err != nil {
					t.Fatal(err)
				}
			default:
				t.Fatal("prompt result did not complete the pending prompt")
			}
			if len(events) != 2 || events[0].Type != types.EventTypeMessageChunk || events[1].Type != types.EventTypeMessageDone {
				t.Fatalf("prompt events = %#v, want reply followed by completion", events)
			}
			if chunk := events[0].Data.(types.MessageChunk); chunk.Content != "Reply to the pending prompt" {
				t.Fatalf("unexpected reply: %q", chunk.Content)
			}
			if usage := events[1].Data.(types.MessageDone).TokenUsage; usage == nil || usage.InputTokens != 15 || usage.OutputTokens != 7 {
				t.Fatalf("unexpected prompt usage: %#v", usage)
			}
		})
	}
}

func TestClaudeLocalBashTaskLifecycleTracksBackgroundStateWithoutToolCards(t *testing.T) {
	events := make([]types.Event, 0, 4)
	s := &session{sessionID: "claude-session", onUpdate: func(event types.Event) {
		events = append(events, event)
	}}

	s.handleTaskStartedMessage(claudeagent.TaskStartedMessage{
		TaskID:      "task-1",
		ToolUseID:   "tool-1",
		TaskType:    "local_bash",
		Description: "Run shell command",
	})
	if !s.HasBackgroundTasks() {
		t.Fatal("local_bash task should be tracked as an active background task")
	}
	s.handleTaskProgressMessage(claudeagent.TaskProgressMessage{
		TaskID:       "task-1",
		ToolUseID:    "tool-1",
		Description:  "Run shell command",
		LastToolName: "Bash",
	})
	s.handleTaskUpdatedMessage(claudeagent.TaskUpdatedMessage{
		TaskID: "task-1",
		Patch:  claudeagent.TaskUpdatePatch{Status: claudeagent.TaskRunStatusCompleted},
	})
	if s.HasBackgroundTasks() {
		t.Fatal("completed local_bash task should clear active background tasks")
	}

	if len(events) != 2 {
		t.Fatalf("events = %#v, want start and clear background_tasks events only", events)
	}
	for _, ev := range events {
		if ev.Type != types.EventTypeBackgroundTasks {
			t.Fatalf("unexpected non-background event %#v for local_bash", ev)
		}
	}
	started := events[0].Data.(types.BackgroundTasksUpdate)
	if len(started.Tasks) != 1 || started.Tasks[0].TaskID != "task-1" || started.Tasks[0].Description != "Run shell command" {
		t.Fatalf("started tasks = %#v", started.Tasks)
	}
	cleared := events[1].Data.(types.BackgroundTasksUpdate)
	if len(cleared.Tasks) != 0 {
		t.Fatalf("cleared tasks = %#v, want empty", cleared.Tasks)
	}
}

func TestClaudeBackgroundBashToolResultAndOutOfTurnNotification(t *testing.T) {
	var events []types.Event
	s := &session{sessionID: "claude-session", onUpdate: func(event types.Event) {
		events = append(events, event)
	}}

	s.trackPendingToolCall(types.ToolCall{
		CallID: "call-bash-1",
		Title:  "Wait for song",
		Status: "running",
		Kind:   types.ToolKindExecute,
		Meta:   map[string]any{"description": "Wait for song"},
	})
	update, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ToolUseResult: map[string]any{
			"stdout":           "",
			"stderr":           "",
			"backgroundTaskId": "bg-1",
		},
	})
	if !ok {
		t.Fatal("expected toolResultUpdate to return updated tool call")
	}
	if update.Meta["backgroundTaskId"] != "bg-1" || update.Meta["backgrounded"] != true {
		t.Fatalf("unexpected tool update meta: %#v", update.Meta)
	}
	if !s.HasBackgroundTasks() {
		t.Fatal("expected backgroundTaskId tool result to track background task")
	}

	// Task finishes after the initial turn ended (no pending user turns).
	s.handleTaskNotificationMessage(claudeagent.TaskNotificationMessage{
		Subtype:   "task_notification",
		TaskID:    "bg-1",
		ToolUseID: "call-bash-1",
		Status:    claudeagent.TaskNotificationStatusCompleted,
		Summary:   "Background command completed",
	})
	if s.HasBackgroundTasks() {
		t.Fatal("task notification should settle background task")
	}

	// Autonomous follow-up turn triggered by the task notification emits a
	// result with origin.kind = task-notification while no user prompt is pending.
	events = events[:0]
	s.handleResultMessage(claudeagent.ResultMessage{
		Subtype: "success",
		Origin:  &claudeagent.MessageOrigin{Kind: claudeagent.MessageOriginKindTaskNotification},
		Result:  "Migration finished.",
		Usage:   &claudeagent.NonNullableUsage{InputTokens: 20, OutputTokens: 5},
	}, nil)

	if len(events) != 2 || events[0].Type != types.EventTypeMessageChunk || events[1].Type != types.EventTypeMessageDone {
		t.Fatalf("out-of-turn notification events = %#v, want chunk + message_done", events)
	}
	if chunk := events[0].Data.(types.MessageChunk); chunk.Content != "Migration finished." {
		t.Fatalf("unexpected continuation chunk: %q", chunk.Content)
	}
}

func TestClaudeAsyncAgentLaunchKeepsTaskCardRunning(t *testing.T) {
	events := make([]types.Event, 0, 4)
	s := &session{sessionID: "claude-session", onUpdate: func(event types.Event) {
		events = append(events, event)
	}}

	s.handleTaskStartedMessage(claudeagent.TaskStartedMessage{
		TaskID:       "task-1",
		ToolUseID:    "tool-1",
		TaskType:     "local_agent",
		SubagentType: "general-purpose",
		Description:  "sleep test",
		Prompt:       "Run the Bash command `sleep 6`.",
	})
	if !s.hasRunningAgentTasks() {
		t.Fatal("agent task was not tracked as running")
	}
	if !s.hasPendingToolCall("tool-1") {
		t.Fatal("task_started did not track the pending Task call")
	}

	update, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ToolUseResult: map[string]any{
			"isAsync":     true,
			"status":      "async_launched",
			"agentId":     "task-1",
			"description": "sleep test",
			"outputFile":  "/tmp/task-1.output",
		},
	})
	if !ok {
		t.Fatal("async launch result returned ok=false")
	}
	if update.CallID != "tool-1" || update.Status != "running" {
		t.Fatalf("update = %#v, want tool-1 still running", update)
	}
	if update.Meta["backgrounded"] != true || update.Meta["asyncLaunched"] != true {
		t.Fatalf("meta = %#v, want backgrounded async launch", update.Meta)
	}
	if update.Meta["taskId"] != "task-1" {
		t.Fatalf("meta task id = %v, want task-1", update.Meta["taskId"])
	}
	if s.hasPendingToolCall("tool-1") {
		t.Fatal("async launch result did not drain the pending Task call")
	}

	s.handleTaskNotificationMessage(claudeagent.TaskNotificationMessage{
		Subtype:   "task_notification",
		TaskID:    "task-1",
		ToolUseID: "tool-1",
		Status:    claudeagent.TaskNotificationStatusCompleted,
		Summary:   "PONG",
	})
	if s.hasRunningAgentTasks() {
		t.Fatal("terminal task notification did not settle the agent task")
	}
}

func TestClaudeSynchronousAgentTaskResultDrainsPendingCall(t *testing.T) {
	events := make([]types.Event, 0, 2)
	s := &session{sessionID: "claude-session", onUpdate: func(event types.Event) {
		events = append(events, event)
	}}
	s.handleTaskStartedMessage(claudeagent.TaskStartedMessage{
		TaskID:      "task-1",
		ToolUseID:   "tool-1",
		TaskType:    "local_agent",
		Description: "sleep test",
	})
	events = events[:0]

	update, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ToolUseResult: map[string]any{
			"status":      "completed",
			"agentId":     "task-1",
			"agentType":   "general-purpose",
			"description": "sleep test",
			"prompt":      "Run the Bash command `sleep 4`.",
		},
	})
	if ok {
		t.Fatalf("synchronous agent result emitted %#v; the task notification owns the final card", update)
	}
	if s.hasPendingToolCall("tool-1") {
		t.Fatal("synchronous agent result did not drain the pending Task call")
	}
}

func TestClaudeResultDefersUntilAgentTasksSettle(t *testing.T) {
	events := make([]types.Event, 0, 2)
	s := &session{sessionID: "claude-session", onUpdate: func(event types.Event) {
		events = append(events, event)
	}}
	s.markRunningAgentTask("task-1")

	s.handleResultMessage(claudeagent.ResultMessage{
		Status:  "success",
		Subtype: "success",
		Usage:   &claudeagent.NonNullableUsage{InputTokens: 10, OutputTokens: 2},
	}, nil)
	for _, event := range events {
		if event.Type == types.EventTypeMessageDone {
			t.Fatal("turn ended while a background agent task was still running")
		}
	}

	s.markAgentTaskSettled("task-1")
	s.handleResultMessage(claudeagent.ResultMessage{
		Status:  "success",
		Subtype: "success",
		Usage:   &claudeagent.NonNullableUsage{InputTokens: 3, OutputTokens: 1},
	}, nil)

	var done *types.MessageDone
	for _, event := range events {
		if event.Type != types.EventTypeMessageDone {
			continue
		}
		value, ok := event.Data.(types.MessageDone)
		if !ok {
			t.Fatalf("message done data = %T", event.Data)
		}
		done = &value
	}
	if done == nil {
		t.Fatal("settled agent task did not end the turn")
	}
	if done.TokenUsage == nil {
		t.Fatal("token usage was not carried into the final result")
	}
	if done.TokenUsage.InputTokens != 13 || done.TokenUsage.OutputTokens != 3 {
		t.Fatalf("token usage = %#v, want the deferred result usage merged in", done.TokenUsage)
	}
}

func TestClaudeResultDefersForQueuedBackgroundAgentReports(t *testing.T) {
	events := make([]types.Event, 0, 4)
	s := &session{sessionID: "claude-session", onUpdate: func(event types.Event) {
		events = append(events, event)
	}}

	s.handleTaskStartedMessage(claudeagent.TaskStartedMessage{
		TaskID:       "task-1",
		ToolUseID:    "tool-1",
		TaskType:     "local_agent",
		SubagentType: "general-purpose",
		Description:  "quick",
	})
	if _, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ToolUseResult: map[string]any{
			"isAsync": true, "status": "async_launched", "agentId": "task-1",
			"description": "quick", "outputFile": "/tmp/task-1.output",
		},
	}); !ok {
		t.Fatal("async launch result was not handled")
	}
	// The agent finishes while the main query is still generating, so its
	// report is queued behind that query's result.
	s.handleTaskNotificationMessage(claudeagent.TaskNotificationMessage{
		Subtype:   "task_notification",
		TaskID:    "task-1",
		ToolUseID: "tool-1",
		Status:    claudeagent.TaskNotificationStatusCompleted,
		Summary:   "PONG",
	})

	countDone := func() int {
		count := 0
		for _, event := range events {
			if event.Type == types.EventTypeMessageDone {
				count++
			}
		}
		return count
	}

	s.handleResultMessage(claudeagent.ResultMessage{Status: "success", Subtype: "success"}, nil)
	if got := countDone(); got != 0 {
		t.Fatalf("message done events after initial result = %d, want 0", got)
	}
	s.handleResultMessage(claudeagent.ResultMessage{Status: "success", Subtype: "success"}, nil)
	if got := countDone(); got != 1 {
		t.Fatalf("message done events after follow-up result = %d, want 1", got)
	}
}

func TestClaudeResultConsumesOneAgentFollowupPerResult(t *testing.T) {
	events := make([]types.Event, 0, 4)
	s := &session{sessionID: "claude-session", onUpdate: func(event types.Event) {
		events = append(events, event)
	}}
	launch := func(taskID, toolUseID string) {
		s.handleTaskStartedMessage(claudeagent.TaskStartedMessage{
			TaskID: taskID, ToolUseID: toolUseID, TaskType: "local_agent",
			SubagentType: "general-purpose", Description: taskID,
		})
		s.toolResultUpdate(claudeagent.UserMessage{ToolUseResult: map[string]any{
			"isAsync": true, "status": "async_launched", "agentId": taskID,
			"description": taskID,
		}})
		s.handleTaskNotificationMessage(claudeagent.TaskNotificationMessage{
			Subtype: "task_notification", TaskID: taskID, ToolUseID: toolUseID,
			Status: claudeagent.TaskNotificationStatusCompleted, Summary: "PONG",
		})
	}
	launch("task-1", "tool-1")
	launch("task-2", "tool-2")

	countDone := func() int {
		count := 0
		for _, event := range events {
			if event.Type == types.EventTypeMessageDone {
				count++
			}
		}
		return count
	}
	for index := 0; index < 2; index++ {
		s.handleResultMessage(claudeagent.ResultMessage{Status: "success", Subtype: "success"}, nil)
		if got := countDone(); got != 0 {
			t.Fatalf("message done emitted after result %d, want none until both follow-ups are consumed", index+1)
		}
	}
	s.handleResultMessage(claudeagent.ResultMessage{Status: "success", Subtype: "success"}, nil)
	if got := countDone(); got != 1 {
		t.Fatalf("message done events = %d, want the final result only", got)
	}
}

func TestClaudeDeferredAgentFollowupStartsNewParagraph(t *testing.T) {
	chunks := make([]string, 0, 4)
	s := &session{sessionID: "claude-session", onUpdate: func(event types.Event) {
		if event.Type != types.EventTypeMessageChunk {
			return
		}
		chunk, ok := event.Data.(types.MessageChunk)
		if ok && chunk.ParentToolUseID == "" {
			chunks = append(chunks, chunk.Content)
		}
	}}
	s.markRunningAgentTask("task-1")
	s.emitMessageChunk("initial reply")
	s.handleResultMessage(claudeagent.ResultMessage{Status: "success", Subtype: "success"}, nil)
	s.emitMessageChunk("background agent finished")

	if len(chunks) != 2 {
		t.Fatalf("chunks = %#v, want two", chunks)
	}
	if chunks[1] != "\n\nbackground agent finished" {
		t.Fatalf("follow-up chunk = %q, want a paragraph break", chunks[1])
	}
}

func TestClaudeLocalBashTaskDoesNotHoldTurn(t *testing.T) {
	s := &session{sessionID: "claude-session", onUpdate: func(types.Event) {}}
	s.handleTaskStartedMessage(claudeagent.TaskStartedMessage{
		TaskID:    "bash-1",
		ToolUseID: "tool-bash",
		TaskType:  "local_bash",
	})
	if s.hasRunningAgentTasks() {
		t.Fatal("bash task must not hold the turn open")
	}
}

func TestClaudeToolProgressHeartbeatDetection(t *testing.T) {
	parent := "call_00_AT1DtZL8sY6waNB01TLv1120"
	cases := []struct {
		name      string
		toolUseID string
		parentID  *string
		want      bool
	}{
		{name: "parent heartbeat", toolUseID: parent + "-heartbeat-0", parentID: &parent, want: true},
		{name: "repeated heartbeat", toolUseID: parent + "-heartbeat-12", want: true},
		{name: "regular progress", toolUseID: parent, parentID: &parent, want: false},
		{name: "non numeric heartbeat", toolUseID: parent + "-heartbeat-latest", want: false},
		{name: "empty", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := isClaudeToolProgressHeartbeat(claudeagent.ToolProgressMessage{
				ToolUseID:       tc.toolUseID,
				ParentToolUseID: tc.parentID,
			})
			if got != tc.want {
				t.Fatalf("isClaudeToolProgressHeartbeat(%q) = %v, want %v", tc.toolUseID, got, tc.want)
			}
		})
	}
}

func TestSummarizeExecuteToolCallPrefersNaturalLanguageDescription(t *testing.T) {
	title, meta := summarizeExecuteToolCall("Bash", json.RawMessage(`{
		"command":"go test ./...",
		"description":"Run the test suite"
	}`), nil)
	if title != "Run the test suite" {
		t.Fatalf("title = %q, want tool description", title)
	}
	if meta["command"] != "go test ./..." || meta["description"] != "Run the test suite" {
		t.Fatalf("meta = %#v, want command and description", meta)
	}
}

func TestSummarizeExecuteToolCallFallsBackToNaturalLanguageTitle(t *testing.T) {
	title, meta := summarizeExecuteToolCall("Bash", json.RawMessage(`{"command":"go test ./..."}`), nil)
	if title != "Run command" {
		t.Fatalf("title = %q, want natural-language fallback", title)
	}
	if meta["command"] != "go test ./..." {
		t.Fatalf("meta = %#v, want original command in details", meta)
	}
}

func TestClaudeLocalAgentTaskProgressEmitsParentTaskUpdate(t *testing.T) {
	events := make([]types.Event, 0, 2)
	s := &session{sessionID: "claude-session", onUpdate: func(event types.Event) {
		events = append(events, event)
	}}

	s.handleTaskStartedMessage(claudeagent.TaskStartedMessage{
		TaskID:       "agent-1",
		ToolUseID:    "tool-1",
		TaskType:     "local_agent",
		Description:  "Print hi",
		SubagentType: "general-purpose",
		Prompt:       "prompt body",
	})
	s.handleTaskProgressMessage(claudeagent.TaskProgressMessage{
		TaskID:       "agent-1",
		ToolUseID:    "tool-1",
		Description:  "Print hi",
		SubagentType: "general-purpose",
	})

	if len(events) != 2 {
		t.Fatalf("events = %#v, want start and progress", events)
	}
	if events[0].Type != types.EventTypeToolCall || events[1].Type != types.EventTypeToolUpdate {
		t.Fatalf("event types = %q, %q", events[0].Type, events[1].Type)
	}
}

func TestClaudeTaskProgressDoesNotOverridePendingToolTitle(t *testing.T) {
	var got types.Event
	s := &session{sessionID: "claude-session", onUpdate: func(event types.Event) {
		got = event
	}}
	s.trackPendingToolCall(types.ToolCall{
		CallID: "tool-1",
		Title:  "Print hi 5 times every 10s",
		Status: "running",
		Kind:   types.ToolKindTask,
	})

	s.handleTaskProgressMessage(claudeagent.TaskProgressMessage{
		TaskID:       "agent-1",
		ToolUseID:    "tool-1",
		Description:  "Acknowledging the user's instructions",
		SubagentType: "general-purpose",
	})

	if got.Type != types.EventTypeToolUpdate {
		t.Fatalf("event type = %q, want tool update", got.Type)
	}
	toolCall, ok := got.Data.(types.ToolCall)
	if !ok {
		t.Fatalf("event data = %T, want ToolCall", got.Data)
	}
	if toolCall.Title != "" {
		t.Fatalf("progress title = %q, want empty to preserve original title", toolCall.Title)
	}
	if toolCall.Meta["progress"] != "Acknowledging the user's instructions" {
		t.Fatalf("progress meta = %#v", toolCall.Meta)
	}
}

func TestClaudeTaskUpdatedUsesOriginalToolUseIDAndDescription(t *testing.T) {
	var got types.Event
	s := &session{sessionID: "claude-session", onUpdate: func(event types.Event) {
		got = event
	}}

	s.handleTaskStartedMessage(claudeagent.TaskStartedMessage{
		TaskID:       "aab5b6559d82ef106",
		ToolUseID:    "call-task-1",
		TaskType:     "local_agent",
		Description:  "Review changed files",
		SubagentType: "general-purpose",
	})
	s.handleTaskUpdatedMessage(claudeagent.TaskUpdatedMessage{
		TaskID:  "aab5b6559d82ef106",
		Subtype: "task_updated",
		Patch:   claudeagent.TaskUpdatePatch{Status: claudeagent.TaskRunStatusCompleted},
	})

	if got.Type != types.EventTypeToolUpdate {
		t.Fatalf("event type = %q, want tool update", got.Type)
	}
	toolCall, ok := got.Data.(types.ToolCall)
	if !ok {
		t.Fatalf("event data = %T, want ToolCall", got.Data)
	}
	if toolCall.CallID != "call-task-1" {
		t.Fatalf("callID = %q, want original tool use id", toolCall.CallID)
	}
	if toolCall.Title != "Review changed files" {
		t.Fatalf("title = %q, want original task description", toolCall.Title)
	}
	if toolCall.Status != "complete" {
		t.Fatalf("status = %q, want complete", toolCall.Status)
	}
	if toolCall.Meta["taskId"] != "aab5b6559d82ef106" || toolCall.Meta["parentToolUseId"] != "call-task-1" {
		t.Fatalf("meta = %#v, want task id and parent tool use id", toolCall.Meta)
	}
}

func TestClaudeTaskCreateAndUpdateToolUseMapToTaskKind(t *testing.T) {
	for _, name := range []string{"TaskCreate", "TaskUpdate", "TaskList", "TaskGet"} {
		if got := mapToolKind(name); got != types.ToolKindTask {
			t.Fatalf("mapToolKind(%q) = %q, want task", name, got)
		}
	}
}

func TestClaudePlanToolsMapToThinkKind(t *testing.T) {
	for _, name := range []string{"Think", "UpdatePlan", "update_plan", "EnterPlanMode", "ExitPlanMode"} {
		if got := mapToolKind(name); got != types.ToolKindThink {
			t.Fatalf("mapToolKind(%q) = %q, want think", name, got)
		}
	}
}

func TestClaudeTaskCreateResultUsesReturnedTaskID(t *testing.T) {
	parentID := "call-create-1"
	s := &session{}
	create := newRunningToolCall(
		parentID,
		"TaskCreate",
		"tool_use",
		json.RawMessage(`{"subject":"检查 git 状态","description":"检查当前 git 修改状态","activeForm":"检查 git 状态"}`),
	)
	create.Meta = mergeToolCallMeta(create.Meta, map[string]any{
		"taskTool":  "TaskCreate",
		"toolUseId": parentID,
	})
	s.trackPendingToolCall(create)

	update, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ParentToolUseID: &parentID,
		ToolUseResult:   map[string]any{"task": map[string]any{"id": "7", "subject": "检查 git 状态"}},
	})
	if !ok {
		t.Fatal("toolResultUpdate returned ok=false")
	}
	if update.CallID != "claude-task-list:7" || update.Status != "running" {
		t.Fatalf("update = %#v, want returned task id and running status", update)
	}
	if update.Title != "检查 git 状态" || update.Meta["taskId"] != "7" || update.Meta["taskTool"] != "TaskCreate" {
		t.Fatalf("update = %#v, want create title and real task meta", update)
	}
}

func TestClaudeTaskUpdateResultPreservesTaskStatus(t *testing.T) {
	parentID := "call-update-1"
	s := &session{}
	updateBase := newRunningToolCall(
		parentID,
		"TaskUpdate",
		"tool_use",
		json.RawMessage(`{"taskId":"7","status":"completed"}`),
	)
	updateBase.Meta = mergeToolCallMeta(updateBase.Meta, map[string]any{
		"taskTool":  "TaskUpdate",
		"toolUseId": parentID,
	})
	s.trackPendingToolCall(updateBase)

	update, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ParentToolUseID: &parentID,
		ToolUseResult: map[string]any{
			"success":       true,
			"taskId":        "7",
			"statusChange":  map[string]any{"from": "pending", "to": "completed"},
			"updatedFields": []any{"status"},
		},
	})
	if !ok {
		t.Fatal("toolResultUpdate returned ok=false")
	}
	if update.CallID != "claude-task-list:7" || update.Status != "complete" {
		t.Fatalf("update = %#v, want real complete task update", update)
	}
	if update.Title != "" || len(update.Content) != 0 {
		t.Fatalf("update = %#v, want status-only task update", update)
	}
	if update.Meta["taskId"] != "7" || update.Meta["taskStatus"] != "complete" {
		t.Fatalf("meta = %#v, want real task id and status", update.Meta)
	}
}

func TestSummarizeGenericToolResultContentBlocks(t *testing.T) {
	raw := map[string]any{
		"content": []any{
			map[string]any{"type": "text", "text": "first"},
			map[string]any{"type": "text", "text": "second"},
		},
	}

	got := summarizeGenericToolResult(raw)
	if got != "first\nsecond" {
		t.Fatalf("summarizeGenericToolResult = %q, want content block text", got)
	}
}

func TestSummarizeGenericToolResultJSONString(t *testing.T) {
	got := summarizeGenericToolResult(`{"output":"git diff output"}`)
	if got != "git diff output" {
		t.Fatalf("summarizeGenericToolResult = %q, want decoded output", got)
	}
}

func TestToolResultUpdateCapturesReadFileContent(t *testing.T) {
	callID := "call-read-1"
	s := &session{
		pendingToolCalls: map[string]types.ToolCall{
			callID: {CallID: callID, Status: "running", Kind: types.ToolKindRead},
		},
	}

	update, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ParentToolUseID: &callID,
		ToolUseResult: map[string]any{
			"type": "text",
			"file": map[string]any{
				"filePath": "main.go",
				"content":  "package main\n\nfunc main() {}\n",
			},
		},
	})
	if !ok {
		t.Fatal("toolResultUpdate returned ok=false")
	}
	if len(update.Content) != 1 || update.Content[0].Text != "package main\n\nfunc main() {}\n" {
		t.Fatalf("content = %#v, want file content", update.Content)
	}
	if update.Meta["output"] != "package main\n\nfunc main() {}\n" {
		t.Fatalf("meta.output = %#v, want file content", update.Meta["output"])
	}
}

func TestToolResultUpdateCapturesSearchContentAndFilenames(t *testing.T) {
	cases := []struct {
		name string
		raw  map[string]any
		want string
	}{
		{
			name: "content mode",
			raw:  map[string]any{"mode": "content", "content": "main.go:12:func main()"},
			want: "main.go:12:func main()",
		},
		{
			name: "files with matches",
			raw:  map[string]any{"mode": "files_with_matches", "filenames": []any{"a.go", "b.go"}},
			want: "a.go\nb.go",
		},
		{
			name: "no matches",
			raw:  map[string]any{"mode": "files_with_matches", "filenames": []any{}},
			want: "No matching files.",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			callID := "call-search-1"
			s := &session{
				pendingToolCalls: map[string]types.ToolCall{
					callID: {CallID: callID, Status: "running", Kind: types.ToolKindSearch},
				},
			}
			update, ok := s.toolResultUpdate(claudeagent.UserMessage{
				ParentToolUseID: &callID,
				ToolUseResult:   tc.raw,
			})
			if !ok {
				t.Fatal("toolResultUpdate returned ok=false")
			}
			if len(update.Content) != 1 || update.Content[0].Text != tc.want {
				t.Fatalf("content = %#v, want %q", update.Content, tc.want)
			}
		})
	}
}

func TestToolResultUpdateCapturesWebSearchLinks(t *testing.T) {
	callID := "call-web-search-1"
	s := &session{
		pendingToolCalls: map[string]types.ToolCall{
			callID: {CallID: callID, Status: "running", Kind: types.ToolKindWebSearch},
		},
	}
	update, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ParentToolUseID: &callID,
		ToolUseResult: map[string]any{
			"query": "mindfs",
			"results": []any{
				map[string]any{
					"content": []any{
						map[string]any{"title": "MindFS", "url": "https://example.com/mindfs"},
					},
				},
				"Search summary text",
			},
		},
	})
	if !ok {
		t.Fatal("toolResultUpdate returned ok=false")
	}
	want := "Search summary text\n\n- [MindFS](https://example.com/mindfs)"
	if len(update.Content) != 1 || update.Content[0].Text != want {
		t.Fatalf("content = %#v, want %q", update.Content, want)
	}
}

func TestToolResultUpdateCapturesFetchTextResult(t *testing.T) {
	callID := "call-fetch-1"
	s := &session{
		pendingToolCalls: map[string]types.ToolCall{
			callID: {CallID: callID, Status: "running", Kind: types.ToolKindFetch},
		},
	}
	update, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ParentToolUseID: &callID,
		ToolUseResult:   "fetched page text",
	})
	if !ok {
		t.Fatal("toolResultUpdate returned ok=false")
	}
	if len(update.Content) != 1 || update.Content[0].Text != "fetched page text" {
		t.Fatalf("content = %#v, want fetched page text", update.Content)
	}
}

func TestToolResultUpdateMatchesParallelCallsByKind(t *testing.T) {
	s := &session{}
	read := types.ToolCall{CallID: "read-1", Status: "running", Kind: types.ToolKindRead, Meta: map[string]any{"filePath": "a.ts"}}
	command := types.ToolCall{CallID: "exec-1", Status: "running", Kind: types.ToolKindExecute, Meta: map[string]any{"command": "ls"}}
	s.trackPendingToolCall(read)
	s.trackPendingToolCall(command)

	update, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ToolUseResult: map[string]any{"stdout": "file-a.ts\n", "stderr": ""},
	})
	if !ok {
		t.Fatal("toolResultUpdate returned ok=false")
	}
	if update.CallID != "exec-1" {
		t.Fatalf("update call id = %q, want exec-1", update.CallID)
	}
	if len(update.Content) != 1 || update.Content[0].Text != "file-a.ts\n" {
		t.Fatalf("content = %#v, want command stdout", update.Content)
	}
	if !s.hasPendingToolCall("read-1") {
		t.Fatal("read call should still be pending")
	}
}

func TestToolResultUpdateMatchesParallelReadsByFilePath(t *testing.T) {
	s := &session{}
	s.trackPendingToolCall(types.ToolCall{CallID: "read-1", Status: "running", Kind: types.ToolKindRead, Meta: map[string]any{"filePath": "a.ts"}})
	s.trackPendingToolCall(types.ToolCall{CallID: "read-2", Status: "running", Kind: types.ToolKindRead, Meta: map[string]any{"filePath": "b.ts"}})

	update, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ToolUseResult: map[string]any{
			"type": "text",
			"file": map[string]any{"filePath": "b.ts", "content": "B CONTENT"},
		},
	})
	if !ok {
		t.Fatal("toolResultUpdate returned ok=false")
	}
	if update.CallID != "read-2" {
		t.Fatalf("update call id = %q, want read-2", update.CallID)
	}
	if len(update.Content) != 1 || update.Content[0].Text != "B CONTENT" {
		t.Fatalf("content = %#v, want B CONTENT", update.Content)
	}
	if !s.hasPendingToolCall("read-1") {
		t.Fatal("read-1 should still be pending")
	}
}

func TestToolResultUpdateDrainsAmbiguousParallelCalls(t *testing.T) {
	s := &session{}
	s.trackPendingToolCall(types.ToolCall{CallID: "exec-1", Status: "running", Kind: types.ToolKindExecute, Meta: map[string]any{"command": "sleep 2"}})
	s.trackPendingToolCall(types.ToolCall{CallID: "exec-2", Status: "running", Kind: types.ToolKindExecute, Meta: map[string]any{"command": "echo FAST"}})

	first, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ToolUseResult: map[string]any{"stdout": "FAST\n", "stderr": ""},
	})
	if !ok {
		t.Fatal("first toolResultUpdate returned ok=false")
	}
	second, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ToolUseResult: map[string]any{"stdout": "SLOW\n", "stderr": ""},
	})
	if !ok {
		t.Fatal("second toolResultUpdate returned ok=false")
	}
	if first.CallID == second.CallID {
		t.Fatalf("both results mapped to %q", first.CallID)
	}
	if len(s.pendingToolCalls) != 0 {
		t.Fatalf("pending calls after both results = %#v, want empty", s.pendingToolCalls)
	}
}

func TestToolResultUpdateCompletesSubagentCall(t *testing.T) {
	parentID := "agent-call"
	s := &session{}
	s.trackPendingToolCall(types.ToolCall{CallID: parentID, Status: "running", Kind: types.ToolKindTask, Meta: map[string]any{"prompt": "do work"}})
	s.trackPendingToolCall(types.ToolCall{
		CallID: "sub-exec-1",
		Status: "running",
		Kind:   types.ToolKindExecute,
		Meta:   map[string]any{"command": "echo hi", "parentToolUseId": parentID},
	})

	update, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ParentToolUseID: &parentID,
		ToolUseResult:   nil,
		Message: claudeagent.APIUserMessage{
			Role:    "user",
			Content: []claudeagent.UserContentBlock{{Type: "tool_result"}},
		},
	})
	if !ok {
		t.Fatal("toolResultUpdate returned ok=false")
	}
	if update.CallID != "sub-exec-1" || update.Status != "complete" {
		t.Fatalf("update = %#v, want subagent call completed", update)
	}
	if !s.hasPendingToolCall(parentID) {
		t.Fatal("parent Task call should still be pending")
	}
}

func TestToolResultUpdateMatchesSubagentResultByParent(t *testing.T) {
	parentID := "agent-call"
	s := &session{}
	s.trackPendingToolCall(types.ToolCall{CallID: parentID, Status: "running", Kind: types.ToolKindTask, Meta: map[string]any{"prompt": "do work"}})
	s.trackPendingToolCall(types.ToolCall{
		CallID: "sub-exec-1",
		Status: "running",
		Kind:   types.ToolKindExecute,
		Meta:   map[string]any{"command": "echo hi", "parentToolUseId": parentID},
	})

	update, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ParentToolUseID: &parentID,
		ToolUseResult:   map[string]any{"stdout": "hi\n", "stderr": ""},
	})
	if !ok {
		t.Fatal("toolResultUpdate returned ok=false")
	}
	if update.CallID != "sub-exec-1" {
		t.Fatalf("update call id = %q, want sub-exec-1", update.CallID)
	}
	if !s.hasPendingToolCall(parentID) {
		t.Fatal("parent Task call should still be pending")
	}
}

func TestToolResultUpdateDoesNotLetStringResultPopReadCall(t *testing.T) {
	s := &session{}
	s.trackPendingToolCall(types.ToolCall{CallID: "read-1", Status: "running", Kind: types.ToolKindRead, Meta: map[string]any{"filePath": "a.ts"}})
	s.trackPendingToolCall(types.ToolCall{CallID: "fetch-1", Status: "running", Kind: types.ToolKindFetch, Meta: map[string]any{}})

	update, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ToolUseResult: "fetched text",
	})
	if !ok {
		t.Fatal("toolResultUpdate returned ok=false")
	}
	if update.CallID != "fetch-1" {
		t.Fatalf("update call id = %q, want fetch-1", update.CallID)
	}
	if !s.hasPendingToolCall("read-1") {
		t.Fatal("read call should still be pending")
	}
}

func TestToolResultUpdateMatchesTaskListCalls(t *testing.T) {
	s := &session{}
	agent := types.ToolCall{CallID: "agent-call", Status: "running", Kind: types.ToolKindTask, Meta: map[string]any{"prompt": "work"}}
	create := types.ToolCall{CallID: "create-call", Status: "running", Kind: types.ToolKindTask, Meta: map[string]any{"taskTool": "TaskCreate"}}
	s.trackPendingToolCall(agent)
	s.trackPendingToolCall(create)

	update, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ToolUseResult: map[string]any{"task": map[string]any{"id": "7", "subject": "Check"}},
	})
	if !ok {
		t.Fatal("toolResultUpdate returned ok=false")
	}
	if update.CallID != "claude-task-list:7" {
		t.Fatalf("update call id = %q, want task list create update", update.CallID)
	}
	if !s.hasPendingToolCall("agent-call") {
		t.Fatal("agent call should still be pending")
	}
}

func TestToolResultUpdateMatchesTaskOutputAfterParallelBashResult(t *testing.T) {
	s := &session{}
	bash := newRunningToolCall("call-bash", "Bash", "tool_use", json.RawMessage(`{"command":"acemusic update --json"}`))
	taskOutput := newRunningToolCall(
		"call-task-output",
		"TaskOutput",
		"tool_use",
		json.RawMessage(`{"task_id":"bk8udgasq","block":true,"timeout":600000}`),
	)
	s.trackPendingToolCall(bash)
	s.trackPendingToolCall(taskOutput)

	bashUpdate, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ToolUseResult: map[string]any{"stdout": "{\"available\":false}", "stderr": ""},
	})
	if !ok || bashUpdate.CallID != "call-bash" || bashUpdate.Status != "complete" {
		t.Fatalf("bash update = %#v, ok=%v", bashUpdate, ok)
	}

	update, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ToolUseResult: map[string]any{
			"retrieval_status": "success",
			"task": map[string]any{
				"task_id":   "bk8udgasq",
				"task_type": "local_bash",
				"status":    "completed",
				"output":    "dependency install complete\n",
			},
		},
	})
	if !ok {
		t.Fatal("task output result returned ok=false")
	}
	if update.CallID != "call-task-output" || update.Status != "complete" {
		t.Fatalf("update = %#v, want completed TaskOutput call", update)
	}
	if len(update.Content) != 1 || update.Content[0].Text != "dependency install complete\n" {
		t.Fatalf("content = %#v, want task output text", update.Content)
	}
	if s.hasPendingToolCall("call-task-output") {
		t.Fatal("task output result did not drain the pending call")
	}
}

func TestToolResultUpdateMatchesParallelTaskOutputsByTaskID(t *testing.T) {
	s := &session{}
	first := newRunningToolCall("call-output-a", "TaskOutput", "tool_use", json.RawMessage(`{"task_id":"task-a","block":true}`))
	second := newRunningToolCall("call-output-b", "TaskOutput", "tool_use", json.RawMessage(`{"task_id":"task-b","block":true}`))
	s.trackPendingToolCall(first)
	s.trackPendingToolCall(second)

	update, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ToolUseResult: map[string]any{
			"retrieval_status": "success",
			"task": map[string]any{
				"task_id":   "task-b",
				"task_type": "local_bash",
				"status":    "completed",
				"output":    "task b output",
			},
		},
	})
	if !ok {
		t.Fatal("task output result returned ok=false")
	}
	if update.CallID != "call-output-b" || update.Status != "complete" {
		t.Fatalf("update = %#v, want TaskOutput call for task-b", update)
	}
	if !s.hasPendingToolCall("call-output-a") || s.hasPendingToolCall("call-output-b") {
		t.Fatal("task_id matching popped the wrong TaskOutput call")
	}
}

func TestToolResultUpdateMatchesTaskStopResult(t *testing.T) {
	s := &session{}
	stop := newRunningToolCall("call-stop", "TaskStop", "tool_use", json.RawMessage(`{"task_id":"bk8udgasq"}`))
	s.trackPendingToolCall(stop)

	update, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ToolUseResult: map[string]any{
			"message":   "Successfully stopped task: bk8udgasq (acemusic setup)",
			"task_id":   "bk8udgasq",
			"task_type": "local_bash",
			"command":   "acemusic setup",
		},
	})
	if !ok {
		t.Fatal("task stop result returned ok=false")
	}
	if update.CallID != "call-stop" || update.Status != "complete" {
		t.Fatalf("update = %#v, want completed TaskStop call", update)
	}
	if len(update.Content) != 1 || update.Content[0].Text != "Successfully stopped task: bk8udgasq (acemusic setup)" {
		t.Fatalf("content = %#v, want stop message", update.Content)
	}
	if s.hasPendingToolCall("call-stop") {
		t.Fatal("task stop result did not drain the pending call")
	}
}

func TestToolResultUpdateFallsBackToOnlyPendingTool(t *testing.T) {
	s := &session{
		pendingToolCalls: map[string]types.ToolCall{
			"call-1": {
				CallID: "call-1",
				Status: "running",
				Kind:   types.ToolKindExecute,
			},
		},
	}

	update, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ToolUseResult: map[string]any{"content": "command output"},
	})
	if !ok {
		t.Fatal("toolResultUpdate returned ok=false")
	}
	if update.Status != "complete" {
		t.Fatalf("status = %q, want complete", update.Status)
	}
	if len(update.Content) != 1 || !strings.Contains(update.Content[0].Text, "command output") {
		t.Fatalf("content = %#v, want command output", update.Content)
	}
}

func TestToolResultUpdateMarksFailedResultAndMatchesCommand(t *testing.T) {
	s := &session{}
	s.trackPendingToolCall(types.ToolCall{
		CallID: "exec-fail",
		Status: "running",
		Kind:   types.ToolKindExecute,
		Meta:   map[string]any{"command": "this-command-does-not-exist-xyz"},
	})
	s.trackPendingToolCall(types.ToolCall{
		CallID: "exec-ok",
		Status: "running",
		Kind:   types.ToolKindExecute,
		Meta:   map[string]any{"command": "echo HELLO"},
	})

	update, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ToolUseResult: "Error: Exit code 127\n/usr/bin/bash: line 1: this-command-does-not-exist-xyz: command not found",
	})
	if !ok {
		t.Fatal("failed toolResultUpdate returned ok=false")
	}
	if update.CallID != "exec-fail" {
		t.Fatalf("update call id = %q, want exec-fail", update.CallID)
	}
	if update.Status != "failed" {
		t.Fatalf("status = %q, want failed", update.Status)
	}
	if len(update.Content) != 1 || !strings.Contains(update.Content[0].Text, "command not found") {
		t.Fatalf("content = %#v, want the error text", update.Content)
	}
	if !s.hasPendingToolCall("exec-ok") {
		t.Fatal("exec-ok should still be pending")
	}

	update, ok = s.toolResultUpdate(claudeagent.UserMessage{
		ToolUseResult: map[string]any{"stdout": "HELLO\n", "stderr": ""},
	})
	if !ok {
		t.Fatal("second toolResultUpdate returned ok=false")
	}
	if update.CallID != "exec-ok" {
		t.Fatalf("second update call id = %q, want exec-ok (a failure must not shift later results)", update.CallID)
	}
	if len(s.pendingToolCalls) != 0 {
		t.Fatalf("pending calls = %#v, want empty", s.pendingToolCalls)
	}
}

func TestToolResultUpdateFailedParallelCallsKeepLaterResultsAligned(t *testing.T) {
	s := &session{}
	commands := []string{
		`node --check "C:\work\a.js"`,
		`node --check "C:\work\b.js"`,
		`node --check "C:\work\c.js"`,
	}
	for index, command := range commands {
		callID := fmt.Sprintf("exec-%d", index+1)
		s.trackPendingToolCall(types.ToolCall{
			CallID: callID,
			Status: "running",
			Kind:   types.ToolKindExecute,
			Meta:   map[string]any{"command": command},
		})
	}
	for index := range commands {
		update, ok := s.toolResultUpdate(claudeagent.UserMessage{
			ToolUseResult: fmt.Sprintf("Error: Exit code 1\nC:\\work\\%c.js:83\nsyntax error", 'a'+index),
		})
		if !ok {
			t.Fatalf("failed result %d returned ok=false", index)
		}
		if want := fmt.Sprintf("exec-%d", index+1); update.CallID != want {
			t.Fatalf("failed result %d matched %q, want %q", index, update.CallID, want)
		}
		if update.Status != "failed" {
			t.Fatalf("failed result %d status = %q, want failed", index, update.Status)
		}
	}
	if len(s.pendingToolCalls) != 0 {
		t.Fatalf("pending calls = %#v, want empty", s.pendingToolCalls)
	}

	s.trackPendingToolCall(types.ToolCall{CallID: "exec-next", Status: "running", Kind: types.ToolKindExecute})
	update, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ToolUseResult: map[string]any{"stdout": "next output\n", "stderr": ""},
	})
	if !ok || update.CallID != "exec-next" {
		t.Fatalf("next update = %#v, ok=%v; want exec-next", update, ok)
	}
}

func TestToolResultUpdateFailedParallelCallsMatchByCommandPath(t *testing.T) {
	s := &session{}
	s.trackPendingToolCall(types.ToolCall{
		CallID: "exec-a",
		Status: "running",
		Kind:   types.ToolKindExecute,
		Meta:   map[string]any{"command": `node --check "C:\work\a.js"`},
	})
	s.trackPendingToolCall(types.ToolCall{
		CallID: "exec-b",
		Status: "running",
		Kind:   types.ToolKindExecute,
		Meta:   map[string]any{"command": `node --check "C:\work\b.js"`},
	})

	// Results arrive in completion order, not tool_use order; the failing
	// path has to identify the call.
	for _, tc := range []struct {
		path string
		want string
	}{
		{`C:\work\b.js`, "exec-b"},
		{`C:\work\a.js`, "exec-a"},
	} {
		update, ok := s.toolResultUpdate(claudeagent.UserMessage{
			ToolUseResult: "Error: Exit code 1\n" + tc.path + ":83\nsyntax error",
		})
		if !ok {
			t.Fatalf("failed result for %s returned ok=false", tc.path)
		}
		if update.CallID != tc.want {
			t.Fatalf("failed result for %s matched %q, want %q", tc.path, update.CallID, tc.want)
		}
	}
	if len(s.pendingToolCalls) != 0 {
		t.Fatalf("pending calls = %#v, want empty", s.pendingToolCalls)
	}
}

func TestToolResultUpdateWithoutPayloadCompletesOldestTopLevelCall(t *testing.T) {
	s := &session{}
	s.trackPendingToolCall(types.ToolCall{CallID: "exec-1", Status: "running", Kind: types.ToolKindExecute})

	update, ok := s.toolResultUpdate(claudeagent.UserMessage{
		Message: claudeagent.APIUserMessage{
			Role:    "user",
			Content: []claudeagent.UserContentBlock{{Type: "tool_result"}},
		},
	})
	if !ok {
		t.Fatal("toolResultUpdate returned ok=false")
	}
	if update.CallID != "exec-1" || update.Status != "complete" {
		t.Fatalf("update = %#v, want exec-1 complete", update)
	}
}

func TestToolResultUpdateFailedEditMatchesPendingCall(t *testing.T) {
	s := &session{}
	s.trackPendingToolCall(types.ToolCall{CallID: "read-1", Status: "running", Kind: types.ToolKindRead, Meta: map[string]any{"filePath": "a.ts"}})
	s.trackPendingToolCall(types.ToolCall{CallID: "edit-1", Status: "running", Kind: types.ToolKindEdit, Meta: map[string]any{"filePath": "b.ts"}})

	update, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ToolUseResult: "Error: String to replace not found in file.\nString: --- a\n+++ b",
	})
	if !ok {
		t.Fatal("toolResultUpdate returned ok=false")
	}
	if update.CallID != "edit-1" || update.Status != "failed" {
		t.Fatalf("update = %#v, want edit-1 failed", update)
	}
	if !s.hasPendingToolCall("read-1") {
		t.Fatal("read-1 should still be pending")
	}
}

func TestToolResultUpdateRejectionCompletesNewestPendingCall(t *testing.T) {
	s := &session{}
	s.trackPendingToolCall(types.ToolCall{CallID: "exec-1", Status: "running", Kind: types.ToolKindExecute})
	s.trackPendingToolCall(types.ToolCall{CallID: "exec-2", Status: "running", Kind: types.ToolKindExecute})

	update, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ToolUseResult: "User rejected tool use",
	})
	if !ok {
		t.Fatal("toolResultUpdate returned ok=false")
	}
	if update.CallID != "exec-2" {
		t.Fatalf("update call id = %q, want newest call exec-2", update.CallID)
	}
	if update.Status != "failed" {
		t.Fatalf("status = %q, want failed", update.Status)
	}
	if !s.hasPendingToolCall("exec-1") {
		t.Fatal("exec-1 should still be pending")
	}
}

func TestToolResultUpdateDoesNotPopSubagentCallForTopLevelResult(t *testing.T) {
	s := &session{}
	parent := "agent-call"
	s.trackPendingToolCall(types.ToolCall{CallID: parent, Status: "running", Kind: types.ToolKindTask})
	s.trackPendingToolCall(types.ToolCall{
		CallID: "child-exec",
		Status: "running",
		Kind:   types.ToolKindExecute,
		Meta:   map[string]any{"parentToolUseId": parent},
	})

	if _, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ToolUseResult: map[string]any{"stdout": "hi\n", "stderr": ""},
	}); ok {
		t.Fatal("top-level result consumed a call of another kind")
	}
	if !s.hasPendingToolCall("child-exec") {
		t.Fatal("subagent child call should stay pending")
	}
}

func TestSettleAbandonedToolCallsFailsTopLevelCalls(t *testing.T) {
	var events []types.Event
	s := &session{
		sessionID: "claude-session",
		onUpdate:  func(event types.Event) { events = append(events, event) },
	}
	parent := "agent-call"
	s.trackPendingToolCall(types.ToolCall{CallID: parent, Status: "running", Kind: types.ToolKindTask})
	s.trackPendingToolCall(types.ToolCall{CallID: "exec-1", Status: "running", Kind: types.ToolKindExecute})
	s.trackPendingToolCall(types.ToolCall{
		CallID: "child-exec",
		Status: "running",
		Kind:   types.ToolKindExecute,
		Meta:   map[string]any{"parentToolUseId": parent},
	})

	s.settleAbandonedToolCalls("test reason")

	if s.hasPendingToolCall("exec-1") || s.hasPendingToolCall(parent) {
		t.Fatalf("top-level calls were not settled: %#v", s.pendingToolCalls)
	}
	if !s.hasPendingToolCall("child-exec") {
		t.Fatal("subagent child call should stay pending")
	}
	if len(events) != 2 {
		t.Fatalf("events = %#v, want two failed tool updates", events)
	}
	for _, event := range events {
		toolCall, ok := event.Data.(types.ToolCall)
		if event.Type != types.EventTypeToolUpdate || !ok {
			t.Fatalf("event = %#v, want tool update", event)
		}
		if toolCall.Status != "failed" {
			t.Fatalf("status = %q, want failed", toolCall.Status)
		}
		if stringMeta(toolCall.Meta, "error") != "test reason" {
			t.Fatalf("meta error = %q, want test reason", stringMeta(toolCall.Meta, "error"))
		}
	}
}

func TestClaudePartialContextEmitsLiveUpdate(t *testing.T) {
	var events []types.Event
	s := &session{
		sessionID: "claude-session",
		context:   types.ContextWindow{ModelContextWindow: 200_000},
		onUpdate:  func(event types.Event) { events = append(events, event) },
	}
	raw, err := json.Marshal(map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"usage": map[string]any{
				"input_tokens":                12,
				"cache_read_input_tokens":     90,
				"cache_creation_input_tokens": 8,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	s.handlePartialAssistantMessage(raw, subagentMeta{})
	if len(events) != 1 || events[0].Type != types.EventTypeContextUpdate {
		t.Fatalf("events = %#v, want one context update", events)
	}
	update, ok := events[0].Data.(types.ContextUpdate)
	if !ok {
		t.Fatalf("event data = %T, want ContextUpdate", events[0].Data)
	}
	if update.ContextWindow.TotalTokens != 110 || update.ContextWindow.ModelContextWindow != 200_000 {
		t.Fatalf("context update = %#v", update.ContextWindow)
	}

	s.handlePartialAssistantMessage(raw, subagentMeta{})
	if len(events) != 1 {
		t.Fatalf("unchanged context emitted another update: %#v", events)
	}

	s.handlePartialAssistantMessage(raw, subagentMeta{ParentToolUseID: "tool-1"})
	if len(events) != 2 {
		t.Fatalf("events = %#v, want a subagent context update", events)
	}
	subagentUpdate, ok := events[1].Data.(types.ContextUpdate)
	if !ok || subagentUpdate.ParentToolUseID != "tool-1" {
		t.Fatalf("subagent update = %#v, want parent tool use id", events[1].Data)
	}
	if subagentUpdate.ContextWindow.TotalTokens != 110 {
		t.Fatalf("subagent context = %#v, want 110", subagentUpdate.ContextWindow)
	}
	s.mu.RLock()
	parentContext := s.context
	s.mu.RUnlock()
	if parentContext.TotalTokens != 110 {
		t.Fatalf("parent context = %#v, want unchanged 110", parentContext)
	}

	delta, err := json.Marshal(map[string]any{
		"type": "message_delta",
		"usage": map[string]any{
			"input_tokens":            20,
			"cache_read_input_tokens": 100,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	s.handlePartialAssistantMessage(delta, subagentMeta{})
	if len(events) != 3 {
		t.Fatalf("events = %#v, want a second parent context update", events)
	}
	update, ok = events[2].Data.(types.ContextUpdate)
	if !ok || update.ContextWindow.TotalTokens != 120 {
		t.Fatalf("delta context update = %#v", events[2].Data)
	}
}

func TestClaudeSubagentUsageTracksContextAndOutput(t *testing.T) {
	var events []types.Event
	s := &session{
		sessionID: "claude-session",
		onUpdate:  func(event types.Event) { events = append(events, event) },
	}
	parentID := "tool-1"
	mustJSON := func(value map[string]any) json.RawMessage {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	messageStart := func(input, cacheRead, cacheWrite, output int) json.RawMessage {
		return mustJSON(map[string]any{
			"type": "message_start",
			"message": map[string]any{
				"usage": map[string]any{
					"input_tokens":                input,
					"cache_read_input_tokens":     cacheRead,
					"cache_creation_input_tokens": cacheWrite,
					"output_tokens":               output,
				},
			},
		})
	}
	messageDelta := func(output int) json.RawMessage {
		return mustJSON(map[string]any{
			"type":  "message_delta",
			"usage": map[string]any{"output_tokens": output},
		})
	}
	lastUpdate := func() types.ContextUpdate {
		t.Helper()
		if len(events) == 0 {
			t.Fatal("no events emitted")
		}
		update, ok := events[len(events)-1].Data.(types.ContextUpdate)
		if !ok {
			t.Fatalf("last event = %#v, want ContextUpdate", events[len(events)-1].Data)
		}
		return update
	}

	s.handlePartialAssistantMessage(messageStart(12, 90, 8, 1), subagentMeta{ParentToolUseID: parentID})
	update := lastUpdate()
	if update.ContextWindow.TotalTokens != 110 || update.TokenUsage == nil || update.TokenUsage.OutputTokens != 1 {
		t.Fatalf("first update = %#v", update)
	}
	if update.TokenUsage.InputTokens != 110 {
		t.Fatalf("logical input = %d, want 110", update.TokenUsage.InputTokens)
	}

	s.handlePartialAssistantMessage(messageDelta(40), subagentMeta{ParentToolUseID: parentID})
	update = lastUpdate()
	if update.ContextWindow.TotalTokens != 110 || update.TokenUsage.OutputTokens != 40 {
		t.Fatalf("delta update = %#v", update)
	}

	// A new API message commits the previous message's output.
	s.handlePartialAssistantMessage(messageStart(200, 0, 0, 1), subagentMeta{ParentToolUseID: parentID})
	update = lastUpdate()
	if update.ContextWindow.TotalTokens != 200 || update.TokenUsage.OutputTokens != 41 {
		t.Fatalf("second message update = %#v", update)
	}

	s.handlePartialAssistantMessage(messageDelta(25), subagentMeta{ParentToolUseID: parentID})
	update = lastUpdate()
	if update.ContextWindow.TotalTokens != 200 || update.TokenUsage.OutputTokens != 65 {
		t.Fatalf("final update = %#v", update)
	}

	s.mu.RLock()
	parentContext := s.context
	s.mu.RUnlock()
	if parentContext != (types.ContextWindow{}) {
		t.Fatalf("parent context = %#v, want untouched", parentContext)
	}
}

func TestClaudeSubagentUsageIsPerRef(t *testing.T) {
	var events []types.Event
	s := &session{
		sessionID: "claude-session",
		onUpdate:  func(event types.Event) { events = append(events, event) },
	}
	raw, err := json.Marshal(map[string]any{
		"type":  "message_delta",
		"usage": map[string]any{"output_tokens": 25},
	})
	if err != nil {
		t.Fatal(err)
	}
	s.handlePartialAssistantMessage(raw, subagentMeta{ParentToolUseID: "tool-a"})
	s.handlePartialAssistantMessage(raw, subagentMeta{ParentToolUseID: "tool-b"})

	byRef := map[string]types.ContextUpdate{}
	for _, event := range events {
		update, ok := event.Data.(types.ContextUpdate)
		if !ok {
			continue
		}
		byRef[update.ParentToolUseID] = update
	}
	if len(byRef) != 2 || byRef["tool-a"].TokenUsage.OutputTokens != 25 || byRef["tool-b"].TokenUsage.OutputTokens != 25 {
		t.Fatalf("per-ref updates = %#v", byRef)
	}
}

func TestReadClaudeSubagentTranscriptUsage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent-task.jsonl")
	lines := []map[string]any{
		{"type": "user", "message": map[string]any{"content": "do it"}},
		{"type": "assistant", "message": map[string]any{
			"id": "msg-1",
			"usage": map[string]any{
				"input_tokens": 100, "output_tokens": 0,
				"cache_read_input_tokens": 20, "cache_creation_input_tokens": 5,
			},
			"content": []map[string]any{{"type": "thinking", "thinking": "..."}},
		}},
		{"type": "assistant", "message": map[string]any{
			"id": "msg-1",
			"usage": map[string]any{
				"input_tokens": 100, "output_tokens": 40,
				"cache_read_input_tokens": 20, "cache_creation_input_tokens": 5,
			},
			"content": []map[string]any{{"type": "text", "text": "hello"}},
		}},
		{"type": "assistant", "message": map[string]any{
			"id": "msg-2",
			"usage": map[string]any{
				"input_tokens": 150, "output_tokens": 25,
			},
			"content": []map[string]any{{"type": "text", "text": "done"}},
		}},
	}
	var builder strings.Builder
	for _, line := range lines {
		raw, err := json.Marshal(line)
		if err != nil {
			t.Fatal(err)
		}
		builder.Write(raw)
		builder.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(builder.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	contextWindow, usage, ok := readClaudeSubagentTranscriptUsage(path)
	if !ok {
		t.Fatal("transcript usage not read")
	}
	if contextWindow.TotalTokens != 150 {
		t.Fatalf("context used = %d, want 150", contextWindow.TotalTokens)
	}
	if usage == nil || usage.InputTokens != 150 || usage.OutputTokens != 65 {
		t.Fatalf("usage = %#v, want input 150 output 65", usage)
	}
	if usage.CacheReadTokens == nil || *usage.CacheReadTokens != 0 {
		t.Fatalf("cache read = %#v, want last message's 0", usage.CacheReadTokens)
	}
}

func TestClaudeSubagentTranscriptDirs(t *testing.T) {
	rootPath := filepath.Join(t.TempDir(), "project")
	s := &session{rootPath: rootPath, sessionID: "session-1"}
	preferred := s.preferredSubagentTranscriptDir()
	if preferred == "" {
		t.Fatal("preferred transcript dir empty")
	}
	wantSuffix := filepath.Join(claudeProjectDirName(rootPath), "session-1", "subagents")
	if !strings.HasSuffix(filepath.Clean(preferred), filepath.Clean(wantSuffix)) {
		t.Fatalf("dir = %q, want suffix %q", preferred, wantSuffix)
	}
	dirs := s.subagentTranscriptDirs()
	found := false
	for _, dir := range dirs {
		if filepath.Clean(dir) == filepath.Clean(preferred) {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("dirs = %#v, want preferred dir included", dirs)
	}
}

func TestClaudePartialContextEmitsBeforeModelWindowKnown(t *testing.T) {
	var events []types.Event
	s := &session{
		sessionID: "claude-session",
		onUpdate:  func(event types.Event) { events = append(events, event) },
	}
	raw, err := json.Marshal(map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"usage": map[string]any{
				"input_tokens":                42,
				"cache_read_input_tokens":     900,
				"cache_creation_input_tokens": 58,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	s.handlePartialAssistantMessage(raw, subagentMeta{})
	if len(events) != 1 || events[0].Type != types.EventTypeContextUpdate {
		t.Fatalf("events = %#v, want one context update", events)
	}
	update, ok := events[0].Data.(types.ContextUpdate)
	if !ok {
		t.Fatalf("event data = %T, want ContextUpdate", events[0].Data)
	}
	if update.ContextWindow.TotalTokens != 1000 || update.ContextWindow.ModelContextWindow != 0 {
		t.Fatalf("context update = %#v", update.ContextWindow)
	}
}

func TestClaudeSubagentFinalizedTextSkippedAfterStreamedDelta(t *testing.T) {
	var events []types.Event
	s := &session{
		sessionID: "claude-session",
		onUpdate:  func(event types.Event) { events = append(events, event) },
	}
	parentID := "tool-1"
	partial, err := json.Marshal(map[string]any{
		"type":  "content_block_delta",
		"delta": map[string]any{"type": "text_delta", "text": "child text"},
	})
	if err != nil {
		t.Fatal(err)
	}
	s.handlePartialAssistantMessage(partial, subagentMeta{ParentToolUseID: parentID})

	msg := claudeagent.AssistantMessage{ParentToolUseID: &parentID}
	msg.Message.Content = []claudeagent.ContentBlock{{Type: "text", Text: "child text"}}
	// The parent turn has not streamed anything, so the session-wide flag is
	// false; the subagent marker is what must suppress the finalized block.
	s.handleAssistantMessage(msg, s.sawDelta)

	chunks := messageChunkContents(events)
	if len(chunks) != 1 || chunks[0] != "child text" {
		t.Fatalf("message chunks = %#v, want one streamed child text", chunks)
	}
}

func TestClaudeSubagentFinalizedTextEmittedWithoutStreamedDelta(t *testing.T) {
	var events []types.Event
	s := &session{
		sessionID: "claude-session",
		onUpdate:  func(event types.Event) { events = append(events, event) },
	}
	parentID := "tool-1"
	msg := claudeagent.AssistantMessage{ParentToolUseID: &parentID}
	msg.Message.Content = []claudeagent.ContentBlock{{Type: "text", Text: "child text"}}
	s.handleAssistantMessage(msg, s.sawDelta)

	chunks := messageChunkContents(events)
	if len(chunks) != 1 || chunks[0] != "child text" {
		t.Fatalf("message chunks = %#v, want finalized child text", chunks)
	}
}

func messageChunkContents(events []types.Event) []string {
	chunks := make([]string, 0)
	for _, event := range events {
		if event.Type != types.EventTypeMessageChunk {
			continue
		}
		if chunk, ok := event.Data.(types.MessageChunk); ok {
			chunks = append(chunks, chunk.Content)
		}
	}
	return chunks
}

func TestTaskListToolResultsEmitFullSnapshots(t *testing.T) {
	var events []types.Event
	s := &session{
		sessionID: "claude-session",
		onUpdate:  func(event types.Event) { events = append(events, event) },
	}

	create := types.ToolCall{
		CallID: "create-1",
		Status: "running",
		Kind:   types.ToolKindTask,
		Title:  "Check git",
		Meta:   map[string]any{"taskTool": "TaskCreate"},
	}
	update, ok := s.taskListToolResultUpdate(create, map[string]any{
		"task": map[string]any{"id": "7", "subject": "Check git"},
	})
	if !ok {
		t.Fatal("TaskCreate result was dropped")
	}
	if update.CallID != "claude-task-list:7" || update.Status != "running" {
		t.Fatalf("create update = %#v", update)
	}
	snapshot := lastTaskSnapshotEvent(t, events)
	if len(snapshot.Items) != 1 || snapshot.Items[0].ID != "7" || snapshot.Items[0].Subject != "Check git" {
		t.Fatalf("create snapshot = %#v", snapshot)
	}
	if snapshot.Items[0].Status != "pending" {
		t.Fatalf("create status = %q, want pending", snapshot.Items[0].Status)
	}

	updateBase := types.ToolCall{
		CallID: "claude-task-list:7",
		Status: "running",
		Kind:   types.ToolKindTask,
		Meta:   map[string]any{"taskTool": "TaskUpdate", "taskId": "7"},
	}
	update, ok = s.taskListToolResultUpdate(updateBase, map[string]any{
		"taskId":       "7",
		"statusChange": map[string]any{"from": "pending", "to": "in_progress"},
	})
	if !ok {
		t.Fatal("TaskUpdate result was dropped")
	}
	if update.Status != "running" {
		t.Fatalf("update status = %q, want running", update.Status)
	}
	snapshot = lastTaskSnapshotEvent(t, events)
	if len(snapshot.Items) != 1 || snapshot.Items[0].Status != "running" {
		t.Fatalf("update snapshot = %#v", snapshot)
	}

	listBase := types.ToolCall{
		CallID: "list-1",
		Status: "running",
		Kind:   types.ToolKindTask,
		Meta:   map[string]any{"taskTool": "TaskList"},
	}
	update, ok = s.taskListToolResultUpdate(listBase, map[string]any{
		"tasks": []any{
			map[string]any{"id": "7", "subject": "Check git", "status": "completed"},
			map[string]any{"id": "8", "subject": "Write tests", "status": "pending"},
		},
	})
	if !ok {
		t.Fatal("TaskList result was dropped")
	}
	if update.Status != "complete" || len(update.Content) == 0 || strings.TrimSpace(update.Content[0].Text) == "" {
		t.Fatalf("list update = %#v, want completed card with readable content", update)
	}
	snapshot = lastTaskSnapshotEvent(t, events)
	if len(snapshot.Items) != 2 {
		t.Fatalf("list snapshot = %#v, want two items", snapshot)
	}
	if snapshot.Items[0].ID != "7" || snapshot.Items[0].Status != "complete" {
		t.Fatalf("first task = %#v", snapshot.Items[0])
	}
	if snapshot.Items[1].ID != "8" || snapshot.Items[1].Status != "pending" {
		t.Fatalf("second task = %#v", snapshot.Items[1])
	}
}

func TestSeedTaskListKeepsResumedTasksInSnapshots(t *testing.T) {
	var events []types.Event
	s := &session{
		sessionID: "claude-session",
		onUpdate:  func(event types.Event) { events = append(events, event) },
	}
	s.seedTaskList(&types.TaskListUpdate{Items: []types.TaskItem{
		{ID: "1", Subject: "Existing task", Status: "pending"},
	}})

	create := types.ToolCall{
		CallID: "create-2",
		Status: "running",
		Kind:   types.ToolKindTask,
		Title:  "New task",
		Meta:   map[string]any{"taskTool": "TaskCreate"},
	}
	if _, ok := s.taskListToolResultUpdate(create, map[string]any{
		"task": map[string]any{"id": "2", "subject": "New task"},
	}); !ok {
		t.Fatal("TaskCreate result was dropped")
	}
	snapshot := lastTaskSnapshotEvent(t, events)
	if len(snapshot.Items) != 2 || snapshot.Items[0].ID != "1" || snapshot.Items[1].ID != "2" {
		t.Fatalf("resumed snapshot = %#v, want seeded task plus new task", snapshot)
	}
}

func lastTaskSnapshotEvent(t *testing.T, events []types.Event) types.TaskListUpdate {
	t.Helper()
	for index := len(events) - 1; index >= 0; index-- {
		if events[index].Type != types.EventTypeTaskUpdate {
			continue
		}
		snapshot, ok := events[index].Data.(types.TaskListUpdate)
		if !ok {
			t.Fatalf("task update data = %T", events[index].Data)
		}
		return snapshot
	}
	t.Fatal("no task update event emitted")
	return types.TaskListUpdate{}
}

func TestSessionEmitSerializesUpdateHandler(t *testing.T) {
	var sess session
	var active int32
	var overlaps int32
	sess.OnUpdate(func(types.Event) {
		if atomic.AddInt32(&active, 1) > 1 {
			atomic.AddInt32(&overlaps, 1)
		}
		time.Sleep(time.Millisecond)
		atomic.AddInt32(&active, -1)
	})

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sess.emit(types.Event{})
		}()
	}
	wg.Wait()
	if overlaps != 0 {
		t.Fatalf("update handler ran concurrently %d times", overlaps)
	}
}

func TestWaitForAssistantAskUserSeesPendingToolCall(t *testing.T) {
	var sess session
	sess.trackPendingToolCall(types.ToolCall{CallID: "call-1"})
	if !sess.waitForAssistantAskUser(context.Background(), "call-1") {
		t.Fatal("expected the assistant tool card to suppress the synthetic card")
	}
}


func TestClaudeSubagentReuseEnrichesTaskIDFromSendMessageAndResume(t *testing.T) {
	var events []types.Event
	s := &session{
		sessionID: "claude-parent",
		onUpdate:  func(ev types.Event) { events = append(events, ev) },
	}

	// Turn 1: Agent tool_use followed by task_started binds call_00 -> agent-123.
	s.handleTaskStartedMessage(claudeagent.TaskStartedMessage{
		TaskID:       "agent-123",
		ToolUseID:    "call_00",
		TaskType:     "local_agent",
		Description:  "Check MCP lifecycle",
		SubagentType: "claude-code-guide",
	})

	// Turn 2: Parent invokes SendMessage to reuse agent-123 under a brand-new tool_use_id call_02.
	sendInput := json.RawMessage(`{"to":"agent-123","summary":"Ask about server mode","message":"Does Claude have server mode?"}`)
	var sendMsg claudeagent.AssistantMessage
	sendMsg.Message.Content = []claudeagent.ContentBlock{
		{Type: "tool_use", ID: "call_02", Name: "SendMessage", Input: sendInput},
	}
	s.handleAssistantMessage(sendMsg, false)

	// Child replies under ParentToolUseID=call_02 (SDK omits TaskID on AssistantMessage).
	parentID := "call_02"
	childMsg := claudeagent.AssistantMessage{ParentToolUseID: &parentID}
	childMsg.Message.Content = []claudeagent.ContentBlock{
		{Type: "text", Text: "No shared daemon mode."},
	}
	s.handleAssistantMessage(childMsg, false)

	var foundSendCall bool
	var foundChildChunk bool
	for _, ev := range events {
		if ev.Type == types.EventTypeToolCall {
			if tc, ok := ev.Data.(types.ToolCall); ok && tc.CallID == "call_02" {
				foundSendCall = true
				if got := stringMeta(tc.Meta, "taskId"); got != "agent-123" {
					t.Fatalf("SendMessage meta taskId = %q, want agent-123", got)
				}
				if got := stringMeta(tc.Meta, "prompt"); got != "Does Claude have server mode?" {
					t.Fatalf("SendMessage meta prompt = %q", got)
				}
			}
		}
		if ev.Type == types.EventTypeMessageChunk {
			if chunk, ok := ev.Data.(types.MessageChunk); ok && chunk.ParentToolUseID == "call_02" {
				foundChildChunk = true
				if chunk.TaskID != "agent-123" {
					t.Fatalf("child chunk TaskID = %q, want agent-123", chunk.TaskID)
				}
				if chunk.SubagentType != "claude-code-guide" {
					t.Fatalf("child chunk SubagentType = %q, want claude-code-guide", chunk.SubagentType)
				}
			}
		}
	}
	if !foundSendCall {
		t.Fatal("expected SendMessage tool call event")
	}
	if !foundChildChunk {
		t.Fatal("expected child MessageChunk with enriched TaskID")
	}
}
