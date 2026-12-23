package antigravity

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	types "mindfs/server/internal/agent/types"
)

func testAskStep(t *testing.T, callID string) TrajectoryStep {
	t.Helper()
	return mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_ASK_QUESTION",
		"status": "CORTEX_STEP_STATUS_WAITING",
		"toolCall": {"id": "`+callID+`", "name": "ask_question"},
		"requestedInteraction": {
			"askQuestion": {
				"questions": [{
					"question": "Question?",
					"options": [{"id": "a", "text": "A"}]
				}]
			}
		}
	}`)
}

func testUserInputStep(t *testing.T) TrajectoryStep {
	t.Helper()
	return mustParseTrajectoryStep(t, `{"type":"CORTEX_STEP_TYPE_USER_INPUT","status":"CORTEX_STEP_STATUS_DONE"}`)
}

func testPlannerDoneStep(t *testing.T, text string) TrajectoryStep {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{
		"type":            "CORTEX_STEP_TYPE_PLANNER_RESPONSE",
		"status":          "CORTEX_STEP_STATUS_DONE",
		"plannerResponse": map[string]any{"response": text, "thinking": ""},
	})
	return mustParseTrajectoryStep(t, string(raw))
}

func TestAskAfterCancelNewTurnVisibleAndAnswerable(t *testing.T) {
	var (
		mu       sync.Mutex
		steps    = []TrajectoryStep{testUserInputStep(t)}
		status   = "CASCADE_RUN_STATUS_RUNNING"
		rpcCalls int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			mu.Lock()
			snapshot := append([]TrajectoryStep(nil), steps...)
			st := status
			mu.Unlock()
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-cancel-new-ask"
			resp.Trajectory.TrajectoryID = "traj-cancel-new-ask"
			resp.Trajectory.Steps = snapshot
			resp.Status = st
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "HandleCascadeUserInteraction":
			mu.Lock()
			rpcCalls++
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		case "CancelCascadeInvocation":
			_, _ = w.Write([]byte(`{}`))
		case "ListBackgroundTasks":
			_, _ = w.Write([]byte(`{"tasks":[]}`))
		case "GetCascadeTrajectoryGeneratorMetadata":
			_, _ = w.Write([]byte(`{"generatorMetadata":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-cancel-new-ask", streamCtx, streamCancel)
	s.sentTurns = 1
	s.syncTrajectoryAndState(context.Background(), -1, "")
	if err := s.CancelCurrentTurn(); err != nil {
		t.Fatalf("CancelCurrentTurn err: %v", err)
	}

	oldAsk := testAskStep(t, "ask-old")
	newAsk := testAskStep(t, "ask-new")
	mu.Lock()
	steps = []TrajectoryStep{testUserInputStep(t), oldAsk, testUserInputStep(t), newAsk}
	status = "CASCADE_RUN_STATUS_RUNNING"
	mu.Unlock()

	var (
		evMu      sync.Mutex
		askEvents []string
	)
	s.OnUpdate(func(ev types.Event) {
		if callID, ok := askToolEventCallID(ev); ok {
			tc := ev.Data.(types.ToolCall)
			evMu.Lock()
			askEvents = append(askEvents, callID+":"+tc.Status)
			evMu.Unlock()
		}
	})
	s.syncTrajectoryAndState(context.Background(), -1, "")
	s.mu.Lock()
	_, hasNew := s.pendingAsks["ask-new"]
	_, hasOld := s.pendingAsks["ask-old"]
	s.mu.Unlock()
	if !hasNew || hasOld {
		t.Fatalf("pendingAsks new=%v old=%v, want only new ask", hasNew, hasOld)
	}
	evMu.Lock()
	if len(askEvents) != 1 || askEvents[0] != "ask-new:in_progress" {
		t.Fatalf("ask events after cancel = %#v, want [ask-new:in_progress]", askEvents)
	}
	evMu.Unlock()

	if err := s.AnswerQuestion(context.Background(), types.AskUserAnswer{
		ToolUseID: "ask-new",
		Answers:   map[string]string{"Question?": "A"},
	}); err != nil {
		t.Fatalf("AnswerQuestion new ask err: %v", err)
	}
	mu.Lock()
	gotRPC := rpcCalls
	mu.Unlock()
	if gotRPC != 1 {
		t.Fatalf("rpcCalls = %d, want 1", gotRPC)
	}
	evMu.Lock()
	gotEvents := append([]string(nil), askEvents...)
	evMu.Unlock()
	if len(gotEvents) != 2 || gotEvents[1] != "ask-new:completed" {
		t.Fatalf("ask events after answer = %#v, want completed on new ask", gotEvents)
	}
}

