package antigravity

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	types "mindfs/server/internal/agent/types"
)

func writeConnectFrame(w http.ResponseWriter, flusher http.Flusher, flag byte, payload any) {
	raw, _ := json.Marshal(payload)
	var hdr [5]byte
	hdr[0] = flag
	binary.BigEndian.PutUint32(hdr[1:5], uint32(len(raw)))
	_, _ = w.Write(hdr[:])
	_, _ = w.Write(raw)
	if flusher != nil {
		flusher.Flush()
	}
}

func TestReadConnectEnvelopeGzipAndTrailer(t *testing.T) {
	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	_, _ = gz.Write([]byte(`{"hello":"world"}`))
	_ = gz.Close()

	var wire bytes.Buffer
	var hdr [5]byte
	hdr[0] = 0x01 // gzip compressed data
	binary.BigEndian.PutUint32(hdr[1:5], uint32(gzBuf.Len()))
	wire.Write(hdr[:])
	wire.Write(gzBuf.Bytes())

	trailer := []byte(`{}`)
	hdr[0] = 0x02 // end-of-stream trailer
	binary.BigEndian.PutUint32(hdr[1:5], uint32(len(trailer)))
	wire.Write(hdr[:])
	wire.Write(trailer)

	flag, body, err := readConnectEnvelope(&wire)
	if err != nil {
		t.Fatalf("readConnectEnvelope(data) err: %v", err)
	}
	if flag != 0 || string(body) != `{"hello":"world"}` {
		t.Fatalf("unexpected data frame: flag=%d body=%s", flag, string(body))
	}

	flag, body, err = readConnectEnvelope(&wire)
	if err != nil {
		t.Fatalf("readConnectEnvelope(trailer) err: %v", err)
	}
	if flag != 2 || string(body) != `{}` {
		t.Fatalf("unexpected trailer frame: flag=%d body=%s", flag, string(body))
	}
}

func TestModelCatalogEffortResolutionAndCascadeConfig(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != lsServicePath+"GetAvailableModels" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"response": {
				"defaultAgentModelId": "gemini-4-neon-high",
				"agentModelSorts": [{
					"displayName": "Recommended",
					"groups": [{
						"modelIds": [
							"gemini-4-neon-xhigh",
							"gemini-4-neon-high",
							"gemini-4-neon-medium",
							"claude-opus-5-5-high",
							"chat_internal_placeholder"
						]
					}]
				}],
				"models": {
					"gemini-4-neon-xhigh": {"displayName":"Gemini 4 Neon (XHigh)","model":"MODEL_PLACEHOLDER_M535","modelProvider":"GOOGLE","recommended":true,"supportsThinking":true},
					"gemini-4-neon-high": {"displayName":"Gemini 4 Neon (High)","model":"MODEL_PLACEHOLDER_M532","modelProvider":"GOOGLE","recommended":true,"supportsThinking":true},
					"gemini-4-neon-medium": {"displayName":"Gemini 4 Neon (Medium)","model":"MODEL_PLACEHOLDER_M533","modelProvider":"GOOGLE","recommended":true,"supportsThinking":true},
					"claude-opus-5-5-high": {"displayName":"Claude Opus 5.5 (High)","model":"MODEL_PLACEHOLDER_M402","modelProvider":"ANTHROPIC","recommended":true,"supportsThinking":true},
					"chat_internal_placeholder": {"displayName":"Internal","model":"MODEL_INTERNAL","isInternal":true}
				}
			}
		}`))
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "test-csrf")
	cat := newModelCatalog()
	if err := cat.ensureFresh(context.Background(), client); err != nil {
		t.Fatalf("ensureFresh failed: %v", err)
	}

	list := cat.toModelList("")
	if list.CurrentModelID != "gemini-4-neon" {
		t.Fatalf("CurrentModelID = %q, want gemini-4-neon", list.CurrentModelID)
	}
	if len(list.Models) != 2 {
		t.Fatalf("len(Models) = %d, want 2 (collapsed gemini-4-neon + claude-opus-5-5-high)", len(list.Models))
	}
	if list.Models[0].ID != "gemini-4-neon" || list.Models[0].Name != "Gemini 4 Neon" || !list.Models[0].SupportEffort || len(list.Models[0].Efforts) != 3 {
		t.Fatalf("expected collapsed family effort support on gemini-4-neon, got %#v", list.Models[0])
	}

	resolved, ok := cat.resolve("gemini-4-neon", "xhigh")
	if !ok || resolved.ID != "gemini-4-neon-xhigh" || resolved.Enum != "MODEL_PLACEHOLDER_M535" {
		t.Fatalf("resolve family+effort failed: %#v ok=%v", resolved, ok)
	}
	resolved2, ok := cat.resolve("gemini-4-neon-high", "xhigh")
	if !ok || resolved2.ID != "gemini-4-neon-xhigh" || resolved2.Enum != "MODEL_PLACEHOLDER_M535" {
		t.Fatalf("resolve suffixed+effort failed: %#v ok=%v", resolved2, ok)
	}

	claudeEntry, ok := cat.resolve("claude-opus-5-5-high", "")
	if !ok {
		t.Fatalf("resolve claude failed")
	}
	cfg := buildCascadeConfig(claudeEntry, nil)
	cp := cfg["checkpointConfig"].(map[string]any)
	if _, exists := cp["maxTokenLimit"]; exists {
		t.Fatalf("claude config should not hardcode maxTokenLimit, got %v", cp["maxTokenLimit"])
	}
	if _, exists := cp["tokenThreshold"]; exists {
		t.Fatalf("claude config should not hardcode tokenThreshold, got %v", cp["tokenThreshold"])
	}
	if cp["isSync"] != false || cp["useLastPlannerModel"] != false {
		t.Fatalf("claude checkpoint flags = %#v, want isSync=false useLastPlannerModel=false", cp)
	}

	// Non-Claude models must also omit maxTokenLimit/tokenThreshold so the
	// language server applies its own default (e.g. 512K).
	geminiCfg := buildCascadeConfig(resolved, nil)
	geminiCP := geminiCfg["checkpointConfig"].(map[string]any)
	if _, exists := geminiCP["maxTokenLimit"]; exists {
		t.Fatalf("fresh gemini config should not hardcode maxTokenLimit, got %v", geminiCP["maxTokenLimit"])
	}
	if _, exists := geminiCP["tokenThreshold"]; exists {
		t.Fatalf("fresh gemini config should not hardcode tokenThreshold, got %v", geminiCP["tokenThreshold"])
	}
	if geminiCP["isSync"] != true || geminiCP["useLastPlannerModel"] != true {
		t.Fatalf("fresh gemini checkpoint flags = %#v, want isSync=true useLastPlannerModel=true", geminiCP)
	}

	// Stale per-model limits in base (e.g. 256K from an older turn or 512K before
	// switching to Claude) are stripped so the server always uses the active model's default.
	staleGeminiBase := json.RawMessage(`{"checkpointConfig":{"maxTokenLimit":512000,"tokenThreshold":280000}}`)
	switchedClaudeCfg := buildCascadeConfig(claudeEntry, staleGeminiBase)
	switchedClaudeCP := switchedClaudeCfg["checkpointConfig"].(map[string]any)
	if _, exists := switchedClaudeCP["maxTokenLimit"]; exists {
		t.Fatalf("switching to claude should strip stale maxTokenLimit, got %v", switchedClaudeCP["maxTokenLimit"])
	}
	if _, exists := switchedClaudeCP["tokenThreshold"]; exists {
		t.Fatalf("switching to claude should strip stale tokenThreshold, got %v", switchedClaudeCP["tokenThreshold"])
	}

	staleOldBase := json.RawMessage(`{"checkpointConfig":{"maxTokenLimit":256000,"tokenThreshold":140000}}`)
	healedGeminiCfg := buildCascadeConfig(resolved, staleOldBase)
	healedGeminiCP := healedGeminiCfg["checkpointConfig"].(map[string]any)
	if _, exists := healedGeminiCP["maxTokenLimit"]; exists {
		t.Fatalf("gemini config should strip stale maxTokenLimit, got %v", healedGeminiCP["maxTokenLimit"])
	}
	if _, exists := healedGeminiCP["tokenThreshold"]; exists {
		t.Fatalf("gemini config should strip stale tokenThreshold, got %v", healedGeminiCP["tokenThreshold"])
	}
}

func TestConnectRPCQuotaSummary(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != lsServicePath+"RetrieveUserQuotaSummary" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("x-codeium-csrf-token") != "secret-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"response": {
				"description": "Quota summary",
				"groups": [{
					"displayName": "Gemini Models",
					"buckets": [
						{"bucketId": "gemini-5h", "remainingFraction": 0.85, "resetTime": "2026-12-22T12:00:00Z"},
						{"bucketId": "gemini-weekly", "remainingFraction": 0.92, "resetTime": "2026-12-28T00:00:00Z"}
					]
				}]
			}
		}`))
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "secret-token")
	status, err := fetchQuotaFromClient(context.Background(), client, newModelCatalog(), time.Unix(1700000000, 0))
	if err != nil {
		t.Fatalf("fetchQuotaFromClient err: %v", err)
	}
	if !status.Available || len(status.Groups) != 1 || len(status.Groups[0].Buckets) != 2 {
		t.Fatalf("unexpected quota status: %#v", status)
	}
	if status.Groups[0].Buckets[0].Window != "5h" || status.Groups[0].Buckets[0].RemainingPercent != 85 {
		t.Fatalf("unexpected 5h bucket: %#v", status.Groups[0].Buckets[0])
	}
}

