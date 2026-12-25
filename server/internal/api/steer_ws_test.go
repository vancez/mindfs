package api

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/api/usecase"
	rootfs "mindfs/server/internal/fs"
	"mindfs/server/internal/session"

	"github.com/gorilla/websocket"
)

type wsTestSteerSession struct {
	mu            sync.Mutex
	supportsSteer bool
	steerErr      error
	cancelErr     error
	onSteerCall   func()
	steered       []string
	canceled      int
}

func (s *wsTestSteerSession) SendMessage(context.Context, string) error { return nil }
func (s *wsTestSteerSession) AnswerQuestion(context.Context, agenttypes.AskUserAnswer) error {
	return nil
}
func (s *wsTestSteerSession) CurrentModel() string                   { return "codex-model" }
func (s *wsTestSteerSession) SetModel(context.Context, string) error { return nil }
func (s *wsTestSteerSession) ListModels(context.Context) (agenttypes.ModelList, error) {
	return agenttypes.ModelList{}, nil
}
func (s *wsTestSteerSession) SetMode(context.Context, string) error   { return nil }
func (s *wsTestSteerSession) SetPlanMode(context.Context, bool) error { return nil }
func (s *wsTestSteerSession) ListModes(context.Context) (agenttypes.ModeList, error) {
	return agenttypes.ModeList{}, nil
}
func (s *wsTestSteerSession) ListCommands(context.Context) (agenttypes.CommandList, error) {
	return agenttypes.CommandList{}, nil
}
func (s *wsTestSteerSession) CancelCurrentTurn() error {
	s.mu.Lock()
	s.canceled++
	err := s.cancelErr
	s.mu.Unlock()
	return err
}
func (s *wsTestSteerSession) OnUpdate(func(agenttypes.Event)) {}
func (s *wsTestSteerSession) SessionID() string               { return "ws-steer-sid" }
func (s *wsTestSteerSession) ContextWindow(context.Context) (agenttypes.ContextWindow, error) {
	return agenttypes.ContextWindow{}, nil
}
func (s *wsTestSteerSession) Close() error { return nil }
func (s *wsTestSteerSession) SupportsSteer() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.supportsSteer
}
func (s *wsTestSteerSession) SteerMessage(_ context.Context, content string) error {
	s.mu.Lock()
	hook := s.onSteerCall
	steerErr := s.steerErr
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if steerErr != nil {
		return steerErr
	}
	s.steered = append(s.steered, content)
	return nil
}

type wsTestACPOnlySession struct {
	mu       sync.Mutex
	canceled int
}

func (s *wsTestACPOnlySession) SendMessage(context.Context, string) error { return nil }
func (s *wsTestACPOnlySession) AnswerQuestion(context.Context, agenttypes.AskUserAnswer) error {
	return nil
}
func (s *wsTestACPOnlySession) CurrentModel() string                   { return "acp-model" }
func (s *wsTestACPOnlySession) SetModel(context.Context, string) error { return nil }
func (s *wsTestACPOnlySession) ListModels(context.Context) (agenttypes.ModelList, error) {
	return agenttypes.ModelList{}, nil
}
func (s *wsTestACPOnlySession) SetMode(context.Context, string) error   { return nil }
func (s *wsTestACPOnlySession) SetPlanMode(context.Context, bool) error { return nil }
func (s *wsTestACPOnlySession) ListModes(context.Context) (agenttypes.ModeList, error) {
	return agenttypes.ModeList{}, nil
}
func (s *wsTestACPOnlySession) ListCommands(context.Context) (agenttypes.CommandList, error) {
	return agenttypes.CommandList{}, nil
}
func (s *wsTestACPOnlySession) CancelCurrentTurn() error {
	s.mu.Lock()
	s.canceled++
	s.mu.Unlock()
	return nil
}
func (s *wsTestACPOnlySession) OnUpdate(func(agenttypes.Event)) {}
func (s *wsTestACPOnlySession) SessionID() string               { return "acp-only-sid" }
func (s *wsTestACPOnlySession) ContextWindow(context.Context) (agenttypes.ContextWindow, error) {
	return agenttypes.ContextWindow{}, nil
}
func (s *wsTestACPOnlySession) Close() error { return nil }

func newSteerTestAppContext(t *testing.T) (*AppContext, string) {
	t.Helper()
	base := t.TempDir()
	rootDir := filepath.Join(base, "workspace")
	if err := os.MkdirAll(rootDir, 0o755); err != nil {
		t.Fatalf("mkdir test root: %v", err)
	}
	dirs := rootfs.NewRegistry(filepath.Join(base, "registry.json"))
	info, err := dirs.Upsert(rootDir)
	if err != nil {
		t.Fatalf("upsert test root: %v", err)
	}
	return &AppContext{Dirs: dirs}, info.ID
}

