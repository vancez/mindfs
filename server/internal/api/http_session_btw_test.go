package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"
	"mindfs/server/internal/agent"
	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

type apiMockBTWImporter struct {
	agentName string
	resolveFn func(ctx context.Context, in agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error)
}

func (m *apiMockBTWImporter) AgentName() string { return m.agentName }

func (m *apiMockBTWImporter) ListExternalSessions(context.Context, agenttypes.ListExternalSessionsInput) (agenttypes.ListExternalSessionsResult, error) {
	return agenttypes.ListExternalSessionsResult{}, nil
}

func (m *apiMockBTWImporter) ImportExternalSession(context.Context, agenttypes.ImportExternalSessionInput) (agenttypes.ImportedExternalSession, error) {
	return agenttypes.ImportedExternalSession{}, nil
}

func (m *apiMockBTWImporter) ResolveForkPointByAgentTurnIndex(ctx context.Context, in agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error) {
	if m.resolveFn != nil {
		return m.resolveFn(ctx, in)
	}
	return agenttypes.ResolveForkPointOutput{}, errors.New("resolveFn not set")
}

type apiMockBTWSession struct {
	sessionID string
	model     string
	mu        sync.Mutex
	onUpdate  func(agenttypes.Event)
	sendFn    func(ctx context.Context, content string, emit func(agenttypes.Event)) error
}

func (s *apiMockBTWSession) SendMessage(ctx context.Context, content string) error {
	emit := func(ev agenttypes.Event) {
		s.mu.Lock()
		cb := s.onUpdate
		s.mu.Unlock()
		if cb != nil {
			cb(ev)
		}
	}
	if s.sendFn != nil {
		return s.sendFn(ctx, content, emit)
	}
	emit(agenttypes.Event{Type: agenttypes.EventTypeMessageChunk, Data: agenttypes.MessageChunk{Content: "btw reply"}})
	emit(agenttypes.Event{Type: agenttypes.EventTypeMessageDone, Data: agenttypes.MessageDone{}})
	return nil
}
func (s *apiMockBTWSession) AnswerQuestion(context.Context, agenttypes.AskUserAnswer) error {
	return nil
}
func (s *apiMockBTWSession) CurrentModel() string                   { return s.model }
func (s *apiMockBTWSession) SetModel(context.Context, string) error { return nil }
func (s *apiMockBTWSession) ListModels(context.Context) (agenttypes.ModelList, error) {
	return agenttypes.ModelList{}, nil
}
func (s *apiMockBTWSession) SetMode(context.Context, string) error   { return nil }
func (s *apiMockBTWSession) SetPlanMode(context.Context, bool) error { return nil }
func (s *apiMockBTWSession) ListModes(context.Context) (agenttypes.ModeList, error) {
	return agenttypes.ModeList{}, nil
}
func (s *apiMockBTWSession) ListCommands(context.Context) (agenttypes.CommandList, error) {
	return agenttypes.CommandList{}, nil
}
func (s *apiMockBTWSession) CancelCurrentTurn() error { return nil }
func (s *apiMockBTWSession) OnUpdate(cb func(agenttypes.Event)) {
	s.mu.Lock()
	s.onUpdate = cb
	s.mu.Unlock()
}
func (s *apiMockBTWSession) SessionID() string { return s.sessionID }
func (s *apiMockBTWSession) ContextWindow(context.Context) (agenttypes.ContextWindow, error) {
	return agenttypes.ContextWindow{}, nil
}
func (s *apiMockBTWSession) Close() error { return nil }

