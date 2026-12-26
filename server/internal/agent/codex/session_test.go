package codex

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agenttypes "mindfs/server/internal/agent/types"

	codexsdk "github.com/fanwenlin/codex-go-sdk/codex"
	codextypes "github.com/fanwenlin/codex-go-sdk/types"
)

type closeSessionRPCExec struct {
	method string
	params map[string]any
	call   func(context.Context, string, map[string]any) (json.RawMessage, error)
}

func (e *closeSessionRPCExec) Run(codexsdk.CodexExecArgs) <-chan codexsdk.ExecResult {
	return make(chan codexsdk.ExecResult)
}

func (e *closeSessionRPCExec) RPCCall(ctx context.Context, method string, params interface{}) (json.RawMessage, error) {
	if e.call != nil {
		return e.call(ctx, method, params.(map[string]any))
	}
	if method == "thread/loaded/list" {
		return json.RawMessage(`{"data":[]}`), nil
	}
	e.method = method
	e.params, _ = params.(map[string]any)
	return json.RawMessage(`{"status":"unsubscribed"}`), nil
}

func TestSessionCloseUnsubscribesCodexThread(t *testing.T) {
	exec := &closeSessionRPCExec{}
	client := codexsdk.NewCodexWithExec(exec, codexsdk.CodexOptions{})
	s := &session{
		client:   client,
		thread:   client.ResumeThread("thread-1", codexsdk.ThreadOptions{}),
		threadID: "thread-1",
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if exec.method != "thread/unsubscribe" || exec.params["threadId"] != "thread-1" {
		t.Fatalf("RPC = %q %#v", exec.method, exec.params)
	}
}

func TestSessionCloseWaitsForUnloadAcrossPages(t *testing.T) {
	listCalls := 0
	exec := &closeSessionRPCExec{call: func(_ context.Context, method string, params map[string]any) (json.RawMessage, error) {
		if method == "thread/unsubscribe" {
			return json.RawMessage(`{"status":"unsubscribed"}`), nil
		}
		if method != "thread/loaded/list" {
			t.Fatalf("unexpected RPC: %s", method)
		}
		listCalls++
		switch listCalls {
		case 1:
			return json.RawMessage(`{"data":["other-thread"],"nextCursor":"page-2"}`), nil
		case 2:
			if params["cursor"] != "page-2" {
				t.Fatalf("cursor = %v", params["cursor"])
			}
			return json.RawMessage(`{"data":["thread-1"]}`), nil
		default:
			if _, ok := params["cursor"]; ok {
				t.Fatal("unload check did not restart pagination")
			}
			return json.RawMessage(`{"data":["other-thread"]}`), nil
		}
	}}
	client := codexsdk.NewCodexWithExec(exec, codexsdk.CodexOptions{})
	s := &session{client: client, thread: client.ResumeThread("thread-1", codexsdk.ThreadOptions{})}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if listCalls != 3 {
		t.Fatalf("loaded-list calls = %d, want 3", listCalls)
	}
}

func TestHandleStreamedEventsEmitsAsyncQuestionAsAskUserCard(t *testing.T) {
	s := &session{}
	var updates []agenttypes.Event
	s.OnUpdate(func(event agenttypes.Event) {
		updates = append(updates, event)
	})
	events := make(chan codextypes.ThreadEvent, 3)
	message := &codextypes.AgentMessageItem{
		ID:       "async-question-1",
		Type:     "agentMessage",
		Text:     "Choose one?\n- First\n- Second",
		Delivery: "async",
		Questions: []codextypes.AsyncUserInputQuestion{{
			Title:   "Choose one?",
			Options: []string{"First", "Second"},
		}},
	}
	events <- &codextypes.ItemStartedEvent{Type: "item.started", Item: message}
	events <- &codextypes.ItemUpdatedEvent{Type: "item.updated", Item: message}
	events <- &codextypes.ItemCompletedEvent{Type: "item.completed", Item: message}
	close(events)

	if err := s.handleStreamedEvents(events); err != nil {
		t.Fatalf("handleStreamedEvents returned error: %v", err)
	}
	if len(updates) != 1 {
		t.Fatalf("got %d updates, want exactly one ask-user card", len(updates))
	}
	if updates[0].Type != agenttypes.EventTypeToolCall {
		t.Fatalf("event type = %q, want tool_call", updates[0].Type)
	}
	toolCall, ok := updates[0].Data.(agenttypes.ToolCall)
	if !ok {
		t.Fatalf("event data has type %T, want ToolCall", updates[0].Data)
	}
	if toolCall.Kind != agenttypes.ToolKindAskUser || toolCall.RawType != "request_user_input_async" {
		t.Fatalf("tool call = %#v", toolCall)
	}
	questions, ok := toolCall.Meta["questions"].([]agenttypes.AskUserQuestionItem)
	if !ok || len(questions) != 1 || questions[0].Question != "Choose one?" || len(questions[0].Options) != 2 {
		t.Fatalf("card questions = %#v", toolCall.Meta["questions"])
	}
}

func TestSessionCloseRequiresConfirmedUnload(t *testing.T) {
	for _, tc := range []struct {
		name, status, loaded, wantErr string
		rpcErr                        error
	}{
		{name: "already unloaded", status: "notLoaded"},
		{name: "already unsubscribed", status: "notSubscribed", loaded: `{"data":[]}`},
		{name: "still loaded", status: "unsubscribed", loaded: `{"data":["thread-1"]}`, wantErr: "deadline exceeded"},
		{name: "missing list", status: "unsubscribed", loaded: `{}`, wantErr: "returned no data"},
		{name: "invalid list", status: "unsubscribed", loaded: `!`, wantErr: "invalid character"},
		{name: "list failed", status: "unsubscribed", rpcErr: errors.New("list failed"), wantErr: "list failed"},
		{name: "unsubscribe failed", rpcErr: errors.New("unsubscribe failed"), wantErr: "unsubscribe failed"},
		{name: "unknown status", status: "future-status", wantErr: "unknown status"},
		{name: "missing status", wantErr: "unknown status"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec := &closeSessionRPCExec{call: func(_ context.Context, method string, _ map[string]any) (json.RawMessage, error) {
				if method == "thread/unsubscribe" {
					if tc.status == "" && tc.rpcErr != nil {
						return nil, tc.rpcErr
					}
					return json.Marshal(map[string]string{"status": tc.status})
				}
				if tc.loaded == "" && tc.rpcErr == nil {
					t.Fatal("unexpected loaded-list RPC")
				}
				return json.RawMessage(tc.loaded), tc.rpcErr
			}}
			client := codexsdk.NewCodexWithExec(exec, codexsdk.CodexOptions{})
			s := &session{client: client, thread: client.ResumeThread("thread-1", codexsdk.ThreadOptions{})}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			err := s.closeThread(ctx)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func TestCodexListModelsParamsIncludesHiddenModels(t *testing.T) {
	params := codexListModelsParams()
	if params.IncludeHidden == nil {
		t.Fatal("IncludeHidden is nil")
	}
	if !*params.IncludeHidden {
		t.Fatal("IncludeHidden = false, want true")
	}
}

func TestCodexTokenUsageNormalizesTurnUsage(t *testing.T) {
	got := codexTokenUsage(codexsdk.Usage{
		InputTokens:       12_400,
		CachedInputTokens: 10_168,
		OutputTokens:      1_100,
	})
	if got == nil || got.InputTokens != 12_400 || got.OutputTokens != 1_100 {
		t.Fatalf("usage = %#v", got)
	}
	if got.CacheReadTokens == nil || *got.CacheReadTokens != 10_168 {
		t.Fatalf("cache read = %#v", got.CacheReadTokens)
	}
}

func TestMapCommandExecutionUsesNaturalLanguageTitle(t *testing.T) {
	path := "server"
	query := "TODO"
	output := "ok\n"
	toolCall, ok := mapToolItem(&codexsdk.CommandExecutionItem{
		ID:      "command-1",
		Type:    "commandExecution",
		Command: "go test ./...",
		CommandActions: []codexsdk.CommandAction{{
			Type:  codexsdk.CommandActionTypeSearch,
			Query: &query,
			Path:  &path,
		}},
		AggregatedOutput: &output,
		Status:           codexsdk.CommandExecutionStatusCompleted,
	}, false)
	if !ok {
		t.Fatal("mapToolItem returned false")
	}
	if toolCall.Title != "Search for TODO in server · go test ./..." {
		t.Fatalf("title = %q, want natural-language title", toolCall.Title)
	}
	if toolCall.Meta["command"] != "go test ./..." {
		t.Fatalf("meta = %#v, want original command in details", toolCall.Meta)
	}
}

func TestCodexCommandTitle(t *testing.T) {
	path := "server"
	tests := []struct {
		name    string
		actions []codexsdk.CommandAction
		want    string
	}{
		{name: "no parsed action", want: "go test ./..."},
		{name: "read", actions: []codexsdk.CommandAction{{Type: codexsdk.CommandActionTypeRead, Name: "README.md"}}, want: "Read README.md · go test ./..."},
		{name: "list", actions: []codexsdk.CommandAction{{Type: codexsdk.CommandActionTypeListFiles, Path: &path}}, want: "List files in server · go test ./..."},
		{name: "multiple structured actions", actions: []codexsdk.CommandAction{
			{Type: codexsdk.CommandActionTypeRead, Name: "go.mod"},
			{Type: codexsdk.CommandActionTypeSearch, Path: &path},
		}, want: "Explore files · go test ./..."},
		{name: "multiple including unknown", actions: []codexsdk.CommandAction{
			{Type: codexsdk.CommandActionTypeRead, Name: "go.mod"},
			{Type: codexsdk.CommandActionTypeUnknown},
		}, want: "go test ./..."},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := codexCommandTitle(tc.actions, "go test ./..."); got != tc.want {
				t.Fatalf("codexCommandTitle() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestHandleRawEventPlanDeltaAggregatesPlanUpdates(t *testing.T) {
	s := &session{}
	var updates []agenttypes.Event
	s.OnUpdate(func(event agenttypes.Event) {
		updates = append(updates, event)
	})

	if !s.handleRawEvent(&codexsdk.RawEvent{
		Type: "item.plan.delta",
		Raw:  json.RawMessage(`{"itemId":"plan-1","delta":"# Plan"}`),
	}) {
		t.Fatal("first plan delta was not handled")
	}
	if !s.handleRawEvent(&codexsdk.RawEvent{
		Type: "item/plan/delta",
		Raw:  json.RawMessage(`{"raw":{"itemId":"plan-1","delta":"\n- Step"}}`),
	}) {
		t.Fatal("second plan delta was not handled")
	}

	if len(updates) != 2 {
		t.Fatalf("updates = %d, want 2", len(updates))
	}
	plan, ok := updates[1].Data.(agenttypes.PlanUpdate)
	if !ok {
		t.Fatalf("update data = %T, want PlanUpdate", updates[1].Data)
	}
	if plan.ID != "plan-1" || plan.Content != "# Plan\n- Step" || plan.Delta {
		t.Fatalf("plan = %#v, want aggregated complete content", plan)
	}
}

func TestHandleRawEventTurnPlanUpdatedEmitsTodoUpdate(t *testing.T) {
	s := &session{}
	var got agenttypes.Event
	s.OnUpdate(func(event agenttypes.Event) {
		got = event
	})

	if !s.handleRawEvent(&codexsdk.RawEvent{
		Type: "turn.plan.updated",
		Raw:  json.RawMessage(`{"plan":[{"step":"Inspect","status":"in_progress"},{"step":"Patch","status":"pending"},{"step":"Verify","status":"completed"}]}`),
	}) {
		t.Fatal("turn plan update was not handled")
	}
	if got.Type != agenttypes.EventTypeTodoUpdate {
		t.Fatalf("event type = %q, want todo_update", got.Type)
	}
	todo, ok := got.Data.(agenttypes.TodoUpdate)
	if !ok {
		t.Fatalf("data = %T, want TodoUpdate", got.Data)
	}
	if len(todo.Items) != 3 || todo.Items[0].Status != "in_progress" || todo.Items[2].Status != "completed" {
		t.Fatalf("todo = %#v", todo)
	}
}

func TestMapJavaScriptToolCall(t *testing.T) {
	tests := []struct {
		name       string
		raw        string
		wantStatus string
		wantParts  []string
	}{
		{
			name:       "text result",
			raw:        `{"id":"js-1","server":"cua_repl","tool":"js","arguments":{"code":"await cua.getState();","title":"查看浏览器"},"result":{"content":[{"type":"text","text":"browser ready"}]},"status":"completed"}`,
			wantStatus: "complete",
			wantParts:  []string{"~~~js\nawait cua.getState();\n~~~", "~~~text\nbrowser ready\n~~~"},
		},
		{
			name:       "structured result",
			raw:        `{"id":"js-1","server":"cua_repl","tool":"js","arguments":{"code":"getState()","title":"查看浏览器"},"result":{"content":"ok","structuredContent":{"ready":true}},"status":"completed"}`,
			wantStatus: "complete",
			wantParts:  []string{"~~~js\ngetState()\n~~~", "~~~text\nok\n~~~", "~~~json\n{\n  \"ready\": true\n}\n~~~"},
		},
		{
			name:       "failure",
			raw:        `{"id":"js-1","server":"cua_repl","tool":"js","arguments":{"code":"throw Error()","title":"查看浏览器"},"error":{"message":"execution failed"},"status":"failed"}`,
			wantStatus: "failed",
			wantParts:  []string{"~~~js\nthrow Error()\n~~~", "~~~text\nexecution failed\n~~~"},
		},
		{
			name:       "running with embedded fence",
			raw:        `{"id":"js-1","server":"cua_repl","tool":"js","arguments":{"code":"console.log('~~~')","title":"查看浏览器"},"status":"inProgress"}`,
			wantStatus: "running",
			wantParts:  []string{"~~~~js\nconsole.log('~~~')\n~~~~"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var item codexsdk.McpToolCallItem
			if err := json.Unmarshal([]byte(tt.raw), &item); err != nil {
				t.Fatal(err)
			}
			got, ok := mapToolItem(&item, false)
			if !ok || got.Title != "查看浏览器" || got.Status != tt.wantStatus || got.CallID != "js-1" {
				t.Fatalf("tool call = %#v", got)
			}
			if len(got.Content) != len(tt.wantParts) {
				t.Fatalf("content = %#v", got.Content)
			}
			for i, want := range tt.wantParts {
				if got.Content[i].Type != "text" || got.Content[i].Text != want {
					t.Fatalf("content[%d] = %#v, want %q", i, got.Content[i], want)
				}
			}
		})
	}
}

func TestMapToolItemWebSearch(t *testing.T) {
	toolCall, ok := mapToolItem(&codexsdk.WebSearchItem{
		ID:    "search-1",
		Type:  "webSearch",
		Query: "codex events",
	}, true)
	if !ok {
		t.Fatal("web search was not mapped")
	}
	if toolCall.Kind != agenttypes.ToolKindWebSearch || toolCall.RawType != "webSearch" {
		t.Fatalf("tool call = %#v", toolCall)
	}
	if toolCall.Title != "codex events" || toolCall.Status != "running" {
		t.Fatalf("tool call title/status = %#v", toolCall)
	}
}

func TestMapToolItemErrorItem(t *testing.T) {
	toolCall, ok := mapToolItem(&codexsdk.ErrorItem{
		ID:      "err-1",
		Type:    "error",
		Message: "non-fatal failure",
	}, false)
	if !ok {
		t.Fatal("error item was not mapped")
	}
	if toolCall.RawType != "error" || toolCall.Status != "failed" || toolCall.Title != "error" {
		t.Fatalf("tool call = %#v", toolCall)
	}
	if len(toolCall.Content) != 1 || toolCall.Content[0].Text != "non-fatal failure" {
		t.Fatalf("content = %#v", toolCall.Content)
	}
}

func TestMapUnknownDynamicToolCall(t *testing.T) {
	toolCall, ok := mapToolItem(&codextypes.UnknownItem{
		Type: "dynamicToolCall",
		Raw:  json.RawMessage(`{"id":"dyn-1","namespace":"ns","tool":"lookup","arguments":{"q":"x"},"status":"completed","contentItems":[{"type":"inputText","text":"result"}],"success":true,"durationMs":7}`),
	}, false)
	if !ok {
		t.Fatal("dynamic tool call was not mapped")
	}
	if toolCall.RawType != "dynamicToolCall" || toolCall.Title != "lookup" || toolCall.Status != "complete" {
		t.Fatalf("tool call = %#v", toolCall)
	}
	if len(toolCall.Content) != 1 || toolCall.Content[0].Text != "result" {
		t.Fatalf("content = %#v", toolCall.Content)
	}
	if toolCall.Meta["namespace"] != "ns" || toolCall.Meta["success"] != true {
		t.Fatalf("meta = %#v", toolCall.Meta)
	}
}

func TestMapUnknownHookPrompt(t *testing.T) {
	toolCall, ok := mapToolItem(&codextypes.UnknownItem{
		Type: "hookPrompt",
		Raw:  json.RawMessage(`{"id":"hook-1","fragments":[{"text":"Retry with tests.","hookRunId":"run-1"},{"text":"Summarize.","hookRunId":"run-2"}]}`),
	}, true)
	if !ok {
		t.Fatal("hook prompt was not mapped")
	}
	if toolCall.RawType != "hookPrompt" || toolCall.Title != "hook prompt" {
		t.Fatalf("tool call = %#v", toolCall)
	}
	if len(toolCall.Content) != 1 || toolCall.Content[0].Text != "Retry with tests.\n\nSummarize." {
		t.Fatalf("content = %#v", toolCall.Content)
	}
}

func TestHandleUnknownPlanAndContextCompactionItems(t *testing.T) {
	s := &session{}
	var updates []agenttypes.Event
	s.OnUpdate(func(event agenttypes.Event) {
		updates = append(updates, event)
	})

	if !s.handleNonToolItem(&codextypes.UnknownItem{
		Type: "plan",
		Raw:  json.RawMessage(`{"id":"plan-2","text":"- Final plan"}`),
	}, false) {
		t.Fatal("unknown plan was not handled")
	}
	if !s.handleNonToolItem(&codextypes.UnknownItem{
		Type: "contextCompaction",
		Raw:  json.RawMessage(`{"id":"compact-1","summary":"Compacted old context"}`),
	}, false) {
		t.Fatal("unknown compaction was not handled")
	}

	if len(updates) != 2 {
		t.Fatalf("updates = %d, want 2", len(updates))
	}
	plan, ok := updates[0].Data.(agenttypes.PlanUpdate)
	if !ok || plan.Content != "- Final plan" {
		t.Fatalf("plan update = %#v", updates[0].Data)
	}
	compact, ok := updates[1].Data.(agenttypes.CompactNotice)
	if !ok || compact.ID != "compact-1" || compact.Status != "complete" {
		t.Fatalf("compact notice = %#v", updates[1].Data)
	}
}

func TestCodexAskUserAnswerValuesSplitsSelectionsAndCustomText(t *testing.T) {
	question := codexsdk.AskUserQuestion{
		Options: []codexsdk.AskUserQuestionOption{
			{Label: "Option A"},
			{Label: "Option B"},
		},
	}
	cases := []struct {
		value string
		want  string
	}{
		{"Option A", "Option A"},
		{"Option A, custom text", "Option A|custom text"},
		{"Option A, Option B", "Option A|Option B"},
		{"Option A, custom, with comma", "Option A|custom, with comma"},
		{"just freeform", "just freeform"},
	}
	for _, tc := range cases {
		got := strings.Join(codexAskUserAnswerValues(question, tc.value), "|")
		if got != tc.want {
			t.Fatalf("codexAskUserAnswerValues(%q) = %q, want %q", tc.value, got, tc.want)
		}
	}
}

func TestMapMcpToolCallRendersResultAndStructuredContent(t *testing.T) {
	t.Run("content blocks text and image", func(t *testing.T) {
		var item codexsdk.McpToolCallItem
		raw := `{"id":"mcp-1","server":"docs","tool":"search_docs","arguments":{"q":"codex"},"result":{"content":[{"type":"text","text":"match 1"},{"type":"image","data":"AAAA","mimeType":"image/png"}]},"status":"completed"}`
		if err := json.Unmarshal([]byte(raw), &item); err != nil {
			t.Fatal(err)
		}
		got, ok := mapToolItem(&item, false)
		if !ok {
			t.Fatal("mapToolItem returned false")
		}
		if got.Title != "search_docs" || got.Status != "complete" || got.RawType != "mcpToolCall" {
			t.Fatalf("tool call = %#v", got)
		}
		if got.Meta["input"] != `{"q":"codex"}` {
			t.Fatalf("meta.input = %#v, want arguments JSON", got.Meta["input"])
		}
		if len(got.Content) != 2 {
			t.Fatalf("content = %#v, want 2 items", got.Content)
		}
		if got.Content[0].Type != "text" || got.Content[0].Text != "match 1" {
			t.Fatalf("content[0] = %#v", got.Content[0])
		}
		if got.Content[1].Type != "image" || got.Content[1].Path != "data:image/png;base64,AAAA" || got.Content[1].Text != "image" {
			t.Fatalf("content[1] = %#v", got.Content[1])
		}
	})

	t.Run("plain string and structuredContent", func(t *testing.T) {
		var item codexsdk.McpToolCallItem
		raw := `{"id":"mcp-2","server":"api","tool":"status","result":{"content":"healthy","structuredContent":{"ok":true,"count":3}},"status":"completed"}`
		if err := json.Unmarshal([]byte(raw), &item); err != nil {
			t.Fatal(err)
		}
		got, ok := mapToolItem(&item, false)
		if !ok {
			t.Fatal("mapToolItem returned false")
		}
		if len(got.Content) != 2 {
			t.Fatalf("content = %#v, want 2 items", got.Content)
		}
		if got.Content[0].Type != "text" || got.Content[0].Text != "healthy" {
			t.Fatalf("content[0] = %#v", got.Content[0])
		}
		wantJSON := "{\n  \"count\": 3,\n  \"ok\": true\n}"
		if got.Content[1].Type != "text" || got.Content[1].Text != wantJSON {
			t.Fatalf("content[1] = %#v, want %q", got.Content[1], wantJSON)
		}
	})

	t.Run("error preserved", func(t *testing.T) {
		var item codexsdk.McpToolCallItem
		raw := `{"id":"mcp-3","server":"api","tool":"fail","error":{"message":"boom"},"status":"failed"}`
		if err := json.Unmarshal([]byte(raw), &item); err != nil {
			t.Fatal(err)
		}
		got, ok := mapToolItem(&item, false)
		if !ok {
			t.Fatal("mapToolItem returned false")
		}
		if got.Status != "failed" || len(got.Content) != 1 || got.Content[0].Text != "boom" {
			t.Fatalf("tool call = %#v", got)
		}
	})

	t.Run("truncates text over 32KiB", func(t *testing.T) {
		longText := strings.Repeat("a", 32*1024) + "你好world"
		got, ok := mapToolItem(&codexsdk.McpToolCallItem{
			ID:     "mcp-4",
			Server: "docs",
			Tool:   "read_big",
			Status: codextypes.McpToolCallStatusCompleted,
			Result: &codexsdk.McpToolCallResult{
				Content: []any{map[string]any{"type": "text", "text": longText}},
			},
		}, false)
		if !ok {
			t.Fatal("mapToolItem returned false")
		}
		want := strings.Repeat("a", 32*1024) + "\n… [truncated 7 chars]"
		if len(got.Content) != 1 {
			t.Fatalf("content = %#v, want 1 item", got.Content)
		}
		if got.Content[0].Text != want {
			t.Fatalf("truncated len=%d, want len=%d", len(got.Content[0].Text), len(want))
		}
	})

	t.Run("truncates on UTF-8 rune boundary", func(t *testing.T) {
		// 32766 ASCII bytes + 3-byte rune '中' (crosses 32768) + '文'
		longText := strings.Repeat("x", 32*1024-2) + "中文"
		got, ok := mapToolItem(&codexsdk.McpToolCallItem{
			ID:     "mcp-5",
			Server: "docs",
			Tool:   "utf8_big",
			Status: codextypes.McpToolCallStatusCompleted,
			Result: &codexsdk.McpToolCallResult{
				Content: longText,
			},
		}, false)
		if !ok || len(got.Content) != 1 {
			t.Fatalf("tool call = %#v", got)
		}
		want := strings.Repeat("x", 32*1024-2) + "\n… [truncated 2 chars]"
		if got.Content[0].Text != want {
			t.Fatalf("got suffix %q, want %q", got.Content[0].Text[len(got.Content[0].Text)-30:], "\n… [truncated 2 chars]")
		}
	})
}

func TestMapToolItemImageView(t *testing.T) {
	t.Run("workspace path", func(t *testing.T) {
		item := &codexsdk.ImageViewItem{
			ID:   "img-1",
			Type: "imageView",
			Path: "docs/screenshot.png",
		}
		if !isToolItem(item) {
			t.Fatal("isToolItem(ImageViewItem) = false, want true")
		}
		got, ok := mapToolItem(item, false)
		if !ok {
			t.Fatal("mapToolItem(ImageViewItem) returned false")
		}
		if got.CallID != "img-1" || got.Kind != agenttypes.ToolKindRead || got.Title != "screenshot.png" || got.Status != "complete" || got.RawType != "imageView" {
			t.Fatalf("tool call = %#v", got)
		}
		if len(got.Content) != 1 || got.Content[0].Type != "image" || got.Content[0].Path != "docs/screenshot.png" || got.Content[0].Text != "image" {
			t.Fatalf("content = %#v", got.Content)
		}
		if len(got.Locations) != 1 || got.Locations[0].Path != "docs/screenshot.png" {
			t.Fatalf("locations = %#v", got.Locations)
		}
	})

	t.Run("url fallback", func(t *testing.T) {
		got, ok := mapToolItem(&codexsdk.ImageViewItem{
			ID:   "img-2",
			Type: "imageView",
			URL:  "https://example.com/assets/diagram.webp?v=2",
		}, true)
		if !ok {
			t.Fatal("mapToolItem(ImageViewItem) returned false")
		}
		if got.Title != "diagram.webp" || got.Status != "running" {
			t.Fatalf("tool call = %#v", got)
		}
		if len(got.Content) != 1 || got.Content[0].Type != "image" || got.Content[0].Path != "https://example.com/assets/diagram.webp?v=2" || got.Content[0].Text != "image" {
			t.Fatalf("content = %#v", got.Content)
		}
	})

	t.Run("data url uses image title", func(t *testing.T) {
		got, ok := mapToolItem(&codexsdk.ImageViewItem{
			ID:   "img-3",
			Type: "imageView",
			URL:  "data:image/png;base64,AAAA",
		}, false)
		if !ok {
			t.Fatal("mapToolItem(ImageViewItem) returned false")
		}
		if got.Title != "image" {
			t.Fatalf("title = %q, want image", got.Title)
		}
		if len(got.Content) != 1 || got.Content[0].Type != "image" || got.Content[0].Path != "data:image/png;base64,AAAA" {
			t.Fatalf("content = %#v", got.Content)
		}
	})
}

func TestHandleNonToolItemIgnoresReviewModeAndUserMessageWithoutCard(t *testing.T) {
	s := &session{}
	var updates []agenttypes.Event
	s.OnUpdate(func(event agenttypes.Event) {
		updates = append(updates, event)
	})

	for _, item := range []codexsdk.ThreadItem{
		&codexsdk.EnteredReviewModeItem{ID: "rev-1", Type: "enteredReviewMode"},
		&codexsdk.ExitedReviewModeItem{ID: "rev-2", Type: "exitedReviewMode"},
		&codexsdk.UserMessageItem{ID: "usr-1", Type: "userMessage", Text: "hello"},
	} {
		if _, mapped := mapToolItem(item, false); mapped {
			t.Fatalf("mapToolItem(%T) unexpectedly produced a tool card", item)
		}
		if !s.handleNonToolItem(item, false) {
			t.Fatalf("handleNonToolItem(%T) = false, want true", item)
		}
	}
	if len(updates) != 0 {
		t.Fatalf("updates = %#v, want no emitted cards", updates)
	}
}

func TestCodexBackgroundTerminalsTrackPollAndSettle(t *testing.T) {
	var listCalls atomic.Int32
	var allowClear atomic.Bool

	exec := &closeSessionRPCExec{call: func(_ context.Context, method string, params map[string]any) (json.RawMessage, error) {
		if method != "thread/backgroundTerminals/list" {
			t.Fatalf("unexpected RPC method: %s", method)
		}
		if params["threadId"] != "thread-bg-1" {
			t.Fatalf("threadId = %v, want thread-bg-1", params["threadId"])
		}
		call := listCalls.Add(1)
		if !allowClear.Load() {
			if cursor, _ := params["cursor"].(string); cursor == "" {
				return json.RawMessage(`{"data":[{"itemId":"cmd-bg-1","processId":"proc-1","command":"npm run dev --port 3000","cwd":"/repo","osPid":4242}],"nextCursor":"page-2"}`), nil
			}
			if params["cursor"] != "page-2" {
				t.Fatalf("cursor = %v, want page-2", params["cursor"])
			}
			return json.RawMessage(`{"data":[{"itemId":"cmd-bg-2","processId":"proc-2","command":"` + strings.Repeat("z", 140) + `"}]}`), nil
		}
		_ = call
		return json.RawMessage(`{"data":[]}`), nil
	}}
	client := codexsdk.NewCodexWithExec(exec, codexsdk.CodexOptions{})
	s := &session{
		client:         client,
		threadID:       "thread-bg-1",
		sessionKey:     "sess-bg-1",
		bgPollInterval: 10 * time.Millisecond,
	}
	defer s.Close()

	var (
		mu      sync.Mutex
		updates []agenttypes.Event
	)
	settledCh := make(chan struct{}, 1)
	s.OnUpdate(func(event agenttypes.Event) {
		mu.Lock()
		updates = append(updates, event)
		mu.Unlock()
		if event.Type == agenttypes.EventTypeBackgroundTasks {
			if bg, ok := event.Data.(agenttypes.BackgroundTasksUpdate); ok && len(bg.Tasks) == 0 {
				select {
				case settledCh <- struct{}{}:
				default:
				}
			}
		}
	})

	events := make(chan codextypes.ThreadEvent, 3)
	events <- &codextypes.ItemStartedEvent{
		Type: "item.started",
		Item: &codextypes.CommandExecutionItem{
			ID:      "cmd-bg-1",
			Type:    "commandExecution",
			Command: "npm run dev --port 3000",
			Source:  "unifiedExecStartup",
			Status:  codextypes.CommandExecutionStatusInProgress,
		},
	}
	events <- &codextypes.TurnCompletedEvent{Type: "turn.completed"}
	close(events)

	if err := s.handleStreamedEvents(events); err != nil {
		t.Fatalf("handleStreamedEvents: %v", err)
	}

	var tracker agenttypes.BackgroundTaskTracker = s
	if !tracker.HasBackgroundTasks() {
		t.Fatal("HasBackgroundTasks() = false, want true")
	}
	tasks := tracker.BackgroundTasks()
	if len(tasks) != 2 {
		t.Fatalf("BackgroundTasks() = %#v, want 2 tasks", tasks)
	}
	if tasks[0].TaskID != "proc-1" || tasks[0].ToolUseID != "cmd-bg-1" || tasks[0].TaskType != "backgroundTerminal" || tasks[0].Description != "npm run dev --port 3000" {
		t.Fatalf("tasks[0] = %#v", tasks[0])
	}
	if tasks[1].TaskID != "proc-2" || tasks[1].ToolUseID != "cmd-bg-2" || !strings.HasSuffix(tasks[1].Description, "...") || len([]rune(tasks[1].Description)) != 123 {
		t.Fatalf("tasks[1] = %#v", tasks[1])
	}

	// Verify the commandExecution card was marked backgrounded and kept running (not complete).
	mu.Lock()
	var sawBgToolUpdate, sawInitialBgEvent, sawDone bool
	for _, ev := range updates {
		switch ev.Type {
		case agenttypes.EventTypeToolUpdate:
			tc, ok := ev.Data.(agenttypes.ToolCall)
			if ok && tc.CallID == "cmd-bg-1" {
				if tc.Status != "running" {
					mu.Unlock()
					t.Fatalf("commandExecution status = %q, want running", tc.Status)
				}
				if tc.Meta["backgrounded"] == true && tc.Meta["backgroundTaskId"] == "proc-1" {
					sawBgToolUpdate = true
				}
			}
		case agenttypes.EventTypeBackgroundTasks:
			bg, ok := ev.Data.(agenttypes.BackgroundTasksUpdate)
			if ok && len(bg.Tasks) == 2 {
				sawInitialBgEvent = true
			}
		case agenttypes.EventTypeMessageDone:
			sawDone = true
		}
	}
	mu.Unlock()
	if !sawBgToolUpdate {
		t.Fatal("expected tool_update marking cmd-bg-1 as backgrounded with backgroundTaskId=proc-1")
	}
	if !sawInitialBgEvent {
		t.Fatal("expected initial EventTypeBackgroundTasks snapshot")
	}
	if !sawDone {
		t.Fatal("expected EventTypeMessageDone")
	}

	// Allow list RPC to return empty and wait for poller to settle and emit empty snapshot.
	allowClear.Store(true)
	select {
	case <-settledCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for background terminals to settle")
	}
	if tracker.HasBackgroundTasks() {
		t.Fatalf("HasBackgroundTasks() = true after settle, tasks = %#v", tracker.BackgroundTasks())
	}
	if got := tracker.BackgroundTasks(); len(got) != 0 {
		t.Fatalf("BackgroundTasks() = %#v, want empty", got)
	}
}

func TestCodexBackgroundTerminalsDegradesQuietlyOnRPCError(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{name: "method not found", err: &codexsdk.RPCError{Code: -32601, Message: "Method not found"}},
		{name: "generic error", err: errors.New("experimental api disabled")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			exec := &closeSessionRPCExec{call: func(_ context.Context, method string, _ map[string]any) (json.RawMessage, error) {
				if method != "thread/backgroundTerminals/list" {
					t.Fatalf("unexpected RPC method: %s", method)
				}
				return nil, tc.err
			}}
			client := codexsdk.NewCodexWithExec(exec, codexsdk.CodexOptions{})
			s := &session{
				client:         client,
				threadID:       "thread-err-1",
				sessionKey:     "sess-err-1",
				bgPollInterval: 10 * time.Millisecond,
			}
			defer s.Close()

			var updates []agenttypes.Event
			s.OnUpdate(func(event agenttypes.Event) {
				updates = append(updates, event)
			})

			events := make(chan codextypes.ThreadEvent, 2)
			events <- &codextypes.ItemStartedEvent{
				Type: "item.started",
				Item: &codextypes.CommandExecutionItem{
					ID:      "cmd-1",
					Type:    "commandExecution",
					Command: "sleep 60",
					Source:  "unifiedExecStartup",
					Status:  codextypes.CommandExecutionStatusInProgress,
				},
			}
			events <- &codextypes.TurnCompletedEvent{Type: "turn.completed"}
			close(events)

			if err := s.handleStreamedEvents(events); err != nil {
				t.Fatalf("handleStreamedEvents failed on RPC error: %v", err)
			}
			if s.HasBackgroundTasks() {
				t.Fatal("HasBackgroundTasks() = true, want false on RPC error")
			}
			var sawDone bool
			for _, ev := range updates {
				if ev.Type == agenttypes.EventTypeBackgroundTasks {
					t.Fatalf("unexpected background_tasks event on RPC error: %#v", ev)
				}
				if ev.Type == agenttypes.EventTypeMessageDone {
					sawDone = true
				}
			}
			if !sawDone {
				t.Fatal("expected turn to complete with EventTypeMessageDone despite RPC error")
			}
		})
	}
}

func TestCodexBackgroundTerminalsSkipsCompletedUnifiedExecAndStopsOnCancelOrClose(t *testing.T) {
	t.Run("completed command does not query list", func(t *testing.T) {
		var listCalls atomic.Int32
		exec := &closeSessionRPCExec{call: func(_ context.Context, method string, _ map[string]any) (json.RawMessage, error) {
			listCalls.Add(1)
			return json.RawMessage(`{"data":[]}`), nil
		}}
		client := codexsdk.NewCodexWithExec(exec, codexsdk.CodexOptions{})
		s := &session{client: client, threadID: "thread-done-1", sessionKey: "sess-done-1"}

		events := make(chan codextypes.ThreadEvent, 3)
		events <- &codextypes.ItemStartedEvent{
			Type: "item.started",
			Item: &codextypes.CommandExecutionItem{
				ID:      "cmd-fast",
				Type:    "commandExecution",
				Command: "echo hi",
				Source:  "unifiedExecStartup",
				Status:  codextypes.CommandExecutionStatusInProgress,
			},
		}
		events <- &codextypes.ItemCompletedEvent{
			Type: "item.completed",
			Item: &codextypes.CommandExecutionItem{
				ID:      "cmd-fast",
				Type:    "commandExecution",
				Command: "echo hi",
				Source:  "unifiedExecStartup",
				Status:  codextypes.CommandExecutionStatusCompleted,
			},
		}
		events <- &codextypes.TurnCompletedEvent{Type: "turn.completed"}
		close(events)

		if err := s.handleStreamedEvents(events); err != nil {
			t.Fatalf("handleStreamedEvents: %v", err)
		}
		if listCalls.Load() != 0 {
			t.Fatalf("listCalls = %d, want 0", listCalls.Load())
		}
	})

	t.Run("cancel and close stop polling", func(t *testing.T) {
		var listCalls atomic.Int32
		polledCh := make(chan struct{}, 1)
		exec := &closeSessionRPCExec{call: func(_ context.Context, method string, _ map[string]any) (json.RawMessage, error) {
			if listCalls.Add(1) >= 2 {
				select {
				case polledCh <- struct{}{}:
				default:
				}
			}
			return json.RawMessage(`{"data":[{"itemId":"cmd-keep","processId":"proc-keep","command":"tail -f /dev/null"}]}`), nil
		}}
		client := codexsdk.NewCodexWithExec(exec, codexsdk.CodexOptions{})
		s := &session{
			client:         client,
			threadID:       "thread-stop-1",
			sessionKey:     "sess-stop-1",
			bgPollInterval: 10 * time.Millisecond,
		}

		events := make(chan codextypes.ThreadEvent, 2)
		events <- &codextypes.ItemStartedEvent{
			Type: "item.started",
			Item: &codextypes.CommandExecutionItem{
				ID:      "cmd-keep",
				Type:    "commandExecution",
				Command: "tail -f /dev/null",
				Source:  "unifiedExecStartup",
				Status:  codextypes.CommandExecutionStatusInProgress,
			},
		}
		events <- &codextypes.TurnCompletedEvent{Type: "turn.completed"}
		close(events)

		if err := s.handleStreamedEvents(events); err != nil {
			t.Fatalf("handleStreamedEvents: %v", err)
		}
		select {
		case <-polledCh:
		case <-time.After(time.Second):
			t.Fatal("expected background poller to run")
		}

		if err := s.CancelCurrentTurn(); err != nil {
			t.Fatalf("CancelCurrentTurn: %v", err)
		}
		time.Sleep(35 * time.Millisecond)
		afterCancel := listCalls.Load()
		time.Sleep(35 * time.Millisecond)
		if listCalls.Load() != afterCancel {
			t.Fatalf("poller continued after CancelCurrentTurn: %d -> %d", afterCancel, listCalls.Load())
		}

		if err := s.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if s.HasBackgroundTasks() {
			t.Fatal("HasBackgroundTasks() = true after Close, want false")
		}
	})
}