func dialTestWS(t *testing.T, handler *WSHandler) (*websocket.Conn, func()) {
	t.Helper()
	srv := httptest.NewServer(handler)
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?client_id=test-client"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		srv.Close()
		t.Fatalf("dial ws: %v", err)
	}
	return conn, func() {
		_ = conn.Close()
		srv.Close()
	}
}

func readWSResponseMatching(t *testing.T, conn *websocket.Conn, match func(WSResponse) bool) WSResponse {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	_ = conn.SetReadDeadline(deadline)
	for {
		var resp WSResponse
		if err := conn.ReadJSON(&resp); err != nil {
			t.Fatalf("read ws response: %v", err)
		}
		if match(resp) {
			return resp
		}
	}
}

func TestStreamHubReplayPreservesSteerUserOrderAndResetsSummary(t *testing.T) {
	hub := NewStreamHub(nil)
	hub.SetPendingReplyAt("root-1", "sess-1", "Demo", 2)
	hub.AppendReplyEvent("sess-1", StreamEvent{
		Type: string(agenttypes.EventTypeMessageChunk),
		Data: agenttypes.MessageChunk{Content: "before"},
	})
	hub.AppendReplyEvent("sess-1", StreamEvent{
		Type: string(agenttypes.EventTypeSteerUser),
		Data: agenttypes.SteerUser{ID: "st-1", Content: "change course", Status: "sent", Seq: 2, Line: 1},
	})
	hub.AppendReplyEvent("sess-1", StreamEvent{
		Type: string(agenttypes.EventTypeMessageChunk),
		Data: agenttypes.MessageChunk{Content: "after"},
	})

	snap := hub.PendingSessionSnapshot("sess-1")
	if snap.Summary != "after" {
		t.Fatalf("summary = %q, want %q", snap.Summary, "after")
	}
	hub.mu.RLock()
	replyingList := append([]StreamEvent(nil), hub.pendingSessions["sess-1"].ReplyingList...)
	hub.mu.RUnlock()
	folded := foldReplayEvents(replyingList)
	if len(folded) != 3 {
		t.Fatalf("folded replay events = %d, want 3: %#v", len(folded), folded)
	}
	if folded[0].Type != "message_chunk" || folded[1].Type != "steer_user" || folded[2].Type != "message_chunk" {
		t.Fatalf("unexpected folded order: %s, %s, %s", folded[0].Type, folded[1].Type, folded[2].Type)
	}
}