func newBTWHTTPTestApp(t *testing.T, agents []agent.Definition) (*AppContext, fs.RootInfo, *session.Manager, *agent.Pool) {
	t.Helper()
	registry := fs.NewRegistry(filepath.Join(t.TempDir(), "registry.json"))
	root, err := registry.Upsert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pool := agent.NewPool(agent.Config{Agents: agents})
	t.Cleanup(pool.CloseAll)
	app := &AppContext{
		Dirs:              registry,
		Agents:            pool,
		externalImporters: make(map[string]agenttypes.ExternalSessionImporter),
	}
	manager, err := app.GetSessionManager(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	return app, root, manager, pool
}

func withChiKeyParam(req *http.Request, key string) *http.Request {
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("key", key)
	return req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
}

func TestHTTPBTWEndToEndListQADetachAndBusyConflicts(t *testing.T) {
	app, root, manager, pool := newBTWHTTPTestApp(t, []agent.Definition{
		{Name: "claude", Protocol: agent.ProtocolClaudeSDK},
		{Name: "gemini", Protocol: agent.ProtocolACP},
	})
	ctx := context.Background()
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Model: "claude-sonnet-4-6", Name: "Parent"})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.AddExchangeForAgent(ctx, parent, "user", "main q", "claude", "default", "high", ""); err != nil {
		t.Fatal(err)
	}
	if err := manager.AddExchangeForAgent(ctx, parent, "agent", "main a", "claude", "default", "high", ""); err != nil {
		t.Fatal(err)
	}
	if err := manager.UpdateAgentState(ctx, parent, "claude", 2, "claude-parent-id"); err != nil {
		t.Fatal(err)
	}

	btwStarted := make(chan struct{})
	releaseBTW := make(chan struct{})
	pool.SetOpenSessionOverride(func(_ context.Context, _ agent.Protocol, _ agent.Definition, in agenttypes.OpenSessionInput) (agenttypes.Session, error) {
		return &apiMockBTWSession{
			sessionID: "claude-btw-id",
			model:     in.Model,
			sendFn: func(ctx context.Context, _ string, emit func(agenttypes.Event)) error {
				close(btwStarted)
				select {
				case <-releaseBTW:
				case <-ctx.Done():
					return ctx.Err()
				}
				emit(agenttypes.Event{Type: agenttypes.EventTypeMessageChunk, Data: agenttypes.MessageChunk{Content: "short answer"}})
				emit(agenttypes.Event{Type: agenttypes.EventTypeMessageDone, Data: agenttypes.MessageDone{}})
				return nil
			},
		}, nil
	})
	app.externalImporters["claude"] = &apiMockBTWImporter{
		agentName: "claude",
		resolveFn: func(_ context.Context, in agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error) {
			return agenttypes.ResolveForkPointOutput{
				Kind:              agenttypes.ForkPointClaudeMessageUUID,
				AgentSessionID:    in.AgentSessionID,
				ClaudeMessageUUID: "msg-1",
			}, nil
		},
	}

	handler := &HTTPHandler{AppContext: app}

	// 1. Create /btw via HTTP.
	createBody, _ := json.Marshal(map[string]any{
		"root_id":     root.ID,
		"session_key": parent.Key,
		"question":    "What is the timeout?",
		"quote":       "timeout = 30s",
	})
	rec := httptest.NewRecorder()
	handler.handleSessionBTWCreate(rec, httptest.NewRequest(http.MethodPost, "/api/sessions/btw", strings.NewReader(string(createBody))))
	if rec.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", rec.Code, rec.Body.String())
	}
	var createdResp struct {
		SessionKey string `json:"session_key"`
		RequestID  string `json:"request_id"`
		Anchor     struct {
			Seq            int    `json:"seq"`
			AgentTurnIndex int    `json:"agent_turn_index"`
			Quote          string `json:"quote"`
		} `json:"anchor"`
		Session map[string]any `json:"session"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &createdResp); err != nil {
		t.Fatal(err)
	}
	if createdResp.SessionKey == "" || createdResp.RequestID == "" {
		t.Fatalf("missing session_key/request_id: %s", rec.Body.String())
	}
	if createdResp.Anchor.Seq != 2 || createdResp.Anchor.AgentTurnIndex != 1 || createdResp.Anchor.Quote != "timeout = 30s" {
		t.Fatalf("unexpected anchor: %+v", createdResp.Anchor)
	}
	if createdResp.Session["source_type"] != "btw" || createdResp.Session["parent_session_key"] != parent.Key {
		t.Fatalf("unexpected session metadata: %+v", createdResp.Session)
	}

	select {
	case <-btwStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("btw background turn did not start")
	}

	// 2. While generating: merge-read and detach must return 409 Conflict.
	mergeBusyRec := httptest.NewRecorder()
	mergeBusyReq := withChiKeyParam(httptest.NewRequest(http.MethodGet, "/api/sessions/"+createdResp.SessionKey+"/btw/qa?root="+root.ID+"&for_merge=1", nil), createdResp.SessionKey)
	handler.handleSessionBTWQA(mergeBusyRec, mergeBusyReq)
	if mergeBusyRec.Code != http.StatusConflict {
		close(releaseBTW)
		t.Fatalf("expected 409 for busy merge QA, got %d: %s", mergeBusyRec.Code, mergeBusyRec.Body.String())
	}

	detachBusyRec := httptest.NewRecorder()
	detachBusyReq := withChiKeyParam(httptest.NewRequest(http.MethodPost, "/api/sessions/"+createdResp.SessionKey+"/detach?root="+root.ID, nil), createdResp.SessionKey)
	handler.handleSessionDetach(detachBusyRec, detachBusyReq)
	if detachBusyRec.Code != http.StatusConflict {
		close(releaseBTW)
		t.Fatalf("expected 409 for busy detach, got %d: %s", detachBusyRec.Code, detachBusyRec.Body.String())
	}

	// Release btw turn and wait for completion.
	close(releaseBTW)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !app.GetSessionStreamHub().SessionPending(createdResp.SessionKey) && !usecase.SessionTurnActive(root.ID, createdResp.SessionKey) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if app.GetSessionStreamHub().SessionPending(createdResp.SessionKey) {
		t.Fatal("btw session still pending after release")
	}

	// 3. List via /api/sessions/children?source_type=btw and /api/sessions/{key}/btw.
	childrenRec := httptest.NewRecorder()
	handler.handleSessionChildren(childrenRec, httptest.NewRequest(http.MethodGet, "/api/sessions/children?root="+root.ID+"&parent_session_key="+parent.Key+"&source_type=btw", nil))
	if childrenRec.Code != http.StatusOK {
		t.Fatalf("children status=%d body=%s", childrenRec.Code, childrenRec.Body.String())
	}
	var children []map[string]any
	if err := json.Unmarshal(childrenRec.Body.Bytes(), &children); err != nil {
		t.Fatal(err)
	}
	if len(children) != 1 || children[0]["key"] != createdResp.SessionKey || children[0]["source_type"] != "btw" {
		t.Fatalf("unexpected children response: %s", childrenRec.Body.String())
	}

	listRec := httptest.NewRecorder()
	listReq := withChiKeyParam(httptest.NewRequest(http.MethodGet, "/api/sessions/"+parent.Key+"/btw?root="+root.ID, nil), parent.Key)
	handler.handleSessionBTWList(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("list btw status=%d body=%s", listRec.Code, listRec.Body.String())
	}
	var listResp struct {
		Items []struct {
			LastQuestion  string `json:"last_question"`
			LastAnswer    string `json:"last_answer"`
			ExchangeCount int    `json:"exchange_count"`
		} `json:"items"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Items) != 1 || listResp.Items[0].LastQuestion != "What is the timeout?" || listResp.Items[0].LastAnswer != "short answer" || listResp.Items[0].ExchangeCount != 2 {
		t.Fatalf("unexpected list btw items: %+v", listResp.Items)
	}

	// 4. Read QA for merge after completion.
	qaRec := httptest.NewRecorder()
	qaReq := withChiKeyParam(httptest.NewRequest(http.MethodGet, "/api/sessions/"+createdResp.SessionKey+"/btw/qa?root="+root.ID+"&for_merge=1", nil), createdResp.SessionKey)
	handler.handleSessionBTWQA(qaRec, qaReq)
	if qaRec.Code != http.StatusOK {
		t.Fatalf("qa status=%d body=%s", qaRec.Code, qaRec.Body.String())
	}
	var qaResp struct {
		MergeText string                    `json:"merge_text"`
		Pairs     []usecase.BTWExchangePair `json:"pairs"`
	}
	if err := json.Unmarshal(qaRec.Body.Bytes(), &qaResp); err != nil {
		t.Fatal(err)
	}
	if len(qaResp.Pairs) != 1 || !strings.Contains(qaResp.MergeText, "short answer") {
		t.Fatalf("unexpected qa response: %+v", qaResp)
	}

	// 5. Detach after completion succeeds.
	detachRec := httptest.NewRecorder()
	detachReq := withChiKeyParam(httptest.NewRequest(http.MethodPost, "/api/sessions/"+createdResp.SessionKey+"/detach?root="+root.ID, nil), createdResp.SessionKey)
	handler.handleSessionDetach(detachRec, detachReq)
	if detachRec.Code != http.StatusOK {
		t.Fatalf("detach status=%d body=%s", detachRec.Code, detachRec.Body.String())
	}
	var detached map[string]any
	if err := json.Unmarshal(detachRec.Body.Bytes(), &detached); err != nil {
		t.Fatal(err)
	}
	if detached["parent_session_key"] != "" || detached["source_type"] != usecase.SessionSourceTypeBTWDetached {
		t.Fatalf("unexpected detached payload (want source_type=%s): %+v", usecase.SessionSourceTypeBTWDetached, detached)
	}

	// 6. ACP parent returns 501 Not Implemented with btw_unsupported code.
	acpParent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "gemini", Name: "ACP"})
	if err != nil {
		t.Fatal(err)
	}
	_ = manager.AddExchangeForAgent(ctx, acpParent, "user", "hi", "gemini", "", "", "")
	_ = manager.AddExchangeForAgent(ctx, acpParent, "agent", "hello", "gemini", "", "", "")
	_ = manager.UpdateAgentState(ctx, acpParent, "gemini", 2, "acp-1")

	acpBody, _ := json.Marshal(map[string]any{
		"root_id":     root.ID,
		"session_key": acpParent.Key,
		"question":    "side question",
	})
	acpRec := httptest.NewRecorder()
	handler.handleSessionBTWCreate(acpRec, httptest.NewRequest(http.MethodPost, "/api/sessions/btw", strings.NewReader(string(acpBody))))
	if acpRec.Code != http.StatusNotImplemented {
		t.Fatalf("expected 501 for ACP btw, got %d: %s", acpRec.Code, acpRec.Body.String())
	}
	var acpErr map[string]any
	if err := json.Unmarshal(acpRec.Body.Bytes(), &acpErr); err != nil {
		t.Fatal(err)
	}
	if acpErr["code"] != "btw_unsupported" {
		t.Fatalf("expected code btw_unsupported, got %+v", acpErr)
	}
}

