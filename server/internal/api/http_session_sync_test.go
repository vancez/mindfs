package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"mindfs/server/internal/agent"
	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

type httpSyncTestImporter struct {
	exchanges []agenttypes.ImportedExchange
	calls     int
}

func (i *httpSyncTestImporter) AgentName() string { return "codex" }

func (i *httpSyncTestImporter) ListExternalSessions(context.Context, agenttypes.ListExternalSessionsInput) (agenttypes.ListExternalSessionsResult, error) {
	return agenttypes.ListExternalSessionsResult{}, nil
}

func (i *httpSyncTestImporter) ImportExternalSession(_ context.Context, in agenttypes.ImportExternalSessionInput) (agenttypes.ImportedExternalSession, error) {
	i.calls++
	return agenttypes.ImportedExternalSession{
		Agent:          i.AgentName(),
		AgentSessionID: in.AgentSessionID,
		Cwd:            in.RootPath,
		Exchanges:      i.exchanges,
	}, nil
}

type httpSyncTestSessionResponse struct {
	Pending   bool `json:"pending"`
	Exchanges []struct {
		Seq     int    `json:"seq"`
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"exchanges"`
	ExchangeAux map[string][]struct {
		ToolCall *agenttypes.ToolCall `json:"toolcall"`
	} `json:"exchange_aux"`
}

func TestSessionExternalSyncSkippedDuringOutOfTurn(t *testing.T) {
	ctx := context.Background()
	registry := fs.NewRegistry(filepath.Join(t.TempDir(), "registry.json"))
	root, err := registry.Upsert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pool := agent.NewPool(agent.Config{})
	defer pool.CloseAll()
	app := &AppContext{Dirs: registry, Agents: pool}
	manager, err := app.GetSessionManager(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	created, err := manager.Create(ctx, session.CreateInput{
		Type:  session.TypeChat,
		Agent: "codex",
		Model: "test-model",
		Name:  "Out of turn session",
	})
	if err != nil {
		t.Fatal(err)
	}
	lastTimestamp := time.Date(2026, 6, 27, 10, 0, 0, 0, time.UTC)
	if err := manager.AddExchangeForAgentAt(ctx, created, "user", "existing", "codex", "", "", "", lastTimestamp); err != nil {
		t.Fatal(err)
	}
	current, err := manager.Get(ctx, created.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.UpdateAgentState(ctx, current, "codex", 1, "external-1"); err != nil {
		t.Fatal(err)
	}
	importer := &httpSyncTestImporter{
		exchanges: []agenttypes.ImportedExchange{
			{Role: "user", Content: "existing", Timestamp: lastTimestamp},
			{
				Role:      "agent",
				Content:   "continued reply",
				Timestamp: lastTimestamp.Add(time.Minute),
				Aux: []agenttypes.ImportedExchangeAux{{
					Line: 0,
					ToolCall: &agenttypes.ToolCall{
						CallID:  "call-sync",
						Title:   "run tests",
						Status:  "complete",
						Kind:    agenttypes.ToolKindExecute,
						RawType: "tool_use",
					},
				}},
			},
		},
	}
	app.mu.Lock()
	app.externalImporters = map[string]agenttypes.ExternalSessionImporter{"codex": importer}
	app.mu.Unlock()

	hub := app.GetSessionStreamHub()
	// Out-of-turn streaming sets pending reply state without a pending user
	// exchange; both refresh (GET) and sync must not import partial deltas.
	hub.SetPendingReply(root.ID, created.Key, created.Name)
	if hub.GetPendingUserExchange(created.Key) != nil {
		t.Fatal("out-of-turn pending reply must not set a pending user exchange")
	}

	h := &HTTPHandler{AppContext: app}
	router := chi.NewRouter()
	router.Get("/api/sessions/{key}", h.handleSessionGet)
	router.Post("/api/sessions/{key}/sync", h.handleSessionSync)

	decode := func(w *httptest.ResponseRecorder) httpSyncTestSessionResponse {
		t.Helper()
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		var resp httpSyncTestSessionResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode response: %v body=%s", err, w.Body.String())
		}
		return resp
	}
	assertUnchanged := func(label string, resp httpSyncTestSessionResponse) {
		t.Helper()
		if !resp.Pending {
			t.Fatalf("%s: pending = false, want true", label)
		}
		if len(resp.Exchanges) != 1 || resp.Exchanges[0].Content != "existing" {
			t.Fatalf("%s: exchanges = %#v, want only existing", label, resp.Exchanges)
		}
		if importer.calls != 0 {
			t.Fatalf("%s: importer calls = %d, want 0 during out-of-turn", label, importer.calls)
		}
	}

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/sessions/"+created.Key+"?root="+root.ID, nil))
	assertUnchanged("refresh", decode(w))

	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/sessions/"+created.Key+"/sync?root="+root.ID, nil))
	assertUnchanged("sync", decode(w))

	// Once the out-of-turn reply finishes and pending state clears, the full
	// sync imports the new exchange at the next sequence with aligned aux.
	hub.ClearSessionPending(created.Key)
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/sessions/"+created.Key+"/sync?root="+root.ID, nil))
	resp := decode(w)
	if resp.Pending {
		t.Fatal("pending = true after clear, want false")
	}
	if importer.calls != 1 {
		t.Fatalf("importer calls = %d, want 1 after out-of-turn finished", importer.calls)
	}
	if len(resp.Exchanges) != 2 {
		t.Fatalf("exchanges = %#v, want 2", resp.Exchanges)
	}
	if got := resp.Exchanges[1]; got.Seq != 2 || got.Role != "agent" || got.Content != "continued reply" {
		t.Fatalf("exchange[1] = %#v, want agent reply at seq 2", got)
	}
	aux := resp.ExchangeAux["2"]
	if len(aux) != 1 || aux[0].ToolCall == nil || aux[0].ToolCall.CallID != "call-sync" {
		t.Fatalf("exchange_aux[2] = %#v, want tool call call-sync", aux)
	}
}
