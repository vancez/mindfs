package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/session"
)

func TestSessionPendingBroadcastReachesUnboundClients(t *testing.T) {
	hub := NewStreamHub(nil)
	registered := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		id := r.URL.Query().Get("client")
		hub.RegisterClient(id, conn)
		defer hub.UnregisterClient(id, conn)
		registered <- struct{}{}
		<-release
	}))
	defer server.Close()
	defer close(release)

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"?client=other-browser", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	<-registered

	userTimestamp := time.Now().UTC().Truncate(time.Millisecond)
	hub.BroadcastSessionUserMessageAt("root", "chat", session.TypeChat, "Chat", "codex", "", "", "", "", false, "hello", userTimestamp, "", false, nil)
	activityAt := hub.PendingActivityAt("chat")
	if !activityAt.Equal(userTimestamp) {
		t.Fatalf("pending activity = %v, want user timestamp %v", activityAt, userTimestamp)
	}
	hub.ClearSessionPending("chat")
	hub.BroadcastSessionPending("root", "chat", false, activityAt)

	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for _, want := range []bool{true, false} {
		for {
			var event struct {
				Type    string         `json:"type"`
				Payload map[string]any `json:"payload"`
			}
			if err := conn.ReadJSON(&event); err != nil {
				t.Fatalf("read pending event: %v", err)
			}
			if event.Type != "session.pending.updated" {
				continue
			}
			if event.Payload["root_id"] != "root" || event.Payload["session_key"] != "chat" || event.Payload["pending"] != want {
				t.Fatalf("pending event = %+v, want pending=%v", event.Payload, want)
			}
			rawUpdatedAt, _ := event.Payload["updated_at"].(string)
			gotUpdatedAt, parseErr := time.Parse(time.RFC3339Nano, rawUpdatedAt)
			if parseErr != nil || !gotUpdatedAt.Equal(userTimestamp) {
				t.Fatalf("pending event updated_at = %v, want %v", event.Payload["updated_at"], userTimestamp)
			}
			break
		}
	}
}

func TestDeleteSessionBroadcastsDeletedKeys(t *testing.T) {
	registry := fs.NewRegistry(filepath.Join(t.TempDir(), "registry.json"))
	root, err := registry.Upsert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := &AppContext{Dirs: registry}
	app.Kanban = kanban.NewService(nil, app)
	defer app.Kanban.Close()
	manager, err := app.GetSessionManager(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "parent"})
	if err != nil {
		t.Fatal(err)
	}
	child, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, ParentSessionKey: parent.Key, Name: "child"})
	if err != nil {
		t.Fatal(err)
	}

	hub := app.GetSessionStreamHub()
	registered := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		id := r.URL.Query().Get("client")
		hub.RegisterClient(id, conn)
		defer hub.UnregisterClient(id, conn)
		registered <- struct{}{}
		<-release
	}))
	defer server.Close()
	defer close(release)

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"?client=other-browser", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	<-registered

	req := httptest.NewRequest(http.MethodDelete, "/api/sessions/"+parent.Key+"?root="+root.ID, nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("key", parent.Key)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	w := httptest.NewRecorder()
	(&HTTPHandler{AppContext: app}).handleSessionDelete(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("delete status=%d: %s", w.Code, w.Body.String())
	}

	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		var event struct {
			Type    string         `json:"type"`
			Payload map[string]any `json:"payload"`
		}
		if err := conn.ReadJSON(&event); err != nil {
			t.Fatalf("read delete event: %v", err)
		}
		if event.Type != "session.deleted" {
			continue
		}
		if event.Payload["root_id"] != root.ID || event.Payload["session_key"] != parent.Key || event.Payload["keep_children"] != false {
			t.Fatalf("unexpected delete payload: %+v", event.Payload)
		}
		rawKeys, _ := event.Payload["keys"].([]any)
		keys := make(map[string]bool, len(rawKeys))
		for _, key := range rawKeys {
			if text, ok := key.(string); ok {
				keys[text] = true
			}
		}
		if !keys[parent.Key] || !keys[child.Key] {
			t.Fatalf("deleted keys = %v, want parent and child", rawKeys)
		}
		return
	}
}

func TestCompleteSessionBroadcastsPersistedCompletionTimestampToUnboundClients(t *testing.T) {
	registry := fs.NewRegistry(filepath.Join(t.TempDir(), "registry.json"))
	root, err := registry.Upsert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := &AppContext{Dirs: registry}
	app.Kanban = kanban.NewService(nil, app)
	defer app.Kanban.Close()
	manager, err := app.GetSessionManager(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := manager.Create(context.Background(), session.CreateInput{Type: session.TypeChat, Name: "Cross-device"})
	if err != nil {
		t.Fatal(err)
	}

	hub := app.GetSessionStreamHub()
	registered := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		hub.RegisterClient("pwa-device", conn)
		defer hub.UnregisterClient("pwa-device", conn)
		registered <- struct{}{}
		<-release
	}))
	defer server.Close()
	defer close(release)

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	<-registered

	turnStart := time.Date(2026, 7, 30, 10, 0, 0, 0, time.UTC)
	completedAt := turnStart.Add(2 * time.Minute)
	hub.SetPendingUserAt(root.ID, sess.Key, sess.Name, "codex", "", "", "", "", false, "hello", turnStart)
	if err := manager.AddExchangeForAgentAt(context.Background(), sess, "agent", "done", "codex", "", "", "", completedAt); err != nil {
		t.Fatal(err)
	}

	app.BroadcastSessionDoneSilent(root.ID, sess.Key, "")

	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		var event struct {
			Type    string         `json:"type"`
			Payload map[string]any `json:"payload"`
		}
		if err := conn.ReadJSON(&event); err != nil {
			t.Fatalf("read pending completion event: %v", err)
		}
		if event.Type != "session.pending.updated" {
			continue
		}
		if event.Payload["root_id"] != root.ID || event.Payload["session_key"] != sess.Key || event.Payload["pending"] != false {
			t.Fatalf("unexpected pending payload: %+v", event.Payload)
		}
		rawUpdatedAt, _ := event.Payload["updated_at"].(string)
		gotUpdatedAt, parseErr := time.Parse(time.RFC3339Nano, rawUpdatedAt)
		if parseErr != nil || !gotUpdatedAt.Equal(completedAt) {
			t.Fatalf("completion updated_at = %v, want persisted completion %v", event.Payload["updated_at"], completedAt)
		}
		return
	}
}