func TestWSBTWCreateStreamsReplyAndHandlesACPUnsupported(t *testing.T) {
	app, root, manager, pool := newBTWHTTPTestApp(t, []agent.Definition{
		{Name: "antigravity", Protocol: agent.ProtocolAntigravityRPC},
		{Name: "gemini", Protocol: agent.ProtocolACP},
	})
	ctx := context.Background()
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "antigravity", Model: "gemini-3-pro", Name: "AG Parent"})
	if err != nil {
		t.Fatal(err)
	}
	_ = manager.AddExchangeForAgent(ctx, parent, "user", "q1", "antigravity", "planning", "high", "")
	_ = manager.AddExchangeForAgent(ctx, parent, "agent", "a1", "antigravity", "planning", "high", "")
	_ = manager.UpdateAgentState(ctx, parent, "antigravity", 2, "ag-cascade-1")

	pool.SetOpenSessionOverride(func(_ context.Context, _ agent.Protocol, _ agent.Definition, in agenttypes.OpenSessionInput) (agenttypes.Session, error) {
		return &apiMockBTWSession{sessionID: "ag-cascade-btw", model: in.Model}, nil
	})
	app.externalImporters["antigravity"] = &apiMockBTWImporter{
		agentName: "antigravity",
		resolveFn: func(_ context.Context, in agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error) {
			return agenttypes.ResolveForkPointOutput{
				Kind:                 agenttypes.ForkPointAntigravityStep,
				AgentSessionID:       in.AgentSessionID,
				AntigravityStepIndex: 5,
			}, nil
		},
	}

	wsHandler := &WSHandler{AppContext: app}
	srv := httptest.NewServer(wsHandler)
	defer srv.Close()

	dialURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?client_id=btw-client-1"
	conn, _, err := websocket.DefaultDialer.Dial(dialURL, nil)
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	defer conn.Close()

	if err := conn.WriteJSON(WSRequest{
		ID:   "req-btw-1",
		Type: "session.btw.create",
		Payload: map[string]any{
			"root_id":     root.ID,
			"session_key": parent.Key,
			"question":    "Quick check over WS?",
		},
	}); err != nil {
		t.Fatal(err)
	}

	var (
		childKey   string
		gotCreated bool
		gotStream  bool
		gotDone    bool
	)
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	for !(gotCreated && gotStream && gotDone) {
		var resp WSResponse
		if err := conn.ReadJSON(&resp); err != nil {
			t.Fatalf("read ws (created=%v stream=%v done=%v): %v", gotCreated, gotStream, gotDone, err)
		}
		switch resp.Type {
		case "session.btw.created":
			if resp.ID != "req-btw-1" {
				t.Fatalf("unexpected id: %q", resp.ID)
			}
			childKey, _ = resp.Payload["session_key"].(string)
			gotCreated = childKey != ""
		case "session.stream":
			if key, _ := resp.Payload["session_key"].(string); key != "" && (childKey == "" || key == childKey) {
				gotStream = true
			}
		case "session.done":
			if key, _ := resp.Payload["session_key"].(string); key != "" && (childKey == "" || key == childKey) {
				gotDone = true
			}
		case "session.error":
			t.Fatalf("unexpected ws error: %+v", resp.Error)
		}
	}

	// ACP parent over WS must return btw_unsupported error code.
	acpParent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "gemini", Name: "ACP WS"})
	if err != nil {
		t.Fatal(err)
	}
	_ = manager.AddExchangeForAgent(ctx, acpParent, "user", "hi", "gemini", "", "", "")
	_ = manager.AddExchangeForAgent(ctx, acpParent, "agent", "hey", "gemini", "", "", "")
	_ = manager.UpdateAgentState(ctx, acpParent, "gemini", 2, "acp-ws-1")

	if err := conn.WriteJSON(WSRequest{
		ID:   "req-btw-acp",
		Type: "session.btw.create",
		Payload: map[string]any{
			"root_id":     root.ID,
			"session_key": acpParent.Key,
			"question":    "should fail",
		},
	}); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		var resp WSResponse
		if err := conn.ReadJSON(&resp); err != nil {
			t.Fatalf("read acp error: %v", err)
		}
		if resp.ID != "req-btw-acp" {
			continue
		}
		if resp.Type != "session.error" || resp.Error == nil || resp.Error.Code != "btw_unsupported" {
			t.Fatalf("expected btw_unsupported ws error, got %+v", resp)
		}
		break
	}
}