func TestOutOfTurnAskAfterCancelVisibleAndAnswerable(t *testing.T) {
	var (
		mu       sync.Mutex
		steps    = []TrajectoryStep{testUserInputStep(t)}
		status   = "CASCADE_RUN_STATUS_RUNNING"
		rpcCalls int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			mu.Lock()
			snapshot := append([]TrajectoryStep(nil), steps...)
			st := status
			mu.Unlock()
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-oot-ask"
			resp.Trajectory.TrajectoryID = "traj-oot-ask"
			resp.Trajectory.Steps = snapshot
			resp.Status = st
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "HandleCascadeUserInteraction":
			mu.Lock()
			rpcCalls++
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		case "CancelCascadeInvocation":
			_, _ = w.Write([]byte(`{}`))
		case "ListBackgroundTasks":
			_, _ = w.Write([]byte(`{"tasks":[]}`))
		case "GetCascadeTrajectoryGeneratorMetadata":
			_, _ = w.Write([]byte(`{"generatorMetadata":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-oot-ask", streamCtx, streamCancel)
	s.syncTrajectoryAndState(context.Background(), -1, "")
	if err := s.CancelCurrentTurn(); err != nil {
		t.Fatalf("CancelCurrentTurn err: %v", err)
	}

	// Background task continuation appends a fresh USER_INPUT then a new ask.
	ootAsk := testAskStep(t, "ask-oot")
	mu.Lock()
	steps = []TrajectoryStep{testUserInputStep(t), testUserInputStep(t), ootAsk}
	status = "CASCADE_RUN_STATUS_RUNNING"
	mu.Unlock()
	s.OnUpdate(func(types.Event) {})

	s.syncTrajectoryAndState(context.Background(), -1, "")
	s.mu.Lock()
	_, pending := s.pendingAsks["ask-oot"]
	s.mu.Unlock()
	if !pending {
		t.Fatal("out-of-turn ask after cancel was not registered")
	}
	if err := s.AnswerQuestion(context.Background(), types.AskUserAnswer{
		ToolUseID: "ask-oot",
		Answers:   map[string]string{"Question?": "A"},
	}); err != nil {
		t.Fatalf("AnswerQuestion out-of-turn ask err: %v", err)
	}
	mu.Lock()
	gotRPC := rpcCalls
	mu.Unlock()
	if gotRPC != 1 {
		t.Fatalf("rpcCalls = %d, want 1", gotRPC)
	}
}

func TestCancelTombstoneFiltersLateDoneUpdate(t *testing.T) {
	var (
		mu     sync.Mutex
		steps  []TrajectoryStep
		status = "CASCADE_RUN_STATUS_RUNNING"
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			mu.Lock()
			snapshot := append([]TrajectoryStep(nil), steps...)
			st := status
			mu.Unlock()
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-tombstone-done"
			resp.Trajectory.TrajectoryID = "traj-tombstone-done"
			resp.Trajectory.Steps = snapshot
			resp.Status = st
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "CancelCascadeInvocation":
			_, _ = w.Write([]byte(`{}`))
		case "ListBackgroundTasks":
			_, _ = w.Write([]byte(`{"tasks":[]}`))
		case "GetCascadeTrajectoryGeneratorMetadata":
			_, _ = w.Write([]byte(`{"generatorMetadata":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-tombstone-done", streamCtx, streamCancel)
	ask := testAskStep(t, "ask-tomb")
	mu.Lock()
	steps = []TrajectoryStep{testUserInputStep(t), ask}
	mu.Unlock()
	var (
		evMu      sync.Mutex
		askEvents []string
	)
	s.OnUpdate(func(ev types.Event) {
		if callID, ok := askToolEventCallID(ev); ok {
			tc := ev.Data.(types.ToolCall)
			evMu.Lock()
			askEvents = append(askEvents, callID+":"+tc.Status)
			evMu.Unlock()
		}
	})
	s.syncTrajectoryAndState(context.Background(), -1, "")
	if err := s.CancelCurrentTurn(); err != nil {
		t.Fatalf("CancelCurrentTurn err: %v", err)
	}

	doneAsk := ask
	doneAsk.Status = "CORTEX_STEP_STATUS_DONE"
	mu.Lock()
	steps = []TrajectoryStep{testUserInputStep(t), doneAsk, testPlannerDoneStep(t, "done")}
	status = "CASCADE_RUN_STATUS_IDLE"
	mu.Unlock()
	s.syncTrajectoryAndState(context.Background(), -1, "")
	evMu.Lock()
	got := append([]string(nil), askEvents...)
	evMu.Unlock()
	if len(got) != 2 || got[0] != "ask-tomb:in_progress" || got[1] != "ask-tomb:cancelled" {
		t.Fatalf("ask events = %#v, want in_progress then cancelled with late done filtered", got)
	}
	s.mu.Lock()
	pending := len(s.pendingAsks)
	_, tombstoned := s.canceledAskCallIDs["ask-tomb"]
	s.mu.Unlock()
	if pending != 0 || !tombstoned {
		t.Fatalf("pending=%d tombstoned=%v, want 0/true", pending, tombstoned)
	}
}

func TestSlowFetchStartedBeforeCancelAllowsNewTurnAsk(t *testing.T) {
	oldAsk := testAskStep(t, "ask-old")
	newAsk := testAskStep(t, "ask-new")
	var (
		mu       sync.Mutex
		steps    = []TrajectoryStep{testUserInputStep(t), oldAsk, testUserInputStep(t), newAsk}
		status   = "CASCADE_RUN_STATUS_RUNNING"
		started  = make(chan struct{}, 1)
		release  = make(chan struct{})
		rpcCalls int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			select {
			case started <- struct{}{}:
			default:
			}
			<-release
			mu.Lock()
			snapshot := append([]TrajectoryStep(nil), steps...)
			st := status
			mu.Unlock()
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-slow-fetch"
			resp.Trajectory.TrajectoryID = "traj-slow-fetch"
			resp.Trajectory.Steps = snapshot
			resp.Status = st
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "HandleCascadeUserInteraction":
			mu.Lock()
			rpcCalls++
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		case "CancelCascadeInvocation":
			_, _ = w.Write([]byte(`{}`))
		case "ListBackgroundTasks":
			_, _ = w.Write([]byte(`{"tasks":[]}`))
		case "GetCascadeTrajectoryGeneratorMetadata":
			_, _ = w.Write([]byte(`{"generatorMetadata":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-slow-fetch", streamCtx, streamCancel)
	s.sentTurns = 1

	syncDone := make(chan struct{})
	go func() {
		defer close(syncDone)
		s.syncTrajectoryAndState(context.Background(), -1, "")
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("slow fetch did not start")
	}
	if err := s.CancelCurrentTurn(); err != nil {
		t.Fatalf("CancelCurrentTurn err: %v", err)
	}
	// New SendMessage turn started while the slow fetch is still in flight.
	s.mu.Lock()
	s.sentTurns++
	s.mu.Unlock()
	close(release)
	select {
	case <-syncDone:
	case <-time.After(2 * time.Second):
		t.Fatal("slow fetch sync did not finish")
	}
	s.mu.Lock()
	_, hasNew := s.pendingAsks["ask-new"]
	_, hasOld := s.pendingAsks["ask-old"]
	s.mu.Unlock()
	if !hasNew || hasOld {
		t.Fatalf("pendingAsks new=%v old=%v, want only new ask from new turn", hasNew, hasOld)
	}
	if err := s.AnswerQuestion(context.Background(), types.AskUserAnswer{
		ToolUseID: "ask-new",
		Answers:   map[string]string{"Question?": "A"},
	}); err != nil {
		t.Fatalf("AnswerQuestion new turn ask err: %v", err)
	}
	mu.Lock()
	gotRPC := rpcCalls
	mu.Unlock()
	if gotRPC != 1 {
		t.Fatalf("rpcCalls = %d, want 1", gotRPC)
	}
}

func TestCancelUnobservedOldAskDoesNotResurrectOrphanCard(t *testing.T) {
	oldAsk := testAskStep(t, "ask-unobserved")
	var (
		mu     sync.Mutex
		steps  []TrajectoryStep
		status = "CASCADE_RUN_STATUS_RUNNING"
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			mu.Lock()
			snapshot := append([]TrajectoryStep(nil), steps...)
			st := status
			mu.Unlock()
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-unobserved"
			resp.Trajectory.TrajectoryID = "traj-unobserved"
			resp.Trajectory.Steps = snapshot
			resp.Status = st
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "CancelCascadeInvocation":
			_, _ = w.Write([]byte(`{}`))
		case "ListBackgroundTasks":
			_, _ = w.Write([]byte(`{"tasks":[]}`))
		case "GetCascadeTrajectoryGeneratorMetadata":
			_, _ = w.Write([]byte(`{"generatorMetadata":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-unobserved", streamCtx, streamCancel)
	s.sentTurns = 1 // canceled turn's USER_INPUT has not even been synced yet
	if err := s.CancelCurrentTurn(); err != nil {
		t.Fatalf("CancelCurrentTurn err: %v", err)
	}
	var (
		evMu      sync.Mutex
		askEvents []string
	)
	s.OnUpdate(func(ev types.Event) {
		if callID, ok := askToolEventCallID(ev); ok {
			tc := ev.Data.(types.ToolCall)
			evMu.Lock()
			askEvents = append(askEvents, callID+":"+tc.Status)
			evMu.Unlock()
		}
	})
	mu.Lock()
	steps = []TrajectoryStep{testUserInputStep(t), oldAsk}
	mu.Unlock()
	s.syncTrajectoryAndState(context.Background(), -1, "")
	s.mu.Lock()
	pending := len(s.pendingAsks)
	s.mu.Unlock()
	if pending != 0 {
		t.Fatalf("pendingAsks = %d, want unobserved old ask suppressed", pending)
	}
	evMu.Lock()
	if len(askEvents) != 0 {
		evMu.Unlock()
		t.Fatalf("unobserved old ask emitted orphan card events: %#v", askEvents)
	}
	evMu.Unlock()

	doneAsk := oldAsk
	doneAsk.Status = "CORTEX_STEP_STATUS_DONE"
	mu.Lock()
	steps = []TrajectoryStep{testUserInputStep(t), doneAsk, testPlannerDoneStep(t, "done")}
	status = "CASCADE_RUN_STATUS_IDLE"
	mu.Unlock()
	s.syncTrajectoryAndState(context.Background(), -1, "")
	evMu.Lock()
	got := append([]string(nil), askEvents...)
	evMu.Unlock()
	if len(got) != 0 {
		t.Fatalf("late DONE for unobserved canceled ask emitted events: %#v", got)
	}
}

func TestPrunedSupersededAskTombstonedAndLateDoneFiltered(t *testing.T) {
	ask := testAskStep(t, "ask-superseded")
	var (
		mu     sync.Mutex
		steps  []TrajectoryStep
		status = "CASCADE_RUN_STATUS_RUNNING"
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			mu.Lock()
			snapshot := append([]TrajectoryStep(nil), steps...)
			st := status
			mu.Unlock()
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-pruned-ask"
			resp.Trajectory.TrajectoryID = "traj-pruned-ask"
			resp.Trajectory.Steps = snapshot
			resp.Status = st
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "ListBackgroundTasks":
			_, _ = w.Write([]byte(`{"tasks":[]}`))
		case "GetCascadeTrajectoryGeneratorMetadata":
			_, _ = w.Write([]byte(`{"generatorMetadata":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-pruned-ask", streamCtx, streamCancel)
	var (
		evMu      sync.Mutex
		askEvents []string
	)
	s.OnUpdate(func(ev types.Event) {
		if callID, ok := askToolEventCallID(ev); ok {
			tc := ev.Data.(types.ToolCall)
			evMu.Lock()
			askEvents = append(askEvents, callID+":"+tc.Status)
			evMu.Unlock()
		}
	})
	mu.Lock()
	steps = []TrajectoryStep{testUserInputStep(t), ask}
	mu.Unlock()
	s.syncTrajectoryAndState(context.Background(), -1, "")
	s.mu.Lock()
	_, pendingBefore := s.pendingAsks["ask-superseded"]
	s.mu.Unlock()
	if !pendingBefore {
		t.Fatal("ask not registered before being superseded")
	}

	mu.Lock()
	steps = []TrajectoryStep{testUserInputStep(t), ask, testUserInputStep(t), testPlannerDoneStep(t, "next turn")}
	mu.Unlock()
	s.syncTrajectoryAndState(context.Background(), -1, "")
	s.mu.Lock()
	_, pendingAfter := s.pendingAsks["ask-superseded"]
	_, tombstoned := s.canceledAskCallIDs["ask-superseded"]
	s.mu.Unlock()
	if pendingAfter || !tombstoned {
		t.Fatalf("pending=%v tombstoned=%v, want false/true after supersede prune", pendingAfter, tombstoned)
	}

	doneAsk := ask
	doneAsk.Status = "CORTEX_STEP_STATUS_DONE"
	mu.Lock()
	steps = []TrajectoryStep{testUserInputStep(t), doneAsk, testUserInputStep(t), testPlannerDoneStep(t, "next turn")}
	status = "CASCADE_RUN_STATUS_IDLE"
	mu.Unlock()
	s.syncTrajectoryAndState(context.Background(), -1, "")
	evMu.Lock()
	got := append([]string(nil), askEvents...)
	evMu.Unlock()
	if len(got) != 2 || got[0] != "ask-superseded:in_progress" || got[1] != "ask-superseded:cancelled" {
		t.Fatalf("ask events = %#v, want in_progress then cancelled with late done filtered", got)
	}
}

func TestCancelNotBlockedBySlowBackgroundRefresh(t *testing.T) {
	var (
		listStarted = make(chan struct{}, 1)
		listRelease = make(chan struct{})
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-slow-rpc"
			resp.Trajectory.TrajectoryID = "traj-slow-rpc"
			resp.Trajectory.Steps = []TrajectoryStep{testUserInputStep(t), testPlannerDoneStep(t, "done")}
			resp.Status = "CASCADE_RUN_STATUS_IDLE"
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "ListBackgroundTasks":
			select {
			case listStarted <- struct{}{}:
			default:
			}
			<-listRelease
			_, _ = w.Write([]byte(`{"tasks":[]}`))
		case "CancelCascadeInvocation":
			_, _ = w.Write([]byte(`{}`))
		case "GetCascadeTrajectoryGeneratorMetadata":
			_, _ = w.Write([]byte(`{"generatorMetadata":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-slow-rpc", streamCtx, streamCancel)
	waiter := &turnWaiter{startSteps: 0, done: make(chan error, 1)}
	s.activeTurn = waiter

	syncDone := make(chan struct{})
	go func() {
		defer close(syncDone)
		s.syncTrajectoryAndState(context.Background(), -1, "")
	}()
	select {
	case <-listStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("slow ListBackgroundTasks RPC did not start")
	}
	cancelDone := make(chan error, 1)
	go func() {
		cancelDone <- s.CancelCurrentTurn()
	}()
	select {
	case err := <-cancelDone:
		if err != nil {
			t.Fatalf("CancelCurrentTurn err: %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		close(listRelease)
		t.Fatal("CancelCurrentTurn blocked on slow background-task RPC")
	}
	close(listRelease)
	select {
	case <-syncDone:
	case <-time.After(2 * time.Second):
		t.Fatal("sync did not finish after slow RPC released")
	}
}

func TestCancelNotBlockedByBlockedEmit(t *testing.T) {
	ask := testAskStep(t, "ask-blocked-emit")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-blocked-emit"
			resp.Trajectory.TrajectoryID = "traj-blocked-emit"
			resp.Trajectory.Steps = []TrajectoryStep{testUserInputStep(t), ask}
			resp.Status = "CASCADE_RUN_STATUS_RUNNING"
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "CancelCascadeInvocation":
			_, _ = w.Write([]byte(`{}`))
		case "ListBackgroundTasks":
			_, _ = w.Write([]byte(`{"tasks":[]}`))
		case "GetCascadeTrajectoryGeneratorMetadata":
			_, _ = w.Write([]byte(`{"generatorMetadata":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-blocked-emit", streamCtx, streamCancel)
	emitStarted := make(chan struct{})
	emitRelease := make(chan struct{})
	cancelledSeen := make(chan struct{}, 1)
	var (
		once   sync.Once
		evMu   sync.Mutex
		askLog []string
	)
	s.OnUpdate(func(ev types.Event) {
		if callID, ok := askToolEventCallID(ev); ok {
			tc := ev.Data.(types.ToolCall)
			evMu.Lock()
			askLog = append(askLog, callID+":"+tc.Status)
			evMu.Unlock()
			if tc.Status == "in_progress" {
				once.Do(func() {
					close(emitStarted)
					<-emitRelease
				})
			}
			if tc.Status == "cancelled" {
				select {
				case cancelledSeen <- struct{}{}:
				default:
				}
			}
		}
	})
	syncDone := make(chan struct{})
	go func() {
		defer close(syncDone)
		s.syncTrajectoryAndState(context.Background(), -1, "")
	}()
	select {
	case <-emitStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("blocked emit did not start")
	}
	cancelDone := make(chan error, 1)
	go func() {
		cancelDone <- s.CancelCurrentTurn()
	}()
	select {
	case err := <-cancelDone:
		if err != nil {
			t.Fatalf("CancelCurrentTurn err: %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		close(emitRelease)
		t.Fatal("CancelCurrentTurn blocked on a blocked OnUpdate callback")
	}
	close(emitRelease)
	select {
	case <-syncDone:
	case <-time.After(2 * time.Second):
		t.Fatal("sync did not finish after emit released")
	}
	select {
	case <-cancelledSeen:
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled event was not delivered after blocked emit released")
	}
	evMu.Lock()
	got := append([]string(nil), askLog...)
	evMu.Unlock()
	if len(got) != 2 || got[0] != "ask-blocked-emit:in_progress" || got[1] != "ask-blocked-emit:cancelled" {
		t.Fatalf("ask events = %#v, want in_progress then cancelled", got)
	}
}

func TestAnswerQuestionRejectsTombstonedToolUseIDWithoutFallback(t *testing.T) {
	var rpcCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "HandleCascadeUserInteraction":
			rpcCalls.Add(1)
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-answer-fallback", streamCtx, streamCancel)
	s.pendingAsks["ask-new"] = pendingAskQuestion{CallID: "ask-new"}
	s.canceledAskCallIDs["ask-old"] = struct{}{}
	err := s.AnswerQuestion(context.Background(), types.AskUserAnswer{
		ToolUseID: "ask-old",
		Answers:   map[string]string{"Question?": "A"},
	})
	if err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("AnswerQuestion tombstoned err = %v, want cancelled error", err)
	}
	if rpcCalls.Load() != 0 {
		t.Fatalf("tombstoned ToolUseID fell back to new ask RPC, calls=%d", rpcCalls.Load())
	}
	s.mu.Lock()
	_, pending := s.pendingAsks["ask-new"]
	s.mu.Unlock()
	if !pending {
		t.Fatal("fallback to new ask removed/modified its pending entry")
	}
	if err := s.AnswerQuestion(context.Background(), types.AskUserAnswer{
		ToolUseID: "ask-new",
		Answers:   map[string]string{"Question?": "A"},
	}); err != nil {
		t.Fatalf("AnswerQuestion new ask err: %v", err)
	}
	if rpcCalls.Load() != 1 {
		t.Fatalf("rpcCalls = %d, want 1", rpcCalls.Load())
	}
}

func TestSubagentWatcherNon404NotFoundTextDoesNotExit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		if method == "GetCascadeTrajectory" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"code":"internal","message":"conversation not found"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	oldGrace := subagentIdleGraceDelay
	subagentIdleGraceDelay = 100 * time.Millisecond
	t.Cleanup(func() { subagentIdleGraceDelay = oldGrace })
	oldSettle := subagentTerminalSettleInterval
	subagentTerminalSettleInterval = 20 * time.Millisecond
	t.Cleanup(func() { subagentTerminalSettleInterval = oldSettle })
	s := newStateTestSession(NewClient(srv.URL, "tok"), "parent-strict-notfound", streamCtx, streamCancel)
	oldStep := testPlannerDoneStep(t, "old")
	tracker := newStepTracker("child-strict", 0, subagentAttribution{
		ParentToolUseID: "subagent-child-strict",
		TaskID:          "child-strict",
		SubagentType:    "self",
		TaskDescription: "Strict Worker",
	})
	tracker.processSteps("traj-child-strict", []TrajectoryStep{oldStep})
	s.subagentTrackers["child-strict"] = tracker
	s.subagentSteps["child-strict"] = []TrajectoryStep{oldStep}
	s.subagentStepsCount["child-strict"] = 1

	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		s.watchSubagent(dispatchedSubagent{
			CallID:         "call-send-strict",
			ConversationID: "child-strict",
			TypeName:       "self",
			Role:           "Strict Worker",
			IsReuse:        true,
		}, tracker, 1)
	}()
	select {
	case <-doneCh:
		t.Fatal("watcher exited on non-404 error whose message only contains 'not found'")
	case <-time.After(300 * time.Millisecond):
	}
	streamCancel()
	select {
	case <-doneCh:
	case <-time.After(2 * time.Second):
		t.Fatal("watcher did not exit after stream cancel")
	}
}

func TestSilentSubagentWatcherConsumesTokenUsageOffset(t *testing.T) {
	oldStep := testPlannerDoneStep(t, "Old reply")
	var metaCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "child-silent"
			resp.Trajectory.TrajectoryID = "traj-child-silent"
			resp.Trajectory.Steps = []TrajectoryStep{oldStep}
			resp.Status = "CASCADE_RUN_STATUS_IDLE"
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "GetCascadeTrajectoryGeneratorMetadata":
			metaCalls.Add(1)
			var req struct {
				Offset int `json:"generatorMetadataOffset"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Offset == 0 {
				_, _ = w.Write([]byte(`{"generatorMetadata":[{"chatModel":{"usage":{"inputTokens":"100","outputTokens":"10"}}}]}`))
			} else {
				_, _ = w.Write([]byte(`{"generatorMetadata":[]}`))
			}
		case "ListBackgroundTasks":
			_, _ = w.Write([]byte(`{"tasks":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	oldGrace := subagentIdleGraceDelay
	subagentIdleGraceDelay = 80 * time.Millisecond
	t.Cleanup(func() { subagentIdleGraceDelay = oldGrace })
	oldSettle := subagentTerminalSettleInterval
	subagentTerminalSettleInterval = 20 * time.Millisecond
	t.Cleanup(func() { subagentTerminalSettleInterval = oldSettle })
	s := newStateTestSession(NewClient(srv.URL, "tok"), "parent-silent", streamCtx, streamCancel)
	tracker := newStepTracker("child-silent", 0, subagentAttribution{
		ParentToolUseID: "subagent-child-silent",
		TaskID:          "child-silent",
		SubagentType:    "self",
		TaskDescription: "Silent Worker",
	})
	tracker.processSteps("traj-child-silent", []TrajectoryStep{oldStep})
	s.subagentTrackers["child-silent"] = tracker
	s.subagentSteps["child-silent"] = []TrajectoryStep{oldStep}
	s.subagentStepsCount["child-silent"] = 1
	var childDone atomic.Int32
	s.OnUpdate(func(ev types.Event) {
		if ev.Type == types.EventTypeMessageDone {
			if d, ok := ev.Data.(types.MessageDone); ok && d.ParentToolUseID != "" {
				childDone.Add(1)
			}
		}
	})
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		s.watchSubagent(dispatchedSubagent{
			CallID:         "call-send-silent",
			ConversationID: "child-silent",
			TypeName:       "self",
			Role:           "Silent Worker",
			IsReuse:        true,
		}, tracker, 1)
	}()
	select {
	case <-doneCh:
	case <-time.After(2 * time.Second):
		t.Fatal("watcher did not exit")
	}
	if childDone.Load() != 0 {
		t.Fatalf("silent watcher emitted %d child MessageDone, want 0", childDone.Load())
	}
	s.mu.Lock()
	offset := s.subagentGenOffsets["child-silent"]
	s.mu.Unlock()
	if offset != 1 {
		t.Fatalf("subagentGenOffsets[child-silent] = %d, want 1 (usage consumed on silent exit)", offset)
	}
	if metaCalls.Load() == 0 {
		t.Fatal("expected generator metadata RPC on silent exit")
	}
}

func TestSubagentWatcherDynamicActivityNotFoundExits(t *testing.T) {
	// Fresh child becomes active (content emitted), then disappears with a
	// conclusive 404; watcher must still exit using dynamic sawActivity.
	replyStep := testPlannerDoneStep(t, "reply")
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		if method == "GetCascadeTrajectory" {
			if calls.Add(1) == 1 {
				w.Header().Set("Content-Type", "application/json")
				resp := UpstreamTrajectoryResp{}
				resp.Trajectory.CascadeID = "child-vanish"
				resp.Trajectory.TrajectoryID = "traj-child-vanish"
				resp.Trajectory.Steps = []TrajectoryStep{replyStep}
				resp.Status = "CASCADE_RUN_STATUS_IDLE"
				payload, _ := json.Marshal(resp)
				_, _ = w.Write(payload)
				return
			}
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "ListBackgroundTasks":
			_, _ = w.Write([]byte(`{"tasks":[]}`))
		case "GetCascadeTrajectoryGeneratorMetadata":
			_, _ = w.Write([]byte(`{"generatorMetadata":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	oldGrace := subagentIdleGraceDelay
	subagentIdleGraceDelay = 100 * time.Millisecond
	t.Cleanup(func() { subagentIdleGraceDelay = oldGrace })
	oldSettle := subagentTerminalSettleInterval
	subagentTerminalSettleInterval = 20 * time.Millisecond
	t.Cleanup(func() { subagentTerminalSettleInterval = oldSettle })
	s := newStateTestSession(NewClient(srv.URL, "tok"), "parent-vanish", streamCtx, streamCancel)
	tracker := newStepTracker("child-vanish", 0, subagentAttribution{
		ParentToolUseID: "subagent-child-vanish",
		TaskID:          "child-vanish",
		SubagentType:    "self",
		TaskDescription: "Vanish Worker",
	})
	// Fresh spawn: first poll emits reply content, then child disappears.
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		s.watchSubagent(dispatchedSubagent{
			CallID:         "subagent-child-vanish",
			ConversationID: "child-vanish",
			TypeName:       "self",
			Role:           "Vanish Worker",
		}, tracker, 0)
	}()
	select {
	case <-doneCh:
	case <-time.After(3 * time.Second):
		t.Fatal("watcher did not exit after active child returned conclusive 404")
	}
}