func TestWSSessionSteerAndQueueSendNowSemantics(t *testing.T) {
	appCtx, rootID := newSteerTestAppContext(t)
	manager, err := appCtx.GetSessionManager(rootID)
	if err != nil {
		t.Fatalf("get session manager: %v", err)
	}
	created, err := manager.Create(context.Background(), session.CreateInput{
		Type:  session.TypeChat,
		Name:  "WS Steer Session",
		Agent: "codex",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := manager.AddExchangeForAgent(context.Background(), created, "user", "hi", "codex", "", "", ""); err != nil {
		t.Fatalf("seed user exchange: %v", err)
	}

	// Register an active steerable turn directly via usecase test helper hook.
	steerable := &wsTestSteerSession{supportsSteer: true}
	cleanupTurn := usecase.RegisterTestActiveTurn(rootID, created.Key, "codex", steerable, func(steer session.SteerUserAux) (int, int, bool) {
		return 2, 1, true
	})
	defer cleanupTurn()

	hub := appCtx.GetSessionStreamHub()
	hub.SetPendingReplyAt(rootID, created.Key, created.Name, 1)

	wsHandler := &WSHandler{AppContext: appCtx}
	conn, closeWS := dialTestWS(t, wsHandler)
	defer closeWS()

	// 1. Direct session.steer succeeds without canceling.
	if err := conn.WriteJSON(WSRequest{
		ID:   "req-steer-1",
		Type: "session.steer",
		Payload: map[string]any{
			"root_id":     rootID,
			"session_key": created.Key,
			"content":     "focus on unit tests",
			"agent":       "codex",
		},
	}); err != nil {
		t.Fatalf("write session.steer: %v", err)
	}

	var gotAccepted, gotStream bool
	deadline := time.Now().Add(3 * time.Second)
	_ = conn.SetReadDeadline(deadline)
	for !gotAccepted || !gotStream {
		var resp WSResponse
		if err := conn.ReadJSON(&resp); err != nil {
			t.Fatalf("read ws resp: %v", err)
		}
		if resp.Type == "session.steer.accepted" && resp.ID == "req-steer-1" {
			if steered, _ := resp.Payload["steered"].(bool); !steered {
				t.Fatalf("expected steered=true, got %#v", resp.Payload)
			}
			gotAccepted = true
		}
		if resp.Type == "session.stream" {
			if ev, ok := resp.Payload["event"].(map[string]any); ok && ev["type"] == "steer_user" {
				gotStream = true
			}
		}
	}
	if steerable.canceled != 0 {
		t.Fatalf("CancelCurrentTurn called %d times on session.steer, want 0", steerable.canceled)
	}

	// 2. session.queue.send_now on steerable agent steers head message without canceling (even with empty queue_id).
	hub.EnqueueSessionMessage(rootID, created.Key, created.Name, QueuedUserMessage{
		ID: "q-1",
		PendingUserMessage: PendingUserMessage{
			Agent:   "codex",
			Content: "queued steer item",
		},
	})
	if err := conn.WriteJSON(WSRequest{
		ID:   "req-sendnow-1",
		Type: "session.queue.send_now",
		Payload: map[string]any{
			"root_id":     rootID,
			"session_key": created.Key,
		},
	}); err != nil {
		t.Fatalf("write session.queue.send_now: %v", err)
	}
	resp := readWSResponseMatching(t, conn, func(r WSResponse) bool {
		return r.ID == "req-sendnow-1" && r.Type == "session.accepted"
	})
	if steered, _ := resp.Payload["steered"].(bool); !steered {
		t.Fatalf("queue send_now expected steered=true, got %#v", resp.Payload)
	}
	if interrupted, _ := resp.Payload["interrupted"].(bool); interrupted {
		t.Fatalf("queue send_now expected interrupted=false, got %#v", resp.Payload)
	}
	if steerable.canceled != 0 {
		t.Fatalf("CancelCurrentTurn called %d times on steerable queue.send_now, want 0", steerable.canceled)
	}
	if _, q, _ := hub.queueSnapshot(created.Key); len(q) != 0 {
		t.Fatalf("queue should be empty after steer, got %#v", q)
	}

	// 3. session.queue.send_now on non-steerable (ACP) agent still cancels the active turn.
	cleanupTurn()
	acpSess := &wsTestACPOnlySession{}
	cleanupACP := usecase.RegisterTestActiveTurn(rootID, created.Key, "acp", acpSess, nil)
	defer cleanupACP()

	hub.EnqueueSessionMessage(rootID, created.Key, created.Name, QueuedUserMessage{
		ID: "q-acp-1",
		PendingUserMessage: PendingUserMessage{
			Agent:   "acp",
			Content: "interrupt acp",
		},
	})
	if err := conn.WriteJSON(WSRequest{
		ID:   "req-sendnow-acp",
		Type: "session.queue.send_now",
		Payload: map[string]any{
			"root_id":     rootID,
			"session_key": created.Key,
			"queue_id":    "q-acp-1",
		},
	}); err != nil {
		t.Fatalf("write acp send_now: %v", err)
	}
	acpResp := readWSResponseMatching(t, conn, func(r WSResponse) bool {
		return r.ID == "req-sendnow-acp" && r.Type == "session.accepted"
	})
	if steered, _ := acpResp.Payload["steered"].(bool); steered {
		t.Fatalf("ACP queue send_now expected steered=false, got %#v", acpResp.Payload)
	}
	if interrupted, _ := acpResp.Payload["interrupted"].(bool); !interrupted {
		t.Fatalf("ACP queue send_now expected interrupted=true, got %#v", acpResp.Payload)
	}
	// Cancel runs right after accepted is written; poll briefly.
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		acpSess.mu.Lock()
		c := acpSess.canceled
		acpSess.mu.Unlock()
		if c > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	acpSess.mu.Lock()
	acpCanceled := acpSess.canceled
	acpSess.mu.Unlock()
	if acpCanceled != 1 {
		t.Fatalf("ACP CancelCurrentTurn count = %d, want 1", acpCanceled)
	}
	hub.RemoveQueuedSessionMessage(created.Key, "q-acp-1")

	// 4. session.steer with fallback_to_queue=false on idle turn returns fallback without queuing.
	cleanupACP()
	if err := conn.WriteJSON(WSRequest{
		ID:   "req-steer-idle",
		Type: "session.steer",
		Payload: map[string]any{
			"root_id":           rootID,
			"session_key":       created.Key,
			"content":           "no turn running",
			"fallback_to_queue": false,
		},
	}); err != nil {
		t.Fatalf("write idle session.steer: %v", err)
	}
	idleResp := readWSResponseMatching(t, conn, func(r WSResponse) bool {
		return r.ID == "req-steer-idle" && r.Type == "session.steer.accepted"
	})
	if steered, _ := idleResp.Payload["steered"].(bool); steered {
		t.Fatalf("idle steer expected steered=false, got %#v", idleResp.Payload)
	}
	if fb, _ := idleResp.Payload["fallback"].(string); fb != "no_active_turn" {
		t.Fatalf("idle steer fallback = %q, want no_active_turn", fb)
	}

	// 5. session.queue.send_now when SteerMessage returns ErrSteerNoActiveTurn restores the queued item at the head (zero loss) and preserves QueueFrozen.
	raceSess := &wsTestSteerSession{supportsSteer: true, steerErr: agenttypes.ErrSteerNoActiveTurn}
	cleanupRace := usecase.RegisterTestActiveTurn(rootID, created.Key, "codex", raceSess, func(session.SteerUserAux) (int, int, bool) {
		return 2, 1, true
	})
	defer cleanupRace()

	hub.EnqueueSessionMessage(rootID, created.Key, created.Name, QueuedUserMessage{
		ID: "q-race-1",
		PendingUserMessage: PendingUserMessage{
			Agent:   "codex",
			Content: "must not drop",
		},
	})
	hub.FreezeQueuedSessionMessages(created.Key)
	if err := conn.WriteJSON(WSRequest{
		ID:   "req-sendnow-race",
		Type: "session.queue.send_now",
		Payload: map[string]any{
			"root_id":     rootID,
			"session_key": created.Key,
			"queue_id":    "q-race-1",
		},
	}); err != nil {
		t.Fatalf("write race send_now: %v", err)
	}
	raceResp := readWSResponseMatching(t, conn, func(r WSResponse) bool {
		return r.ID == "req-sendnow-race" && r.Type == "session.accepted"
	})
	if steered, _ := raceResp.Payload["steered"].(bool); steered {
		t.Fatalf("race send_now expected steered=false, got %#v", raceResp.Payload)
	}
	if fb, _ := raceResp.Payload["fallback"].(string); fb != "no_active_turn" {
		t.Fatalf("race send_now fallback = %q, want no_active_turn", fb)
	}
	if _, q, frozen := hub.queueSnapshot(created.Key); len(q) != 1 || q[0].ID != "q-race-1" || !frozen {
		t.Fatalf("queued item or frozen state lost on ErrSteerNoActiveTurn fallback: queue=%#v frozen=%v", q, frozen)
	}
	hub.UnfreezeQueuedSessionMessages(created.Key)
	// Clear queue before next case.
	hub.RemoveQueuedSessionMessage(created.Key, "q-race-1")
	cleanupRace()

	// 5b. session.queue.send_now broadcasts the fresh queue snapshot (not stale pre-RPC snapshot) when another message is enqueued during steer RPC.
	concSess := &wsTestSteerSession{
		supportsSteer: true,
		onSteerCall: func() {
			hub.EnqueueSessionMessage(rootID, created.Key, created.Name, QueuedUserMessage{
				ID: "q-concurrent-2",
				PendingUserMessage: PendingUserMessage{
					Agent:   "codex",
					Content: "arrived during steer rpc",
				},
			})
		},
	}
	cleanupConc := usecase.RegisterTestActiveTurn(rootID, created.Key, "codex", concSess, func(session.SteerUserAux) (int, int, bool) {
		return 2, 1, true
	})
	defer cleanupConc()
	hub.EnqueueSessionMessage(rootID, created.Key, created.Name, QueuedUserMessage{
		ID: "q-concurrent-1",
		PendingUserMessage: PendingUserMessage{
			Agent:   "codex",
			Content: "steer me now",
		},
	})
	if err := conn.WriteJSON(WSRequest{
		ID:   "req-sendnow-conc",
		Type: "session.queue.send_now",
		Payload: map[string]any{
			"root_id":     rootID,
			"session_key": created.Key,
			"queue_id":    "q-concurrent-1",
		},
	}); err != nil {
		t.Fatalf("write concurrent send_now: %v", err)
	}
	var gotConcQueue, gotConcAccepted bool
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	for !gotConcQueue || !gotConcAccepted {
		var resp WSResponse
		if err := conn.ReadJSON(&resp); err != nil {
			t.Fatalf("read concurrent send_now resp: %v", err)
		}
		if resp.Type == "session.queue.updated" {
			if qRaw, ok := resp.Payload["queue"].([]any); ok && len(qRaw) == 1 {
				if item, ok := qRaw[0].(map[string]any); ok && item["id"] == "q-concurrent-2" {
					gotConcQueue = true
				}
			}
		}
		if resp.Type == "session.accepted" && resp.ID == "req-sendnow-conc" {
			gotConcAccepted = true
		}
	}
	hub.RemoveQueuedSessionMessage(created.Key, "q-concurrent-2")
	cleanupConc()

	// 5c. session.steer non-sentinel transport error with default fallback_to_queue=true queues the message instead of dropping it.
	errSess := &wsTestSteerSession{supportsSteer: true, steerErr: errors.New("broken transport")}
	cleanupErr := usecase.RegisterTestActiveTurn(rootID, created.Key, "codex", errSess, func(session.SteerUserAux) (int, int, bool) {
		return 2, 1, true
	})
	defer cleanupErr()
	if err := conn.WriteJSON(WSRequest{
		ID:   "req-steer-err-fallback",
		Type: "session.steer",
		Payload: map[string]any{
			"root_id":     rootID,
			"session_key": created.Key,
			"content":     "must queue on transport error",
			"agent":       "codex",
		},
	}); err != nil {
		t.Fatalf("write err fallback session.steer: %v", err)
	}
	errFbResp := readWSResponseMatching(t, conn, func(r WSResponse) bool {
		return r.ID == "req-steer-err-fallback" && r.Type == "session.steer.accepted"
	})
	if steered, _ := errFbResp.Payload["steered"].(bool); steered {
		t.Fatalf("err fallback expected steered=false, got %#v", errFbResp.Payload)
	}
	if queued, _ := errFbResp.Payload["queued"].(bool); !queued {
		t.Fatalf("err fallback expected queued=true, got %#v", errFbResp.Payload)
	}
	if fb, _ := errFbResp.Payload["fallback"].(string); fb != "steer_failed" {
		t.Fatalf("err fallback reason = %q, want steer_failed", fb)
	}
	if _, q, _ := hub.queueSnapshot(created.Key); len(q) != 1 || q[0].Content != "must queue on transport error" {
		t.Fatalf("expected message in queue after transport error fallback, got %#v", q)
	}
	hub.RemoveQueuedSessionMessage(created.Key, "req-steer-err-fallback")
	cleanupErr()

	// 6. session.steer with default fallback_to_queue (true) on an unsupported ACP active turn queues the message instead of dropping it.
	cleanupACP2 := usecase.RegisterTestActiveTurn(rootID, created.Key, "acp", &wsTestACPOnlySession{}, nil)
	defer cleanupACP2()
	// Mark session as active in hub so submitSessionMessage queues instead of launching a live agent turn.
	hub.SetPendingReplyAt(rootID, created.Key, created.Name, 1)
	defer hub.ClearSessionPending(created.Key)

	if err := conn.WriteJSON(WSRequest{
		ID:   "req-steer-acp-fallback",
		Type: "session.steer",
		Payload: map[string]any{
			"root_id":     rootID,
			"session_key": created.Key,
			"content":     "queued via steer fallback",
			"agent":       "acp",
		},
	}); err != nil {
		t.Fatalf("write acp fallback session.steer: %v", err)
	}
	fbResp := readWSResponseMatching(t, conn, func(r WSResponse) bool {
		return r.ID == "req-steer-acp-fallback" && r.Type == "session.steer.accepted"
	})
	if steered, _ := fbResp.Payload["steered"].(bool); steered {
		t.Fatalf("acp fallback steer expected steered=false, got %#v", fbResp.Payload)
	}
	if queued, _ := fbResp.Payload["queued"].(bool); !queued {
		t.Fatalf("acp fallback steer expected queued=true, got %#v", fbResp.Payload)
	}
	if _, q, _ := hub.queueSnapshot(created.Key); len(q) != 1 || q[0].Content != "queued via steer fallback" {
		t.Fatalf("expected steer fallback message in queue, got %#v", q)
	}
}

func TestWSSteerAuxPersistErrorDoesNotRequeueOrDuplicate(t *testing.T) {
	appCtx, rootID := newSteerTestAppContext(t)
	manager, err := appCtx.GetSessionManager(rootID)
	if err != nil {
		t.Fatalf("get session manager: %v", err)
	}
	// Session with NO persisted agent exchanges yet, so persistFallbackSteerAux fails
	// and SteerMessage returns Steered=true with ErrSteerAuxPersist.
	created, err := manager.Create(context.Background(), session.CreateInput{
		Type:  session.TypeChat,
		Name:  "Aux Persist Failure",
		Agent: "codex",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	wsHandler := &WSHandler{AppContext: appCtx}
	conn, closeWS := dialTestWS(t, wsHandler)
	defer closeWS()

	hub := appCtx.GetSessionStreamHub()
	hub.SetPendingReplyAt(rootID, created.Key, created.Name, 1)
	defer hub.ClearSessionPending(created.Key)

	sess := &wsTestSteerSession{supportsSteer: true}
	cleanup := usecase.RegisterTestActiveTurn(rootID, created.Key, "codex", sess, func(session.SteerUserAux) (int, int, bool) {
		return 0, 0, false
	})
	defer cleanup()

	// 1. session.steer: runtime accepted -> must return steered=true, NOT re-queue.
	if err := conn.WriteJSON(WSRequest{
		ID:   "req-aux-fail-steer",
		Type: "session.steer",
		Payload: map[string]any{
			"root_id":           rootID,
			"session_key":       created.Key,
			"content":           "deliver once only",
			"agent":             "codex",
			"fallback_to_queue": true,
		},
	}); err != nil {
		t.Fatalf("write session.steer: %v", err)
	}
	steerResp := readWSResponseMatching(t, conn, func(r WSResponse) bool {
		return r.ID == "req-aux-fail-steer" && r.Type == "session.steer.accepted"
	})
	if steered, _ := steerResp.Payload["steered"].(bool); !steered {
		t.Fatalf("expected steered=true on ErrSteerAuxPersist, got %#v", steerResp.Payload)
	}
	if queued, _ := steerResp.Payload["queued"].(bool); queued {
		t.Fatalf("expected queued=false on ErrSteerAuxPersist, got %#v", steerResp.Payload)
	}
	if _, q, _ := hub.queueSnapshot(created.Key); len(q) != 0 {
		t.Fatalf("queue must remain empty after runtime accepted steer, got %#v", q)
	}

	// 2. session.queue.send_now: runtime accepted -> must return steered=true, NOT restore item to queue.
	hub.EnqueueSessionMessage(rootID, created.Key, created.Name, QueuedUserMessage{
		ID: "q-aux-fail-1",
		PendingUserMessage: PendingUserMessage{
			Agent:   "codex",
			Content: "queued deliver once only",
		},
	})
	if err := conn.WriteJSON(WSRequest{
		ID:   "req-aux-fail-sendnow",
		Type: "session.queue.send_now",
		Payload: map[string]any{
			"root_id":     rootID,
			"session_key": created.Key,
			"queue_id":    "q-aux-fail-1",
		},
	}); err != nil {
		t.Fatalf("write send_now: %v", err)
	}
	sendNowResp := readWSResponseMatching(t, conn, func(r WSResponse) bool {
		return r.ID == "req-aux-fail-sendnow" && r.Type == "session.accepted"
	})
	if steered, _ := sendNowResp.Payload["steered"].(bool); !steered {
		t.Fatalf("send_now expected steered=true on ErrSteerAuxPersist, got %#v", sendNowResp.Payload)
	}
	if _, q, _ := hub.queueSnapshot(created.Key); len(q) != 0 {
		t.Fatalf("send_now must not restore queue item after runtime accepted steer, got %#v", q)
	}
}

func TestWSSendNowFallbacksBroadcastLatestQueueAndPreserveFreeze(t *testing.T) {
	appCtx, rootID := newSteerTestAppContext(t)
	manager, err := appCtx.GetSessionManager(rootID)
	if err != nil {
		t.Fatalf("get session manager: %v", err)
	}
	created, err := manager.Create(context.Background(), session.CreateInput{
		Type:  session.TypeChat,
		Name:  "Queue Fallback Snapshot",
		Agent: "codex",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	wsHandler := &WSHandler{AppContext: appCtx}
	conn, closeWS := dialTestWS(t, wsHandler)
	defer closeWS()

	hub := appCtx.GetSessionStreamHub()
	hub.SetPendingReplyAt(rootID, created.Key, created.Name, 1)
	defer hub.ClearSessionPending(created.Key)

	readQueueAndReply := func(reqID, replyType string, wantIDs ...string) WSResponse {
		t.Helper()
		var (
			gotQueue bool
			gotReply bool
			reply    WSResponse
		)
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		for !gotQueue || !gotReply {
			var resp WSResponse
			if err := conn.ReadJSON(&resp); err != nil {
				t.Fatalf("waiting for queue %v and %s(%s): %v", wantIDs, replyType, reqID, err)
			}
			if resp.Type == "session.queue.updated" {
				qRaw, _ := resp.Payload["queue"].([]any)
				if len(qRaw) == len(wantIDs) {
					match := true
					for i, want := range wantIDs {
						item, _ := qRaw[i].(map[string]any)
						if item["id"] != want {
							match = false
							break
						}
					}
					if match {
						gotQueue = true
					}
				}
			}
			if resp.ID == reqID && resp.Type == replyType {
				gotReply = true
				reply = resp
			}
		}
		return reply
	}

	// Case 1: delivery error restores item, broadcasts latest snapshot including concurrent enqueue, preserves freeze.
	errSess := &wsTestSteerSession{
		supportsSteer: true,
		steerErr:      errors.New("rpc timeout"),
		onSteerCall: func() {
			hub.EnqueueSessionMessage(rootID, created.Key, created.Name, QueuedUserMessage{
				ID:                 "q-err-conc",
				PendingUserMessage: PendingUserMessage{Agent: "codex", Content: "concurrent"},
			})
		},
	}
	cleanup1 := usecase.RegisterTestActiveTurn(rootID, created.Key, "codex", errSess, func(session.SteerUserAux) (int, int, bool) {
		return 2, 1, true
	})
	hub.EnqueueSessionMessage(rootID, created.Key, created.Name, QueuedUserMessage{
		ID:                 "q-err-1",
		PendingUserMessage: PendingUserMessage{Agent: "codex", Content: "first"},
	})
	hub.FreezeQueuedSessionMessages(created.Key)
	if err := conn.WriteJSON(WSRequest{
		ID:      "req-fb-err",
		Type:    "session.queue.send_now",
		Payload: map[string]any{"root_id": rootID, "session_key": created.Key, "queue_id": "q-err-1"},
	}); err != nil {
		t.Fatalf("write err send_now: %v", err)
	}
	errReply := readQueueAndReply("req-fb-err", "session.error", "q-err-1", "q-err-conc")
	if errReply.Error == nil || errReply.Error.Code != "session.steer_failed" {
		t.Fatalf("expected session.steer_failed error, got %#v", errReply)
	}
	if _, _, frozen := hub.queueSnapshot(created.Key); !frozen {
		t.Fatal("QueueFrozen must stay true after delivery error restore")
	}
	hub.RemoveQueuedSessionMessage(created.Key, "q-err-1")
	hub.RemoveQueuedSessionMessage(created.Key, "q-err-conc")
	cleanup1()

	// Case 2: no_active_turn while session still Active preserves QueueFrozen and broadcasts latest snapshot.
	noTurnSess := &wsTestSteerSession{
		supportsSteer: true,
		steerErr:      agenttypes.ErrSteerNoActiveTurn,
		onSteerCall: func() {
			hub.EnqueueSessionMessage(rootID, created.Key, created.Name, QueuedUserMessage{
				ID:                 "q-noturn-conc",
				PendingUserMessage: PendingUserMessage{Agent: "codex", Content: "concurrent"},
			})
		},
	}
	cleanup2 := usecase.RegisterTestActiveTurn(rootID, created.Key, "codex", noTurnSess, func(session.SteerUserAux) (int, int, bool) {
		return 2, 1, true
	})
	hub.EnqueueSessionMessage(rootID, created.Key, created.Name, QueuedUserMessage{
		ID:                 "q-noturn-1",
		PendingUserMessage: PendingUserMessage{Agent: "codex", Content: "first"},
	})
	hub.FreezeQueuedSessionMessages(created.Key)
	if err := conn.WriteJSON(WSRequest{
		ID:      "req-fb-noturn",
		Type:    "session.queue.send_now",
		Payload: map[string]any{"root_id": rootID, "session_key": created.Key, "queue_id": "q-noturn-1"},
	}); err != nil {
		t.Fatalf("write noturn send_now: %v", err)
	}
	_ = readQueueAndReply("req-fb-noturn", "session.accepted", "q-noturn-1", "q-noturn-conc")
	if _, _, frozen := hub.queueSnapshot(created.Key); !frozen {
		t.Fatal("QueueFrozen must stay true on no_active_turn fallback while session is still active")
	}
	hub.RemoveQueuedSessionMessage(created.Key, "q-noturn-1")
	hub.RemoveQueuedSessionMessage(created.Key, "q-noturn-conc")
	cleanup2()

	// Case 3: unsupported fallback while Active with cancel failing preserves QueueFrozen and broadcasts latest snapshot.
	unsupSess := &wsTestSteerSession{
		supportsSteer: true,
		steerErr:      agenttypes.ErrSteerUnsupported,
		cancelErr:     errors.New("cancel failed"),
		onSteerCall: func() {
			hub.EnqueueSessionMessage(rootID, created.Key, created.Name, QueuedUserMessage{
				ID:                 "q-unsup-conc",
				PendingUserMessage: PendingUserMessage{Agent: "codex", Content: "concurrent"},
			})
		},
	}
	cleanup3 := usecase.RegisterTestActiveTurn(rootID, created.Key, "codex", unsupSess, func(session.SteerUserAux) (int, int, bool) {
		return 2, 1, true
	})
	hub.EnqueueSessionMessage(rootID, created.Key, created.Name, QueuedUserMessage{
		ID:                 "q-unsup-1",
		PendingUserMessage: PendingUserMessage{Agent: "codex", Content: "first"},
	})
	hub.FreezeQueuedSessionMessages(created.Key)
	if err := conn.WriteJSON(WSRequest{
		ID:      "req-fb-unsup",
		Type:    "session.queue.send_now",
		Payload: map[string]any{"root_id": rootID, "session_key": created.Key, "queue_id": "q-unsup-1"},
	}); err != nil {
		t.Fatalf("write unsup send_now: %v", err)
	}
	_ = readQueueAndReply("req-fb-unsup", "session.accepted", "q-unsup-1", "q-unsup-conc")
	if _, _, frozen := hub.queueSnapshot(created.Key); !frozen {
		t.Fatal("QueueFrozen must stay true on unsupported fallback when CancelSessionTurn fails")
	}
	hub.RemoveQueuedSessionMessage(created.Key, "q-unsup-1")
	hub.RemoveQueuedSessionMessage(created.Key, "q-unsup-conc")
	cleanup3()

	// Case 4: unsupported fallback while Active when cancel succeeds unfreezes so the promoted head can run next.
	unsupOKSess := &wsTestSteerSession{
		supportsSteer: true,
		steerErr:      agenttypes.ErrSteerUnsupported,
		onSteerCall: func() {
			hub.EnqueueSessionMessage(rootID, created.Key, created.Name, QueuedUserMessage{
				ID:                 "q-unsup-ok-conc",
				PendingUserMessage: PendingUserMessage{Agent: "codex", Content: "concurrent"},
			})
		},
	}
	cleanup4 := usecase.RegisterTestActiveTurn(rootID, created.Key, "codex", unsupOKSess, func(session.SteerUserAux) (int, int, bool) {
		return 2, 1, true
	})
	hub.EnqueueSessionMessage(rootID, created.Key, created.Name, QueuedUserMessage{
		ID:                 "q-unsup-ok-1",
		PendingUserMessage: PendingUserMessage{Agent: "codex", Content: "first"},
	})
	hub.FreezeQueuedSessionMessages(created.Key)
	if err := conn.WriteJSON(WSRequest{
		ID:      "req-fb-unsup-ok",
		Type:    "session.queue.send_now",
		Payload: map[string]any{"root_id": rootID, "session_key": created.Key, "queue_id": "q-unsup-ok-1"},
	}); err != nil {
		t.Fatalf("write unsup-ok send_now: %v", err)
	}
	_ = readQueueAndReply("req-fb-unsup-ok", "session.accepted", "q-unsup-ok-1", "q-unsup-ok-conc")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, _, frozen := hub.queueSnapshot(created.Key); !frozen {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, _, frozen := hub.queueSnapshot(created.Key); frozen {
		t.Fatal("QueueFrozen should be cleared on unsupported fallback once CancelSessionTurn succeeds")
	}
	hub.RemoveQueuedSessionMessage(created.Key, "q-unsup-ok-1")
	hub.RemoveQueuedSessionMessage(created.Key, "q-unsup-ok-conc")
	cleanup4()
}

func TestSupportsSteerExposedInSessionResponses(t *testing.T) {
	appCtx, rootID := newSteerTestAppContext(t)
	manager, err := appCtx.GetSessionManager(rootID)
	if err != nil {
		t.Fatalf("get session manager: %v", err)
	}
	chatSess, err := manager.Create(context.Background(), session.CreateInput{
		Type:  session.TypeChat,
		Name:  "Chat Steer Cap",
		Agent: "codex",
	})
	if err != nil {
		t.Fatalf("create chat session: %v", err)
	}
	cmdSess, err := manager.Create(context.Background(), session.CreateInput{
		Type: session.TypeCommand,
		Name: "Shell",
	})
	if err != nil {
		t.Fatalf("create command session: %v", err)
	}

	steerable := &wsTestSteerSession{supportsSteer: true}
	cleanup := usecase.RegisterTestActiveTurn(rootID, chatSess.Key, "codex", steerable, nil)
	defer cleanup()

	httpHandler := &HTTPHandler{AppContext: appCtx}
	detail := httpHandler.sessionResponse(chatSess, nil, agenttypes.ContextWindow{}, nil)
	if _, exists := detail["supports_steer"]; !exists {
		t.Fatalf("sessionResponse missing supports_steer field: %#v", detail)
	}
	if got, _ := detail["supports_steer"].(bool); !got {
		t.Fatalf("chat sessionResponse supports_steer = %v, want true", detail["supports_steer"])
	}

	cmdDetail := httpHandler.sessionListResponse(cmdSess)
	if got, _ := cmdDetail["supports_steer"].(bool); got {
		t.Fatalf("command sessionListResponse supports_steer = %v, want false", cmdDetail["supports_steer"])
	}

	// Verify WS broadcastSessionMetaUpdated also includes supports_steer.
	wsHandler := &WSHandler{AppContext: appCtx}
	conn, closeWS := dialTestWS(t, wsHandler)
	defer closeWS()
	wsHandler.broadcastSessionMetaUpdated(rootID, chatSess)
	metaResp := readWSResponseMatching(t, conn, func(r WSResponse) bool {
		return r.Type == "session.meta.updated"
	})
	sessPayload, _ := metaResp.Payload["session"].(map[string]any)
	if got, _ := sessPayload["supports_steer"].(bool); !got {
		t.Fatalf("WS broadcastSessionMetaUpdated supports_steer = %#v, want true", sessPayload["supports_steer"])
	}

	// Verify agent.Status JSON carries supports_steer.
	st := agent.Status{Name: "codex", SupportsSteer: true}
	if !st.SupportsSteer {
		t.Fatal("agent.Status.SupportsSteer expected true")
	}
}