func TestWSBTWCreateDuplicateRequestReplaysAndTopLevelSelection(t *testing.T) {
	app, root, manager, pool := newBTWHTTPTestApp(t, []agent.Definition{
		{Name: "claude", Protocol: agent.ProtocolClaudeSDK},
	})
	ctx := context.Background()
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Model: "claude-sonnet-4-6", Name: "WS Parent"})
	if err != nil {
		t.Fatal(err)
	}
	_ = manager.AddExchangeForAgent(ctx, parent, "user", "q1", "claude", "", "", "")
	_ = manager.AddExchangeForAgent(ctx, parent, "agent", "a1", "claude", "", "", "")
	_ = manager.UpdateAgentState(ctx, parent, "claude", 2, "claude-ws-1")

	var createCount int
	var mu sync.Mutex
	pool.SetOpenSessionOverride(func(_ context.Context, _ agent.Protocol, _ agent.Definition, in agenttypes.OpenSessionInput) (agenttypes.Session, error) {
		mu.Lock()
		createCount++
		mu.Unlock()
		return &apiMockBTWSession{sessionID: "claude-ws-btw-1", model: in.Model}, nil
	})
	app.externalImporters["claude"] = &apiMockBTWImporter{
		agentName: "claude",
		resolveFn: func(_ context.Context, in agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error) {
			return agenttypes.ResolveForkPointOutput{
				Kind:              agenttypes.ForkPointClaudeMessageUUID,
				AgentSessionID:    in.AgentSessionID,
				ClaudeMessageUUID: "uuid-ws-1",
			}, nil
		},
	}

	wsHandler := &WSHandler{AppContext: app}
	srv := httptest.NewServer(wsHandler)
	defer srv.Close()

	dialURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?client_id=btw-dup-client"
	conn, _, err := websocket.DefaultDialer.Dial(dialURL, nil)
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	defer conn.Close()

	reqPayload := map[string]any{
		"root_id":     root.ID,
		"session_key": parent.Key,
		"question":    "Explain selected lines?",
		"selection": map[string]any{
			"file_path":  "server/main.go",
			"start_line": 10,
			"end_line":   20,
			"text":       "func main() {}",
		},
	}

	// First request with top-level selection.
	if err := conn.WriteJSON(WSRequest{
		ID:      "req-btw-dup-1",
		Type:    "session.btw.create",
		Payload: reqPayload,
	}); err != nil {
		t.Fatal(err)
	}

	var firstChildKey string
	var gotDone bool
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	for firstChildKey == "" || !gotDone {
		var resp WSResponse
		if err := conn.ReadJSON(&resp); err != nil {
			t.Fatalf("read ws first: %v", err)
		}
		switch resp.Type {
		case "session.btw.created":
			if resp.ID == "req-btw-dup-1" {
				firstChildKey, _ = resp.Payload["session_key"].(string)
			}
		case "session.done":
			if key, _ := resp.Payload["session_key"].(string); key != "" && (firstChildKey == "" || key == firstChildKey) {
				gotDone = true
			}
		case "session.error":
			t.Fatalf("unexpected ws error: %+v", resp.Error)
		}
	}

	// Verify top-level selection was persisted on the btw child's first user exchange.
	child, err := manager.GetSnapshot(ctx, firstChildKey, 0)
	if err != nil {
		t.Fatalf("get btw child: %v", err)
	}
	if len(child.Exchanges) < 1 || child.Exchanges[0].Selection == nil {
		t.Fatalf("expected top-level selection persisted on first user exchange, got %+v", child.Exchanges)
	}
	sel := child.Exchanges[0].Selection
	if sel.FilePath != "server/main.go" || sel.StartLine != 10 || sel.EndLine != 20 || sel.Text != "func main() {}" {
		t.Fatalf("unexpected persisted selection: %+v", sel)
	}

	// Duplicate WS session.btw.create with same request ID must replay session.btw.created
	// with the original session_key (NOT session.accepted, NOT creating a second session).
	if err := conn.WriteJSON(WSRequest{
		ID:      "req-btw-dup-1",
		Type:    "session.btw.create",
		Payload: reqPayload,
	}); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		var resp WSResponse
		if err := conn.ReadJSON(&resp); err != nil {
			t.Fatalf("read ws duplicate reply: %v", err)
		}
		if resp.ID != "req-btw-dup-1" {
			continue
		}
		if resp.Type != "session.btw.created" {
			t.Fatalf("expected replayed session.btw.created for duplicate request, got type=%q resp=%+v", resp.Type, resp)
		}
		if gotKey, _ := resp.Payload["session_key"].(string); gotKey != firstChildKey {
			t.Fatalf("replayed session_key = %q, want %q", gotKey, firstChildKey)
		}
		break
	}

	mu.Lock()
	totalCreated := createCount
	mu.Unlock()
	if totalCreated != 1 {
		t.Fatalf("expected 1 forked session created across duplicate requests, got %d", totalCreated)
	}
}

func TestSessionDisplaySettingsPreservesZeroExchangeBTWDetached(t *testing.T) {
	s := &session.Session{
		Key:    "btw-detached-zero",
		Type:   session.TypeChat,
		Source: `{"type":"btw_detached","session_key":"parent-1","mode":"planning","effort":"high","fast_service":"fast"}`,
	}
	mode, effort, fastService := sessionDisplaySettings(s)
	if mode != "planning" || effort != "high" || fastService != "fast" {
		t.Fatalf("sessionDisplaySettings(btw_detached) = (%q,%q,%q), want (planning,high,fast)", mode, effort, fastService)
	}
}