func TestSessionStreamSubagentBackgroundTaskAndAskQuestion(t *testing.T) {
	var (
		mu                  sync.Mutex
		parentStatus        = "CASCADE_RUN_STATUS_IDLE"
		parentSteps         []TrajectoryStep
		childStatus         = "CASCADE_RUN_STATUS_RUNNING"
		childSteps          []TrajectoryStep
		bgTasks             []map[string]any
		answeredInteraction map[string]any
		planAnnotated       bool
		parentWake          = make(chan struct{}, 8)
		childWake           = make(chan struct{}, 8)
		slashExpanded       bool
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		switch method {
		case "GetStatus":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))

		case "GetAvailableModels":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"response": {
					"defaultAgentModelId": "gemini-4-neon-high",
					"models": {
						"gemini-4-neon-high": {"displayName":"Gemini 4 Neon (High)","model":"MODEL_PLACEHOLDER_M532","modelProvider":"GOOGLE","recommended":true}
					}
				}
			}`))

		case "GetSlashCommands":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"commands": [{
					"title": "Plan",
					"description": "Create a plan",
					"info": {"name": "plan", "type": "SLASH_COMMAND_TYPE_SYSTEM", "modelFacingText": "PLAN_TEXT"}
				}]
			}`))

		case "StartCascade":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"cascadeId": "parent-cascade-1"}`))

		case "UpdateConversationAnnotations":
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			if ann, ok := req["annotations"].(map[string]any); ok {
				if v, ok := ann["planExecute"].(bool); ok && v {
					mu.Lock()
					planAnnotated = true
					mu.Unlock()
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))

		case "SendUserCascadeMessage":
			var req struct {
				Items []map[string]any `json:"items"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			if len(req.Items) > 0 {
				if _, hasItem := req.Items[0]["item"]; hasItem {
					slashExpanded = true
				}
			}
			parentStatus = "CASCADE_RUN_STATUS_RUNNING"
			parentSteps = []TrajectoryStep{
				{Type: "CORTEX_STEP_TYPE_USER_INPUT", Status: "CORTEX_STEP_STATUS_DONE"},
				{
					Type:   "CORTEX_STEP_TYPE_PLANNER_RESPONSE",
					Status: "CORTEX_STEP_STATUS_RUNNING",
					PlannerResponse: &struct {
						Response         string `json:"response"`
						ModifiedResponse string `json:"modifiedResponse,omitempty"`
						Thinking         string `json:"thinking"`
						RawThinking      string `json:"rawThinking,omitempty"`
						ToolCalls        []struct {
							ID            string `json:"id,omitempty"`
							Name          string `json:"name,omitempty"`
							ArgumentsJson string `json:"argumentsJson,omitempty"`
						} `json:"toolCalls,omitempty"`
					}{
						Thinking: "Inspecting codebase...",
						Response: "Starting work. ",
					},
				},
				{
					Type:   "CORTEX_STEP_TYPE_GENERIC",
					Status: "CORTEX_STEP_STATUS_DONE",
					ToolCall: &struct {
						ID            string `json:"id"`
						Name          string `json:"name"`
						ToolSummary   string `json:"toolSummary,omitempty"`
						ToolAction    string `json:"toolAction,omitempty"`
						ArgumentsJson string `json:"argumentsJson,omitempty"`
					}{
						ID:            "tc-steps",
						Name:          "update_steps",
						ArgumentsJson: `{"steps":[{"title":"Inspect","status":"in_progress"},{"title":"Implement","status":"pending"}]}`,
					},
				},
				{
					Type:   "CORTEX_STEP_TYPE_INVOKE_SUBAGENT",
					Status: "CORTEX_STEP_STATUS_RUNNING",
					InvokeSubagent: &struct {
						Subagents []struct {
							TypeName      string `json:"typeName"`
							Role          string `json:"role"`
							InitialPrompt string `json:"initialPrompt"`
							ModelTier     string `json:"modelTier"`
						} `json:"subagents"`
						Results []struct {
							ConversationID string `json:"conversationId"`
						} `json:"results"`
					}{
						Subagents: []struct {
							TypeName      string `json:"typeName"`
							Role          string `json:"role"`
							InitialPrompt string `json:"initialPrompt"`
							ModelTier     string `json:"modelTier"`
						}{{TypeName: "research", Role: "Code Researcher", InitialPrompt: "Find files"}},
						Results: []struct {
							ConversationID string `json:"conversationId"`
						}{{ConversationID: "child-cascade-1"}},
					},
				},
				{
					Type:   "CORTEX_STEP_TYPE_ASK_QUESTION",
					Status: "CORTEX_STEP_STATUS_WAITING",
					ToolCall: &struct {
						ID            string `json:"id"`
						Name          string `json:"name"`
						ToolSummary   string `json:"toolSummary,omitempty"`
						ToolAction    string `json:"toolAction,omitempty"`
						ArgumentsJson string `json:"argumentsJson,omitempty"`
					}{ID: "ask-1", Name: "ask_question"},
					RequestedInteraction: &UpstreamRequestedInteraction{
						AskQuestion: &struct {
							Questions []UpstreamAskQuestion `json:"questions"`
						}{
							Questions: []UpstreamAskQuestion{{
								Question: "Choose mode?",
								Options: []struct {
									ID   string `json:"id"`
									Text string `json:"text"`
								}{{ID: "opt-a", Text: "Fast"}, {ID: "opt-b", Text: "Thorough"}},
							}},
						},
					},
				},
			}
			childSteps = []TrajectoryStep{
				{
					Type:   "CORTEX_STEP_TYPE_PLANNER_RESPONSE",
					Status: "CORTEX_STEP_STATUS_DONE",
					PlannerResponse: &struct {
						Response         string `json:"response"`
						ModifiedResponse string `json:"modifiedResponse,omitempty"`
						Thinking         string `json:"thinking"`
						RawThinking      string `json:"rawThinking,omitempty"`
						ToolCalls        []struct {
							ID            string `json:"id,omitempty"`
							Name          string `json:"name,omitempty"`
							ArgumentsJson string `json:"argumentsJson,omitempty"`
						} `json:"toolCalls,omitempty"`
					}{
						Thinking: "Child thinking",
						Response: "Child found 3 files",
					},
				},
			}
			childStatus = "CASCADE_RUN_STATUS_IDLE"
			bgTasks = []map[string]any{
				{
					"conversationId": "parent-cascade-1",
					"task": map[string]any{
						"taskId":      "bg-1",
						"stepIndex":   10,
						"toolName":    "run_command",
						"toolSummary": "Dev server",
						"isDaemon":    true,
					},
				},
			}
			mu.Unlock()
			select {
			case parentWake <- struct{}{}:
			default:
			}
			select {
			case childWake <- struct{}{}:
			default:
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))

		case "HandleCascadeUserInteraction":
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			answeredInteraction = req
			// Mark ask_question done, append final response, and mark cascade IDLE.
			parentSteps[4].Status = "CORTEX_STEP_STATUS_DONE"
			parentSteps[1].PlannerResponse.Response = "Starting work. All done!"
			parentSteps[1].Status = "CORTEX_STEP_STATUS_DONE"
			parentStatus = "CASCADE_RUN_STATUS_IDLE"
			mu.Unlock()
			select {
			case parentWake <- struct{}{}:
			default:
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))

		case "GetCascadeTrajectory":
			var req struct {
				CascadeID string `json:"cascadeId"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			resp := UpstreamTrajectoryResp{}
			if req.CascadeID == "child-cascade-1" {
				resp.Trajectory.CascadeID = "child-cascade-1"
				resp.Trajectory.TrajectoryID = "traj-child-1"
				resp.Trajectory.Steps = append([]TrajectoryStep(nil), childSteps...)
				resp.Status = childStatus
			} else {
				resp.Trajectory.CascadeID = "parent-cascade-1"
				resp.Trajectory.TrajectoryID = "traj-parent-1"
				resp.Trajectory.Steps = append([]TrajectoryStep(nil), parentSteps...)
				resp.Status = parentStatus
			}
			payload, _ := json.Marshal(resp)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(payload)

		case "ListBackgroundTasks":
			mu.Lock()
			tasks := append([]map[string]any(nil), bgTasks...)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"tasks": tasks})

		case "StreamAgentStateUpdates":
			var req struct {
				ConversationID string `json:"conversationId"`
			}
			// Skip 5-byte Connect envelope header.
			_, body, err := readConnectEnvelope(r.Body)
			if err == nil {
				_ = json.Unmarshal(body, &req)
			}
			w.Header().Set("Content-Type", "application/connect+json")
			flusher, _ := w.(http.Flusher)
			writeConnectFrame(w, flusher, 0, map[string]any{
				"update": map[string]any{
					"conversationId": req.ConversationID,
					"status":         "CASCADE_RUN_STATUS_IDLE",
					"contextWindowUsage": map[string]any{
						"estimatedTokensUsed": 12000,
						"maxContextTokens":    1000000,
					},
				},
			})
			wake := parentWake
			if req.ConversationID == "child-cascade-1" {
				wake = childWake
			}
			for {
				select {
				case <-r.Context().Done():
					return
				case <-wake:
					mu.Lock()
					st := parentStatus
					n := len(parentSteps)
					if req.ConversationID == "child-cascade-1" {
						st = childStatus
						n = len(childSteps)
					}
					mu.Unlock()
					writeConnectFrame(w, flusher, 0, map[string]any{
						"update": map[string]any{
							"conversationId": req.ConversationID,
							"status":         st,
							"mainTrajectoryUpdate": map[string]any{
								"stepsUpdate": map[string]any{
									"indices":     []int{0},
									"totalLength": n,
								},
							},
						},
					})
				}
			}

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	rt := NewRuntime(context.Background())
	rt.overrideClientFn = func(string) (*Client, bool) {
		return NewClient(srv.URL, "test-token"), true
	}

	sess, err := rt.OpenSession(context.Background(), OpenOptions{
		AgentName:  "antigravity",
		SessionKey: "test-sess-1",
		RootPath:   t.TempDir(),
		PlanMode:   true,
	})
	if err != nil {
		t.Fatalf("OpenSession err: %v", err)
	}
	defer sess.Close()

	var (
		evMu        sync.Mutex
		events      []types.Event
		askCallIDCh = make(chan string, 1)
		childDoneCh = make(chan struct{}, 1)
	)
	sess.OnUpdate(func(ev types.Event) {
		evMu.Lock()
		events = append(events, ev)
		evMu.Unlock()
		if ev.Type == types.EventTypeToolCall {
			if tc, ok := ev.Data.(types.ToolCall); ok && tc.Kind == types.ToolKindAskUser {
				select {
				case askCallIDCh <- tc.CallID:
				default:
				}
			}
		}
		if ev.Type == types.EventTypeMessageDone {
			if done, ok := ev.Data.(types.MessageDone); ok && done.ParentToolUseID != "" {
				select {
				case childDoneCh <- struct{}{}:
				default:
				}
			}
		}
	})

	sendErrCh := make(chan error, 1)
	go func() {
		sendErrCh <- sess.SendMessage(context.Background(), "/plan Build feature")
	}()

	// Wait for ask_question tool call, then answer it.
	select {
	case askID := <-askCallIDCh:
		if err := sess.AnswerQuestion(context.Background(), types.AskUserAnswer{
			ToolUseID: askID,
			Answers:   map[string]string{"Choose mode?": "Fast"},
		}); err != nil {
			t.Fatalf("AnswerQuestion err: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for ask_question event")
	}

	select {
	case err := <-sendErrCh:
		if err != nil {
			t.Fatalf("SendMessage err: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for SendMessage completion")
	}

	select {
	case <-childDoneCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for child subagent completion")
	}

	mu.Lock()
	gotSlash := slashExpanded
	gotPlan := planAnnotated
	gotAns := answeredInteraction
	mu.Unlock()

	if !gotSlash {
		t.Fatalf("expected /plan to expand into native SlashCommandScopeItem")
	}
	if !gotPlan {
		t.Fatalf("expected PlanMode to annotate planExecute=true")
	}
	if gotAns == nil {
		t.Fatalf("expected HandleCascadeUserInteraction to be called")
	}

	tracker := sess.(types.BackgroundTaskTracker)
	if !tracker.HasBackgroundTasks() || len(tracker.BackgroundTasks()) != 1 {
		t.Fatalf("expected 1 background task, got %#v", tracker.BackgroundTasks())
	}

	evMu.Lock()
	var (
		gotThought    bool
		gotParentText strings.Builder
		gotChildText  strings.Builder
		gotTaskUpdate bool
		gotContext    bool
		gotParentDone bool
	)
	for _, ev := range events {
		switch ev.Type {
		case types.EventTypeThoughtChunk:
			if c, ok := ev.Data.(types.ThoughtChunk); ok && c.ParentToolUseID == "" {
				gotThought = true
			}
		case types.EventTypeMessageChunk:
			if c, ok := ev.Data.(types.MessageChunk); ok {
				if c.ParentToolUseID == "" {
					gotParentText.WriteString(c.Content)
				} else {
					gotChildText.WriteString(c.Content)
				}
			}
		case types.EventTypeTaskUpdate:
			if tu, ok := ev.Data.(types.TaskListUpdate); ok && len(tu.Items) == 2 && tu.Items[0].Status == "running" {
				gotTaskUpdate = true
			}
		case types.EventTypeContextUpdate:
			if cu, ok := ev.Data.(types.ContextUpdate); ok && cu.ContextWindow.TotalTokens == 12000 {
				gotContext = true
			}
		case types.EventTypeMessageDone:
			if d, ok := ev.Data.(types.MessageDone); ok && d.ParentToolUseID == "" {
				gotParentDone = true
			}
		}
	}
	evMu.Unlock()

	if !gotThought {
		t.Errorf("expected parent ThoughtChunk")
	}
	if gotParentText.String() != "Starting work. All done!" {
		t.Errorf("parent text = %q, want %q", gotParentText.String(), "Starting work. All done!")
	}
	if gotChildText.String() != "Child found 3 files" {
		t.Errorf("child subagent text = %q, want %q", gotChildText.String(), "Child found 3 files")
	}
	if !gotTaskUpdate {
		t.Errorf("expected TaskListUpdate from update_steps")
	}
	if !gotContext {
		t.Errorf("expected ContextUpdate from StreamAgentStateUpdates")
	}
	if !gotParentDone {
		t.Errorf("expected parent MessageDone")
	}
}

func TestImporterListImportAndForkPoint(t *testing.T) {
	wsDir := t.TempDir()
	wsURI := PathToFileURI(wsDir)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetStatus", "LoadTrajectory":
			_, _ = w.Write([]byte(`{}`))
		case "GetAllCascadeTrajectories":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"trajectorySummaries": map[string]any{
					"root-1": map[string]any{
						"summary":          "Fix bug",
						"lastModifiedTime": "2026-12-22T01:00:00Z",
						"workspaceUris":    []string{wsURI},
					},
					"sub-1": map[string]any{
						"summary":          "Child",
						"lastModifiedTime": "2026-12-22T01:05:00Z",
						"workspaceUris":    []string{wsURI},
						"trajectoryMetadata": map[string]any{
							"parentConversationId": "root-1",
						},
					},
				},
			})
		case "GetCascadeTrajectory":
			var req struct {
				CascadeID string `json:"cascadeId"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.CascadeID == "sub-1" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"trajectory": map[string]any{
						"cascadeId": "sub-1",
						"steps": []map[string]any{
							{"type": "CORTEX_STEP_TYPE_SYSTEM_MESSAGE", "content": "The following is a <SYSTEM_MESSAGE> not actually sent by the user.\n\n<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-22T01:00:00Z sender=root-1 priority=MESSAGE_PRIORITY_HIGH content=Research X\n</SYSTEM_MESSAGE>"},
							{"type": "CORTEX_STEP_TYPE_PLANNER_RESPONSE", "plannerResponse": map[string]any{"response": "Found X"}},
							{"type": "CORTEX_STEP_TYPE_SYSTEM_MESSAGE", "content": "The following is a <SYSTEM_MESSAGE> not actually sent by the user.\n\n<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-22T01:01:00Z sender=root-1 priority=MESSAGE_PRIORITY_HIGH content=Research Y\n</SYSTEM_MESSAGE>"},
							{"type": "CORTEX_STEP_TYPE_PLANNER_RESPONSE", "plannerResponse": map[string]any{"response": "Found Y"}},
						},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"trajectory": map[string]any{
					"cascadeId":     "root-1",
					"workspaceUris": []string{wsURI},
					"summary":       "Fix bug",
					"steps": []map[string]any{
						{"type": "CORTEX_STEP_TYPE_USER_INPUT", "userInput": map[string]any{"userResponse": "Turn 1"}},
						{"type": "CORTEX_STEP_TYPE_PLANNER_RESPONSE", "plannerResponse": map[string]any{"response": "Answer 1"}},
						{
							"type": "CORTEX_STEP_TYPE_INVOKE_SUBAGENT",
							"invokeSubagent": map[string]any{
								"subagents": []map[string]any{{"typeName": "research", "role": "Researcher", "initialPrompt": "Research X"}},
								"results":   []map[string]any{{"conversationId": "sub-1"}},
							},
						},
						{"type": "CORTEX_STEP_TYPE_USER_INPUT", "userInput": map[string]any{"userResponse": "Turn 2"}},
						{"type": "CORTEX_STEP_TYPE_PLANNER_RESPONSE", "plannerResponse": map[string]any{"response": "Answer 2"}},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	rt := NewRuntime(context.Background())
	rt.overrideClientFn = func(string) (*Client, bool) {
		return NewClient(srv.URL, "tok"), true
	}
	imp := NewImporter(ImporterOptions{AgentName: "antigravity", Runtime: rt})

	listed, err := imp.ListExternalSessions(context.Background(), types.ListExternalSessionsInput{RootPath: wsDir, Limit: 10})
	if err != nil {
		t.Fatalf("ListExternalSessions err: %v", err)
	}
	if len(listed.Items) != 1 || listed.Items[0].AgentSessionID != "root-1" {
		t.Fatalf("unexpected listed sessions: %#v", listed.Items)
	}

	imported, err := imp.ImportExternalSession(context.Background(), types.ImportExternalSessionInput{AgentSessionID: "root-1"})
	if err != nil {
		t.Fatalf("ImportExternalSession err: %v", err)
	}
	if len(imported.Exchanges) != 4 {
		t.Fatalf("len(Exchanges) = %d, want 4", len(imported.Exchanges))
	}
	if len(imported.Subagents) != 1 || imported.Subagents[0].AgentSessionID != "sub-1" {
		t.Fatalf("unexpected imported subagents: %#v", imported.Subagents)
	}
	subExchanges := imported.Subagents[0].Exchanges
	if len(subExchanges) != 4 ||
		subExchanges[0].Role != "user" || subExchanges[0].Content != "Research X" ||
		subExchanges[1].Role != "agent" || subExchanges[1].Content != "Found X" ||
		subExchanges[2].Role != "user" || subExchanges[2].Content != "Research Y" ||
		subExchanges[3].Role != "agent" || subExchanges[3].Content != "Found Y" {
		t.Fatalf("unexpected imported subagent exchanges: %#v", subExchanges)
	}

	fp, err := imp.ResolveForkPointByAgentTurnIndex(context.Background(), types.ResolveForkPointInput{
		AgentSessionID: "root-1",
		AgentTurnIndex: 1,
	})
	if err != nil {
		t.Fatalf("ResolveForkPointByAgentTurnIndex err: %v", err)
	}
	if fp.Kind != types.ForkPointAntigravityStep || fp.AntigravityStepIndex != 2 {
		t.Fatalf("unexpected fork point: %#v (want step 2)", fp)
	}
}

func TestDaemonDiscoveryCLIServerJSON(t *testing.T) {
	dir := t.TempDir()
	// Write cli-server.json pointing to current test process PID (guaranteed alive).
	payload, _ := json.Marshal(map[string]any{
		"pid":       os.Getpid(),
		"port":      43210,
		"version":   "1.6.1",
		"csrfToken": "abc-123",
		"mode":      "local",
	})
	if err := os.WriteFile(filepath.Join(dir, cliServerDiscoveryFilename), payload, 0o600); err != nil {
		t.Fatal(err)
	}
	// Also write an ephemeral cli_*.json for another PID; external discovery must ignore it.
	ephemeral, _ := json.Marshal(map[string]any{
		"pid":       os.Getpid() + 99999,
		"httpPort":  49243,
		"lsVersion": "1.6.1",
		"csrfToken": "eph-token",
	})
	if err := os.WriteFile(filepath.Join(dir, "cli_49243.json"), ephemeral, 0o600); err != nil {
		t.Fatal(err)
	}

	cands := scanDaemonDiscoveryCandidates([]string{dir}, 0)
	if len(cands) != 1 {
		t.Fatalf("len(cands) = %d, want 1", len(cands))
	}
	if !cands[0].isCLIServer || cands[0].info.HTTPPort != 43210 || cands[0].info.LSVersion != "1.6.1" {
		t.Fatalf("unexpected discovery candidate: %#v", cands[0])
	}
}

func TestAntigravityStepTrackerSendMessageReusesSubagent(t *testing.T) {
	tracker := newStepTracker("parent-1", 0, subagentAttribution{})
	steps := []TrajectoryStep{
		{
			Type:   "CORTEX_STEP_TYPE_GENERIC",
			Status: "CORTEX_STEP_STATUS_DONE",
			ToolCall: &struct {
				ID            string `json:"id"`
				Name          string `json:"name"`
				ToolSummary   string `json:"toolSummary,omitempty"`
				ToolAction    string `json:"toolAction,omitempty"`
				ArgumentsJson string `json:"argumentsJson,omitempty"`
			}{
				ID:            "call-send-1",
				Name:          "send_message",
				ArgumentsJson: `{"Recipient":"child-cid-9","Message":"Check edge case"}`,
			},
		},
	}

	diff := tracker.processSteps("traj-1", steps)
	if len(diff.NewSubagents) != 1 {
		t.Fatalf("len(NewSubagents) = %d, want 1", len(diff.NewSubagents))
	}
	sub := diff.NewSubagents[0]
	if !sub.IsReuse || sub.ConversationID != "child-cid-9" || sub.InitialPrompt != "Check edge case" || sub.CallID != "call-send-1" {
		t.Fatalf("unexpected reused subagent: %#v", sub)
	}
	if len(diff.Events) != 1 || diff.Events[0].Type != types.EventTypeToolCall {
		t.Fatalf("unexpected events: %#v", diff.Events)
	}
	tc := diff.Events[0].Data.(types.ToolCall)
	if tc.Meta["taskId"] != "child-cid-9" || tc.Meta["prompt"] != "Check edge case" {
		t.Fatalf("unexpected send_message tool meta: %#v", tc.Meta)
	}
}

func TestWindowsAntigravityProcessCreationFlagsSuppressConsoleWindow(t *testing.T) {
	const (
		createNewProcessGroup  = uint32(0x00000200)
		createDefaultErrorMode = uint32(0x04000000)
		createNoWindow         = uint32(0x08000000)
	)
	flags := windowsAntigravityProcessCreationFlags()
	if flags&createNewProcessGroup == 0 {
		t.Fatalf("flags = %#x, want CREATE_NEW_PROCESS_GROUP", flags)
	}
	if flags&createDefaultErrorMode == 0 {
		t.Fatalf("flags = %#x, want CREATE_DEFAULT_ERROR_MODE", flags)
	}
	if flags&createNoWindow == 0 {
		t.Fatalf("flags = %#x, want CREATE_NO_WINDOW", flags)
	}
}

func TestEnsureInstanceSingleflight(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	rt := NewRuntime(context.Background())
	rt.daemonDirsFn = func(map[string]string) []string { return []string{t.TempDir()} }

	var starts atomic.Int32
	rt.startManagedFn = func(ctx context.Context, opts OpenOptions, dirs []string) (*serverInstance, error) {
		starts.Add(1)
		time.Sleep(60 * time.Millisecond)
		return &serverInstance{
			client:        NewClient(srv.URL, "tok"),
			pid:           12345,
			version:       "1.6.1",
			lastHealthyAt: time.Now(),
			models:        newModelCatalog(),
			commands:      newSlashCommandCatalog(),
		}, nil
	}

	const workers = 6
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			inst, err := rt.EnsureInstance(context.Background(), OpenOptions{AgentName: "antigravity"})
			if err != nil {
				errs <- err
				return
			}
			if inst == nil || inst.pid != 12345 {
				errs <- os.ErrInvalid
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("EnsureInstance concurrent error: %v", err)
	}
	if got := starts.Load(); got != 1 {
		t.Fatalf("managed server start count = %d, want 1", got)
	}
}

func TestImporterDeltaSyncAfterTimestampRoleAndCursor(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetStatus", "LoadTrajectory":
			_, _ = w.Write([]byte(`{}`))
		case "GetCascadeTrajectory":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"trajectory": map[string]any{
					"cascadeId": "cid-delta",
					"steps": []map[string]any{
						{
							"type":      "CORTEX_STEP_TYPE_USER_INPUT",
							"metadata":  map[string]any{"createdAt": "2026-12-22T07:10:07.408Z"},
							"userInput": map[string]any{"userResponse": "Old prompt 1"},
						},
						{
							"type":            "CORTEX_STEP_TYPE_PLANNER_RESPONSE",
							"metadata":        map[string]any{"completedAt": "2026-12-22T07:19:59.000Z"},
							"plannerResponse": map[string]any{"modifiedResponse": "Old reply 1"},
						},
						{
							"type":      "CORTEX_STEP_TYPE_USER_INPUT",
							"metadata":  map[string]any{"createdAt": "2026-12-22T10:26:21.621Z"},
							"userInput": map[string]any{"userResponse": "Old prompt 2"},
						},
						{
							"type":            "CORTEX_STEP_TYPE_PLANNER_RESPONSE",
							"metadata":        map[string]any{"completedAt": "2026-12-22T10:26:55.500Z"},
							"plannerResponse": map[string]any{"response": "Old reply 2"},
						},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	rt := NewRuntime(context.Background())
	rt.overrideClientFn = func(string) (*Client, bool) {
		return NewClient(srv.URL, "tok"), true
	}
	imp := NewImporter(ImporterOptions{AgentName: "antigravity", Runtime: rt})

	// 1. Full import must use Role "agent" (not "assistant") and preserve modifiedResponse.
	full, err := imp.ImportExternalSession(context.Background(), types.ImportExternalSessionInput{
		AgentSessionID: "cid-delta",
	})
	if err != nil {
		t.Fatalf("full import err: %v", err)
	}
	if len(full.Exchanges) != 4 {
		t.Fatalf("len(full.Exchanges) = %d, want 4", len(full.Exchanges))
	}
	if full.Exchanges[1].Role != "agent" || full.Exchanges[1].Content != "Old reply 1" {
		t.Fatalf("unexpected exchange[1]: %#v", full.Exchanges[1])
	}
	if full.Exchanges[3].Role != "agent" || full.Exchanges[3].Content != "Old reply 2" {
		t.Fatalf("unexpected exchange[3]: %#v", full.Exchanges[3])
	}
	if full.Cursor.SourcePath != "antigravity:cid-delta" || full.Cursor.Offset != 4 {
		t.Fatalf("unexpected cursor: %#v", full.Cursor)
	}

	// 2. Delta sync with AfterTimestamp at end of last MindFS exchange must return 0 exchanges.
	afterLast, _ := time.Parse(time.RFC3339Nano, "2026-12-22T10:26:56.042Z")
	delta, err := imp.ImportExternalSession(context.Background(), types.ImportExternalSessionInput{
		AgentSessionID: "cid-delta",
		AfterTimestamp: afterLast,
	})
	if err != nil {
		t.Fatalf("delta import err: %v", err)
	}
	if len(delta.Exchanges) != 0 {
		t.Fatalf("delta after last exchange returned %d duplicates: %#v", len(delta.Exchanges), delta.Exchanges)
	}

	// 3. Delta sync with AfterTimestamp between turn 1 and turn 2 returns only turn 2.
	midTime, _ := time.Parse(time.RFC3339Nano, "2026-12-22T08:00:00Z")
	midDelta, err := imp.ImportExternalSession(context.Background(), types.ImportExternalSessionInput{
		AgentSessionID: "cid-delta",
		AfterTimestamp: midTime,
	})
	if err != nil {
		t.Fatalf("mid delta err: %v", err)
	}
	if len(midDelta.Exchanges) != 2 || midDelta.Exchanges[0].Content != "Old prompt 2" || midDelta.Exchanges[1].Role != "agent" {
		t.Fatalf("unexpected mid delta: %#v", midDelta.Exchanges)
	}

	// 4. Delta sync with unchanged cursor short-circuits cleanly.
	cachedDelta, err := imp.ImportExternalSession(context.Background(), types.ImportExternalSessionInput{
		AgentSessionID: "cid-delta",
		AfterTimestamp: midTime,
		Cursor:         full.Cursor,
	})
	if err != nil {
		t.Fatalf("cached delta err: %v", err)
	}
	if len(cachedDelta.Exchanges) != 0 {
		t.Fatalf("expected 0 exchanges on unchanged cursor, got %d", len(cachedDelta.Exchanges))
	}
}

func TestFetchQuotaTopLevelBuckets(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "RetrieveUserQuotaSummary":
			_, _ = w.Write([]byte(`{
				"buckets": [
					{"bucketId": "gemini-5h", "remainingFraction": 0.85, "resetTime": "2030-01-01T05:00:00Z"},
					{"bucketId": "3p-5h", "remainingFraction": 0.42, "resetTime": "2030-01-01T05:00:00Z"}
				]
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	q, err := fetchQuotaFromClient(context.Background(), NewClient(srv.URL, "tok"), newModelCatalog(), time.Now())
	if err != nil {
		t.Fatalf("fetchQuotaFromClient err: %v", err)
	}
	if !q.Available || len(q.Groups) != 2 {
		t.Fatalf("unexpected quota result: %#v", q)
	}
	if q.Groups[0].Name != "Gemini Models" || q.Groups[0].Buckets[0].RemainingPercent != 85 {
		t.Fatalf("unexpected group[0]: %#v", q.Groups[0])
	}
	if q.Groups[1].Name != "Claude and GPT models" || q.Groups[1].Buckets[0].RemainingPercent != 42 {
		t.Fatalf("unexpected group[1]: %#v", q.Groups[1])
	}
}

func TestStepTrackerUpdateStepsNoFlipFlop(t *testing.T) {
	tracker := newStepTracker("root-1", 0, subagentAttribution{})
	mkUpdateStep := func(id, args string) TrajectoryStep {
		return TrajectoryStep{
			Type:   "CORTEX_STEP_TYPE_GENERIC",
			Status: "CORTEX_STEP_STATUS_DONE",
			ToolCall: &struct {
				ID            string `json:"id"`
				Name          string `json:"name"`
				ToolSummary   string `json:"toolSummary,omitempty"`
				ToolAction    string `json:"toolAction,omitempty"`
				ArgumentsJson string `json:"argumentsJson,omitempty"`
			}{
				ID:            id,
				Name:          "update_steps",
				ArgumentsJson: args,
			},
		}
	}

	steps := []TrajectoryStep{
		mkUpdateStep("u1", `{"steps":[{"title":"Step A","status":"in_progress"},{"title":"Step B","status":"pending"}]}`),
		mkUpdateStep("u2", `{"steps":[{"title":"Step A","status":"done"},{"title":"Step B","status":"in_progress"}]}`),
	}

	// First scan emits ONLY the latest task list once.
	diff1 := tracker.processSteps("traj-1", steps)
	if len(diff1.Events) != 1 || diff1.Events[0].Type != types.EventTypeTaskUpdate {
		t.Fatalf("first processSteps events = %#v, want 1 TaskUpdate", diff1.Events)
	}
	tu := diff1.Events[0].Data.(types.TaskListUpdate)
	if len(tu.Items) != 2 || tu.Items[0].Status != "complete" || tu.Items[1].Status != "running" {
		t.Fatalf("unexpected task items: %#v", tu.Items)
	}

	// Subsequent scans over the same steps MUST emit 0 events (no flip-flop!).
	for i := 0; i < 5; i++ {
		diff := tracker.processSteps("traj-1", steps)
		if len(diff.Events) != 0 {
			t.Fatalf("poll #%d emitted %d spurious events (flip-flop regression): %#v", i+1, len(diff.Events), diff.Events)
		}
	}

	// Appending a newer update_steps step emits exactly 1 update.
	steps = append(steps, mkUpdateStep("u3", `{"steps":[{"title":"Step A","status":"done"},{"title":"Step B","status":"done"}]}`))
	diff3 := tracker.processSteps("traj-1", steps)
	if len(diff3.Events) != 1 || diff3.Events[0].Type != types.EventTypeTaskUpdate {
		t.Fatalf("third update_steps events = %#v, want 1 TaskUpdate", diff3.Events)
	}
}

func TestBuildAskQuestionInteractionResponseSupportsQPrefixKeys(t *testing.T) {
	pending := pendingAskQuestion{
		CallID:       "call-ask-1",
		TrajectoryID: "traj-1",
		StepIndex:    12,
		Questions: []UpstreamAskQuestion{
			{
				Question: "Proceed with commit?",
				Options: []struct {
					ID   string `json:"id"`
					Text string `json:"text"`
				}{
					{ID: "opt-1", Text: "(Recommended) Commit and push"},
					{ID: "opt-2", Text: "Skip"},
				},
			},
		},
	}

	payload := buildAskQuestionInteractionResponse(pending, types.AskUserAnswer{
		ToolUseID: "call-ask-1",
		Answers: map[string]string{
			"q_0": "(Recommended) Commit and push",
		},
	})
	ask := payload["askQuestion"].(map[string]any)
	resps := ask["responses"].([]map[string]any)
	if len(resps) != 1 {
		t.Fatalf("len(responses) = %d, want 1", len(resps))
	}
	if skipped, _ := resps[0]["skipped"].(bool); skipped {
		t.Fatalf("expected skipped=false when q_0 answer provided, got %#v", resps[0])
	}
	ids := resps[0]["selectedOptionIds"].([]string)
	if len(ids) != 1 || ids[0] != "opt-1" {
		t.Fatalf("selectedOptionIds = %#v, want [opt-1]", ids)
	}
}

func TestModelCatalogFallbackToGetUserStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetAvailableModels":
			_, _ = w.Write([]byte(`{}`))
		case "GetUserStatus":
			_, _ = w.Write([]byte(`{
				"userStatus": {
					"cascadeModelConfigData": {
						"clientModelConfigs": [
							{"label":"Gemini Neon (High)","modelId":"gemini-4-neon-high","modelOrAlias":{"model":"MODEL_PLACEHOLDER_M532"}},
							{"label":"Gemini Neon (Low)","modelId":"gemini-4-neon-low","modelOrAlias":{"model":"MODEL_PLACEHOLDER_M534"}}
						]
					}
				}
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cat := newModelCatalog()
	if err := cat.ensureFresh(context.Background(), NewClient(srv.URL, "tok")); err != nil {
		t.Fatalf("ensureFresh fallback failed: %v", err)
	}
	list := cat.toModelList("")
	if len(list.Models) != 1 || list.Models[0].ID != "gemini-4-neon" || len(list.Models[0].Efforts) != 2 {
		t.Fatalf("unexpected fallback model list: %#v", list)
	}
}

func TestModelCatalogRefreshWaitsForAuthBeforeFetchingModels(t *testing.T) {
	oldPoll, oldBudget := modelAuthPollInterval, modelAuthWaitBudget
	modelAuthPollInterval = 5 * time.Millisecond
	modelAuthWaitBudget = 2 * time.Second
	defer func() { modelAuthPollInterval, modelAuthWaitBudget = oldPoll, oldBudget }()

	var authCalls atomic.Int32
	var preAuthFetches atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetAuthStatus":
			if authCalls.Add(1) < 4 {
				// Cold start: the host answers, but its OAuth setup is still running.
				_, _ = w.Write([]byte(`{"authResult":{"uiMessage":"Sign in from the CLI session that started remote control."}}`))
				return
			}
			_, _ = w.Write([]byte(`{"authResult":{"hasValidAuth":true}}`))
		case "GetAvailableModels":
			if authCalls.Load() < 4 {
				preAuthFetches.Add(1)
				_, _ = w.Write([]byte(`{}`))
				return
			}
			_, _ = w.Write([]byte(`{
				"response": {
					"defaultAgentModelId": "gemini-4-neon-high",
					"agentModelSorts": [{"groups": [{"modelIds": ["gemini-4-neon-high"]}]}],
					"models": {
						"gemini-4-neon-high": {"displayName":"Gemini 4 Neon (High)","model":"MODEL_PLACEHOLDER_M532","modelProvider":"GOOGLE","recommended":true}
					}
				}
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cat := newModelCatalog()
	if err := cat.ensureFresh(context.Background(), NewClient(srv.URL, "tok")); err != nil {
		t.Fatalf("ensureFresh failed: %v", err)
	}
	if n := preAuthFetches.Load(); n != 0 {
		t.Fatalf("expected model fetch to wait for auth, got %d pre-auth fetches", n)
	}
	list := cat.toModelList("")
	if len(list.Models) != 1 || list.Models[0].ID != "gemini-4-neon-high" {
		t.Fatalf("unexpected model list after cold-start auth: %#v", list.Models)
	}
}

func TestModelCatalogRefreshReportsAuthNotReady(t *testing.T) {
	oldPoll, oldBudget := modelAuthPollInterval, modelAuthWaitBudget
	modelAuthPollInterval = 5 * time.Millisecond
	modelAuthWaitBudget = 40 * time.Millisecond
	defer func() { modelAuthPollInterval, modelAuthWaitBudget = oldPoll, oldBudget }()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/GetAuthStatus") {
			_, _ = w.Write([]byte(`{"authResult":{"uiMessage":"Sign in from the CLI session that started remote control."}}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	err := newModelCatalog().ensureFresh(context.Background(), NewClient(srv.URL, "tok"))
	if err == nil || !strings.Contains(err.Error(), "agy login") {
		t.Fatalf("expected auth-not-ready error mentioning agy login, got %v", err)
	}
}

func TestModelCatalogRefreshBackoffCoversStartupFailureWindow(t *testing.T) {
	var total time.Duration
	for _, d := range modelRefreshBackoff {
		total += d
	}
	if total < 12*time.Second {
		t.Fatalf("modelRefreshBackoff total = %v, want >= 12s to outlast upstream failure cache", total)
	}

	oldBackoff := modelRefreshBackoff
	modelRefreshBackoff = []time.Duration{0, time.Millisecond, time.Millisecond, time.Millisecond, time.Millisecond, time.Millisecond}
	defer func() { modelRefreshBackoff = oldBackoff }()

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetAuthStatus":
			_, _ = w.Write([]byte(`{"authResult":{"hasValidAuth":true}}`))
		case "GetAvailableModels":
			if calls.Add(1) < 6 {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"code":"internal","message":"failed to get load code assist response"}`))
				return
			}
			_, _ = w.Write([]byte(`{
				"response": {
					"defaultAgentModelId": "gemini-4-neon-high",
					"agentModelSorts": [{"groups": [{"modelIds": ["gemini-4-neon-high"]}]}],
					"models": {
						"gemini-4-neon-high": {"displayName":"Gemini 4 Neon (High)","model":"MODEL_PLACEHOLDER_M532","modelProvider":"GOOGLE","recommended":true}
					}
				}
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cat := newModelCatalog()
	if err := cat.ensureFresh(context.Background(), NewClient(srv.URL, "tok")); err != nil {
		t.Fatalf("ensureFresh failed on late recovery: %v", err)
	}
	if got := calls.Load(); got != 6 {
		t.Fatalf("GetAvailableModels calls = %d, want 6", got)
	}
	list := cat.toModelList("")
	if len(list.Models) != 1 || list.Models[0].ID != "gemini-4-neon-high" {
		t.Fatalf("unexpected model list after retry recovery: %#v", list.Models)
	}
}

func TestClientGetAuthStatusUnauthenticatedCode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":"unauthenticated","message":"login required"}`))
	}))
	defer srv.Close()

	valid, err := NewClient(srv.URL, "tok").GetAuthStatus(context.Background())
	if err != nil || valid {
		t.Fatalf("GetAuthStatus = (%v, %v), want (false, nil)", valid, err)
	}
}

func TestDiscoveredAuthReady(t *testing.T) {
	pending := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"authResult":{"uiMessage":"Sign in from the CLI session that started remote control."}}`))
	}))
	defer pending.Close()
	if discoveredAuthReady(context.Background(), &serverInstance{client: NewClient(pending.URL, "tok")}) {
		t.Fatalf("expected pending OAuth instance to be not ready")
	}

	valid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"authResult":{"hasValidAuth":true}}`))
	}))
	defer valid.Close()
	if !discoveredAuthReady(context.Background(), &serverInstance{client: NewClient(valid.URL, "tok")}) {
		t.Fatalf("expected valid-auth instance to be ready")
	}

	legacy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer legacy.Close()
	if !discoveredAuthReady(context.Background(), &serverInstance{client: NewClient(legacy.URL, "tok")}) {
		t.Fatalf("expected build without GetAuthStatus to count as ready")
	}
}

func TestBuildAutoApprovePermissionOmitsEditedTarget(t *testing.T) {
	var req UpstreamRequestedInteraction
	if err := json.Unmarshal([]byte(`{"permission":{"resource":{"action":"command","target":"Start-Sleep -Seconds 25"}}}`), &req); err != nil {
		t.Fatalf("unmarshal interaction: %v", err)
	}
	payload := buildAutoApproveInteraction(autoApproveInteraction{
		TrajectoryID: "traj-1",
		StepIndex:    12,
		Interaction:  &req,
	})
	perm, ok := payload["permission"].(map[string]any)
	if !ok {
		t.Fatalf("missing permission payload: %#v", payload)
	}
	if _, hasEdited := perm["editedTarget"]; hasEdited {
		t.Fatalf("permission auto-approve must omit editedTarget, got %#v", perm)
	}
	if allow, _ := perm["allow"].(bool); !allow {
		t.Fatalf("expected allow=true, got %#v", perm)
	}
}

func TestImporterDeltaSyncSkipsEarlierStepsInSameTurn(t *testing.T) {
	t0 := "2026-12-22T11:16:02Z"
	t1 := "2026-12-22T11:16:51Z"
	t2 := "2026-12-22T11:23:49Z"
	t3 := "2026-12-22T11:24:29Z"
	steps := []TrajectoryStep{
		{
			Type:   "CORTEX_STEP_TYPE_USER_INPUT",
			Status: "CORTEX_STEP_STATUS_DONE",
		},
		{
			Type:   "CORTEX_STEP_TYPE_PLANNER_RESPONSE",
			Status: "CORTEX_STEP_STATUS_DONE",
			PlannerResponse: &struct {
				Response         string `json:"response"`
				ModifiedResponse string `json:"modifiedResponse,omitempty"`
				Thinking         string `json:"thinking"`
				RawThinking      string `json:"rawThinking,omitempty"`
				ToolCalls        []struct {
					ID            string `json:"id,omitempty"`
					Name          string `json:"name,omitempty"`
					ArgumentsJson string `json:"argumentsJson,omitempty"`
				} `json:"toolCalls,omitempty"`
			}{Response: "first turn reply"},
		},
		{
			Type:   "CORTEX_STEP_TYPE_PLANNER_RESPONSE",
			Status: "CORTEX_STEP_STATUS_DONE",
			PlannerResponse: &struct {
				Response         string `json:"response"`
				ModifiedResponse string `json:"modifiedResponse,omitempty"`
				Thinking         string `json:"thinking"`
				RawThinking      string `json:"rawThinking,omitempty"`
				ToolCalls        []struct {
					ID            string `json:"id,omitempty"`
					Name          string `json:"name,omitempty"`
					ArgumentsJson string `json:"argumentsJson,omitempty"`
				} `json:"toolCalls,omitempty"`
			}{Response: "second turn reply"},
		},
		{
			Type:   "CORTEX_STEP_TYPE_PLANNER_RESPONSE",
			Status: "CORTEX_STEP_STATUS_DONE",
			PlannerResponse: &struct {
				Response         string `json:"response"`
				ModifiedResponse string `json:"modifiedResponse,omitempty"`
				Thinking         string `json:"thinking"`
				RawThinking      string `json:"rawThinking,omitempty"`
				ToolCalls        []struct {
					ID            string `json:"id,omitempty"`
					Name          string `json:"name,omitempty"`
					ArgumentsJson string `json:"argumentsJson,omitempty"`
				} `json:"toolCalls,omitempty"`
			}{Response: "out-of-turn callback reply"},
		},
	}
	steps[0].Metadata.CompletedAt = t0
	steps[1].Metadata.CompletedAt = t1
	steps[2].Metadata.CompletedAt = t2
	steps[3].Metadata.CompletedAt = t3

	after, _ := time.Parse(time.RFC3339, t2)
	exchanges, _ := convertStepsToImportedExchangesAfter(steps, 0, after)
	if len(exchanges) != 1 {
		t.Fatalf("expected 1 new exchange after %s, got %d: %#v", t2, len(exchanges), exchanges)
	}
	if exchanges[0].Content != "out-of-turn callback reply" {
		t.Fatalf("delta import must not re-include earlier replies in same turn, got %q", exchanges[0].Content)
	}
}

func TestBuildToolCallFromStepCodeActionDiffAndConciseTitle(t *testing.T) {
	raw := `{
		"type": "CORTEX_STEP_TYPE_CODE_ACTION",
		"status": "CORTEX_STEP_STATUS_DONE",
		"metadata": {
			"toolSummary": "Edit antigravity_test.go",
			"toolCall": {
				"id": "call_edit_1",
				"name": "edit_file",
				"argumentsJson": "{\"Path\":\"D:\\\\mindfs\\\\server\\\\internal\\\\agent\\\\antigravity\\\\antigravity_test.go\",\"Target\":\"oldLine\",\"Replacement\":\"newLine\"}"
			}
		},
		"codeAction": {
			"actionResult": {
				"edit": {
					"absoluteUri": "file:///D:/mindfs/server/internal/agent/antigravity/antigravity_test.go"
				}
			}
		}
	}`
	var step TrajectoryStep
	if err := json.Unmarshal([]byte(raw), &step); err != nil {
		t.Fatalf("unmarshal step: %v", err)
	}
	tc, ok := buildToolCallFromStep(step, 5)
	if !ok {
		t.Fatal("expected buildToolCallFromStep to return ok=true")
	}
	if tc.Title != "antigravity_test.go" {
		t.Fatalf("expected Claude-style basename title, got %q", tc.Title)
	}
	if len(tc.Content) != 1 || tc.Content[0].Type != "diff" || tc.Content[0].OldText == nil || *tc.Content[0].OldText != "oldLine" || tc.Content[0].NewText != "newLine" {
		t.Fatalf("expected structured diff content, got %#v", tc.Content)
	}
	if len(tc.Locations) != 1 || tc.Locations[0].Path == "" {
		t.Fatalf("expected file location for edit badge, got %#v", tc.Locations)
	}
}

func TestConsumeTurnTokenUsageAggregatesNewGeneratorMetadata(t *testing.T) {
	allMeta := []map[string]any{
		{
			"chatModel": map[string]any{
				"usage": map[string]any{
					"inputTokens":          "1000",
					"cacheReadTokens":      "9000",
					"outputTokens":         "200",
					"thinkingOutputTokens": "50",
				},
			},
		},
		{
			"chatModel": map[string]any{
				"usage": map[string]any{
					"inputTokens":          "500",
					"cacheReadTokens":      "9500",
					"cacheCreationTokens":  "100",
					"outputTokens":         "300",
					"thinkingOutputTokens": "100",
				},
			},
		},
		{
			"chatModel": map[string]any{
				"chatStartMetadata": map[string]any{
					"contextWindowMetadata": map[string]any{
						"estimatedTokensUsed": "12000",
						"maxContextTokens":    "256000",
					},
				},
				"usage": map[string]any{
					"inputTokens":          "200",
					"cacheReadTokens":      "11800",
					"outputTokens":         "400",
					"thinkingOutputTokens": "80",
				},
			},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimPrefix(r.URL.Path, lsServicePath) != "GetCascadeTrajectoryGeneratorMetadata" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			GeneratorMetadataOffset int `json:"generatorMetadataOffset"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		off := req.GeneratorMetadataOffset
		if off < 0 {
			off = 0
		}
		if off > len(allMeta) {
			off = len(allMeta)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"generatorMetadata": allMeta[off:],
		})
	}))
	defer srv.Close()

	s := &session{
		inst: &serverInstance{
			client: NewClient(srv.URL, "tok"),
		},
		cascadeID:     "cid-usage-1",
		genMetaOffset: 1, // entry 0 belonged to a prior turn
		genMetaInit:   true,
	}

	usage, cw := s.consumeTurnTokenUsage(context.Background())
	if usage == nil {
		t.Fatal("expected non-nil TokenUsage")
	}
	// Entry 1: input = 500 + 100 + 9500 = 10100, output = 300 + 100 = 400, cacheRead = 9500, cacheWrite = 100
	// Entry 2: input = 200 + 0 + 11800 = 12000, output = 400 + 80 = 480, cacheRead = 11800, cacheWrite = 0
	if usage.InputTokens != 22100 || usage.OutputTokens != 880 {
		t.Fatalf("unexpected token totals: %+v", usage)
	}
	if usage.CacheReadTokens == nil || *usage.CacheReadTokens != 21300 {
		t.Fatalf("unexpected cacheReadTokens: %+v", usage.CacheReadTokens)
	}
	if usage.CacheWriteTokens == nil || *usage.CacheWriteTokens != 100 {
		t.Fatalf("unexpected cacheWriteTokens: %+v", usage.CacheWriteTokens)
	}
	if cw.TotalTokens != 12000 || cw.ModelContextWindow != 256000 {
		t.Fatalf("unexpected fallback context window: %+v", cw)
	}
	if s.genMetaOffset != 3 {
		t.Fatalf("expected genMetaOffset=3, got %d", s.genMetaOffset)
	}
	// Second consume with no new entries returns nil.
	if nextUsage, _ := s.consumeTurnTokenUsage(context.Background()); nextUsage != nil {
		t.Fatalf("expected nil TokenUsage when no new metadata entries, got %+v", nextUsage)
	}
}

func TestAggregateGeneratorMetadataUsageParsesTokenBreakdown(t *testing.T) {
	raw := []byte(`[
		{
			"chatModel": {
				"chatStartMetadata": {
					"contextWindowMetadata": {
						"estimatedTokensUsed": "195200",
						"maxContextTokens": "512000",
						"tokenBreakdown": {
							"totalTokens": "195200",
							"groups": [
								{
									"name": "System Prompt",
									"type": "TOKEN_TYPE_SYSTEM_PROMPT",
									"source": "TOKEN_SOURCE_SYSTEM",
									"numTokens": "3142",
									"children": [
										{"name": "identity", "numTokens": "99"},
										{"name": "artifacts", "numTokens": "1177"}
									]
								},
								{
									"name": "Tools",
									"type": "TOKEN_TYPE_TOOLS",
									"numTokens": "12118",
									"children": [
										{"name": "read_file", "numTokens": "2800"},
										{"name": "swarm", "numTokens": "1788"}
									]
								},
								{
									"name": "Mcp Tools",
									"type": "TOKEN_TYPE_MCP_TOOLS",
									"numTokens": "666",
									"children": [
										{"name": "mcp_servers", "numTokens": "666"}
									]
								},
								{
									"name": "Rules",
									"type": "TOKEN_TYPE_RULES",
									"numTokens": "631",
									"children": [
										{"name": "user_rules", "numTokens": "631"}
									]
								},
								{
									"name": "Skills",
									"type": "TOKEN_TYPE_SKILLS",
									"numTokens": "1419",
									"children": [
										{"name": "skills", "numTokens": "1419"}
									]
								},
								{
									"name": "Subagents",
									"type": "TOKEN_TYPE_SUBAGENTS",
									"numTokens": "606"
								},
								{
									"name": "Chat Messages",
									"type": "TOKEN_TYPE_CHAT_MESSAGES",
									"numTokens": "176618",
									"children": [
										{"name": "0: USER_INPUT", "numTokens": "520"},
										{"name": "1: PLANNER_RESPONSE", "numTokens": "10000"},
										{"name": "2: GENERIC", "numTokens": "165911"},
										{"name": "9: SYSTEM_MESSAGE", "numTokens": "187"}
									]
								}
							]
						}
					}
				}
			}
		}
	]`)
	var entries []UpstreamGeneratorMetadata
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatalf("unmarshal entries: %v", err)
	}
	_, cw := aggregateGeneratorMetadataUsage(entries, nil)
	if cw.TotalTokens != 195200 || cw.ModelContextWindow != 512000 {
		t.Fatalf("cw = %#v", cw)
	}
	if cw.Breakdown == nil {
		t.Fatal("expected non-nil Breakdown")
	}
	if cw.Breakdown.AutoCompactThreshold != 0 {
		t.Fatalf("unexpected AutoCompactThreshold = %d", cw.Breakdown.AutoCompactThreshold)
	}
	byKey := map[string]types.ContextBreakdownCategory{}
	for _, cat := range cw.Breakdown.Categories {
		byKey[cat.Key] = cat
	}
	if byKey["system_prompt"].Tokens != 3142+606 {
		t.Fatalf("system_prompt = %#v", byKey["system_prompt"])
	}
	if byKey["tools"].Tokens != 12118+666 {
		t.Fatalf("tools = %#v", byKey["tools"])
	}
	if len(byKey["tools"].Items) < 2 || byKey["tools"].Items[0].Name != "read_file" {
		t.Fatalf("expected tools items sorted desc, got %#v", byKey["tools"].Items)
	}
	if byKey["injected"].Tokens != 631+187 {
		t.Fatalf("injected = %#v", byKey["injected"])
	}
	if byKey["skills"].Tokens != 1419 {
		t.Fatalf("skills = %#v", byKey["skills"])
	}
	if byKey["user_messages"].Tokens != 520 {
		t.Fatalf("user_messages = %#v", byKey["user_messages"])
	}
	if byKey["assistant_messages"].Tokens != 10000 {
		t.Fatalf("assistant_messages = %#v", byKey["assistant_messages"])
	}
	if byKey["tool_results"].Tokens != 165911 {
		t.Fatalf("tool_results = %#v", byKey["tool_results"])
	}
}

func TestBackgroundTaskHandoffAvoidsCompletedFlash(t *testing.T) {
	oldGrace := bgHandoffGrace
	bgHandoffGrace = 120 * time.Millisecond
	t.Cleanup(func() { bgHandoffGrace = oldGrace })

	var mu sync.Mutex
	bgTasks := []map[string]any{
		{
			"taskId":         "cmd-bg-1",
			"conversationId": "cid-handoff",
			"toolName":       "run_command",
			"toolSummary":    "Sleep 5s",
			"stepIndex":      1,
			"isDaemon":       false,
		},
	}
	cascadeStatus := "CASCADE_RUN_STATUS_IDLE"
	steps := []map[string]any{
		{
			"type":   "CORTEX_STEP_TYPE_RUN_COMMAND",
			"status": "CORTEX_STEP_STATUS_RUNNING",
			"runCommand": map[string]any{
				"commandLine": "Start-Sleep 5",
			},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		switch method {
		case "ListBackgroundTasks":
			_ = json.NewEncoder(w).Encode(map[string]any{"tasks": bgTasks})
		case "GetCascadeTrajectory":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": cascadeStatus,
				"trajectory": map[string]any{
					"cascadeId":    "cid-handoff",
					"trajectoryId": "traj-handoff",
					"steps":        steps,
				},
			})
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()

	var eventsMu sync.Mutex
	var events []types.Event
	s := &session{
		inst:               &serverInstance{client: NewClient(srv.URL, "tok")},
		cascadeID:          "cid-handoff",
		tracker:            newStepTracker("cid-handoff", 0, subagentAttribution{}),
		pendingAsks:        make(map[string]pendingAskQuestion),
		backgroundDaemons:  make(map[string]bool),
		subagentGenOffsets: make(map[string]int),
		subagentTrackers:   make(map[string]*stepTracker),
		activeSubagents:    make(map[string]types.BackgroundTask),
		subagentStepsCount: make(map[string]int),
		streamCtx:          streamCtx,
		streamCancel:       streamCancel,
	}
	s.OnUpdate(func(ev types.Event) {
		eventsMu.Lock()
		events = append(events, ev)
		eventsMu.Unlock()
	})

	// Seed initial running step and active non-daemon background task.
	s.tracker.processSteps("traj-handoff", []TrajectoryStep{{
		Type:   "CORTEX_STEP_TYPE_RUN_COMMAND",
		Status: "CORTEX_STEP_STATUS_RUNNING",
	}})
	s.refreshBackgroundTasks(context.Background())
	if len(s.BackgroundTasks()) != 1 {
		t.Fatalf("expected 1 active background task, got %d", len(s.BackgroundTasks()))
	}

	eventsMu.Lock()
	events = nil
	eventsMu.Unlock()

	// 1. Background command step completes while cascade is still IDLE:
	// must emit the tool-card completion update so the timeline card can show
	// final status/output, but never a spurious MessageDone or phantom turn.
	mu.Lock()
	steps[0]["status"] = "CORTEX_STEP_STATUS_DONE"
	mu.Unlock()
	s.syncTrajectoryAndState(context.Background(), -1, "CASCADE_RUN_STATUS_IDLE")

	eventsMu.Lock()
	sawToolUpdate := false
	for _, ev := range events {
		switch ev.Type {
		case types.EventTypeMessageDone, types.EventTypeTurnStart:
			eventsMu.Unlock()
			t.Fatalf("unexpected turn event during IDLE background completion: %+v", ev)
		case types.EventTypeToolUpdate:
			if tc, ok := ev.Data.(types.ToolCall); ok && tc.Status == "completed" {
				sawToolUpdate = true
			}
		}
	}
	eventsMu.Unlock()
	if !sawToolUpdate {
		t.Fatalf("expected completed ToolUpdate for the background command card")
	}

	// 2. ListBackgroundTasks now returns empty while cascade is still IDLE:
	// handoff grace window must hold the amber bar (no empty background_tasks emitted yet).
	mu.Lock()
	bgTasks = nil
	mu.Unlock()
	s.refreshBackgroundTasksWithHandoff(context.Background(), true)

	if len(s.BackgroundTasks()) != 1 {
		t.Fatalf("expected background task held during handoff grace, got %d", len(s.BackgroundTasks()))
	}

	// 3. Upstream cascade transitions to RUNNING: must emit TurnStart FIRST,
	// then clear held background tasks so UI transitions atomically Amber -> Blue.
	s.emitOutOfTurnStartIfNeeded("CASCADE_RUN_STATUS_RUNNING")

	eventsMu.Lock()
	gotEvents := append([]types.Event(nil), events...)
	eventsMu.Unlock()
	turnStartIdx, bgClearIdx := -1, -1
	for i, ev := range gotEvents {
		if ev.Type == types.EventTypeTurnStart && turnStartIdx < 0 {
			turnStartIdx = i
		}
		if ev.Type == types.EventTypeBackgroundTasks {
			if bg, ok := ev.Data.(types.BackgroundTasksUpdate); ok && len(bg.Tasks) == 0 && bgClearIdx < 0 {
				bgClearIdx = i
			}
		}
	}
	if turnStartIdx < 0 || bgClearIdx < 0 || turnStartIdx >= bgClearIdx {
		t.Fatalf("expected TurnStart before empty BackgroundTasks, got turnStartIdx=%d bgClearIdx=%d events=%+v", turnStartIdx, bgClearIdx, gotEvents)
	}

	// 4. Verify handoff grace expires cleanly if no continuation starts.
	s.mu.Lock()
	s.outOfTurnActive = false
	s.backgroundTasks = []types.BackgroundTask{{TaskID: "cmd-bg-2", Description: "Cancelled"}}
	s.backgroundDaemons = map[string]bool{}
	s.bgHandoffUntil = time.Time{}
	s.mu.Unlock()

	s.refreshBackgroundTasksWithHandoff(context.Background(), true)
	if len(s.BackgroundTasks()) != 1 {
		t.Fatalf("expected task held right after entering grace")
	}
	time.Sleep(150 * time.Millisecond)
	s.refreshBackgroundTasksWithHandoff(context.Background(), true)
	if len(s.BackgroundTasks()) != 0 {
		t.Fatalf("expected task cleared after grace expiry, got %d", len(s.BackgroundTasks()))
	}
}

func TestBackgroundTaskToolUseIDResolvesTimelineCallID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch strings.TrimPrefix(r.URL.Path, lsServicePath) {
		case "ListBackgroundTasks":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tasks": []map[string]any{{
					"conversationId": "cid-bg-id",
					"task": map[string]any{
						"taskId":      "bg-call-id",
						"stepIndex":   0,
						"toolName":    "run_command",
						"toolSummary": "Dev server",
					},
				}},
			})
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	var bgStep TrajectoryStep
	if err := json.Unmarshal([]byte(`{
		"type": "CORTEX_STEP_TYPE_RUN_COMMAND",
		"status": "CORTEX_STEP_STATUS_RUNNING",
		"metadata": {"toolCall": {"id": "toolu-bg-1", "name": "run_command"}}
	}`), &bgStep); err != nil {
		t.Fatalf("unmarshal step: %v", err)
	}
	s := &session{
		inst:              &serverInstance{client: NewClient(srv.URL, "tok")},
		cascadeID:         "cid-bg-id",
		backgroundDaemons: make(map[string]bool),
		stepsCache:        []TrajectoryStep{bgStep},
	}
	s.refreshBackgroundTasks(context.Background())

	tasks := s.BackgroundTasks()
	if len(tasks) != 1 {
		t.Fatalf("expected 1 background task, got %#v", tasks)
	}
	if tasks[0].ToolUseID != "toolu-bg-1" {
		t.Fatalf("ToolUseID = %q, want timeline call id toolu-bg-1", tasks[0].ToolUseID)
	}
}

func TestIdleSessionIgnoresStaleRunningStatusWithoutContinuationSignal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "CASCADE_RUN_STATUS_IDLE",
				"trajectory": map[string]any{
					"cascadeId":    "cid-idle",
					"trajectoryId": "traj-idle",
					"steps": []map[string]any{
						{
							"type":            "CORTEX_STEP_TYPE_PLANNER_RESPONSE",
							"status":          "CORTEX_STEP_STATUS_DONE",
							"plannerResponse": map[string]any{"response": "Already done"},
						},
					},
				},
			})
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()

	var events []types.Event
	s := &session{
		inst:               &serverInstance{client: NewClient(srv.URL, "tok")},
		cascadeID:          "cid-idle",
		tracker:            newStepTracker("cid-idle", 1, subagentAttribution{}),
		lastIdleSteps:      1,
		pendingAsks:        make(map[string]pendingAskQuestion),
		backgroundDaemons:  make(map[string]bool),
		subagentGenOffsets: make(map[string]int),
		subagentTrackers:   make(map[string]*stepTracker),
		activeSubagents:    make(map[string]types.BackgroundTask),
		subagentStepsCount: make(map[string]int),
		streamCtx:          streamCtx,
		streamCancel:       streamCancel,
	}
	s.OnUpdate(func(ev types.Event) {
		events = append(events, ev)
	})

	// A stale RUNNING hint while idle with no background task or new steps must
	// not trigger TurnStart or an empty MessageDone loop.
	s.emitOutOfTurnStartIfNeeded("CASCADE_RUN_STATUS_RUNNING")
	s.syncTrajectoryAndState(context.Background(), -1, "CASCADE_RUN_STATUS_RUNNING")

	if len(events) != 0 {
		t.Fatalf("expected 0 events for stale RUNNING on idle cascade, got %+v", events)
	}
	if s.outOfTurnActive {
		t.Fatal("expected outOfTurnActive to remain false")
	}
}

func TestActiveSubagentReflectedInParentBackgroundTasks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tasks":[]}`))
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()

	s := &session{
		inst:               &serverInstance{client: NewClient(srv.URL, "tok")},
		cascadeID:          "cid-parent",
		tracker:            newStepTracker("cid-parent", 0, subagentAttribution{}),
		pendingAsks:        make(map[string]pendingAskQuestion),
		backgroundDaemons:  make(map[string]bool),
		subagentGenOffsets: make(map[string]int),
		subagentTrackers:   make(map[string]*stepTracker),
		activeSubagents: map[string]types.BackgroundTask{
			"child-1": {
				TaskID:      "subagent:child-1",
				ToolUseID:   "call-1",
				TaskType:    "subagent",
				Description: "Final Verification Subagent",
			},
		},
		subagentStepsCount: make(map[string]int),
		streamCtx:          streamCtx,
		streamCancel:       streamCancel,
	}

	s.refreshBackgroundTasks(context.Background())
	got := s.BackgroundTasks()
	if len(got) != 1 || got[0].TaskID != "subagent:child-1" || got[0].Description != "Final Verification Subagent" {
		t.Fatalf("expected active subagent in BackgroundTasks, got %+v", got)
	}
}

func TestSubagentWatcherWaitsForTrailingFinalStepOnTerminalStatus(t *testing.T) {
	var calls atomic.Int32
	firstSteps := []map[string]any{
		{
			"type":            "CORTEX_STEP_TYPE_PLANNER_RESPONSE",
			"status":          "CORTEX_STEP_STATUS_DONE",
			"plannerResponse": map[string]any{"response": "", "thinking": ""},
		},
	}
	finalSteps := append(append([]map[string]any(nil), firstSteps...), map[string]any{
		"type":            "CORTEX_STEP_TYPE_PLANNER_RESPONSE",
		"status":          "CORTEX_STEP_STATUS_DONE",
		"plannerResponse": map[string]any{"response": "Both sleeps completed and reported to the parent agent."},
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch strings.TrimPrefix(r.URL.Path, lsServicePath) {
		case "GetCascadeTrajectory":
			steps := firstSteps
			if calls.Add(1) > 1 {
				steps = finalSteps
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "CASCADE_RUN_STATUS_IDLE",
				"trajectory": map[string]any{
					"cascadeId":    "child-settle",
					"trajectoryId": "traj-child-settle",
					"steps":        steps,
				},
			})
		case "GetCascadeTrajectoryGeneratorMetadata":
			_, _ = w.Write([]byte(`{"generatorMetadata":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()

	var (
		mu     sync.Mutex
		events []types.Event
	)
	s := &session{
		inst:               &serverInstance{client: NewClient(srv.URL, "tok")},
		cascadeID:          "parent-settle",
		subagentStepsCount: make(map[string]int),
		subagentTrackers:   make(map[string]*stepTracker),
		activeSubagents:    make(map[string]types.BackgroundTask),
		subagentGenOffsets: make(map[string]int),
		streamCtx:          streamCtx,
		streamCancel:       streamCancel,
	}
	s.OnUpdate(func(ev types.Event) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	})

	sub := dispatchedSubagent{
		CallID:         "call-child-settle",
		ConversationID: "child-settle",
		TypeName:       "self",
		Role:           "Sleeper Agent 1",
	}
	tracker := newStepTracker("child-settle", 0, subagentAttribution{
		ParentToolUseID: sub.CallID,
		TaskID:          sub.ConversationID,
		SubagentType:    sub.TypeName,
		TaskDescription: sub.Role,
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.watchSubagent(sub, tracker, 0)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("watchSubagent did not finish")
	}

	mu.Lock()
	snapshot := append([]types.Event(nil), events...)
	mu.Unlock()
	var text strings.Builder
	sawDone := false
	for _, ev := range snapshot {
		switch ev.Type {
		case types.EventTypeMessageChunk:
			if chunk, ok := ev.Data.(types.MessageChunk); ok {
				text.WriteString(chunk.Content)
			}
		case types.EventTypeMessageDone:
			sawDone = true
		}
	}
	if !strings.Contains(text.String(), "Both sleeps completed") {
		t.Fatalf("final child text missing from live events (calls=%d): %q, events=%#v", calls.Load(), text.String(), snapshot)
	}
	if !sawDone {
		t.Fatal("expected MessageDone after trailing final step settled")
	}
	if calls.Load() < 3 {
		t.Fatalf("GetCascadeTrajectory calls = %d, want settle re-polls", calls.Load())
	}
}

func TestSubagentWatcherWaitsForChildBackgroundTaskBeforeFinishing(t *testing.T) {
	var mu sync.Mutex
	waitingSteps := []map[string]any{
		{
			"type":            "CORTEX_STEP_TYPE_PLANNER_RESPONSE",
			"status":          "CORTEX_STEP_STATUS_DONE",
			"plannerResponse": map[string]any{"response": "Waiting for the first sleep task (task-2) to finish."},
		},
	}
	steps := append([]map[string]any(nil), waitingSteps...)
	tasks := []map[string]any{
		{
			"conversationId": "child-bg",
			"task": map[string]any{
				"taskId":      "child-bg/task-2",
				"toolName":    "run_command",
				"toolSummary": "Sleep for 15 seconds",
				"stepIndex":   1,
			},
		},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch strings.TrimPrefix(r.URL.Path, lsServicePath) {
		case "GetCascadeTrajectory":
			mu.Lock()
			snapshot := append([]map[string]any(nil), steps...)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "CASCADE_RUN_STATUS_IDLE",
				"trajectory": map[string]any{
					"cascadeId":    "child-bg",
					"trajectoryId": "traj-child-bg",
					"steps":        snapshot,
				},
			})
		case "ListBackgroundTasks":
			mu.Lock()
			snapshot := append([]map[string]any(nil), tasks...)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"tasks": snapshot})
		case "GetCascadeTrajectoryGeneratorMetadata":
			_, _ = w.Write([]byte(`{"generatorMetadata":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()

	var (
		eventsMu sync.Mutex
		events   []types.Event
	)
	s := &session{
		inst:               &serverInstance{client: NewClient(srv.URL, "tok")},
		cascadeID:          "parent-bg",
		subagentStepsCount: make(map[string]int),
		subagentTrackers:   make(map[string]*stepTracker),
		activeSubagents:    make(map[string]types.BackgroundTask),
		subagentGenOffsets: make(map[string]int),
		streamCtx:          streamCtx,
		streamCancel:       streamCancel,
	}
	s.OnUpdate(func(ev types.Event) {
		eventsMu.Lock()
		events = append(events, ev)
		eventsMu.Unlock()
	})

	sub := dispatchedSubagent{
		CallID:         "call-child-bg",
		ConversationID: "child-bg",
		TypeName:       "self",
		Role:           "Sleeper Agent A",
	}
	tracker := newStepTracker("child-bg", 0, subagentAttribution{
		ParentToolUseID: sub.CallID,
		TaskID:          sub.ConversationID,
		SubagentType:    sub.TypeName,
		TaskDescription: sub.Role,
	})

	// The child cascade goes IDLE while its run_command is backgrounded, then
	// resumes and finishes once the upstream task completes.
	time.AfterFunc(350*time.Millisecond, func() {
		mu.Lock()
		tasks = nil
		steps = append(steps, map[string]any{
			"type":            "CORTEX_STEP_TYPE_PLANNER_RESPONSE",
			"status":          "CORTEX_STEP_STATUS_DONE",
			"plannerResponse": map[string]any{"response": "All sleeps finished"},
		})
		mu.Unlock()
	})

	done := make(chan struct{})
	go func() {
		defer close(done)
		s.watchSubagent(sub, tracker, 0)
	}()
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("watchSubagent did not finish")
	}

	eventsMu.Lock()
	snapshot := append([]types.Event(nil), events...)
	eventsMu.Unlock()
	var text strings.Builder
	sawDone := false
	for _, ev := range snapshot {
		switch ev.Type {
		case types.EventTypeMessageChunk:
			if chunk, ok := ev.Data.(types.MessageChunk); ok {
				text.WriteString(chunk.Content)
			}
		case types.EventTypeMessageDone:
			sawDone = true
		}
	}
	if !strings.Contains(text.String(), "All sleeps finished") {
		t.Fatalf("child resumed text missing from live events: %q", text.String())
	}
	if !sawDone {
		t.Fatal("expected MessageDone after child background task completed")
	}
}

func TestStartCascadeIncludesTrajectorySource(t *testing.T) {
	var payloads []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("decode StartCascade body: %v", err)
		}
		payloads = append(payloads, body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"cascadeId":"cid-new-1"}`))
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "tok")
	if _, err := client.StartCascade(context.Background(), "/tmp/project", "MODEL_TEST"); err != nil {
		t.Fatalf("StartCascade(workspace) err: %v", err)
	}
	if _, err := client.StartCascade(context.Background(), "", ""); err != nil {
		t.Fatalf("StartCascade(empty) err: %v", err)
	}
	if len(payloads) != 2 {
		t.Fatalf("got %d payloads, want 2", len(payloads))
	}
	if payloads[0]["source"] != "CORTEX_TRAJECTORY_SOURCE_INTERACTIVE_CASCADE" {
		t.Fatalf("workspace source = %v, want CORTEX_TRAJECTORY_SOURCE_INTERACTIVE_CASCADE", payloads[0]["source"])
	}
	if payloads[1]["source"] != "CORTEX_TRAJECTORY_SOURCE_CASCADE_CLIENT" {
		t.Fatalf("empty workspace source = %v, want CORTEX_TRAJECTORY_SOURCE_CASCADE_CLIENT", payloads[1]["source"])
	}
}

func TestBuildToolCallFromStepSkipsGenericInvokeSubagent(t *testing.T) {
	var step TrajectoryStep
	if err := json.Unmarshal([]byte(`{
		"type": "CORTEX_STEP_TYPE_GENERIC",
		"status": "CORTEX_STEP_STATUS_DONE",
		"metadata": {"toolCall": {"id": "call-invoke-1", "name": "invoke_subagent"}},
		"generic": {"args": {"Role": "Sleeper Agent 1"}}
	}`), &step); err != nil {
		t.Fatalf("unmarshal step: %v", err)
	}
	if tc, ok := buildToolCallFromStep(step, 3); ok {
		t.Fatalf("generic invoke_subagent must not emit a duplicate tool card: %#v", tc)
	}
}

func TestBuildToolCallFromStepGenericToolArgsAndOutputFallback(t *testing.T) {
	t.Run("generic args and result output", func(t *testing.T) {
		raw := `{
			"type": "CORTEX_STEP_TYPE_GENERIC",
			"status": "CORTEX_STEP_STATUS_DONE",
			"metadata": {
				"toolCall": {
					"id": "call-mt-1",
					"name": "manage_task"
				}
			},
			"generic": {
				"args": {
					"Action": "\"kill\"",
					"TaskId": "\"conv-1/task-4\""
				},
				"result": {
					"output": "Task \"conv-1/task-4\" is not running (status: DONE); nothing to kill."
				}
			}
		}`
		var step TrajectoryStep
		if err := json.Unmarshal([]byte(raw), &step); err != nil {
			t.Fatalf("unmarshal step: %v", err)
		}
		tc, ok := buildToolCallFromStep(step, 6)
		if !ok {
			t.Fatal("expected tool call to be emitted")
		}
		if tc.Title != "manage_task (kill)" {
			t.Fatalf("title = %q, want %q", tc.Title, "manage_task (kill)")
		}
		inputMeta, _ := tc.Meta["input"].(string)
		if !strings.Contains(inputMeta, `"Action": "kill"`) || !strings.Contains(inputMeta, `"TaskId": "conv-1/task-4"`) {
			t.Fatalf("unexpected meta.input: %q", inputMeta)
		}
		if len(tc.Content) != 1 {
			t.Fatalf("expected 1 content item (output only, args in meta.input), got %#v", tc.Content)
		}
		if tc.Content[0].Text != `Task "conv-1/task-4" is not running (status: DONE); nothing to kill.` {
			t.Fatalf("unexpected output content: %q", tc.Content[0].Text)
		}
	})

	t.Run("partial stepRenderInfo puts args in meta.input and extracts nested result parts", func(t *testing.T) {
		raw := `{
			"type": "CORTEX_STEP_TYPE_GENERIC",
			"status": "CORTEX_STEP_STATUS_DONE",
			"metadata": {
				"toolCall": {
					"id": "call-mt-2",
					"name": "manage_task",
					"argumentsJson": "{\"Action\":\"list\"}"
				}
			},
			"generic": {
				"result": {
					"stepRenderInfo": {
						"title": "List tasks"
					},
					"response": {
						"parts": [
							{"text": "No active background tasks."}
						]
					}
				}
			}
		}`
		var step TrajectoryStep
		if err := json.Unmarshal([]byte(raw), &step); err != nil {
			t.Fatalf("unmarshal step: %v", err)
		}
		tc, ok := buildToolCallFromStep(step, 7)
		if !ok {
			t.Fatal("expected tool call to be emitted")
		}
		if tc.Title != "List tasks" {
			t.Fatalf("title = %q, want %q", tc.Title, "List tasks")
		}
		inputMeta, _ := tc.Meta["input"].(string)
		if !strings.Contains(inputMeta, `"Action": "list"`) {
			t.Fatalf("unexpected meta.input: %q", inputMeta)
		}
		if len(tc.Content) != 1 {
			t.Fatalf("expected 1 content item (output only), got %#v", tc.Content)
		}
		if tc.Content[0].Text != "No active background tasks." {
			t.Fatalf("unexpected output content: %q", tc.Content[0].Text)
		}
	})

	t.Run("step content fallback and ignores stray scalar metadata", func(t *testing.T) {
		raw := `{
			"type": "CORTEX_STEP_TYPE_GENERIC",
			"status": "CORTEX_STEP_STATUS_DONE",
			"durationMs": 42,
			"metadata": {
				"toolCall": {
					"id": "call-mt-3",
					"name": "manage_task",
					"argumentsJson": "{\"Action\":\"status\",\"TaskId\":\"task-9\"}"
				}
			},
			"content": "Task task-9 is running."
		}`
		var step TrajectoryStep
		if err := json.Unmarshal([]byte(raw), &step); err != nil {
			t.Fatalf("unmarshal step: %v", err)
		}
		tc, ok := buildToolCallFromStep(step, 8)
		if !ok {
			t.Fatal("expected tool call to be emitted")
		}
		inputMeta, _ := tc.Meta["input"].(string)
		if !strings.Contains(inputMeta, `"Action": "status"`) || !strings.Contains(inputMeta, `"TaskId": "task-9"`) {
			t.Fatalf("unexpected meta.input: %q", inputMeta)
		}
		if len(tc.Content) != 1 {
			t.Fatalf("expected 1 content item (output only), got %#v", tc.Content)
		}
		if tc.Content[0].Text != "Task task-9 is running." {
			t.Fatalf("unexpected output content: %q", tc.Content[0].Text)
		}
	})

	t.Run("unknown top-level payload object extracted without scalar noise", func(t *testing.T) {
		raw := `{
			"type": "CORTEX_STEP_TYPE_MANAGE_TASK",
			"status": "CORTEX_STEP_STATUS_DONE",
			"stepId": "ignore-me",
			"metadata": {
				"toolCall": {
					"id": "call-mt-4",
					"name": "manage_task",
					"argumentsJson": "{\"Action\":\"kill\",\"TaskId\":\"task-4\"}"
				}
			},
			"manageTask": {
				"action": "kill",
				"taskId": "task-4",
				"output": "Killed task-4."
			}
		}`
		var step TrajectoryStep
		if err := json.Unmarshal([]byte(raw), &step); err != nil {
			t.Fatalf("unmarshal step: %v", err)
		}
		tc, ok := buildToolCallFromStep(step, 9)
		if !ok {
			t.Fatal("expected tool call to be emitted")
		}
		inputMeta, _ := tc.Meta["input"].(string)
		if !strings.Contains(inputMeta, `"Action": "kill"`) {
			t.Fatalf("unexpected meta.input: %q", inputMeta)
		}
		if len(tc.Content) != 1 || tc.Content[0].Text != "Killed task-4." {
			t.Fatalf("unexpected content: %#v", tc.Content)
		}
	})

	t.Run("curated stepRenderInfo preserves markdown without duplicating args", func(t *testing.T) {
		raw := `{
			"type": "CORTEX_STEP_TYPE_GENERIC",
			"status": "CORTEX_STEP_STATUS_DONE",
			"metadata": {
				"toolCall": {
					"id": "call-mt-5",
					"name": "manage_task",
					"argumentsJson": "{\"Action\":\"list\"}"
				}
			},
			"generic": {
				"result": {
					"stepRenderInfo": {
						"title": "Tasks",
						"contentBlocks": [
							{"text": "All clear"}
						]
					},
					"output": "Duplicate raw output"
				}
			}
		}`
		var step TrajectoryStep
		if err := json.Unmarshal([]byte(raw), &step); err != nil {
			t.Fatalf("unmarshal step: %v", err)
		}
		tc, ok := buildToolCallFromStep(step, 10)
		if !ok {
			t.Fatal("expected tool call to be emitted")
		}
		if inputMeta, _ := tc.Meta["input"].(string); !strings.Contains(inputMeta, `"Action": "list"`) {
			t.Fatalf("expected args in meta.input, got %#v", tc.Meta)
		}
		if len(tc.Content) != 1 || tc.Content[0].Text != "All clear" {
			t.Fatalf("expected only stepRenderInfo content, got %#v", tc.Content)
		}
	})

	t.Run("streaming transition from running args to done output emits update", func(t *testing.T) {
		tracker := newStepTracker("cid-stream", 0, subagentAttribution{})
		var runningStep TrajectoryStep
		if err := json.Unmarshal([]byte(`{
			"type": "CORTEX_STEP_TYPE_GENERIC",
			"status": "CORTEX_STEP_STATUS_RUNNING",
			"metadata": {"toolCall": {"id": "call-mt-6", "name": "manage_task", "argumentsJson": "{\"Action\":\"kill\",\"TaskId\":\"task-4\"}"}}
		}`), &runningStep); err != nil {
			t.Fatalf("unmarshal runningStep: %v", err)
		}
		diff1 := tracker.processSteps("traj-1", []TrajectoryStep{runningStep})
		if len(diff1.Events) != 1 || diff1.Events[0].Type != types.EventTypeToolCall {
			t.Fatalf("diff1 events = %#v, want 1 ToolCall", diff1.Events)
		}
		tc1 := diff1.Events[0].Data.(types.ToolCall)
		if len(tc1.Content) != 0 {
			t.Fatalf("running tool call must not put args in Content, got %#v", tc1.Content)
		}
		if inputMeta, _ := tc1.Meta["input"].(string); !strings.Contains(inputMeta, `"Action": "kill"`) {
			t.Fatalf("running tool call should store args in meta.input, got %#v", tc1.Meta)
		}

		var doneStep TrajectoryStep
		if err := json.Unmarshal([]byte(`{
			"type": "CORTEX_STEP_TYPE_GENERIC",
			"status": "CORTEX_STEP_STATUS_DONE",
			"metadata": {"toolCall": {"id": "call-mt-6", "name": "manage_task", "argumentsJson": "{\"Action\":\"kill\",\"TaskId\":\"task-4\"}"}},
			"generic": {"result": "Task \"task-4\" is not running."}
		}`), &doneStep); err != nil {
			t.Fatalf("unmarshal doneStep: %v", err)
		}
		diff2 := tracker.processSteps("traj-1", []TrajectoryStep{doneStep})
		if len(diff2.Events) != 1 || diff2.Events[0].Type != types.EventTypeToolUpdate {
			t.Fatalf("diff2 events = %#v, want 1 ToolUpdate", diff2.Events)
		}
		tc2 := diff2.Events[0].Data.(types.ToolCall)
		if len(tc2.Content) != 1 || tc2.Content[0].Text != `Task "task-4" is not running.` {
			t.Fatalf("done tool update should contain only result in Content, got %#v", tc2.Content)
		}
		if inputMeta, _ := tc2.Meta["input"].(string); !strings.Contains(inputMeta, `"Action": "kill"`) {
			t.Fatalf("done tool update should keep args in meta.input, got %#v", tc2.Meta)
		}
	})
}

func TestSubagentBackgroundCommandListedWithAttribution(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "ListBackgroundTasks":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tasks": []map[string]any{
					{
						"conversationId": "cid-parent",
						"task": map[string]any{
							"taskId":      "bg-parent",
							"stepIndex":   0,
							"toolName":    "run_command",
							"toolSummary": "Parent dev server",
						},
					},
					{
						"conversationId": "child-1",
						"task": map[string]any{
							"taskId":      "bg-child",
							"stepIndex":   0,
							"toolName":    "run_command",
							"toolSummary": "Child background test",
						},
					},
				},
			})
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	var childStep TrajectoryStep
	if err := json.Unmarshal([]byte(`{
		"type": "CORTEX_STEP_TYPE_RUN_COMMAND",
		"status": "CORTEX_STEP_STATUS_RUNNING",
		"metadata": {"toolCall": {"id": "toolu-child-bg", "name": "run_command"}}
	}`), &childStep); err != nil {
		t.Fatalf("unmarshal step: %v", err)
	}
	childTracker := newStepTracker("child-1", 0, subagentAttribution{
		ParentToolUseID: "subagent-child-1",
		TaskID:          "child-1",
		SubagentType:    "general-purpose",
		TaskDescription: "Sleep Worker A",
	})
	s := &session{
		inst:               &serverInstance{client: NewClient(srv.URL, "tok")},
		cascadeID:          "cid-parent",
		tracker:            newStepTracker("cid-parent", 0, subagentAttribution{}),
		pendingAsks:        make(map[string]pendingAskQuestion),
		backgroundDaemons:  make(map[string]bool),
		subagentGenOffsets: make(map[string]int),
		subagentTrackers:   map[string]*stepTracker{"child-1": childTracker},
		subagentSteps:      map[string][]TrajectoryStep{"child-1": {childStep}},
		subagentStepsCount: make(map[string]int),
		activeSubagents:    make(map[string]types.BackgroundTask),
	}
	s.refreshBackgroundTasks(context.Background())

	var childTask *types.BackgroundTask
	for _, task := range s.BackgroundTasks() {
		if task.TaskID == "bg-parent" && (task.ParentToolUseID != "" || task.SubagentTaskID != "") {
			t.Fatalf("parent task unexpectedly attributed: %#v", task)
		}
		if task.TaskID == "bg-child" {
			copy := task
			childTask = &copy
		}
	}
	if childTask == nil {
		t.Fatalf("subagent background task missing: %#v", s.BackgroundTasks())
	}
	if childTask.ToolUseID != "toolu-child-bg" || childTask.TaskType != "run_command" {
		t.Fatalf("task = %#v, want run_command toolu-child-bg", childTask)
	}
	if childTask.ParentToolUseID != "subagent-child-1" || childTask.SubagentTaskID != "child-1" {
		t.Fatalf("attribution = %#v", childTask)
	}
	if childTask.SubagentDescription != "Sleep Worker A" {
		t.Fatalf("SubagentDescription = %q, want Sleep Worker A", childTask.SubagentDescription)
	}
}

func TestSubagentRunningCommandTrackedAsBackgroundTask(t *testing.T) {
	s := &session{}
	attr := subagentAttribution{
		ParentToolUseID: "subagent-child-1",
		TaskID:          "child-1",
		SubagentType:    "general-purpose",
		TaskDescription: "Sleep Worker A",
	}
	changed := s.recordSubagentToolBackgroundEvents(attr, []types.Event{{
		Type: types.EventTypeToolCall,
		Data: types.ToolCall{
			CallID: "toolu-child-1",
			Title:  "Sleep 5",
			Status: "running",
			Kind:   types.ToolKindExecute,
		},
	}})
	if !changed {
		t.Fatal("expected subagent tool call to add a background task")
	}
	s.mu.Lock()
	task, ok := s.subagentToolTasks[subagentToolBackgroundTaskID("toolu-child-1")]
	merged := s.mergeSubagentToolTasksLocked(nil)
	s.mu.Unlock()
	if !ok || len(merged) != 1 {
		t.Fatalf("subagent tool tasks = %#v, want one entry", merged)
	}
	if task.TaskType != "run_command" || task.ToolUseID != "toolu-child-1" || task.Description != "Sleep 5" {
		t.Fatalf("task = %#v", task)
	}
	if task.ParentToolUseID != "subagent-child-1" || task.SubagentTaskID != "child-1" || task.SubagentDescription != "Sleep Worker A" {
		t.Fatalf("attribution = %#v", task)
	}

	changed = s.recordSubagentToolBackgroundEvents(attr, []types.Event{{
		Type: types.EventTypeToolUpdate,
		Data: types.ToolCall{
			CallID: "toolu-child-1",
			Status: "complete",
			Kind:   types.ToolKindExecute,
		},
	}})
	if !changed {
		t.Fatal("expected terminal subagent tool update to clear the background task")
	}
	s.mu.Lock()
	remaining := len(s.subagentToolTasks)
	s.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("subagent tool tasks remaining = %d, want 0", remaining)
	}
}

func TestSubagentToolTaskDedupedAgainstUpstreamChildTask(t *testing.T) {
	s := &session{
		subagentToolTasks: map[string]types.BackgroundTask{
			subagentToolBackgroundTaskID("toolu-child-1"): {
				TaskID:          subagentToolBackgroundTaskID("toolu-child-1"),
				ToolUseID:       "toolu-child-1",
				TaskType:        "run_command",
				Description:     "Sleep 15",
				ParentToolUseID: "subagent-child-1",
				SubagentTaskID:  "child-1",
			},
		},
	}
	raw := []types.BackgroundTask{{
		TaskID:          "upstream-task-1",
		ToolUseID:       "toolu-child-1",
		TaskType:        "run_command",
		Description:     "Sleep 15",
		ParentToolUseID: "subagent-child-1",
		SubagentTaskID:  "child-1",
	}}
	s.mu.Lock()
	merged := s.mergeSubagentToolTasksLocked(append([]types.BackgroundTask(nil), raw...))
	s.mu.Unlock()
	if len(merged) != 1 || merged[0].TaskID != "upstream-task-1" {
		t.Fatalf("merged tasks = %#v, want only upstream child task", merged)
	}
}

func TestResolveStepIndexForTurnOutOfRangeAndInProgress(t *testing.T) {
	completedSteps := []TrajectoryStep{
		{Type: "CORTEX_STEP_TYPE_USER_INPUT", Status: "CORTEX_STEP_STATUS_DONE"},
		{Type: "CORTEX_STEP_TYPE_PLANNER_RESPONSE", Status: "CORTEX_STEP_STATUS_DONE"},
		{Type: "CORTEX_STEP_TYPE_USER_INPUT", Status: "CORTEX_STEP_STATUS_DONE"},
		{Type: "CORTEX_STEP_TYPE_PLANNER_RESPONSE", Status: "CORTEX_STEP_STATUS_RUNNING"},
	}

	// Turn 1 is completed even while turn 2 is running.
	stepIdx, err := resolveStepIndexForTurn(completedSteps, 1)
	if err != nil {
		t.Fatalf("turn 1 err: %v", err)
	}
	if stepIdx != 1 {
		t.Fatalf("turn 1 stepIdx = %d, want 1", stepIdx)
	}

	// Turn 2 is still running and must error with ErrForkPointTurnUnavailable rather than clamping to the tail.
	if _, err := resolveStepIndexForTurn(completedSteps, 2); !errors.Is(err, types.ErrForkPointTurnUnavailable) {
		t.Fatalf("expected ErrForkPointTurnUnavailable for in-progress final turn 2, got %v", err)
	}

	// Turn 3 is out of range and must error with ErrForkPointTurnUnavailable rather than clamping to len(steps)-1.
	if _, err := resolveStepIndexForTurn(completedSteps, 3); !errors.Is(err, types.ErrForkPointTurnUnavailable) {
		t.Fatalf("expected ErrForkPointTurnUnavailable for out-of-range turn 3, got %v", err)
	}

	// Trajectory with no user turns must error rather than clamping.
	noUserSteps := []TrajectoryStep{
		{Type: "CORTEX_STEP_TYPE_PLANNER_RESPONSE", Status: "CORTEX_STEP_STATUS_DONE"},
	}
	if _, err := resolveStepIndexForTurn(noUserSteps, 1); !errors.Is(err, types.ErrForkPointTurnUnavailable) {
		t.Fatalf("expected ErrForkPointTurnUnavailable for trajectory without user turns, got %v", err)
	}

	// A final turn containing a WAITING step (e.g. ask_question / auto-approve) remains forkable.
	waitingSteps := []TrajectoryStep{
		{Type: "CORTEX_STEP_TYPE_USER_INPUT", Status: "CORTEX_STEP_STATUS_DONE"},
		{Type: "CORTEX_STEP_TYPE_PLANNER_RESPONSE", Status: "CORTEX_STEP_STATUS_WAITING"},
	}
	stepIdx, err = resolveStepIndexForTurn(waitingSteps, 1)
	if err != nil {
		t.Fatalf("expected WAITING final turn to be forkable, got err: %v", err)
	}
	if stepIdx != 1 {
		t.Fatalf("waiting final turn stepIdx = %d, want 1", stepIdx)
	}

	// Steered trajectory: extra USER_INPUT splits Turn 1 into native sub-turns 1 and 2.
	// Resolving native turn 2 lands on step 3 (AFTER the steer USER_INPUT and its response).
	steeredSteps := []TrajectoryStep{
		{Type: "CORTEX_STEP_TYPE_USER_INPUT", Status: "CORTEX_STEP_STATUS_DONE"},
		{Type: "CORTEX_STEP_TYPE_PLANNER_RESPONSE", Status: "CORTEX_STEP_STATUS_DONE"},
		{Type: "CORTEX_STEP_TYPE_USER_INPUT", Status: "CORTEX_STEP_STATUS_DONE"},
		{Type: "CORTEX_STEP_TYPE_PLANNER_RESPONSE", Status: "CORTEX_STEP_STATUS_DONE"},
		{Type: "CORTEX_STEP_TYPE_USER_INPUT", Status: "CORTEX_STEP_STATUS_DONE"},
		{Type: "CORTEX_STEP_TYPE_PLANNER_RESPONSE", Status: "CORTEX_STEP_STATUS_DONE"},
	}
	stepIdx, err = resolveStepIndexForTurn(steeredSteps, 2)
	if err != nil {
		t.Fatalf("steered turn 2 err: %v", err)
	}
	if stepIdx != 3 {
		t.Fatalf("steered turn 2 stepIdx = %d, want 3", stepIdx)
	}

	// Once turn 2 completes, resolving turn 2 returns step 3.
	completedSteps[3].Status = "CORTEX_STEP_STATUS_DONE"
	stepIdx, err = resolveStepIndexForTurn(completedSteps, 2)
	if err != nil {
		t.Fatalf("completed turn 2 err: %v", err)
	}
	if stepIdx != 3 {
		t.Fatalf("completed turn 2 stepIdx = %d, want 3", stepIdx)
	}

	// Consecutive USER_INPUT steps with no intervening agent response (or only
	// SYSTEM_MESSAGE / empty cancelled PLANNER_RESPONSE) coalesce into a single
	// completed turn so turn indices match imported native turns.
	var coalescedSteps []TrajectoryStep
	if err := json.Unmarshal([]byte(`[
		{"type":"CORTEX_STEP_TYPE_USER_INPUT","status":"CORTEX_STEP_STATUS_DONE"},
		{"type":"CORTEX_STEP_TYPE_PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_CANCELED","plannerResponse":{"thinking":"aborted"}},
		{"type":"CORTEX_STEP_TYPE_SYSTEM_MESSAGE","status":"CORTEX_STEP_STATUS_DONE"},
		{"type":"CORTEX_STEP_TYPE_USER_INPUT","status":"CORTEX_STEP_STATUS_DONE"},
		{"type":"CORTEX_STEP_TYPE_PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_DONE","plannerResponse":{"response":"turn 1 answer"}},
		{"type":"CORTEX_STEP_TYPE_SYSTEM_MESSAGE","status":"CORTEX_STEP_STATUS_DONE"},
		{"type":"CORTEX_STEP_TYPE_PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_DONE","plannerResponse":{"response":"turn 1 wakeup answer"}},
		{"type":"CORTEX_STEP_TYPE_USER_INPUT","status":"CORTEX_STEP_STATUS_DONE"}
	]`), &coalescedSteps); err != nil {
		t.Fatalf("unmarshal coalescedSteps: %v", err)
	}
	stepIdx, err = resolveStepIndexForTurn(coalescedSteps, 1)
	if err != nil {
		t.Fatalf("coalesced turn 1 err: %v", err)
	}
	if stepIdx != 6 {
		t.Fatalf("coalesced turn 1 stepIdx = %d, want 6", stepIdx)
	}
	if _, err := resolveStepIndexForTurn(coalescedSteps, 2); !errors.Is(err, types.ErrForkPointTurnUnavailable) {
		t.Fatalf("expected ErrForkPointTurnUnavailable for trailing unanswered USER_INPUT turn 2, got %v", err)
	}
}

func TestStartSideQuestionCascadePayloads(t *testing.T) {
	var payloads []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("decode StartCascade body: %v", err)
		}
		payloads = append(payloads, body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"cascadeId":"side-cid-1"}`))
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "tok")
	if cid, err := client.StartSideQuestionCascade(context.Background(), "parent-1", nil); err != nil || cid != "side-cid-1" {
		t.Fatalf("StartSideQuestionCascade(tip) = (%q, %v), want (side-cid-1, nil)", cid, err)
	}
	step := 5
	if cid, err := client.StartSideQuestionCascade(context.Background(), "parent-1", &step); err != nil || cid != "side-cid-1" {
		t.Fatalf("StartSideQuestionCascade(forkFrom) = (%q, %v), want (side-cid-1, nil)", cid, err)
	}
	if len(payloads) != 2 {
		t.Fatalf("got %d payloads, want 2", len(payloads))
	}

	// 1. Tip side question uses baseTrajectoryIdentifier.cascadeId.
	if payloads[0]["source"] != "CORTEX_TRAJECTORY_SOURCE_CASCADE_CLIENT" ||
		payloads[0]["trajectoryType"] != "CORTEX_TRAJECTORY_TYPE_SIDE_QUESTION" {
		t.Fatalf("unexpected tip payload header: %#v", payloads[0])
	}
	base0, _ := payloads[0]["baseTrajectoryIdentifier"].(map[string]any)
	if base0["cascadeId"] != "parent-1" || base0["forkFrom"] != nil {
		t.Fatalf("unexpected tip baseTrajectoryIdentifier: %#v", base0)
	}

	// 2. Historical anchor uses baseTrajectoryIdentifier.forkFrom.
	if payloads[1]["source"] != "CORTEX_TRAJECTORY_SOURCE_CASCADE_CLIENT" ||
		payloads[1]["trajectoryType"] != "CORTEX_TRAJECTORY_TYPE_SIDE_QUESTION" {
		t.Fatalf("unexpected forkFrom payload header: %#v", payloads[1])
	}
	base1, _ := payloads[1]["baseTrajectoryIdentifier"].(map[string]any)
	forkFrom, _ := base1["forkFrom"].(map[string]any)
	if forkFrom["cascadeId"] != "parent-1" ||
		forkFrom["stepIndex"] != float64(5) ||
		forkFrom["referenceType"] != "CORTEX_TRAJECTORY_REFERENCE_TYPE_FORK" {
		t.Fatalf("unexpected forkFrom payload: %#v", base1)
	}
}

func TestOpenSessionSideQuestionUsesStartCascadeAndSupportsSubagentsAndFallback(t *testing.T) {
	t.Run("latest turn with subagent uses tip StartCascade without ForkConversation", func(t *testing.T) {
		var (
			mu                sync.Mutex
			startPayloads     []map[string]any
			forkCalled        bool
			promotePayload    map[string]any
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			method := strings.TrimPrefix(r.URL.Path, lsServicePath)
			w.Header().Set("Content-Type", "application/json")
			switch method {
			case "GetStatus", "LoadTrajectory":
				_, _ = w.Write([]byte(`{}`))
			case "GetModelConfig", "GetAvailableModels":
				_, _ = w.Write([]byte(`{"models":{"gemini-4-neon-high":{"displayName":"Gemini 4 Neon (High)","model":"MODEL_M1","modelProvider":"GOOGLE","recommended":true}}}`))
			case "ForkConversation":
				var req map[string]any
				_ = json.NewDecoder(r.Body).Decode(&req)
				mu.Lock()
				if req["sourceCascadeId"] == "parent-subagent" {
					forkCalled = true
					mu.Unlock()
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(`{"code":"internal","message":"forking is not supported for conversations that have invoked subagents"}`))
					return
				}
				promotePayload = req
				mu.Unlock()
				_, _ = w.Write([]byte(`{"newCascadeId":"promoted-standalone-1"}`))
			case "StartCascade":
				var req map[string]any
				_ = json.NewDecoder(r.Body).Decode(&req)
				mu.Lock()
				startPayloads = append(startPayloads, req)
				mu.Unlock()
				_, _ = w.Write([]byte(`{"cascadeId":"side-subagent-1"}`))
			case "GetCascadeTrajectory":
				var req struct {
					CascadeID string `json:"cascadeId"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				if req.CascadeID == "parent-subagent" {
					_, _ = w.Write([]byte(`{
						"status": "CASCADE_RUN_STATUS_IDLE",
						"trajectory": {
							"trajectoryId": "traj-parent",
							"cascadeId": "parent-subagent",
							"steps": [
								{"type":"CORTEX_STEP_TYPE_USER_INPUT","status":"CORTEX_STEP_STATUS_DONE"},
								{"type":"CORTEX_STEP_TYPE_INVOKE_SUBAGENT","status":"CORTEX_STEP_STATUS_DONE"},
								{"type":"CORTEX_STEP_TYPE_PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_DONE","plannerResponse":{"response":"parent answer"}}
							],
							"executorMetadatas": [
								{"cascadeConfig":{"plannerConfig":{"modelName":"gemini-4-neon-high"}}}
							]
						}
					}`))
					return
				}
				_, _ = w.Write([]byte(`{
					"status": "CASCADE_RUN_STATUS_IDLE",
					"trajectory": {
						"trajectoryId": "traj-side",
						"cascadeId": "side-subagent-1",
						"trajectoryType": "CORTEX_TRAJECTORY_TYPE_SIDE_QUESTION",
						"steps": [
							{"type":"CORTEX_STEP_TYPE_USER_INPUT","status":"CORTEX_STEP_STATUS_DONE"},
							{"type":"CORTEX_STEP_TYPE_INVOKE_SUBAGENT","status":"CORTEX_STEP_STATUS_DONE"},
							{"type":"CORTEX_STEP_TYPE_PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_DONE","plannerResponse":{"response":"parent answer"}},
							{"type":"CORTEX_STEP_TYPE_SYSTEM_MESSAGE","status":"CORTEX_STEP_STATUS_DONE"}
						]
					}
				}`))
			case "GetCascadeTrajectoryGeneratorMetadata":
				_, _ = w.Write([]byte(`{"generatorMetadata":[{},{}]}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		rt := NewRuntime(context.Background())
		defer rt.CloseAll()
		rt.overrideClientFn = func(string) (*Client, bool) {
			return NewClient(srv.URL, "test-token"), true
		}

		latestStep := 2
		rawSess, err := rt.OpenSession(context.Background(), OpenOptions{
			AgentName:       "antigravity",
			SessionKey:      "btw-sess-1",
			RootPath:        t.TempDir(),
			ForkSessionID:   "parent-subagent",
			ForkAtStepIndex: &latestStep,
			SideQuestion:    true,
			Probe:           true,
		})
		if err != nil {
			t.Fatalf("OpenSession(SideQuestion) failed: %v", err)
		}
		defer rawSess.Close()

		mu.Lock()
		gotFork := forkCalled
		gotPayloads := append([]map[string]any(nil), startPayloads...)
		mu.Unlock()
		if gotFork {
			t.Fatal("ForkConversation must not be called when opening a side question")
		}
		if len(gotPayloads) != 1 {
			t.Fatalf("StartCascade calls = %d, want 1", len(gotPayloads))
		}
		if gotPayloads[0]["trajectoryType"] != "CORTEX_TRAJECTORY_TYPE_SIDE_QUESTION" {
			t.Fatalf("trajectoryType = %v, want CORTEX_TRAJECTORY_TYPE_SIDE_QUESTION", gotPayloads[0]["trajectoryType"])
		}
		baseID, _ := gotPayloads[0]["baseTrajectoryIdentifier"].(map[string]any)
		if baseID["cascadeId"] != "parent-subagent" || baseID["forkFrom"] != nil {
			t.Fatalf("latest turn should use baseTrajectoryIdentifier.cascadeId, got %#v", baseID)
		}

		agSess := rawSess.(*session)
		if agSess.SessionID() != "side-subagent-1" {
			t.Fatalf("SessionID = %q, want side-subagent-1", agSess.SessionID())
		}
		if agSess.tracker.baseStepIdx != 4 {
			t.Fatalf("tracker.baseStepIdx = %d, want 4 (skip inherited steps + boundary)", agSess.tracker.baseStepIdx)
		}
		if len(agSess.lastCascadeConfig) == 0 || !strings.Contains(string(agSess.lastCascadeConfig), "gemini-4-neon-high") {
			t.Fatalf("expected inherited parent cascadeConfig, got %s", string(agSess.lastCascadeConfig))
		}

		// PromoteSideQuestion calls ForkConversation(sideID, -1).
		promotedID, err := agSess.PromoteSideQuestion(context.Background())
		if err != nil {
			t.Fatalf("PromoteSideQuestion err: %v", err)
		}
		if promotedID != "promoted-standalone-1" {
			t.Fatalf("promotedID = %q, want promoted-standalone-1", promotedID)
		}
		mu.Lock()
		gotPromote := promotePayload
		mu.Unlock()
		if gotPromote["sourceCascadeId"] != "side-subagent-1" || gotPromote["forkAtStepIndex"] != float64(-1) {
			t.Fatalf("unexpected promote ForkConversation payload: %#v", gotPromote)
		}
	})

	t.Run("earlier turn uses forkFrom and falls back to parent cascadeId on subagent fork rejection", func(t *testing.T) {
		var (
			mu            sync.Mutex
			startPayloads []map[string]any
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			method := strings.TrimPrefix(r.URL.Path, lsServicePath)
			w.Header().Set("Content-Type", "application/json")
			switch method {
			case "GetStatus", "LoadTrajectory":
				_, _ = w.Write([]byte(`{}`))
			case "GetModelConfig", "GetAvailableModels":
				_, _ = w.Write([]byte(`{"models":{"gemini-4-neon-high":{"displayName":"Gemini 4 Neon (High)","model":"MODEL_M1","modelProvider":"GOOGLE","recommended":true}}}`))
			case "StartCascade":
				var req map[string]any
				_ = json.NewDecoder(r.Body).Decode(&req)
				mu.Lock()
				startPayloads = append(startPayloads, req)
				mu.Unlock()
				if base, ok := req["baseTrajectoryIdentifier"].(map[string]any); ok && base["forkFrom"] != nil {
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(`{"code":"internal","message":"forking is not supported for conversations that have invoked subagents"}`))
					return
				}
				_, _ = w.Write([]byte(`{"cascadeId":"side-fallback-1"}`))
			case "GetCascadeTrajectory":
				var req struct {
					CascadeID string `json:"cascadeId"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				if req.CascadeID == "parent-multi" {
					_, _ = w.Write([]byte(`{
						"status": "CASCADE_RUN_STATUS_IDLE",
						"trajectory": {
							"cascadeId": "parent-multi",
							"steps": [
								{"type":"CORTEX_STEP_TYPE_USER_INPUT","status":"CORTEX_STEP_STATUS_DONE"},
								{"type":"CORTEX_STEP_TYPE_PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_DONE"},
								{"type":"CORTEX_STEP_TYPE_USER_INPUT","status":"CORTEX_STEP_STATUS_DONE"},
								{"type":"CORTEX_STEP_TYPE_PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_DONE"}
							]
						}
					}`))
					return
				}
				_, _ = w.Write([]byte(`{"status":"CASCADE_RUN_STATUS_IDLE","trajectory":{"cascadeId":"side-fallback-1","steps":[]}}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		rt := NewRuntime(context.Background())
		defer rt.CloseAll()
		rt.overrideClientFn = func(string) (*Client, bool) {
			return NewClient(srv.URL, "test-token"), true
		}

		earlierStep := 1
		sess, err := rt.OpenSession(context.Background(), OpenOptions{
			AgentName:       "antigravity",
			SessionKey:      "btw-sess-fallback",
			RootPath:        t.TempDir(),
			ForkSessionID:   "parent-multi",
			ForkAtStepIndex: &earlierStep,
			SideQuestion:    true,
			Probe:           true,
		})
		if err != nil {
			t.Fatalf("OpenSession(SideQuestion fallback) failed: %v", err)
		}
		defer sess.Close()
		if sess.SessionID() != "side-fallback-1" {
			t.Fatalf("SessionID = %q, want side-fallback-1", sess.SessionID())
		}
		mu.Lock()
		gotPayloads := append([]map[string]any(nil), startPayloads...)
		mu.Unlock()
		if len(gotPayloads) != 2 {
			t.Fatalf("StartCascade attempts = %d, want 2 (forkFrom then tip fallback)", len(gotPayloads))
		}
		base0, _ := gotPayloads[0]["baseTrajectoryIdentifier"].(map[string]any)
		fork0, _ := base0["forkFrom"].(map[string]any)
		if fork0["cascadeId"] != "parent-multi" || fork0["stepIndex"] != float64(1) {
			t.Fatalf("first attempt should use forkFrom(step=1), got %#v", base0)
		}
		base1, _ := gotPayloads[1]["baseTrajectoryIdentifier"].(map[string]any)
		if base1["cascadeId"] != "parent-multi" || base1["forkFrom"] != nil {
			t.Fatalf("fallback attempt should use cascadeId only, got %#v", base1)
		}
	})
}

func TestScanExternalSessionsSkipsSideQuestionTrajectories(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetStatus":
			_, _ = w.Write([]byte(`{}`))
		case "GetAllCascadeTrajectories":
			_, _ = w.Write([]byte(`{
				"trajectorySummaries": {
					"normal-1": {
						"summary": "Main task",
						"trajectoryType": "CORTEX_TRAJECTORY_TYPE_CASCADE",
						"lastModifiedTime": "2026-12-29T09:00:00Z"
					},
					"side-top-1": {
						"summary": "Side question top",
						"trajectoryType": "CORTEX_TRAJECTORY_TYPE_SIDE_QUESTION",
						"lastModifiedTime": "2026-12-29T09:01:00Z"
					},
					"side-meta-1": {
						"summary": "Side question meta",
						"trajectoryMetadata": {
							"trajectoryType": "CORTEX_TRAJECTORY_TYPE_SIDE_QUESTION"
						},
						"lastModifiedTime": "2026-12-29T09:02:00Z"
					}
				}
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	rt := NewRuntime(context.Background())
	defer rt.CloseAll()
	rt.overrideClientFn = func(string) (*Client, bool) {
		return NewClient(srv.URL, "test-token"), true
	}

	imp := NewImporter(ImporterOptions{AgentName: "antigravity", Runtime: rt})
	res, err := imp.ListExternalSessions(context.Background(), types.ListExternalSessionsInput{Limit: 10})
	if err != nil {
		t.Fatalf("ListExternalSessions err: %v", err)
	}
	if len(res.Items) != 1 || res.Items[0].AgentSessionID != "normal-1" {
		t.Fatalf("expected only normal-1 (side questions filtered), got %+v", res.Items)
	}
}

func TestAggregateGeneratorMetadataPreservesBreakdownAcrossTrailingTotalsEntry(t *testing.T) {
	entries := []UpstreamGeneratorMetadata{
		func() UpstreamGeneratorMetadata {
			var m UpstreamGeneratorMetadata
			m.ChatModel.ChatStartMetadata = &struct {
				ContextWindowMetadata *struct {
					MaxContextTokens    flexInt64               `json:"maxContextTokens"`
					EstimatedTokensUsed flexInt64               `json:"estimatedTokensUsed"`
					TokenBreakdown      *UpstreamTokenBreakdown `json:"tokenBreakdown,omitempty"`
				} `json:"contextWindowMetadata"`
			}{
				ContextWindowMetadata: &struct {
					MaxContextTokens    flexInt64               `json:"maxContextTokens"`
					EstimatedTokensUsed flexInt64               `json:"estimatedTokensUsed"`
					TokenBreakdown      *UpstreamTokenBreakdown `json:"tokenBreakdown,omitempty"`
				}{
					MaxContextTokens:    512000,
					EstimatedTokensUsed: 497026,
					TokenBreakdown: &UpstreamTokenBreakdown{
						TotalTokens: 497026,
						Groups: []UpstreamTopLevelTokenGroup{
							{Name: "System Prompt", Type: json.RawMessage(`"TOKEN_TYPE_SYSTEM_PROMPT"`), NumTokens: 12000},
							{Name: "Chat Messages", Type: json.RawMessage(`"TOKEN_TYPE_CHAT_MESSAGES"`), NumTokens: 485026, Children: []UpstreamTokenGroup{
								{Name: "step:CORTEX_STEP_TYPE_USER_INPUT", NumTokens: 5000},
								{Name: "step:CORTEX_STEP_TYPE_GENERIC", NumTokens: 480026},
							}},
						},
					},
				},
			}
			return m
		}(),
		func() UpstreamGeneratorMetadata {
			var m UpstreamGeneratorMetadata
			m.ChatModel.ChatStartMetadata = &struct {
				ContextWindowMetadata *struct {
					MaxContextTokens    flexInt64               `json:"maxContextTokens"`
					EstimatedTokensUsed flexInt64               `json:"estimatedTokensUsed"`
					TokenBreakdown      *UpstreamTokenBreakdown `json:"tokenBreakdown,omitempty"`
				} `json:"contextWindowMetadata"`
			}{
				ContextWindowMetadata: &struct {
					MaxContextTokens    flexInt64               `json:"maxContextTokens"`
					EstimatedTokensUsed flexInt64               `json:"estimatedTokensUsed"`
					TokenBreakdown      *UpstreamTokenBreakdown `json:"tokenBreakdown,omitempty"`
				}{
					MaxContextTokens:    512000,
					EstimatedTokensUsed: 498207,
				},
			}
			return m
		}(),
	}

	_, cw := aggregateGeneratorMetadataUsage(entries, nil)
	if cw.TotalTokens != 498207 || cw.ModelContextWindow != 512000 {
		t.Fatalf("unexpected context window totals: %#v", cw)
	}
	if cw.Breakdown == nil || len(cw.Breakdown.Categories) == 0 {
		t.Fatalf("expected Breakdown preserved across trailing totals-only entry, got %#v", cw)
	}

	// Simulate post-reply StreamAgentStateUpdates frame with slightly larger token count.
	postReply := (types.ContextWindow{
		TotalTokens:        499100,
		ModelContextWindow: 512000,
	}).PreserveBreakdownFrom(cw)
	if postReply.Breakdown == nil {
		t.Fatalf("expected Breakdown preserved on post-reply token increment, got %#v", postReply)
	}

	// Simulate compaction drop: breakdown must be cleared.
	compacted := (types.ContextWindow{
		TotalTokens:        92000,
		ModelContextWindow: 512000,
	}).PreserveBreakdownFrom(postReply)
	if compacted.Breakdown != nil {
		t.Fatalf("expected Breakdown cleared on compaction drop, got %#v", compacted)
	}
}

func TestNormalizeAntigravityTokenBreakdownResolvesStepsAndGroupsTools(t *testing.T) {
	steps := []TrajectoryStep{
		{
			Type: "CORTEX_STEP_TYPE_USER_INPUT",
			UserInput: &struct {
				UserResponse string `json:"userResponse,omitempty"`
				Items        []struct {
					Text string `json:"text,omitempty"`
					Item *struct {
						SlashCommand *struct {
							Info *struct {
								Name string `json:"name,omitempty"`
							} `json:"info,omitempty"`
						} `json:"slashCommand,omitempty"`
					} `json:"item,omitempty"`
				} `json:"items,omitempty"`
			}{
				UserResponse: "<USER_REQUEST>\n帮我查下上下文占用\n</USER_REQUEST>",
			},
		},
		{
			Type: "CORTEX_STEP_TYPE_PLANNER_RESPONSE",
			PlannerResponse: &struct {
				Response         string `json:"response"`
				ModifiedResponse string `json:"modifiedResponse,omitempty"`
				Thinking         string `json:"thinking"`
				RawThinking      string `json:"rawThinking,omitempty"`
				ToolCalls        []struct {
					ID            string `json:"id,omitempty"`
					Name          string `json:"name,omitempty"`
					ArgumentsJson string `json:"argumentsJson,omitempty"`
				} `json:"toolCalls,omitempty"`
			}{
				ToolCalls: []struct {
					ID            string `json:"id,omitempty"`
					Name          string `json:"name,omitempty"`
					ArgumentsJson string `json:"argumentsJson,omitempty"`
				}{
					{Name: "read_file", ArgumentsJson: `{"Path":"D:\\mindfs\\server\\session.go"}`},
					{Name: "read_file", ArgumentsJson: `{"Path":"D:\\mindfs\\web\\App.tsx"}`},
				},
			},
		},
		{
			Type: "CORTEX_STEP_TYPE_GENERIC",
			Metadata: struct {
				CreatedAt                string `json:"createdAt"`
				StartedAt                string `json:"startedAt,omitempty"`
				CompletedAt              string `json:"completedAt,omitempty"`
				GeneratorModel           string `json:"generatorModel,omitempty"`
				ToolSummary              string `json:"toolSummary,omitempty"`
				ToolAction               string `json:"toolAction,omitempty"`
				SourceTrajectoryStepInfo *struct {
					StepIndex int `json:"stepIndex"`
				} `json:"sourceTrajectoryStepInfo,omitempty"`
				ToolCall *struct {
					ID            string `json:"id"`
					Name          string `json:"name"`
					ArgumentsJson string `json:"argumentsJson,omitempty"`
				} `json:"toolCall,omitempty"`
			}{
				ToolCall: &struct {
					ID            string `json:"id"`
					Name          string `json:"name"`
					ArgumentsJson string `json:"argumentsJson,omitempty"`
				}{
					Name:          "read_file",
					ArgumentsJson: `{"Path":"D:\\mindfs\\server\\session.go","StartLine":10,"EndLine":90}`,
				},
			},
		},
		{
			Type: "CORTEX_STEP_TYPE_GENERIC",
			Metadata: struct {
				CreatedAt                string `json:"createdAt"`
				StartedAt                string `json:"startedAt,omitempty"`
				CompletedAt              string `json:"completedAt,omitempty"`
				GeneratorModel           string `json:"generatorModel,omitempty"`
				ToolSummary              string `json:"toolSummary,omitempty"`
				ToolAction               string `json:"toolAction,omitempty"`
				SourceTrajectoryStepInfo *struct {
					StepIndex int `json:"stepIndex"`
				} `json:"sourceTrajectoryStepInfo,omitempty"`
				ToolCall *struct {
					ID            string `json:"id"`
					Name          string `json:"name"`
					ArgumentsJson string `json:"argumentsJson,omitempty"`
				} `json:"toolCall,omitempty"`
			}{
				ToolCall: &struct {
					ID            string `json:"id"`
					Name          string `json:"name"`
					ArgumentsJson string `json:"argumentsJson,omitempty"`
				}{
					Name:          "read_file",
					ArgumentsJson: `{"Path":"D:\\mindfs\\web\\App.tsx"}`,
				},
			},
		},
		{
			Type: "CORTEX_STEP_TYPE_GENERIC",
			Metadata: struct {
				CreatedAt                string `json:"createdAt"`
				StartedAt                string `json:"startedAt,omitempty"`
				CompletedAt              string `json:"completedAt,omitempty"`
				GeneratorModel           string `json:"generatorModel,omitempty"`
				ToolSummary              string `json:"toolSummary,omitempty"`
				ToolAction               string `json:"toolAction,omitempty"`
				SourceTrajectoryStepInfo *struct {
					StepIndex int `json:"stepIndex"`
				} `json:"sourceTrajectoryStepInfo,omitempty"`
				ToolCall *struct {
					ID            string `json:"id"`
					Name          string `json:"name"`
					ArgumentsJson string `json:"argumentsJson,omitempty"`
				} `json:"toolCall,omitempty"`
			}{
				ToolSummary: "Run Go unit tests",
				ToolCall: &struct {
					ID            string `json:"id"`
					Name          string `json:"name"`
					ArgumentsJson string `json:"argumentsJson,omitempty"`
				}{
					Name: "run_command",
				},
			},
		},
		{
			Type: "CORTEX_STEP_TYPE_PLANNER_RESPONSE",
			PlannerResponse: &struct {
				Response         string `json:"response"`
				ModifiedResponse string `json:"modifiedResponse,omitempty"`
				Thinking         string `json:"thinking"`
				RawThinking      string `json:"rawThinking,omitempty"`
				ToolCalls        []struct {
					ID            string `json:"id,omitempty"`
					Name          string `json:"name,omitempty"`
					ArgumentsJson string `json:"argumentsJson,omitempty"`
				} `json:"toolCalls,omitempty"`
			}{
				Response: "已定位问题并修复完成。",
			},
		},
	}

	tb := &UpstreamTokenBreakdown{
		TotalTokens: 15000,
		Groups: []UpstreamTopLevelTokenGroup{
			{
				Name:      "Chat Messages",
				Type:      json.RawMessage(`"TOKEN_TYPE_CHAT_MESSAGES"`),
				NumTokens: 15000,
				Children: []UpstreamTokenGroup{
					{Name: "0: USER_INPUT", NumTokens: 300},
					{Name: "1: PLANNER_RESPONSE", NumTokens: 1200},
					{Name: "2: GENERIC", NumTokens: 6000},
					{Name: "3: GENERIC", NumTokens: 4000},
					{Name: "4: GENERIC", NumTokens: 2500},
					{Name: "5: PLANNER_RESPONSE", NumTokens: 1000},
				},
			},
		},
	}

	bd := normalizeAntigravityTokenBreakdown(tb, 15000, 512000, steps)
	if bd == nil {
		t.Fatal("expected non-nil breakdown")
	}
	byKey := map[string]types.ContextBreakdownCategory{}
	for _, cat := range bd.Categories {
		byKey[cat.Key] = cat
	}

	if len(byKey["user_messages"].Items) != 1 || byKey["user_messages"].Items[0].Name != "帮我查下上下文占用" {
		t.Fatalf("unexpected user_messages items: %#v", byKey["user_messages"].Items)
	}

	// Assistant messages should be split into Tool calls (1200) and Assistant text (1000).
	asstItems := byKey["assistant_messages"].Items
	if len(asstItems) != 2 || asstItems[0].Name != "Tool calls" || asstItems[0].Tokens != 1200 || asstItems[1].Name != "Assistant text" || asstItems[1].Tokens != 1000 {
		t.Fatalf("unexpected assistant_messages items: %#v", asstItems)
	}
	if !strings.Contains(asstItems[0].Detail, "read_file ×2") {
		t.Fatalf("expected tool call summary in detail, got %#v", asstItems[0])
	}
	if !strings.Contains(asstItems[1].Detail, "已定位问题并修复完成") {
		t.Fatalf("expected reply snippet in detail, got %#v", asstItems[1])
	}

	// Tool results should be grouped into read_file (10000, 2 calls with file sub-items) and run_command (2500).
	toolItems := byKey["tool_results"].Items
	if len(toolItems) != 2 || toolItems[0].Name != "read_file" || toolItems[0].Tokens != 10000 || toolItems[1].Name != "run_command" || toolItems[1].Tokens != 2500 {
		t.Fatalf("unexpected tool_results items: %#v", toolItems)
	}
	if toolItems[0].Detail != "2 calls" || len(toolItems[0].Items) != 2 || toolItems[0].Items[0].Name != "session.go:10-90" || toolItems[0].Items[1].Name != "App.tsx" {
		t.Fatalf("unexpected read_file sub-items: %#v", toolItems[0])
	}
	if !strings.Contains(toolItems[1].Detail, "Run Go unit tests") {
		t.Fatalf("expected run_command summary in detail, got %#v", toolItems[1])
	}
}