func TestSessionListEndpointsPromoteInFlightPendingSessionsForFreshClients(t *testing.T) {
	registry := fs.NewRegistry(filepath.Join(t.TempDir(), "registry.json"))
	rootA, err := registry.Upsert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rootB, err := registry.Upsert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := &AppContext{Dirs: registry}
	managerA, err := app.GetSessionManager(rootA.ID)
	if err != nil {
		t.Fatal(err)
	}
	managerB, err := app.GetSessionManager(rootB.ID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	oldA, err := managerA.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "Old A"})
	if err != nil {
		t.Fatal(err)
	}
	if err := managerA.AddExchangeForAgentAt(ctx, oldA, "user", "old", "codex", "", "", "", time.Date(2026, 7, 30, 10, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	newA, err := managerA.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "New A"})
	if err != nil {
		t.Fatal(err)
	}
	if err := managerA.AddExchangeForAgentAt(ctx, newA, "user", "newer", "codex", "", "", "", time.Date(2026, 7, 30, 11, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	newB, err := managerB.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "New B"})
	if err != nil {
		t.Fatal(err)
	}
	if err := managerB.AddExchangeForAgentAt(ctx, newB, "user", "newest", "codex", "", "", "", time.Date(2026, 7, 30, 12, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}

	// oldA starts a new turn at 13:00 (still in-flight, not persisted yet, and
	// outside limit=1 in SQLite).
	activeAt := time.Date(2026, 7, 30, 13, 0, 0, 0, time.UTC)
	app.GetSessionStreamHub().SetPendingUserAt(rootA.ID, oldA.Key, oldA.Name, "codex", "", "", "", "", false, "wake up", activeAt)

	handler := &HTTPHandler{AppContext: app}

	// 1. Freshly opened multi-root view with limit_per_root=1 must rank rootA
	// first and include oldA at the top of rootA.
	multiReq := httptest.NewRequest(http.MethodGet, "/api/sessions?multi_root=1&limit_per_root=1", nil)
	multiW := httptest.NewRecorder()
	handler.handleSessions(multiW, multiReq)
	if multiW.Code != http.StatusOK {
		t.Fatalf("multi_root status=%d: %s", multiW.Code, multiW.Body.String())
	}
	var multiResp struct {
		Groups []struct {
			RootID            string    `json:"root_id"`
			LatestSessionTime time.Time `json:"latest_session_time"`
			Items             []struct {
				Key       string    `json:"key"`
				Pending   bool      `json:"pending"`
				UpdatedAt time.Time `json:"updated_at"`
			} `json:"items"`
		} `json:"groups"`
	}
	if err := json.Unmarshal(multiW.Body.Bytes(), &multiResp); err != nil {
		t.Fatalf("decode multi_root: %v", err)
	}
	if len(multiResp.Groups) != 2 {
		t.Fatalf("groups len = %d, want 2", len(multiResp.Groups))
	}
	if multiResp.Groups[0].RootID != rootA.ID {
		t.Fatalf("first group = %s, want %s", multiResp.Groups[0].RootID, rootA.ID)
	}
	if !multiResp.Groups[0].LatestSessionTime.Equal(activeAt) {
		t.Fatalf("first group latest_session_time = %v, want %v", multiResp.Groups[0].LatestSessionTime, activeAt)
	}
	if len(multiResp.Groups[0].Items) == 0 || multiResp.Groups[0].Items[0].Key != oldA.Key || !multiResp.Groups[0].Items[0].Pending || !multiResp.Groups[0].Items[0].UpdatedAt.Equal(activeAt) {
		t.Fatalf("first group top item = %+v, want pending %s at %v", multiResp.Groups[0].Items, oldA.Key, activeAt)
	}

	// 2. Freshly opened single-root view with limit=1 must also place oldA first.
	singleReq := httptest.NewRequest(http.MethodGet, "/api/sessions?root="+rootA.ID+"&limit=1&top_level=1", nil)
	singleW := httptest.NewRecorder()
	handler.handleSessions(singleW, singleReq)
	if singleW.Code != http.StatusOK {
		t.Fatalf("single_root status=%d: %s", singleW.Code, singleW.Body.String())
	}
	var singleResp struct {
		Items []struct {
			Key       string    `json:"key"`
			Pending   bool      `json:"pending"`
			UpdatedAt time.Time `json:"updated_at"`
		} `json:"items"`
	}
	if err := json.Unmarshal(singleW.Body.Bytes(), &singleResp); err != nil {
		t.Fatalf("decode single_root: %v", err)
	}
	if len(singleResp.Items) == 0 || singleResp.Items[0].Key != oldA.Key || !singleResp.Items[0].Pending || !singleResp.Items[0].UpdatedAt.Equal(activeAt) {
		t.Fatalf("single root top item = %+v, want pending %s at %v", singleResp.Items, oldA.Key, activeAt)
	}
}
