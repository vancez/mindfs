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
	"unicode/utf8"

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
	if notice.ID != "compact-1" || notice.Status != "completed" || notice.Trigger != "auto" || notice.PreTokens != 1200 {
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

func TestClaudeTaskNotificationResultWhilePromptPendingClearsContinuationState(t *testing.T) {
	var events []types.Event
	s := &session{sessionID: "claude-session", onUpdate: func(event types.Event) {
		events = append(events, event)
	}}
	waiter := make(chan error, 1)
	s.enqueueTurn(waiter)

	// Stale output from an older task-notification continuation is still
	// buffered when its result arrives behind a queued user prompt.
	s.pendingText.WriteString("stale continuation tail")
	s.pendingThinking.WriteString("stale continuation thought")
	s.sawDelta = true
	s.sawMessageText = true
	s.sawSubagentText = map[string]bool{"task-1": true}
	s.outOfTurnActive = true

	s.handleResultMessage(claudeagent.ResultMessage{
		Subtype: "success",
		Origin:  &claudeagent.MessageOrigin{Kind: claudeagent.MessageOriginKindTaskNotification},
		Result:  "stale continuation",
		Usage:   &claudeagent.NonNullableUsage{InputTokens: 1, OutputTokens: 1},
	}, nil)

	select {
	case err := <-waiter:
		t.Fatalf("task notification result completed the pending prompt: %v", err)
	default:
	}
	if s.pendingText.Len() != 0 || s.pendingThinking.Len() != 0 {
		t.Fatalf("pending deltas = %q / %q, want flushed", s.pendingText.String(), s.pendingThinking.String())
	}
	if s.sawDelta || s.sawMessageText || s.sawSubagentText != nil || s.outOfTurnActive {
		t.Fatalf("turn output state = sawDelta:%v sawMessageText:%v sawSubagentText:%v outOfTurnActive:%v, want reset",
			s.sawDelta, s.sawMessageText, s.sawSubagentText, s.outOfTurnActive)
	}
	if len(events) != 2 ||
		events[0].Type != types.EventTypeMessageChunk ||
		events[1].Type != types.EventTypeThoughtChunk {
		t.Fatalf("stale continuation events = %#v, want flushed chunk + thought", events)
	}
	if chunk := events[0].Data.(types.MessageChunk); chunk.Content != "stale continuation tail" {
		t.Fatalf("stale continuation chunk = %q", chunk.Content)
	}
	if thought := events[1].Data.(types.ThoughtChunk); thought.Content != "stale continuation thought" {
		t.Fatalf("stale continuation thought = %q", thought.Content)
	}

	// The queued user turn's fallback result must not be suppressed by the
	// stale continuation's sawMessageText flag.
	events = events[:0]
	s.handleResultMessage(claudeagent.ResultMessage{
		Subtype: "success",
		Origin:  &claudeagent.MessageOrigin{Kind: claudeagent.MessageOriginKindHuman},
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
}

func TestClaudeResultCompletesTurnWhileBackgroundAgentRuns(t *testing.T) {
	events := make([]types.Event, 0, 6)
	s := &session{sessionID: "claude-session", onUpdate: func(event types.Event) {
		events = append(events, event)
	}}
	s.handleTaskStartedMessage(claudeagent.TaskStartedMessage{
		TaskID:       "agent-b",
		ToolUseID:    "tool-b",
		TaskType:     "local_agent",
		SubagentType: "general-purpose",
		Description:  "sleep test",
	})
	if !s.HasBackgroundTasks() {
		t.Fatal("background agent task was not tracked as a background task")
	}
	tasks := s.BackgroundTasks()
	if len(tasks) != 1 || tasks[0].TaskType != "subagent" || tasks[0].TaskID != "agent-b" {
		t.Fatalf("background tasks = %#v, want subagent agent-b", tasks)
	}
	events = events[:0]

	waiter := make(chan error, 1)
	s.enqueueTurn(waiter)
	s.handleResultMessage(claudeagent.ResultMessage{
		Subtype: "success",
		Result:  "Started agent B.",
		Usage:   &claudeagent.NonNullableUsage{InputTokens: 10, OutputTokens: 2},
	}, nil)

	// The assistant reply ends the turn immediately even though the
	// backgrounded agent is still running, so new user messages do not queue.
	select {
	case err := <-waiter:
		if err != nil {
			t.Fatalf("turn completed with error: %v", err)
		}
	default:
		t.Fatal("result did not complete the turn while background agent was running")
	}
	sawDone, sawStarted := false, false
	for _, ev := range events {
		switch ev.Type {
		case types.EventTypeMessageDone:
			sawDone = true
		case types.EventTypeMessageChunk:
			if chunk, ok := ev.Data.(types.MessageChunk); ok && strings.Contains(chunk.Content, "Started agent B.") {
				sawStarted = true
			}
		}
	}
	if !sawStarted || !sawDone {
		t.Fatalf("events = %#v, want reply chunk and message_done", events)
	}

	// Agent B finishes: the notification settles the hidden background task.
	events = events[:0]
	s.handleTaskNotificationMessage(claudeagent.TaskNotificationMessage{
		Subtype:   "task_notification",
		TaskID:    "agent-b",
		ToolUseID: "tool-b",
		Status:    claudeagent.TaskNotificationStatusCompleted,
		Summary:   "B done",
	})
	if s.HasBackgroundTasks() {
		t.Fatalf("terminal task notification did not settle background task: %#v", s.BackgroundTasks())
	}

	// With no pending prompt, the CLI's task-notification continuation result
	// is emitted as a standalone out-of-turn reply.
	events = events[:0]
	s.handleResultMessage(claudeagent.ResultMessage{
		Subtype: "success",
		Origin:  &claudeagent.MessageOrigin{Kind: claudeagent.MessageOriginKindTaskNotification},
		Result:  "Agent B finished.",
		Usage:   &claudeagent.NonNullableUsage{InputTokens: 12, OutputTokens: 3},
	}, nil)
	sawContinuation, sawContinuationDone := false, false
	for _, ev := range events {
		switch ev.Type {
		case types.EventTypeMessageDone:
			sawContinuationDone = true
		case types.EventTypeMessageChunk:
			if chunk, ok := ev.Data.(types.MessageChunk); ok && strings.Contains(chunk.Content, "Agent B finished.") {
				sawContinuation = true
			}
		}
	}
	if !sawContinuation || !sawContinuationDone {
		t.Fatalf("continuation events = %#v, want chunk and message_done", events)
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
	if !s.HasBackgroundTasks() {
		t.Fatal("agent task was not tracked as background work")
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
	if s.HasBackgroundTasks() {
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

func TestClaudeLocalBashTaskTrackedAsBackgroundTask(t *testing.T) {
	s := &session{sessionID: "claude-session", onUpdate: func(types.Event) {}}
	s.handleTaskStartedMessage(claudeagent.TaskStartedMessage{
		TaskID:    "bash-1",
		ToolUseID: "tool-bash",
		TaskType:  "local_bash",
	})
	tasks := s.BackgroundTasks()
	if len(tasks) != 1 || tasks[0].TaskType != "local_bash" || tasks[0].TaskID != "bash-1" {
		t.Fatalf("background tasks = %#v, want local_bash bash-1", tasks)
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

	if len(events) != 3 {
		t.Fatalf("events = %#v, want background task, start and progress", events)
	}
	if events[0].Type != types.EventTypeBackgroundTasks || events[1].Type != types.EventTypeToolCall || events[2].Type != types.EventTypeToolUpdate {
		t.Fatalf("event types = %q, %q, %q", events[0].Type, events[1].Type, events[2].Type)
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

func thoughtChunkEvents(events []types.Event) []types.ThoughtChunk {
	chunks := make([]types.ThoughtChunk, 0)
	for _, event := range events {
		if event.Type != types.EventTypeThoughtChunk {
			continue
		}
		if chunk, ok := event.Data.(types.ThoughtChunk); ok {
			chunks = append(chunks, chunk)
		}
	}
	return chunks
}

func TestClaudeSubagentFinalizedThinkingEmittedFromThinkingField(t *testing.T) {
	var events []types.Event
	s := &session{
		sessionID: "claude-session",
		onUpdate:  func(event types.Event) { events = append(events, event) },
	}
	// Parent streamed thinking must not suppress a subagent's finalized thinking block.
	s.sawThinkingDelta = true

	parentID := "tool-agent-1"
	msg := claudeagent.AssistantMessage{
		ParentToolUseID: &parentID,
		SubagentType:    "general-purpose",
		TaskDescription: "Inspect files",
	}
	msg.Message.Content = []claudeagent.ContentBlock{
		{Type: "thinking", Thinking: "   "},
		{Type: "thinking", Thinking: "First inspect the repository layout.", Signature: "sig-1"},
	}
	s.handleAssistantMessage(msg, s.sawDelta)

	chunks := thoughtChunkEvents(events)
	if len(chunks) != 1 {
		t.Fatalf("thought chunks = %#v, want 1", chunks)
	}
	if chunks[0].Content != "First inspect the repository layout." ||
		chunks[0].ParentToolUseID != parentID ||
		chunks[0].SubagentType != "general-purpose" ||
		chunks[0].TaskDescription != "Inspect files" {
		t.Fatalf("thought chunk = %#v", chunks[0])
	}
}

func TestClaudeMainAndSubagentFinalizedThinkingDeduplicatedAfterDelta(t *testing.T) {
	var events []types.Event
	s := &session{
		sessionID: "claude-session",
		onUpdate:  func(event types.Event) { events = append(events, event) },
	}

	// Main session: streamed thinking delta suppresses its finalized thinking
	// block, then resets so a subsequent non-streamed finalized block still emits.
	mainPartial, err := json.Marshal(map[string]any{
		"type":  "content_block_delta",
		"delta": map[string]any{"type": "thinking_delta", "thinking": "main streamed thought."},
	})
	if err != nil {
		t.Fatal(err)
	}
	s.handlePartialAssistantMessage(mainPartial, subagentMeta{})
	s.flushAllDeltas()

	mainFinal := claudeagent.AssistantMessage{}
	mainFinal.Message.Content = []claudeagent.ContentBlock{
		{Type: "thinking", Thinking: "main streamed thought."},
	}
	s.handleAssistantMessage(mainFinal, s.sawDelta)

	mainSecondFinal := claudeagent.AssistantMessage{}
	mainSecondFinal.Message.Content = []claudeagent.ContentBlock{
		{Type: "thinking", Thinking: "main second thought."},
	}
	s.handleAssistantMessage(mainSecondFinal, s.sawDelta)

	// Subagent: streamed thinking delta suppresses its finalized thinking block,
	// then resets so a later finalized block without deltas is still emitted.
	parentID := "tool-sub-1"
	subPartial, err := json.Marshal(map[string]any{
		"type":  "content_block_delta",
		"delta": map[string]any{"type": "thinking_delta", "thinking": "sub streamed thought."},
	})
	if err != nil {
		t.Fatal(err)
	}
	s.handlePartialAssistantMessage(subPartial, subagentMeta{ParentToolUseID: parentID})

	subFinal := claudeagent.AssistantMessage{ParentToolUseID: &parentID}
	subFinal.Message.Content = []claudeagent.ContentBlock{
		{Type: "thinking", Thinking: "sub streamed thought."},
	}
	s.handleAssistantMessage(subFinal, s.sawDelta)

	subSecondFinal := claudeagent.AssistantMessage{ParentToolUseID: &parentID}
	subSecondFinal.Message.Content = []claudeagent.ContentBlock{
		{Type: "thinking", Thinking: "sub second thought."},
	}
	s.handleAssistantMessage(subSecondFinal, s.sawDelta)

	chunks := thoughtChunkEvents(events)
	want := []struct {
		content string
		parent  string
	}{
		{"main streamed thought.", ""},
		{"main second thought.", ""},
		{"sub streamed thought.", parentID},
		{"sub second thought.", parentID},
	}
	if len(chunks) != len(want) {
		t.Fatalf("thought chunks = %#v, want %d items", chunks, len(want))
	}
	for i, w := range want {
		if chunks[i].Content != w.content || chunks[i].ParentToolUseID != w.parent {
			t.Fatalf("thought[%d] = %#v, want content=%q parent=%q", i, chunks[i], w.content, w.parent)
		}
	}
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

func TestClaudeCompactStatusRefreshesContextWindow(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	rootPath := filepath.Join(t.TempDir(), "project")
	projectDir := filepath.Join(home, ".claude", "projects", claudeProjectDirName(rootPath))
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	transcript := `{"type":"user","message":{"role":"user","content":"old"}}` + "\n" +
		`{"type":"system","subtype":"compact_boundary","compactMetadata":{"trigger":"manual","preTokens":709654,"postTokens":11462}}` + "\n"
	if err := os.WriteFile(filepath.Join(projectDir, "sess-compact.jsonl"), []byte(transcript), 0o644); err != nil {
		t.Fatal(err)
	}
	var events []types.Event
	s := &session{
		sessionID: "sess-compact",
		rootPath:  rootPath,
		context:   types.ContextWindow{TotalTokens: 709654, ModelContextWindow: 1000000},
		onUpdate:  func(event types.Event) { events = append(events, event) },
	}

	s.handleStatusMessage(claudeagent.StatusMessage{
		Subtype:       "status",
		CompactResult: claudeagent.CompactResultSuccess,
	})

	if len(events) != 1 || events[0].Type != types.EventTypeContextUpdate {
		t.Fatalf("events = %#v, want one context update", events)
	}
	update, ok := events[0].Data.(types.ContextUpdate)
	if !ok {
		t.Fatalf("event data = %T, want ContextUpdate", events[0].Data)
	}
	if update.ContextWindow.TotalTokens != 11462 || update.ContextWindow.ModelContextWindow != 1000000 {
		t.Fatalf("context window = %#v, want postTokens 11462 / 1000000", update.ContextWindow)
	}
	if got, _ := s.ContextWindow(context.Background()); got.TotalTokens != 11462 {
		t.Fatalf("stored context window = %#v, want postTokens 11462", got)
	}
}

func TestClaudeSendMessageQueuedResultCompletesToolCall(t *testing.T) {
	var events []types.Event
	s := &session{
		sessionID: "claude-session",
		onUpdate:  func(event types.Event) { events = append(events, event) },
	}
	s.trackPendingToolCall(types.ToolCall{
		CallID: "task-a",
		Kind:   types.ToolKindTask,
		Status: "running",
		Title:  "Background sleep agent A",
	})
	s.trackPendingToolCall(types.ToolCall{
		CallID: "task-b",
		Kind:   types.ToolKindTask,
		Status: "running",
		Title:  "Background sleep agent B",
	})
	sendMsg := claudeagent.AssistantMessage{}
	sendMsg.Message.Content = []claudeagent.ContentBlock{
		{
			Type:  "tool_use",
			ID:    "call-send",
			Name:  "SendMessage",
			Input: json.RawMessage(`{"to":"agent-a","message":"sleep 120 again"}`),
		},
	}
	s.handleAssistantMessage(sendMsg, false)
	events = events[:0]

	update, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ToolUseResult: map[string]any{
			"success": true,
			"message": "Message queued for delivery to agent-a at its next tool round.",
			"pin": map[string]any{
				"id":   "agent-a",
				"name": "agent-a",
				"ref":  "f14a35",
			},
		},
	})
	if !ok {
		t.Fatal("queued SendMessage result did not match the pending tool call")
	}
	if update.CallID != "call-send" || update.Status != "complete" {
		t.Fatalf("update = %#v, want complete call-send", update)
	}
	if s.hasPendingToolCall("call-send") {
		t.Fatal("queued SendMessage result did not drain the pending call")
	}
	if got := stringMeta(update.Meta, "output"); !strings.Contains(got, "Message queued") {
		t.Fatalf("output = %q, want queued ack", got)
	}
	if !s.hasPendingToolCall("task-a") || !s.hasPendingToolCall("task-b") {
		t.Fatal("SendMessage result drained unrelated pending task calls")
	}
}

func TestClaudeSubagentBackgroundTaskCarriesAttribution(t *testing.T) {
	s := &session{sessionID: "claude-session", onUpdate: func(types.Event) {}}
	s.handleTaskStartedMessage(claudeagent.TaskStartedMessage{
		TaskID:       "agent-a",
		ToolUseID:    "tool-agent-a",
		TaskType:     "local_agent",
		SubagentType: "general-purpose",
		Description:  "Sleep 45s agent A",
	})
	if _, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ToolUseResult: map[string]any{
			"isAsync":     true,
			"status":      "async_launched",
			"agentId":     "agent-a",
			"description": "Sleep 45s agent A",
		},
	}); !ok {
		t.Fatal("async agent launch result did not match")
	}

	parentID := "tool-agent-a"
	assistant := claudeagent.AssistantMessage{ParentToolUseID: &parentID}
	assistant.Message.Content = []claudeagent.ContentBlock{{
		Type:  "tool_use",
		ID:    "call-child-bg",
		Name:  "Bash",
		Input: json.RawMessage(`{"command":"sleep 60","description":"Sleep 60s in background","run_in_background":true}`),
	}}
	s.handleAssistantMessage(assistant, false)

	update, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ParentToolUseID: &parentID,
		ToolUseResult: map[string]any{
			"stdout":           "",
			"stderr":           "",
			"backgroundTaskId": "bg-child-1",
		},
	})
	if !ok {
		t.Fatal("subagent background bash result did not match")
	}
	if update.CallID != "call-child-bg" {
		t.Fatalf("update call id = %q, want call-child-bg", update.CallID)
	}

	var childTask *types.BackgroundTask
	for _, task := range s.BackgroundTasks() {
		if task.TaskID == "bg-child-1" {
			copy := task
			childTask = &copy
		}
	}
	if childTask == nil {
		t.Fatalf("subagent background task missing: %#v", s.BackgroundTasks())
	}
	if childTask.ToolUseID != "call-child-bg" || childTask.TaskType != "local_bash" {
		t.Fatalf("task = %#v, want local_bash call-child-bg", childTask)
	}
	if childTask.ParentToolUseID != "tool-agent-a" {
		t.Fatalf("ParentToolUseID = %q, want tool-agent-a", childTask.ParentToolUseID)
	}
	if childTask.SubagentTaskID != "agent-a" {
		t.Fatalf("SubagentTaskID = %q, want agent-a", childTask.SubagentTaskID)
	}
	if childTask.SubagentDescription != "Sleep 45s agent A" {
		t.Fatalf("SubagentDescription = %q, want Sleep 45s agent A", childTask.SubagentDescription)
	}
}

func TestClaudeSubagentCommandTaskStartedCarriesAttribution(t *testing.T) {
	s := &session{sessionID: "claude-session", onUpdate: func(types.Event) {}}
	s.handleTaskStartedMessage(claudeagent.TaskStartedMessage{
		TaskID:       "agent-a",
		ToolUseID:    "tool-agent-a",
		TaskType:     "local_agent",
		SubagentType: "general-purpose",
		Description:  "Sleep agent A",
	})
	parentID := "tool-agent-a"
	assistant := claudeagent.AssistantMessage{ParentToolUseID: &parentID}
	assistant.Message.Content = []claudeagent.ContentBlock{{
		Type:  "tool_use",
		ID:    "call-child-bash",
		Name:  "Bash",
		Input: json.RawMessage(`{"command":"sleep 5","description":"Sleep for 5 seconds"}`),
	}}
	s.handleAssistantMessage(assistant, false)

	// The command entry is surfaced immediately from the child tool_use so the
	// dock is as timely as the streamed tool card.
	var task *types.BackgroundTask
	for _, item := range s.BackgroundTasks() {
		if item.TaskID == subagentToolBackgroundTaskID("call-child-bash") {
			copy := item
			task = &copy
		}
	}
	if task == nil {
		t.Fatalf("subagent command task missing from background tasks: %#v", s.BackgroundTasks())
	}
	if task.TaskType != "local_bash" || task.ToolUseID != "call-child-bash" || task.Description != "Sleep for 5 seconds" {
		t.Fatalf("task = %#v, want local_bash command card", task)
	}
	if task.ParentToolUseID != "tool-agent-a" || task.SubagentTaskID != "agent-a" || task.SubagentDescription != "Sleep agent A" {
		t.Fatalf("attribution = %#v", task)
	}

	// The CLI's delayed task_started for the same command must not duplicate
	// or revive the entry.
	s.handleTaskStartedMessage(claudeagent.TaskStartedMessage{
		TaskID:      "task-bash-1",
		ToolUseID:   "call-child-bash",
		TaskType:    "local_bash",
		Description: "Sleep for 5 seconds",
	})
	childCommandTasks := 0
	for _, item := range s.BackgroundTasks() {
		if item.TaskID == "task-bash-1" {
			t.Fatalf("delayed subagent task_started duplicated command entry: %#v", item)
		}
		if strings.HasPrefix(item.TaskID, subagentToolBackgroundTaskPrefix) {
			childCommandTasks++
		}
	}
	if childCommandTasks != 1 {
		t.Fatalf("child command tasks = %d, want 1", childCommandTasks)
	}

	update, ok := s.toolResultUpdate(claudeagent.UserMessage{
		ParentToolUseID: &parentID,
		ToolUseResult:   map[string]any{"stdout": "", "stderr": ""},
	})
	if !ok || update.CallID != "call-child-bash" {
		t.Fatalf("child bash result update = %#v ok=%v", update, ok)
	}
	for _, item := range s.BackgroundTasks() {
		if strings.HasPrefix(item.TaskID, subagentToolBackgroundTaskPrefix) {
			t.Fatalf("completed subagent command still listed: %#v", item)
		}
	}
}

func TestClaudeToolResultUpdateRealTranscriptShapes(t *testing.T) {
	cases := []struct {
		name           string
		toolName       string
		input          string
		toolUseResult  any
		wantText       string
		wantContains   []string
		wantNoContent  bool
		wantNoMetaOut  bool
		wantKeepDiff   bool
		wantKind       types.ToolKind
	}{
		{
			name:     "WebFetch success extracts result markdown",
			toolName: "WebFetch",
			input:    `{"url":"https://example.com/docs","prompt":"summarize"}`,
			toolUseResult: map[string]any{
				"bytes":      137718,
				"code":       200,
				"codeText":   "OK",
				"durationMs": 512,
				"result":     "# Example Docs\n\nFetched summary content.",
				"url":        "https://example.com/docs",
			},
			wantKind: types.ToolKindFetch,
			wantText: "# Example Docs\n\nFetched summary content.",
		},
		{
			name:     "CronList formats jobs one per line",
			toolName: "CronList",
			input:    `{}`,
			toolUseResult: map[string]any{
				"jobs": []any{
					map[string]any{
						"cron":          "42 18 25 12 *",
						"durable":       false,
						"humanSchedule": "42 18 25 12 *",
						"id":            "efb80b2d",
						"prompt":        "Check deploy status",
						"recurring":     false,
					},
					map[string]any{
						"cron":          "0 9 * * *",
						"durable":       true,
						"humanSchedule": "Every day at 9:00 AM",
						"id":            "abc12345",
						"prompt":        "Daily standup digest",
						"recurring":     true,
					},
				},
			},
			wantKind: types.ToolKindOther,
			wantText: "- efb80b2d — 42 18 25 12 * (42 18 25 12 *) [one-shot] [session-only]: Check deploy status\n" +
				"- abc12345 — 0 9 * * * (Every day at 9:00 AM) [recurring] [durable]: Daily standup digest",
		},
		{
			name:          "CronList empty jobs is readable",
			toolName:      "CronList",
			input:         `{}`,
			toolUseResult: map[string]any{"jobs": []any{}},
			wantKind:      types.ToolKindOther,
			wantText:      "No scheduled jobs.",
		},
		{
			name:     "CronCreate falls back to indented JSON",
			toolName: "CronCreate",
			input:    `{"cron":"42 18 25 12 *","prompt":"ping"}`,
			toolUseResult: map[string]any{
				"durable":       false,
				"humanSchedule": "42 18 25 12 *",
				"id":            "efb80b2d",
				"recurring":     false,
			},
			wantKind: types.ToolKindOther,
			wantContains: []string{
				`"durable": false`,
				`"humanSchedule": "42 18 25 12 *"`,
				`"id": "efb80b2d"`,
				`"recurring": false`,
			},
		},
		{
			name:     "CronDelete unknown shape falls back to indented JSON",
			toolName: "CronDelete",
			input:    `{"id":"efb80b2d"}`,
			toolUseResult: map[string]any{
				"deleted": true,
				"id":      "efb80b2d",
			},
			wantKind: types.ToolKindOther,
			wantContains: []string{
				`"deleted": true`,
				`"id": "efb80b2d"`,
			},
		},
		{
			name:     "ToolSearch extracts matches",
			toolName: "ToolSearch",
			input:    `{"query":"select:CronList"}`,
			toolUseResult: map[string]any{
				"matches":              []any{"CronList"},
				"query":                "select:CronList",
				"total_deferred_tools": 23,
			},
			wantKind: types.ToolKindOther,
			wantText: "CronList",
		},
		{
			name:     "ToolSearch empty matches is readable",
			toolName: "ToolSearch",
			input:    `{"query":"select:NonExistent"}`,
			toolUseResult: map[string]any{
				"matches":              []any{},
				"query":                "select:NonExistent",
				"total_deferred_tools": 23,
			},
			wantKind: types.ToolKindOther,
			wantText: "No matching tools.",
		},
		{
			name:     "Skill extracts commandName",
			toolName: "Skill",
			input:    `{"skill":"frontend-design:frontend-design"}`,
			toolUseResult: map[string]any{
				"success":     true,
				"commandName": "frontend-design:frontend-design",
			},
			wantKind: types.ToolKindOther,
			wantText: "frontend-design:frontend-design",
		},
		{
			name:     "ExitPlanMode extracts raw plan markdown",
			toolName: "ExitPlanMode",
			input:    `{}`,
			toolUseResult: map[string]any{
				"plan":     "# Implementation Plan\n\n- Step 1\n- Step 2",
				"filePath": "/tmp/plan.md",
				"isAgent":  false,
			},
			wantKind: types.ToolKindThink,
			wantText: "# Implementation Plan\n\n- Step 1\n- Step 2",
		},
		{
			name:     "EnterPlanMode extracts message",
			toolName: "EnterPlanMode",
			input:    `{}`,
			toolUseResult: map[string]any{
				"message": "Entered plan mode. Explore the codebase before editing.",
			},
			wantKind: types.ToolKindThink,
			wantText: "Entered plan mode. Explore the codebase before editing.",
		},
		{
			name:     "Glob zero matches without mode returns No matching files",
			toolName: "Glob",
			input:    `{"pattern":"**/*.nonexistent"}`,
			toolUseResult: map[string]any{
				"filenames":       []any{},
				"durationMs":      341,
				"numFiles":        0,
				"truncated":       false,
				"totalMatches":    0,
				"countIsComplete": true,
			},
			wantKind: types.ToolKindSearch,
			wantText: "No matching files.",
		},
		{
			name:     "Grep content mode empty preserves empty output without JSON dump",
			toolName: "Grep",
			input:    `{"pattern":"nevermatches"}`,
			toolUseResult: map[string]any{
				"mode":      "content",
				"filenames": []any{},
				"content":   "",
				"numFiles":  0,
			},
			wantKind:      types.ToolKindSearch,
			wantNoContent: true,
			wantNoMetaOut: true,
		},
		{
			name:     "Bash empty stdout and stderr does not dump JSON",
			toolName: "Bash",
			input:    `{"command":"true"}`,
			toolUseResult: map[string]any{
				"stdout":           "",
				"stderr":           "",
				"interrupted":      false,
				"noOutputExpected": true,
			},
			wantKind:      types.ToolKindExecute,
			wantNoContent: true,
			wantNoMetaOut: true,
		},
		{
			name:     "Edit structuredPatch preserves diff and does not dump JSON into output",
			toolName: "Edit",
			input:    `{"file_path":"a.go","old_string":"old","new_string":"new"}`,
			toolUseResult: map[string]any{
				"filePath":        "a.go",
				"oldString":       "old",
				"newString":       "new",
				"originalFile":    "package a\n// old\n",
				"structuredPatch": []any{map[string]any{"oldStart": 1}},
			},
			wantKind:      types.ToolKindEdit,
			wantKeepDiff:  true,
			wantNoMetaOut: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &session{}
			call := newRunningToolCall("call-1", tc.toolName, "tool_use", json.RawMessage(tc.input))
			if call.Kind != tc.wantKind {
				t.Fatalf("call.Kind = %q, want %q", call.Kind, tc.wantKind)
			}
			s.trackPendingToolCall(call)

			update, ok := s.toolResultUpdate(claudeagent.UserMessage{
				ToolUseResult: tc.toolUseResult,
			})
			if !ok {
				t.Fatalf("toolResultUpdate returned ok=false")
			}
			if update.CallID != "call-1" || update.Status != "complete" {
				t.Fatalf("update = %#v, want call-1 complete", update)
			}
			if tc.wantKeepDiff {
				if len(update.Content) != 1 || update.Content[0].Type != "diff" {
					t.Fatalf("content = %#v, want preserved diff item", update.Content)
				}
			} else if tc.wantNoContent {
				if len(update.Content) != 0 {
					t.Fatalf("content = %#v, want empty", update.Content)
				}
			} else {
				if len(update.Content) != 1 || update.Content[0].Type != "text" {
					t.Fatalf("content = %#v, want single text item", update.Content)
				}
				got := update.Content[0].Text
				if tc.wantText != "" && got != tc.wantText {
					t.Fatalf("text = %q, want %q", got, tc.wantText)
				}
				for _, substr := range tc.wantContains {
					if !strings.Contains(got, substr) {
						t.Fatalf("text = %q, want substring %q", got, substr)
					}
				}
			}
			if tc.wantNoMetaOut {
				if out, exists := update.Meta["output"]; exists {
					t.Fatalf("meta.output = %#v, want absent", out)
				}
			}
		})
	}
}

func TestToolResultUpdateCapturesReadImage(t *testing.T) {
	cases := []struct {
		name     string
		filePath string
		wantText string
	}{
		{
			name:     "posix path",
			filePath: "/workspace/screenshots/banner.png",
			wantText: "banner.png (1257×205)",
		},
		{
			name:     "windows path",
			filePath: `D:\mindfs\assets\diagram.png`,
			wantText: "diagram.png (1257×205)",
		},
	}

	rawResult := map[string]any{
		"type": "image",
		"file": map[string]any{
			"base64": "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=",
			"dimensions": map[string]any{
				"displayHeight":  205,
				"displayWidth":   1257,
				"originalHeight": 205,
				"originalWidth":  1257,
			},
			"originalSize": 32945,
			"type":         "image/png",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &session{}
			input, _ := json.Marshal(map[string]any{"file_path": tc.filePath})
			call := newRunningToolCall("call-read-img", "Read", "tool_use", input)
			s.trackPendingToolCall(call)

			update, ok := s.toolResultUpdate(claudeagent.UserMessage{
				ToolUseResult: rawResult,
			})
			if !ok {
				t.Fatal("toolResultUpdate returned ok=false")
			}
			if update.Status != "complete" {
				t.Fatalf("status = %q, want complete", update.Status)
			}
			if len(update.Content) != 1 {
				t.Fatalf("content = %#v, want 1 image item", update.Content)
			}
			item := update.Content[0]
			if item.Type != "image" || item.Path != tc.filePath || item.Text != tc.wantText {
				t.Fatalf("image item = %#v, want {Type:image Path:%q Text:%q}", item, tc.filePath, tc.wantText)
			}
			if out, _ := update.Meta["output"].(string); strings.Contains(out, "iVBORw0KGgo") {
				t.Fatalf("meta.output leaked base64: %q", out)
			}
		})
	}

	// Direct summarizeToolResult on Read image must also avoid dumping base64 JSON.
	if got := summarizeToolResult(types.ToolKindRead, rawResult); strings.Contains(got, "iVBORw0KGgo") || got != "image (1257×205)" {
		t.Fatalf("summarizeToolResult(Read, image) = %q, want %q", got, "image (1257×205)")
	}
}

func TestClaudeToolResultTruncationAndReadExemption(t *testing.T) {
	t.Run("WebFetch truncates ascii result over 32KiB", func(t *testing.T) {
		longBody := strings.Repeat("a", maxGenericToolResultBytes+123)
		s := &session{}
		call := newRunningToolCall("call-fetch-long", "WebFetch", "tool_use", json.RawMessage(`{"url":"https://example.com"}`))
		s.trackPendingToolCall(call)

		update, ok := s.toolResultUpdate(claudeagent.UserMessage{
			ToolUseResult: map[string]any{
				"bytes":      len(longBody),
				"code":       200,
				"codeText":   "OK",
				"durationMs": 100,
				"result":     longBody,
				"url":        "https://example.com",
			},
		})
		if !ok {
			t.Fatal("toolResultUpdate returned ok=false")
		}
		want := strings.Repeat("a", maxGenericToolResultBytes) + "\n… [truncated 123 chars]"
		if len(update.Content) != 1 || update.Content[0].Text != want {
			t.Fatalf("truncated len=%d suffix=%q, want len=%d suffix=%q",
				len(update.Content[0].Text),
				update.Content[0].Text[max(0, len(update.Content[0].Text)-40):],
				len(want),
				want[len(want)-40:],
			)
		}
	})

	t.Run("WebFetch truncates UTF-8 safely on rune boundary", func(t *testing.T) {
		// Each CJK rune is 3 bytes; 32768 % 3 == 2, so cutoff must back up to 32766 (10922 runes).
		totalRunes := 11000
		longBody := strings.Repeat("汉", totalRunes)
		got := summarizeToolResult(types.ToolKindFetch, map[string]any{
			"url":    "https://example.com",
			"result": longBody,
		})
		if !utf8.ValidString(got) {
			t.Fatal("truncated string is not valid UTF-8")
		}
		keptRunes := maxGenericToolResultBytes / 3
		droppedRunes := totalRunes - keptRunes
		wantSuffix := fmt.Sprintf("\n… [truncated %d chars]", droppedRunes)
		if !strings.HasSuffix(got, wantSuffix) {
			t.Fatalf("suffix = %q, want %q", got[max(0, len(got)-40):], wantSuffix)
		}
		prefix := strings.TrimSuffix(got, wantSuffix)
		if len(prefix) > maxGenericToolResultBytes {
			t.Fatalf("prefix byte len = %d, exceeds %d", len(prefix), maxGenericToolResultBytes)
		}
	})

	t.Run("WebFetch exact 32KiB is not truncated", func(t *testing.T) {
		exactBody := strings.Repeat("b", maxGenericToolResultBytes)
		got := summarizeToolResult(types.ToolKindFetch, map[string]any{
			"url":    "https://example.com",
			"result": exactBody,
		})
		if got != exactBody {
			t.Fatalf("exact 32KiB result was modified (len=%d)", len(got))
		}
	})

	t.Run("Read file content over 32KiB is not truncated", func(t *testing.T) {
		bigFile := strings.Repeat("x", maxGenericToolResultBytes+5000)
		s := &session{}
		call := newRunningToolCall("call-read-big", "Read", "tool_use", json.RawMessage(`{"file_path":"big.go"}`))
		s.trackPendingToolCall(call)

		update, ok := s.toolResultUpdate(claudeagent.UserMessage{
			ToolUseResult: map[string]any{
				"type": "text",
				"file": map[string]any{
					"filePath": "big.go",
					"content":  bigFile,
				},
			},
		})
		if !ok {
			t.Fatal("toolResultUpdate returned ok=false")
		}
		if len(update.Content) != 1 || update.Content[0].Text != bigFile {
			t.Fatalf("read content len = %d, want full %d bytes", len(update.Content[0].Text), len(bigFile))
		}
	})

	t.Run("Read empty text file returns empty instead of JSON fallback", func(t *testing.T) {
		got := summarizeToolResult(types.ToolKindRead, map[string]any{
			"type": "text",
			"file": map[string]any{
				"filePath": "empty.txt",
				"content":  "",
			},
		})
		if got != "" {
			t.Fatalf("empty Read result = %q, want empty", got)
		}
	})
}

func TestSummarizeGenericToolResultValueEdgeCases(t *testing.T) {
	cases := []struct {
		name string
		raw  any
		want string
	}{
		{name: "empty map returns empty", raw: map[string]any{}, want: ""},
		{name: "empty slice returns empty", raw: []any{}, want: ""},
		{name: "nil returns empty", raw: nil, want: ""},
		{name: "blank string returns empty", raw: "   ", want: ""},
		{
			name: "existing priority key output beats result",
			raw:  map[string]any{"output": "from output", "result": "from result"},
			want: "from output",
		},
		{
			name: "existing priority key message beats commandName",
			raw:  map[string]any{"message": "skill failed", "commandName": "foo:bar"},
			want: "skill failed",
		},
		{
			name: "existing priority key error beats plan",
			raw:  map[string]any{"error": "plan rejected", "plan": "# Plan"},
			want: "plan rejected",
		},
		{
			name: "unrecognized non-empty slice falls back to indented JSON",
			raw:  []any{map[string]any{"id": 1}, map[string]any{"id": 2}},
			want: "[\n  {\n    \"id\": 1\n  },\n  {\n    \"id\": 2\n  }\n]",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := summarizeGenericToolResult(tc.raw); got != tc.want {
				t.Fatalf("summarizeGenericToolResult = %q, want %q", got, tc.want)
			}
		})
	}

	// AskUser / Todo / SwitchMode keep default empty behavior in summarizeToolResult.
	for _, kind := range []types.ToolKind{types.ToolKindAskUser, types.ToolKindTodo, types.ToolKindSwitchMode} {
		if got := summarizeToolResult(kind, map[string]any{"message": "should stay empty"}); got != "" {
			t.Fatalf("summarizeToolResult(%q) = %q, want empty", kind, got)
		}
	}
}

func TestClaudeCompactLifecycleEnrichesFromTranscript(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	rootPath := filepath.Join(t.TempDir(), "project")
	projectDir := filepath.Join(home, ".claude", "projects", claudeProjectDirName(rootPath))
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	transcriptPath := filepath.Join(projectDir, "sess-compact-rich.jsonl")

	var events []types.Event
	s := &session{
		sessionID: "sess-compact-rich",
		rootPath:  rootPath,
		context:   types.ContextWindow{TotalTokens: 633038, ModelContextWindow: 1000000},
		onUpdate:  func(event types.Event) { events = append(events, event) },
	}

	compacting := claudeagent.SDKStatusCompacting
	s.handleStatusMessage(claudeagent.StatusMessage{
		Subtype: "status",
		Status:  &compacting,
		UUID:    "status-running-1",
	})
	if len(events) != 1 || events[0].Type != types.EventTypeCompact {
		t.Fatalf("running events = %#v", events)
	}
	runningNotice := events[0].Data.(types.CompactNotice)
	if runningNotice.ID != "status-running-1" || runningNotice.Status != "running" || runningNotice.PreTokens != 633038 {
		t.Fatalf("running notice = %#v", runningNotice)
	}

	s.handleCompactBoundaryMessage(claudeagent.CompactBoundaryMessage{
		UUID:      "boundary-uuid-1",
		SessionID: "sess-compact-rich",
		CompactMetadata: claudeagent.CompactMetadata{
			Trigger:   "manual",
			PreTokens: 633038,
		},
	})
	if len(events) != 2 || events[1].Type != types.EventTypeCompact {
		t.Fatalf("boundary events = %#v", events)
	}
	boundaryNotice := events[1].Data.(types.CompactNotice)
	if boundaryNotice.ID != "status-running-1" || boundaryNotice.Status != "completed" || boundaryNotice.Trigger != "manual" || boundaryNotice.PreTokens != 633038 {
		t.Fatalf("boundary notice = %#v", boundaryNotice)
	}

	transcript := strings.Join([]string{
		`{"type":"system","subtype":"compact_boundary","uuid":"boundary-uuid-1","compactMetadata":{"trigger":"manual","preTokens":633038,"postTokens":7058,"durationMs":43271,"cumulativeDroppedTokens":625980,"preservedMessages":{"anchorUuid":"sum-1","uuids":["m1","m2"]}}}`,
		`{"type":"user","uuid":"sum-1","parentUuid":"boundary-uuid-1","isCompactSummary":true,"message":{"role":"user","content":"### Summary\n1. Kept essential bug list."}}`,
		`{"type":"user","parentUuid":"sum-1","isMeta":true,"message":{"role":"user","content":"<local-command-caveat>ignore</local-command-caveat>"}}`,
		`{"type":"user","parentUuid":"sum-1","message":{"role":"user","content":"<command-name>/compact</command-name>\n<command-args>keep bug list only</command-args>"}}`,
		`{"type":"attachment","attachment":{"type":"compact_file_reference","filename":"D:\\mindfs\\web\\src\\components\\SessionViewer.tsx","displayPath":"web\\src\\components\\SessionViewer.tsx"}}`,
		`{"type":"attachment","attachment":{"type":"compact_file_reference","filename":"D:\\mindfs\\server\\internal\\agent\\claude\\session.go","displayPath":"server\\internal\\agent\\claude\\session.go"}}`,
		`{"type":"user","message":{"role":"user","content":"next real prompt"}}`,
		`{"type":"attachment","attachment":{"type":"compact_file_reference","displayPath":"should-not-leak.go"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(transcriptPath, []byte(transcript), 0o644); err != nil {
		t.Fatal(err)
	}

	s.handleStatusMessage(claudeagent.StatusMessage{
		Subtype:       "status",
		CompactResult: claudeagent.CompactResultSuccess,
	})

	if len(events) != 4 {
		t.Fatalf("events count = %d, want 4 (%#v)", len(events), events)
	}
	if events[2].Type != types.EventTypeCompact {
		t.Fatalf("events[2].Type = %q, want compact", events[2].Type)
	}
	enriched := events[2].Data.(types.CompactNotice)
	if enriched.ID != "status-running-1" ||
		enriched.Status != "completed" ||
		enriched.Trigger != "manual" ||
		enriched.PreTokens != 633038 ||
		enriched.PostTokens != 7058 ||
		enriched.DurationMs != 43271 ||
		enriched.CumulativeDroppedTokens != 625980 ||
		enriched.PreservedMessages != 2 ||
		enriched.Instructions != "keep bug list only" ||
		!strings.Contains(enriched.Summary, "Kept essential bug list.") {
		t.Fatalf("enriched notice = %#v", enriched)
	}
	if len(enriched.FileReferences) != 2 ||
		enriched.FileReferences[0] != `web\src\components\SessionViewer.tsx` ||
		enriched.FileReferences[1] != `server\internal\agent\claude\session.go` {
		t.Fatalf("FileReferences = %#v", enriched.FileReferences)
	}
	if events[3].Type != types.EventTypeContextUpdate {
		t.Fatalf("events[3].Type = %q, want context_update", events[3].Type)
	}
}

func TestClaudeCompactFailedEmitsErrorNotice(t *testing.T) {
	var events []types.Event
	s := &session{
		sessionID: "claude-session",
		context:   types.ContextWindow{TotalTokens: 42000},
		onUpdate:  func(event types.Event) { events = append(events, event) },
	}
	compacting := claudeagent.SDKStatusCompacting
	s.handleStatusMessage(claudeagent.StatusMessage{
		Subtype: "status",
		Status:  &compacting,
		UUID:    "compact-run-1",
	})
	s.handleStatusMessage(claudeagent.StatusMessage{
		Subtype:       "status",
		CompactResult: claudeagent.CompactResultFailed,
		CompactError:  "context too small to compact",
		UUID:          "compact-fail-2",
	})
	if len(events) != 2 {
		t.Fatalf("events = %#v", events)
	}
	failed := events[1].Data.(types.CompactNotice)
	if failed.ID != "compact-run-1" || failed.Status != "error" || failed.Error != "context too small to compact" || failed.PreTokens != 42000 {
		t.Fatalf("failed notice = %#v", failed)
	}
}

func TestClaudeCompactStatusSuccessBeforeBoundaryDoesNotDuplicate(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	rootPath := filepath.Join(t.TempDir(), "project")
	projectDir := filepath.Join(home, ".claude", "projects", claudeProjectDirName(rootPath))
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	transcriptPath := filepath.Join(projectDir, "sess-order-a.jsonl")

	var events []types.Event
	s := &session{
		sessionID: "sess-order-a",
		rootPath:  rootPath,
		context:   types.ContextWindow{TotalTokens: 120000, ModelContextWindow: 200000},
		onUpdate:  func(event types.Event) { events = append(events, event) },
	}

	compacting := claudeagent.SDKStatusCompacting
	s.handleStatusMessage(claudeagent.StatusMessage{
		Subtype: "status",
		Status:  &compacting,
		UUID:    "status-run-1",
	})

	transcript := strings.Join([]string{
		`{"type":"system","subtype":"compact_boundary","uuid":"boundary-1","compactMetadata":{"trigger":"manual","preTokens":120000,"postTokens":8500,"durationMs":12345,"cumulativeDroppedTokens":111500}}`,
		`{"type":"user","uuid":"sum-1","parentUuid":"boundary-1","isCompactSummary":true,"message":{"role":"user","content":"First compact summary"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(transcriptPath, []byte(transcript), 0o644); err != nil {
		t.Fatal(err)
	}

	// Claude CLI emits compact_result=success BEFORE compact_boundary.
	s.handleStatusMessage(claudeagent.StatusMessage{
		Subtype:       "status",
		CompactResult: claudeagent.CompactResultSuccess,
		UUID:          "status-done-1",
	})
	s.handleCompactBoundaryMessage(claudeagent.CompactBoundaryMessage{
		UUID:      "boundary-1",
		SessionID: "sess-order-a",
		CompactMetadata: claudeagent.CompactMetadata{
			Trigger:   "manual",
			PreTokens: 120000,
		},
	})

	compactIDs := map[string]struct{}{}
	var lastCompact types.CompactNotice
	for _, ev := range events {
		if ev.Type == types.EventTypeCompact {
			n := ev.Data.(types.CompactNotice)
			compactIDs[n.ID] = struct{}{}
			lastCompact = n
		}
	}
	if len(compactIDs) != 1 {
		t.Fatalf("expected exactly 1 compact notice ID across running/success/boundary, got %v (events=%#v)", compactIDs, events)
	}
	if lastCompact.ID != "status-run-1" || lastCompact.Status != "completed" || lastCompact.PreTokens != 120000 || lastCompact.PostTokens != 8500 || lastCompact.Summary != "First compact summary" {
		t.Fatalf("last compact = %#v", lastCompact)
	}

	// A second compaction later in the same session must emit a distinct ID
	// and read the second boundary rather than the stale first one.
	events = nil
	s.handleStatusMessage(claudeagent.StatusMessage{
		Subtype: "status",
		Status:  &compacting,
		UUID:    "status-run-2",
	})
	transcript2 := transcript + strings.Join([]string{
		`{"type":"system","subtype":"compact_boundary","uuid":"boundary-2","compactMetadata":{"trigger":"auto","preTokens":150000,"postTokens":9200,"durationMs":9800,"cumulativeDroppedTokens":252300}}`,
		`{"type":"user","uuid":"sum-2","parentUuid":"boundary-2","isCompactSummary":true,"message":{"role":"user","content":"Second compact summary"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(transcriptPath, []byte(transcript2), 0o644); err != nil {
		t.Fatal(err)
	}
	s.handleStatusMessage(claudeagent.StatusMessage{
		Subtype:       "status",
		CompactResult: claudeagent.CompactResultSuccess,
		UUID:          "status-done-2",
	})
	s.handleCompactBoundaryMessage(claudeagent.CompactBoundaryMessage{
		UUID:      "boundary-2",
		SessionID: "sess-order-a",
		CompactMetadata: claudeagent.CompactMetadata{
			Trigger:   "auto",
			PreTokens: 150000,
		},
	})
	compactIDs = map[string]struct{}{}
	for _, ev := range events {
		if ev.Type == types.EventTypeCompact {
			n := ev.Data.(types.CompactNotice)
			compactIDs[n.ID] = struct{}{}
			lastCompact = n
		}
	}
	if len(compactIDs) != 1 || lastCompact.ID != "status-run-2" || lastCompact.PostTokens != 9200 || lastCompact.Summary != "Second compact summary" {
		t.Fatalf("second compact IDs=%v last=%#v", compactIDs, lastCompact)
	}
}

func TestClaudeCompactForkedTranscriptSkipsInheritedBoundary(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	rootPath := filepath.Join(t.TempDir(), "project")
	projectDir := filepath.Join(home, ".claude", "projects", claudeProjectDirName(rootPath))
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	transcriptPath := filepath.Join(projectDir, "sess-forked.jsonl")

	// Forked transcript already contains an older compact_boundary inherited
	// from the parent session before this process ever started.
	parentHistory := strings.Join([]string{
		`{"type":"system","subtype":"compact_boundary","uuid":"parent-old-boundary","compactMetadata":{"trigger":"manual","preTokens":500000,"postTokens":6000,"durationMs":30000}}`,
		`{"type":"user","uuid":"parent-sum","parentUuid":"parent-old-boundary","isCompactSummary":true,"message":{"role":"user","content":"Old parent summary"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(transcriptPath, []byte(parentHistory), 0o644); err != nil {
		t.Fatal(err)
	}

	var events []types.Event
	s := &session{
		sessionID: "sess-forked",
		rootPath:  rootPath,
		context:   types.ContextWindow{TotalTokens: 90000, ModelContextWindow: 200000},
		onUpdate:  func(event types.Event) { events = append(events, event) },
	}

	compacting := claudeagent.SDKStatusCompacting
	s.handleStatusMessage(claudeagent.StatusMessage{
		Subtype: "status",
		Status:  &compacting,
		UUID:    "fork-status-1",
	})

	// New compaction appends its boundary to the forked transcript.
	withNewCompact := parentHistory + strings.Join([]string{
		`{"type":"system","subtype":"compact_boundary","uuid":"fork-new-boundary","compactMetadata":{"trigger":"manual","preTokens":90000,"postTokens":4500,"durationMs":5400}}`,
		`{"type":"user","uuid":"fork-sum","parentUuid":"fork-new-boundary","isCompactSummary":true,"message":{"role":"user","content":"New forked summary"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(transcriptPath, []byte(withNewCompact), 0o644); err != nil {
		t.Fatal(err)
	}

	s.handleStatusMessage(claudeagent.StatusMessage{
		Subtype:       "status",
		CompactResult: claudeagent.CompactResultSuccess,
		UUID:          "fork-status-done",
	})
	s.handleCompactBoundaryMessage(claudeagent.CompactBoundaryMessage{
		UUID:      "fork-new-boundary",
		SessionID: "sess-forked",
		CompactMetadata: claudeagent.CompactMetadata{
			Trigger:   "manual",
			PreTokens: 90000,
		},
	})

	compactIDs := map[string]struct{}{}
	var lastCompact types.CompactNotice
	for _, ev := range events {
		if ev.Type == types.EventTypeCompact {
			n := ev.Data.(types.CompactNotice)
			compactIDs[n.ID] = struct{}{}
			lastCompact = n
		}
	}
	if len(compactIDs) != 1 {
		t.Fatalf("expected 1 compact ID in forked session, got %v (events=%#v)", compactIDs, events)
	}
	if lastCompact.ID != "fork-status-1" || lastCompact.PreTokens != 90000 || lastCompact.PostTokens != 4500 || lastCompact.Summary != "New forked summary" {
		t.Fatalf("lastCompact = %#v", lastCompact)
	}
}
