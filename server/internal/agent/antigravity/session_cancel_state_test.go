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
		steps    []TrajectoryStep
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
	oldAsk := testAskStep(t, "ask-old")
	mu.Lock()
	steps = []TrajectoryStep{testUserInputStep(t), oldAsk}
	mu.Unlock()
	s.syncTrajectoryAndState(context.Background(), -1, "")
	if err := s.CancelCurrentTurn(); err != nil {
		t.Fatalf("CancelCurrentTurn err: %v", err)
	}

	// Out-of-turn continuation appends a planner response and a new ask
	// without any new USER_INPUT step.
	ootPlanner := testPlannerDoneStep(t, "background task resumed")
	ootAsk := testAskStep(t, "ask-oot")
	mu.Lock()
	steps = []TrajectoryStep{testUserInputStep(t), oldAsk, ootPlanner, ootAsk}
	mu.Unlock()
	var (
		evdMu     sync.Mutex
		askEvents []string
	)
	s.OnUpdate(func(ev types.Event) {
		if callID, ok := askToolEventCallID(ev); ok {
			tc := ev.Data.(types.ToolCall)
			evdMu.Lock()
			askEvents = append(askEvents, callID+":"+tc.Status)
			evdMu.Unlock()
		}
	})
	s.syncTrajectoryAndState(context.Background(), -1, "")
	s.mu.Lock()
	_, pending := s.pendingAsks["ask-oot"]
	_, oldPending := s.pendingAsks["ask-old"]
	s.mu.Unlock()
	if !pending || oldPending {
		t.Fatalf("pendingAsks ask-oot=%v ask-old=%v, want out-of-turn ask visible", pending, oldPending)
	}
	evdMu.Lock()
	gotEvents := append([]string(nil), askEvents...)
	evdMu.Unlock()
	if len(gotEvents) != 1 || gotEvents[0] != "ask-oot:in_progress" {
		t.Fatalf("ask events = %#v, want [ask-oot:in_progress]", gotEvents)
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
	s.cancelSnapshotTimeout = 50 * time.Millisecond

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
	s.turnGen++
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
	// The old WAITING ask exists upstream but has never been synced locally.
	mu.Lock()
	steps = []TrajectoryStep{testUserInputStep(t), oldAsk}
	mu.Unlock()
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

func TestCancelDuringPreSendRPCKeepsNextTurnAskAnswerable(t *testing.T) {
	ask := testAskStep(t, "ask-f1")
	user := testUserInputStep(t)
	var (
		mu          sync.Mutex
		steps       []TrajectoryStep
		status      = "CASCADE_RUN_STATUS_IDLE"
		seedStarted = make(chan struct{}, 1)
		seedRelease = make(chan struct{})
		seedCalls   atomic.Int32
		sendCalls   int
		sendCh      = make(chan int, 4)
		rpcCalls    atomic.Int32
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
			resp.Trajectory.CascadeID = "cid-f1"
			resp.Trajectory.TrajectoryID = "traj-f1"
			resp.Trajectory.Steps = snapshot
			resp.Status = st
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "SendUserCascadeMessage":
			mu.Lock()
			sendCalls++
			n := sendCalls
			steps = []TrajectoryStep{user, ask}
			status = "CASCADE_RUN_STATUS_RUNNING"
			mu.Unlock()
			sendCh <- n
			_, _ = w.Write([]byte(`{}`))
		case "GetCascadeTrajectoryGeneratorMetadata":
			if seedCalls.Add(1) == 1 {
				seedStarted <- struct{}{}
				<-seedRelease
			}
			_, _ = w.Write([]byte(`{"generatorMetadata":[]}`))
		case "HandleCascadeUserInteraction":
			rpcCalls.Add(1)
			_, _ = w.Write([]byte(`{}`))
		case "CancelCascadeInvocation":
			_, _ = w.Write([]byte(`{}`))
		case "ListBackgroundTasks":
			_, _ = w.Write([]byte(`{"tasks":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-f1", streamCtx, streamCancel)
	s.inst.commands = newSlashCommandCatalog()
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
	sendErr1 := make(chan error, 1)
	go func() { sendErr1 <- s.SendMessage(context.Background(), "first") }()
	select {
	case <-seedStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("pre-send seed metadata RPC did not start")
	}
	if err := s.CancelCurrentTurn(); err != nil {
		t.Fatalf("CancelCurrentTurn err: %v", err)
	}
	close(seedRelease)
	select {
	case <-sendErr1:
	case <-time.After(2 * time.Second):
		t.Fatal("first SendMessage did not return after cancel")
	}
	s.mu.Lock()
	boundary := s.canceledStepBoundary
	s.mu.Unlock()
	if boundary != 0 {
		t.Fatalf("pre-send cancel boundary=%d, want 0", boundary)
	}
	mu.Lock()
	firstSendCalls := sendCalls
	mu.Unlock()
	if firstSendCalls != 0 {
		t.Fatalf("SendUserCascadeMessage called %d during canceled pre-send, want 0", firstSendCalls)
	}

	sendErr2 := make(chan error, 1)
	go func() { sendErr2 <- s.SendMessage(context.Background(), "second") }()
	select {
	case n := <-sendCh:
		if n != 1 {
			t.Fatalf("send count = %d, want 1", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second SendMessage did not reach upstream")
	}
	s.syncTrajectoryAndState(context.Background(), -1, "")
	s.mu.Lock()
	_, pending := s.pendingAsks["ask-f1"]
	s.mu.Unlock()
	if !pending {
		t.Fatal("first ask of real first turn was suppressed after pre-send cancel")
	}
	if err := s.AnswerQuestion(context.Background(), types.AskUserAnswer{
		ToolUseID: "ask-f1",
		Answers:   map[string]string{"Question?": "A"},
	}); err != nil {
		t.Fatalf("AnswerQuestion err: %v", err)
	}
	if rpcCalls.Load() != 1 {
		t.Fatalf("rpcCalls = %d, want 1", rpcCalls.Load())
	}
	evMu.Lock()
	gotEvents := append([]string(nil), askEvents...)
	evMu.Unlock()
	if len(gotEvents) < 2 || gotEvents[0] != "ask-f1:in_progress" {
		t.Fatalf("ask events = %#v, want ask-f1 visible and answerable", gotEvents)
	}
	_ = s.Close()
	select {
	case <-sendErr2:
	case <-time.After(2 * time.Second):
		t.Fatal("second SendMessage did not finish after close")
	}
}

func TestCancelDuringInFlightSendDoesNotResurrectTurnAsk(t *testing.T) {
	user1 := testUserInputStep(t)
	user2 := testUserInputStep(t)
	ask2 := testAskStep(t, "ask-f2")
	var (
		mu          sync.Mutex
		steps       = []TrajectoryStep{user1}
		status      = "CASCADE_RUN_STATUS_IDLE"
		sendStarted = make(chan struct{}, 1)
		sendRelease = make(chan struct{})
		rpcCalls    atomic.Int32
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
			resp.Trajectory.CascadeID = "cid-f2"
			resp.Trajectory.TrajectoryID = "traj-f2"
			resp.Trajectory.Steps = snapshot
			resp.Status = st
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "SendUserCascadeMessage":
			mu.Lock()
			steps = []TrajectoryStep{user1, user2, ask2}
			status = "CASCADE_RUN_STATUS_RUNNING"
			mu.Unlock()
			sendStarted <- struct{}{}
			<-sendRelease
			_, _ = w.Write([]byte(`{}`))
		case "GetCascadeTrajectoryGeneratorMetadata":
			_, _ = w.Write([]byte(`{"generatorMetadata":[]}`))
		case "HandleCascadeUserInteraction":
			rpcCalls.Add(1)
			_, _ = w.Write([]byte(`{}`))
		case "CancelCascadeInvocation":
			_, _ = w.Write([]byte(`{}`))
		case "ListBackgroundTasks":
			_, _ = w.Write([]byte(`{"tasks":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-f2", streamCtx, streamCancel)
	s.inst.commands = newSlashCommandCatalog()
	s.syncTrajectoryAndState(context.Background(), -1, "")
	sendErr := make(chan error, 1)
	go func() { sendErr <- s.SendMessage(context.Background(), "second") }()
	select {
	case <-sendStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("SendUserCascadeMessage did not start")
	}
	if err := s.CancelCurrentTurn(); err != nil {
		t.Fatalf("CancelCurrentTurn err: %v", err)
	}
	close(sendRelease)
	select {
	case <-sendErr:
	case <-time.After(2 * time.Second):
		t.Fatal("SendMessage did not return after cancel")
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
	s.syncTrajectoryAndState(context.Background(), -1, "")
	s.mu.Lock()
	pending := len(s.pendingAsks)
	_, tombstoned := s.canceledAskCallIDs["ask-f2"]
	s.mu.Unlock()
	if pending != 0 || !tombstoned {
		t.Fatalf("pending=%d tombstoned=%v, want canceled in-flight turn ask suppressed", pending, tombstoned)
	}
	evMu.Lock()
	gotEvents := append([]string(nil), askEvents...)
	evMu.Unlock()
	if len(gotEvents) != 0 {
		t.Fatalf("canceled in-flight send ask emitted events: %#v", gotEvents)
	}
	if err := s.AnswerQuestion(context.Background(), types.AskUserAnswer{
		ToolUseID: "ask-f2",
		Answers:   map[string]string{"Question?": "A"},
	}); err == nil {
		t.Fatal("AnswerQuestion accepted canceled in-flight turn ask")
	}
	if rpcCalls.Load() != 0 {
		t.Fatalf("rpcCalls = %d, want 0", rpcCalls.Load())
	}
}

func TestMessageDoneWaiterFinishesAfterBlockedQueuedEvents(t *testing.T) {
	var (
		eventsMu  sync.Mutex
		events    []types.Event
		emitStart = make(chan struct{})
		release   = make(chan struct{})
		once      sync.Once
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-queue-order"
			resp.Trajectory.TrajectoryID = "traj-queue-order"
			resp.Trajectory.Steps = []TrajectoryStep{testUserInputStep(t), testPlannerDoneStep(t, "final")}
			resp.Status = "CASCADE_RUN_STATUS_IDLE"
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
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-queue-order", streamCtx, streamCancel)
	s.OnUpdate(func(ev types.Event) {
		eventsMu.Lock()
		events = append(events, ev)
		eventsMu.Unlock()
		if ev.Type == types.EventTypeTurnStart {
			once.Do(func() {
				close(emitStart)
				<-release
			})
		}
	})
	waiter := &turnWaiter{startSteps: 0, done: make(chan error, 1)}
	s.activeTurn = waiter

	// Goroutine A becomes the active drainer and blocks in OnUpdate.
	blockerDone := make(chan struct{})
	go func() {
		defer close(blockerDone)
		s.emit(types.Event{Type: types.EventTypeTurnStart, SessionID: s.cascadeID})
	}()
	select {
	case <-emitStart:
	case <-time.After(2 * time.Second):
		t.Fatal("blocking OnUpdate did not start")
	}

	// Goroutine B syncs a terminal snapshot: enqueue chunk + MessageDone then
	// queue waiter finish behind them.
	syncDone := make(chan struct{})
	go func() {
		defer close(syncDone)
		s.syncTrajectoryAndState(context.Background(), -1, "")
	}()
	select {
	case <-syncDone:
	case <-time.After(2 * time.Second):
		t.Fatal("terminal sync blocked on earlier drainer")
	}
	select {
	case err := <-waiter.done:
		t.Fatalf("waiter finished before blocked queued events delivered: %v", err)
	default:
	}
	eventsMu.Lock()
	before := append([]types.Event(nil), events...)
	eventsMu.Unlock()
	if len(before) != 1 || before[0].Type != types.EventTypeTurnStart {
		t.Fatalf("events delivered before unblock = %#v, want only blocked TurnStart", before)
	}
	close(release)
	select {
	case <-blockerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("drainer did not finish after release")
	}
	select {
	case err := <-waiter.done:
		if err != nil {
			t.Fatalf("waiter finish err: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiter did not finish after queued events drained")
	}
	eventsMu.Lock()
	got := append([]types.Event(nil), events...)
	eventsMu.Unlock()
	chunkIdx, doneIdx := -1, -1
	for i, ev := range got {
		if ev.Type == types.EventTypeMessageChunk && chunkIdx < 0 {
			chunkIdx = i
		}
		if ev.Type == types.EventTypeMessageDone {
			doneIdx = i
		}
	}
	if chunkIdx < 0 || doneIdx < 0 || chunkIdx >= doneIdx {
		t.Fatalf("tail event order wrong: chunkIdx=%d doneIdx=%d events=%#v", chunkIdx, doneIdx, got)
	}
}

func TestCanceledSlowFetchDoesNotEmitMessageDone(t *testing.T) {
	var (
		fetchStarted = make(chan struct{}, 1)
		fetchRelease = make(chan struct{})
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			select {
			case fetchStarted <- struct{}{}:
			default:
			}
			<-fetchRelease
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-canceled-fetch"
			resp.Trajectory.TrajectoryID = "traj-canceled-fetch"
			resp.Trajectory.Steps = []TrajectoryStep{testUserInputStep(t), testPlannerDoneStep(t, "late")}
			resp.Status = "CASCADE_RUN_STATUS_IDLE"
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
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-canceled-fetch", streamCtx, streamCancel)
	s.cancelSnapshotTimeout = 50 * time.Millisecond
	waiter := &turnWaiter{startSteps: 0, done: make(chan error, 1)}
	s.activeTurn = waiter
	var (
		evMu    sync.Mutex
		doneSaw int
	)
	s.OnUpdate(func(ev types.Event) {
		if ev.Type == types.EventTypeMessageDone {
			if d, ok := ev.Data.(types.MessageDone); ok && d.ParentToolUseID == "" {
				evMu.Lock()
				doneSaw++
				evMu.Unlock()
			}
		}
	})
	syncDone := make(chan struct{})
	go func() {
		defer close(syncDone)
		s.syncTrajectoryAndState(context.Background(), -1, "")
	}()
	select {
	case <-fetchStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("slow fetch did not start")
	}
	if err := s.CancelCurrentTurn(); err != nil {
		t.Fatalf("CancelCurrentTurn err: %v", err)
	}
	close(fetchRelease)
	select {
	case <-syncDone:
	case <-time.After(2 * time.Second):
		t.Fatal("slow fetch sync did not finish")
	}
	// activeTurn still points at canceled waiter (simulating SendMessage defer
	// blocked in cancelUpstreamInvocation).
	s.mu.Lock()
	stillActive := s.activeTurn == waiter
	s.mu.Unlock()
	if !stillActive {
		t.Fatal("test invariant: activeTurn should still reference waiter")
	}
	s.syncTrajectoryAndState(context.Background(), -1, "")
	select {
	case err := <-waiter.done:
		t.Fatalf("canceled turn waiter finished via MessageDone: %v", err)
	default:
	}
	evMu.Lock()
	gotDone := doneSaw
	evMu.Unlock()
	if gotDone != 0 {
		t.Fatalf("canceled turn emitted %d MessageDone events, want 0", gotDone)
	}
}

func TestCancelDeliversCancelledBeforeSlowCancelRPC(t *testing.T) {
	ask := testAskStep(t, "ask-slow-cancel")
	var (
		cancelStarted  atomic.Bool
		cancelRPCReach = make(chan struct{}, 1)
		cancelRelease  = make(chan struct{})
		cancelledSeen  = make(chan struct{}, 1)
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-slow-cancel"
			resp.Trajectory.TrajectoryID = "traj-slow-cancel"
			resp.Trajectory.Steps = []TrajectoryStep{testUserInputStep(t), ask}
			resp.Status = "CASCADE_RUN_STATUS_RUNNING"
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "CancelCascadeInvocation":
			cancelStarted.Store(true)
			select {
			case cancelRPCReach <- struct{}{}:
			default:
			}
			<-cancelRelease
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
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-slow-cancel", streamCtx, streamCancel)
	s.syncTrajectoryAndState(context.Background(), -1, "")
	s.OnUpdate(func(ev types.Event) {
		if callID, ok := askToolEventCallID(ev); ok {
			if tc, ok := ev.Data.(types.ToolCall); ok && callID == "ask-slow-cancel" && tc.Status == "cancelled" {
				if cancelStarted.Load() {
					t.Errorf("cancelled event delivered after slow cancel RPC started")
				}
				select {
				case cancelledSeen <- struct{}{}:
				default:
				}
			}
		}
	})
	cancelDone := make(chan error, 1)
	go func() { cancelDone <- s.CancelCurrentTurn() }()
	select {
	case <-cancelledSeen:
	case <-time.After(2 * time.Second):
		close(cancelRelease)
		t.Fatal("cancelled event was not delivered before cancel RPC completed")
	}
	select {
	case <-cancelRPCReach:
	case <-time.After(2 * time.Second):
		close(cancelRelease)
		t.Fatal("cancel RPC did not start")
	}
	close(cancelRelease)
	select {
	case err := <-cancelDone:
		if err != nil {
			t.Fatalf("CancelCurrentTurn err: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("CancelCurrentTurn did not return")
	}
}

func TestCancelInFlightSendFailureWithoutUpstreamInputDoesNotKillNextAsk(t *testing.T) {
	user1 := testUserInputStep(t)
	user2 := testUserInputStep(t)
	ask := testAskStep(t, "ask-next-after-failed-send")
	var (
		mu          sync.Mutex
		steps       = []TrajectoryStep{user1}
		status      = "CASCADE_RUN_STATUS_RUNNING"
		sendStarted = make(chan struct{}, 1)
		sendRelease = make(chan struct{})
		sendCount   int
		sendCh      = make(chan int, 4)
		rpcCalls    atomic.Int32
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
			resp.Trajectory.CascadeID = "cid-failed-send"
			resp.Trajectory.TrajectoryID = "traj-failed-send"
			resp.Trajectory.Steps = snapshot
			resp.Status = st
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "SendUserCascadeMessage":
			mu.Lock()
			sendCount++
			n := sendCount
			mu.Unlock()
			if n == 1 {
				sendStarted <- struct{}{}
				<-sendRelease
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"code":"internal","message":"send failed"}`))
				return
			}
			mu.Lock()
			steps = []TrajectoryStep{user1, user2, ask}
			status = "CASCADE_RUN_STATUS_RUNNING"
			mu.Unlock()
			sendCh <- n
			_, _ = w.Write([]byte(`{}`))
		case "GetCascadeTrajectoryGeneratorMetadata":
			_, _ = w.Write([]byte(`{"generatorMetadata":[]}`))
		case "HandleCascadeUserInteraction":
			rpcCalls.Add(1)
			_, _ = w.Write([]byte(`{}`))
		case "CancelCascadeInvocation":
			_, _ = w.Write([]byte(`{}`))
		case "ListBackgroundTasks":
			_, _ = w.Write([]byte(`{"tasks":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-failed-send", streamCtx, streamCancel)
	s.inst.commands = newSlashCommandCatalog()
	s.syncTrajectoryAndState(context.Background(), -1, "")

	sendErr1 := make(chan error, 1)
	go func() { sendErr1 <- s.SendMessage(context.Background(), "second") }()
	select {
	case <-sendStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("first send did not start")
	}
	if err := s.CancelCurrentTurn(); err != nil {
		t.Fatalf("CancelCurrentTurn err: %v", err)
	}
	close(sendRelease)
	select {
	case err := <-sendErr1:
		if err == nil {
			t.Fatal("expected failed send error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("failed SendMessage did not return")
	}

	sendErr2 := make(chan error, 1)
	go func() { sendErr2 <- s.SendMessage(context.Background(), "third") }()
	select {
	case n := <-sendCh:
		if n != 2 {
			t.Fatalf("send count = %d, want 2", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("next SendMessage did not reach upstream")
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
	s.syncTrajectoryAndState(context.Background(), -1, "")
	s.mu.Lock()
	_, pending := s.pendingAsks["ask-next-after-failed-send"]
	s.mu.Unlock()
	if !pending {
		t.Fatal("next real message ask was suppressed after canceled failed send")
	}
	if err := s.AnswerQuestion(context.Background(), types.AskUserAnswer{
		ToolUseID: "ask-next-after-failed-send",
		Answers:   map[string]string{"Question?": "A"},
	}); err != nil {
		t.Fatalf("AnswerQuestion err: %v", err)
	}
	if rpcCalls.Load() != 1 {
		t.Fatalf("rpcCalls = %d, want 1", rpcCalls.Load())
	}
	evMu.Lock()
	gotEvents := append([]string(nil), askEvents...)
	evMu.Unlock()
	if len(gotEvents) == 0 || gotEvents[0] != "ask-next-after-failed-send:in_progress" {
		t.Fatalf("ask events = %#v", gotEvents)
	}
	_ = s.Close()
	select {
	case <-sendErr2:
	case <-time.After(2 * time.Second):
		t.Fatal("second SendMessage did not finish after close")
	}
}

func TestCancelWithCachedUserInputTombstonesLateAskAtBoundary(t *testing.T) {
	u1 := testUserInputStep(t)
	p1 := testPlannerDoneStep(t, "one")
	u2 := testUserInputStep(t)
	p2 := testPlannerDoneStep(t, "two")
	lateAsk := testAskStep(t, "ask-late-at-boundary")
	var (
		mu     sync.Mutex
		steps  = []TrajectoryStep{u1, p1, u2, p2}
		status = "CASCADE_RUN_STATUS_RUNNING"
		rpc    atomic.Int32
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
			resp.Trajectory.CascadeID = "cid-late-boundary"
			resp.Trajectory.TrajectoryID = "traj-late-boundary"
			resp.Trajectory.Steps = snapshot
			resp.Status = st
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "HandleCascadeUserInteraction":
			rpc.Add(1)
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
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-late-boundary", streamCtx, streamCancel)
	s.syncTrajectoryAndState(context.Background(), -1, "")
	s.mu.Lock()
	cachedLen := len(s.stepsCache)
	s.mu.Unlock()
	if cachedLen != 4 {
		t.Fatalf("cached len = %d, want 4", cachedLen)
	}
	// Turn 2 WAITING ask appears at index == cached boundary, but upstream
	// snapshot at cancel time includes it.
	mu.Lock()
	steps = []TrajectoryStep{u1, p1, u2, p2, lateAsk}
	mu.Unlock()
	if err := s.CancelCurrentTurn(); err != nil {
		t.Fatalf("CancelCurrentTurn err: %v", err)
	}
	s.mu.Lock()
	boundary := s.canceledStepBoundary
	_, tombstoned := s.canceledAskCallIDs["ask-late-at-boundary"]
	s.mu.Unlock()
	if boundary < 5 || !tombstoned {
		t.Fatalf("boundary=%d tombstoned=%v, want cancel snapshot boundary/tombstone", boundary, tombstoned)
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
	s.syncTrajectoryAndState(context.Background(), -1, "")
	s.mu.Lock()
	pending := len(s.pendingAsks)
	s.mu.Unlock()
	if pending != 0 {
		t.Fatalf("late ask at boundary resurrected pending=%d", pending)
	}
	evMu.Lock()
	got := append([]string(nil), askEvents...)
	evMu.Unlock()
	if len(got) != 0 {
		t.Fatalf("late ask emitted events: %#v", got)
	}
	if err := s.AnswerQuestion(context.Background(), types.AskUserAnswer{
		ToolUseID: "ask-late-at-boundary",
		Answers:   map[string]string{"Question?": "A"},
	}); err == nil {
		t.Fatal("AnswerQuestion accepted tombstoned late ask")
	}
	if rpc.Load() != 0 {
		t.Fatalf("rpc calls = %d, want 0", rpc.Load())
	}
}

func TestOutOfTurnAskSurvivesSlowFailingNewSend(t *testing.T) {
	u1 := testUserInputStep(t)
	oldAsk := testAskStep(t, "ask-old-oot")
	planner := testPlannerDoneStep(t, "resumed")
	ootAsk := testAskStep(t, "ask-oot-keep")
	var (
		mu          sync.Mutex
		steps       = []TrajectoryStep{u1, oldAsk}
		status      = "CASCADE_RUN_STATUS_RUNNING"
		sendStarted = make(chan struct{}, 1)
		sendRelease = make(chan struct{})
		rpcCalls    atomic.Int32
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
			resp.Trajectory.CascadeID = "cid-oot-slow-send"
			resp.Trajectory.TrajectoryID = "traj-oot-slow-send"
			resp.Trajectory.Steps = snapshot
			resp.Status = st
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "SendUserCascadeMessage":
			sendStarted <- struct{}{}
			<-sendRelease
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"code":"internal","message":"send failed"}`))
		case "GetCascadeTrajectoryGeneratorMetadata":
			_, _ = w.Write([]byte(`{"generatorMetadata":[]}`))
		case "HandleCascadeUserInteraction":
			rpcCalls.Add(1)
			_, _ = w.Write([]byte(`{}`))
		case "CancelCascadeInvocation":
			_, _ = w.Write([]byte(`{}`))
		case "ListBackgroundTasks":
			_, _ = w.Write([]byte(`{"tasks":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-oot-slow-send", streamCtx, streamCancel)
	s.inst.commands = newSlashCommandCatalog()
	s.syncTrajectoryAndState(context.Background(), -1, "")
	if err := s.CancelCurrentTurn(); err != nil {
		t.Fatalf("CancelCurrentTurn err: %v", err)
	}
	mu.Lock()
	steps = []TrajectoryStep{u1, oldAsk, planner, ootAsk}
	mu.Unlock()
	var (
		evMu      sync.Mutex
		cancelled []string
		askEvents []string
	)
	s.OnUpdate(func(ev types.Event) {
		if callID, ok := askToolEventCallID(ev); ok {
			tc := ev.Data.(types.ToolCall)
			evMu.Lock()
			askEvents = append(askEvents, callID+":"+tc.Status)
			if tc.Status == "cancelled" {
				cancelled = append(cancelled, callID)
			}
			evMu.Unlock()
		}
	})
	s.syncTrajectoryAndState(context.Background(), -1, "")
	s.mu.Lock()
	_, pendingBefore := s.pendingAsks["ask-oot-keep"]
	s.mu.Unlock()
	if !pendingBefore {
		t.Fatal("out-of-turn ask not pending before new send")
	}

	sendErr := make(chan error, 1)
	go func() { sendErr <- s.SendMessage(context.Background(), "new message") }()
	select {
	case <-sendStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("new send did not start")
	}
	// Sync while the new send is in flight but no new USER_INPUT exists yet.
	s.syncTrajectoryAndState(context.Background(), -1, "")
	s.mu.Lock()
	_, pendingDuring := s.pendingAsks["ask-oot-keep"]
	_, tombstoned := s.canceledAskCallIDs["ask-oot-keep"]
	s.mu.Unlock()
	if !pendingDuring || tombstoned {
		t.Fatalf("out-of-turn ask prematurely tombstoned during slow send: pending=%v tombstoned=%v", pendingDuring, tombstoned)
	}
	close(sendRelease)
	select {
	case err := <-sendErr:
		if err == nil {
			t.Fatal("expected failing send error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("failing SendMessage did not return")
	}
	s.syncTrajectoryAndState(context.Background(), -1, "")
	s.mu.Lock()
	_, pendingAfter := s.pendingAsks["ask-oot-keep"]
	s.mu.Unlock()
	if !pendingAfter {
		t.Fatal("out-of-turn ask lost after failed new send")
	}
	if err := s.AnswerQuestion(context.Background(), types.AskUserAnswer{
		ToolUseID: "ask-oot-keep",
		Answers:   map[string]string{"Question?": "A"},
	}); err != nil {
		t.Fatalf("AnswerQuestion out-of-turn ask err: %v", err)
	}
	if rpcCalls.Load() != 1 {
		t.Fatalf("rpcCalls = %d, want 1", rpcCalls.Load())
	}
	evMu.Lock()
	gotEvents := append([]string(nil), askEvents...)
	gotCancelled := append([]string(nil), cancelled...)
	evMu.Unlock()
	if len(gotCancelled) != 0 {
		t.Fatalf("unexpected cancelled events for out-of-turn ask: %#v", gotCancelled)
	}
	foundCompleted := false
	for _, entry := range gotEvents {
		if entry == "ask-oot-keep:completed" {
			foundCompleted = true
		}
	}
	if !foundCompleted {
		t.Fatalf("ask events = %#v, want ask-oot-keep completed", gotEvents)
	}
}

func TestCancelSnapshotFailureFallsBackToObservedBoundary(t *testing.T) {
	user := testUserInputStep(t)
	oldAsk := testAskStep(t, "ask-old-fallback")
	newAsk := testAskStep(t, "ask-new-after-fallback")
	var (
		mu     sync.Mutex
		steps  = []TrajectoryStep{user, oldAsk}
		status = "CASCADE_RUN_STATUS_RUNNING"
		calls  atomic.Int32
		rpc    atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		switch method {
		case "GetCascadeTrajectory":
			n := calls.Add(1)
			if n == 2 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"code":"internal","message":"snapshot failed"}`))
				return
			}
			mu.Lock()
			snapshot := append([]TrajectoryStep(nil), steps...)
			st := status
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-fallback"
			resp.Trajectory.TrajectoryID = "traj-fallback"
			resp.Trajectory.Steps = snapshot
			resp.Status = st
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "HandleCascadeUserInteraction":
			rpc.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		case "CancelCascadeInvocation":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		case "ListBackgroundTasks":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tasks":[]}`))
		case "GetCascadeTrajectoryGeneratorMetadata":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"generatorMetadata":[]}`))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-fallback", streamCtx, streamCancel)
	s.syncTrajectoryAndState(context.Background(), -1, "")
	var cancelled []string
	var evMu sync.Mutex
	s.OnUpdate(func(ev types.Event) {
		if callID, ok := askToolEventCallID(ev); ok {
			tc := ev.Data.(types.ToolCall)
			if tc.Status == "cancelled" {
				evMu.Lock()
				cancelled = append(cancelled, callID)
				evMu.Unlock()
			}
		}
	})
	if err := s.CancelCurrentTurn(); err != nil {
		t.Fatalf("CancelCurrentTurn err: %v", err)
	}
	s.mu.Lock()
	boundary := s.canceledStepBoundary
	pending := len(s.pendingAsks)
	_, tombstoned := s.canceledAskCallIDs["ask-old-fallback"]
	s.mu.Unlock()
	if boundary != 2 || pending != 0 || !tombstoned {
		t.Fatalf("fallback state boundary=%d pending=%d tombstoned=%v, want 2/0/true", boundary, pending, tombstoned)
	}
	evMu.Lock()
	gotCancelled := append([]string(nil), cancelled...)
	evMu.Unlock()
	if len(gotCancelled) != 1 || gotCancelled[0] != "ask-old-fallback" {
		t.Fatalf("cancelled events = %#v, want old ask cancelled", gotCancelled)
	}

	s.mu.Lock()
	s.turnGen++
	s.mu.Unlock()
	mu.Lock()
	steps = []TrajectoryStep{user, oldAsk, testUserInputStep(t), newAsk}
	mu.Unlock()
	var askEvents []string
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
	_, newPending := s.pendingAsks["ask-new-after-fallback"]
	s.mu.Unlock()
	if !newPending {
		t.Fatal("new ask after fallback boundary was not registered")
	}
	if err := s.AnswerQuestion(context.Background(), types.AskUserAnswer{
		ToolUseID: "ask-new-after-fallback",
		Answers:   map[string]string{"Question?": "A"},
	}); err != nil {
		t.Fatalf("AnswerQuestion new ask err: %v", err)
	}
	if rpc.Load() != 1 {
		t.Fatalf("rpc = %d, want 1", rpc.Load())
	}
	evMu.Lock()
	gotEvents := append([]string(nil), askEvents...)
	evMu.Unlock()
	if len(gotEvents) == 0 || gotEvents[0] != "ask-new-after-fallback:in_progress" {
		t.Fatalf("new ask events = %#v", gotEvents)
	}
	_ = s.Close()
}

func TestConsecutiveCancelsKeepLaterNewAskAnswerable(t *testing.T) {
	user := testUserInputStep(t)
	planner := testPlannerDoneStep(t, "between cancels")
	newAsk := testAskStep(t, "ask-after-two-cancels")
	var (
		mu     sync.Mutex
		steps  = []TrajectoryStep{user}
		status = "CASCADE_RUN_STATUS_RUNNING"
		rpc    atomic.Int32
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
			resp.Trajectory.CascadeID = "cid-two-cancels"
			resp.Trajectory.TrajectoryID = "traj-two-cancels"
			resp.Trajectory.Steps = snapshot
			resp.Status = st
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "HandleCascadeUserInteraction":
			rpc.Add(1)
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
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-two-cancels", streamCtx, streamCancel)
	s.syncTrajectoryAndState(context.Background(), -1, "")
	if err := s.CancelCurrentTurn(); err != nil {
		t.Fatalf("first cancel err: %v", err)
	}
	mu.Lock()
	steps = []TrajectoryStep{user, planner}
	mu.Unlock()
	s.syncTrajectoryAndState(context.Background(), -1, "")
	if err := s.CancelCurrentTurn(); err != nil {
		t.Fatalf("second cancel err: %v", err)
	}
	s.mu.Lock()
	boundary := s.canceledStepBoundary
	s.mu.Unlock()
	if boundary != 2 {
		t.Fatalf("boundary after two cancels = %d, want 2", boundary)
	}
	mu.Lock()
	steps = []TrajectoryStep{user, planner, testUserInputStep(t), newAsk}
	mu.Unlock()
	s.syncTrajectoryAndState(context.Background(), -1, "")
	s.mu.Lock()
	_, pending := s.pendingAsks["ask-after-two-cancels"]
	s.mu.Unlock()
	if !pending {
		t.Fatal("ask after two consecutive cancels was suppressed")
	}
	if err := s.AnswerQuestion(context.Background(), types.AskUserAnswer{
		ToolUseID: "ask-after-two-cancels",
		Answers:   map[string]string{"Question?": "A"},
	}); err != nil {
		t.Fatalf("AnswerQuestion err: %v", err)
	}
	if rpc.Load() != 1 {
		t.Fatalf("rpc = %d, want 1", rpc.Load())
	}
}

func TestCancelSnapshotRunsAfterUpstreamStopAndCapturesLateAsk(t *testing.T) {
	u1 := testUserInputStep(t)
	p1 := testPlannerDoneStep(t, "one")
	lateAsk := testAskStep(t, "ask-after-snapshot-before-stop")
	var (
		mu                sync.Mutex
		steps             = []TrajectoryStep{u1, p1}
		status            = "CASCADE_RUN_STATUS_RUNNING"
		cancelCalled      atomic.Bool
		getCalls          atomic.Int32
		finalizeSawCancel bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			n := getCalls.Add(1)
			if n > 1 && cancelCalled.Load() {
				mu.Lock()
				finalizeSawCancel = true
				mu.Unlock()
			}
			mu.Lock()
			snapshot := append([]TrajectoryStep(nil), steps...)
			st := status
			mu.Unlock()
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-post-stop"
			resp.Trajectory.TrajectoryID = "traj-post-stop"
			resp.Trajectory.Steps = snapshot
			resp.Status = st
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "CancelCascadeInvocation":
			cancelCalled.Store(true)
			// Ask step materialised before upstream actually stopped.
			mu.Lock()
			steps = []TrajectoryStep{u1, p1, lateAsk}
			status = "CASCADE_RUN_STATUS_IDLE"
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		case "HandleCascadeUserInteraction":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"code":"internal","message":"should not answer"}`))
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
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-post-stop", streamCtx, streamCancel)
	s.syncTrajectoryAndState(context.Background(), -1, "")
	if err := s.CancelCurrentTurn(); err != nil {
		t.Fatalf("CancelCurrentTurn err: %v", err)
	}
	mu.Lock()
	gotFinalizeAfterCancel := finalizeSawCancel
	mu.Unlock()
	if !gotFinalizeAfterCancel {
		t.Fatal("post-stop cancel snapshot was not fetched after CancelCascadeInvocation")
	}
	s.mu.Lock()
	boundary := s.canceledStepBoundary
	_, tombstoned := s.canceledAskCallIDs["ask-after-snapshot-before-stop"]
	s.mu.Unlock()
	if boundary < 3 || !tombstoned {
		t.Fatalf("boundary=%d tombstoned=%v, want late ask covered by post-stop snapshot", boundary, tombstoned)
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
	s.syncTrajectoryAndState(context.Background(), -1, "")
	s.mu.Lock()
	pending := len(s.pendingAsks)
	s.mu.Unlock()
	if pending != 0 {
		t.Fatalf("late post-snapshot ask resurrected pending=%d", pending)
	}
	evMu.Lock()
	gotEvents := append([]string(nil), askEvents...)
	evMu.Unlock()
	if len(gotEvents) != 0 {
		t.Fatalf("late post-snapshot ask emitted events: %#v", gotEvents)
	}
	if err := s.AnswerQuestion(context.Background(), types.AskUserAnswer{
		ToolUseID: "ask-after-snapshot-before-stop",
		Answers:   map[string]string{"Question?": "A"},
	}); err == nil {
		t.Fatal("AnswerQuestion accepted late post-snapshot ask")
	}
}

func TestStaleInFlightFetchAskDroppedAndRetried(t *testing.T) {
	u1 := testUserInputStep(t)
	p1 := testPlannerDoneStep(t, "one")
	staleAsk := testAskStep(t, "ask-from-stale-fetch")
	var (
		mu             sync.Mutex
		steps          = []TrajectoryStep{u1, p1}
		status         = "CASCADE_RUN_STATUS_RUNNING"
		firstBlocked   = make(chan struct{}, 1)
		releaseBlocked = make(chan struct{})
		getCalls       atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			n := getCalls.Add(1)
			if n == 2 {
				firstBlocked <- struct{}{}
				<-releaseBlocked
				// Stale pre-cancel fetch returns an ask that must be ignored.
				resp := UpstreamTrajectoryResp{}
				resp.Trajectory.CascadeID = "cid-stale-fetch-retry"
				resp.Trajectory.TrajectoryID = "traj-stale-fetch-retry"
				resp.Trajectory.Steps = []TrajectoryStep{u1, p1, staleAsk}
				resp.Status = "CASCADE_RUN_STATUS_RUNNING"
				payload, _ := json.Marshal(resp)
				_, _ = w.Write(payload)
				return
			}
			mu.Lock()
			snapshot := append([]TrajectoryStep(nil), steps...)
			st := status
			mu.Unlock()
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-stale-fetch-retry"
			resp.Trajectory.TrajectoryID = "traj-stale-fetch-retry"
			resp.Trajectory.Steps = snapshot
			resp.Status = st
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "CancelCascadeInvocation":
			_, _ = w.Write([]byte(`{}`))
		case "HandleCascadeUserInteraction":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"code":"internal","message":"should not answer"}`))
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
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-stale-fetch-retry", streamCtx, streamCancel)
	s.syncTrajectoryAndState(context.Background(), -1, "")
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
	syncDone := make(chan struct{})
	go func() {
		defer close(syncDone)
		s.syncTrajectoryAndState(context.Background(), -1, "")
	}()
	select {
	case <-firstBlocked:
	case <-time.After(2 * time.Second):
		t.Fatal("stale fetch did not block")
	}
	if err := s.CancelCurrentTurn(); err != nil {
		t.Fatalf("CancelCurrentTurn err: %v", err)
	}
	close(releaseBlocked)
	select {
	case <-syncDone:
	case <-time.After(2 * time.Second):
		t.Fatal("stale sync retry did not finish")
	}
	s.mu.Lock()
	pending := len(s.pendingAsks)
	_, tombstoned := s.canceledAskCallIDs["ask-from-stale-fetch"]
	s.mu.Unlock()
	if pending != 0 || tombstoned {
		t.Fatalf("pending=%d tombstoned=%v, stale pre-cancel fetch ask should be dropped without tombstone", pending, tombstoned)
	}
	evMu.Lock()
	gotEvents := append([]string(nil), askEvents...)
	evMu.Unlock()
	if len(gotEvents) != 0 {
		t.Fatalf("stale pre-cancel fetch emitted ask events: %#v", gotEvents)
	}
	if getCalls.Load() < 4 {
		t.Fatalf("getCalls = %d, want retry fetch after stale snapshot drop", getCalls.Load())
	}
}

func TestCancelFallbackSnapshotFailureProtectsUnobservedOldAsk(t *testing.T) {
	u1 := testUserInputStep(t)
	p1 := testPlannerDoneStep(t, "one")
	u2 := testUserInputStep(t)
	p2 := testPlannerDoneStep(t, "two")
	oldAsk := testAskStep(t, "ask-old-unobserved")
	newUser := testUserInputStep(t)
	newAsk := testAskStep(t, "ask-new-after-evidence")
	var (
		mu     sync.Mutex
		steps  = []TrajectoryStep{u1, p1, u2, p2}
		status = "CASCADE_RUN_STATUS_RUNNING"
		calls  atomic.Int32
		rpc    atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			n := calls.Add(1)
			if n == 2 {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"code":"internal","message":"cancel snapshot failed"}`))
				return
			}
			mu.Lock()
			snapshot := append([]TrajectoryStep(nil), steps...)
			st := status
			mu.Unlock()
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-fallback-old-ask"
			resp.Trajectory.TrajectoryID = "traj-fallback-old-ask"
			resp.Trajectory.Steps = snapshot
			resp.Status = st
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "HandleCascadeUserInteraction":
			rpc.Add(1)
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
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-fallback-old-ask", streamCtx, streamCancel)
	s.syncTrajectoryAndState(context.Background(), -1, "")
	mu.Lock()
	steps = []TrajectoryStep{u1, p1, u2, p2, oldAsk}
	mu.Unlock()
	if err := s.CancelCurrentTurn(); err != nil {
		t.Fatalf("CancelCurrentTurn err: %v", err)
	}
	s.mu.Lock()
	boundary := s.canceledStepBoundary
	unconfirmed := s.cancelBoundaryUnconfirmed
	s.mu.Unlock()
	if boundary != 4 || !unconfirmed {
		t.Fatalf("boundary=%d unconfirmed=%v, want fallback 4/true", boundary, unconfirmed)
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
	s.syncTrajectoryAndState(context.Background(), -1, "")
	s.mu.Lock()
	pendingOld := len(s.pendingAsks)
	_, oldTombstoned := s.canceledAskCallIDs["ask-old-unobserved"]
	s.mu.Unlock()
	if pendingOld != 0 || !oldTombstoned {
		t.Fatalf("fallback old ask pending=%d tombstoned=%v, want protected", pendingOld, oldTombstoned)
	}
	evMu.Lock()
	if len(askEvents) != 0 {
		evMu.Unlock()
		t.Fatalf("fallback old ask emitted events: %#v", askEvents)
	}
	evMu.Unlock()

	s.mu.Lock()
	s.turnGen++
	s.mu.Unlock()
	mu.Lock()
	steps = []TrajectoryStep{u1, p1, u2, p2, oldAsk, newUser, newAsk}
	mu.Unlock()
	s.syncTrajectoryAndState(context.Background(), -1, "")
	s.mu.Lock()
	_, newPending := s.pendingAsks["ask-new-after-evidence"]
	unconfirmedAfter := s.cancelBoundaryUnconfirmed
	s.mu.Unlock()
	if !newPending || unconfirmedAfter {
		t.Fatalf("new ask pending=%v unconfirmed=%v, want evidence-based registration", newPending, unconfirmedAfter)
	}
	if err := s.AnswerQuestion(context.Background(), types.AskUserAnswer{
		ToolUseID: "ask-new-after-evidence",
		Answers:   map[string]string{"Question?": "A"},
	}); err != nil {
		t.Fatalf("AnswerQuestion err: %v", err)
	}
	if rpc.Load() != 1 {
		t.Fatalf("rpc = %d, want 1", rpc.Load())
	}
}

func TestStaleTerminalSnapshotDoesNotCompleteNewWaiter(t *testing.T) {
	u1 := testUserInputStep(t)
	p1 := testPlannerDoneStep(t, "old turn reply")
	u2 := testUserInputStep(t)
	p2 := testPlannerDoneStep(t, "new turn reply")
	var (
		mu             sync.Mutex
		phase          = "initial"
		oldTermSteps   = []TrajectoryStep{u1, p1}
		newTermSteps   = []TrajectoryStep{u1, p1, u2, p2}
		getCalls       atomic.Int32
		sendStarted    = make(chan struct{}, 1)
		sendRelease    = make(chan struct{})
		sendFinished   = make(chan struct{})
		sFetchStarted  = make(chan struct{}, 1)
		sFetchRelease  = make(chan struct{})
		blockSyncFetch atomic.Bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			getCalls.Add(1)
			if blockSyncFetch.CompareAndSwap(true, false) {
				sFetchStarted <- struct{}{}
				<-sFetchRelease
			}
			mu.Lock()
			p := phase
			oldSnapshot := append([]TrajectoryStep(nil), oldTermSteps...)
			newSnapshot := append([]TrajectoryStep(nil), newTermSteps...)
			mu.Unlock()
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-gen-waiter"
			resp.Trajectory.TrajectoryID = "traj-gen-waiter"
			switch p {
			case "initial":
				resp.Trajectory.Steps = []TrajectoryStep{u1}
			case "new-terminal":
				resp.Trajectory.Steps = newSnapshot
			default:
				resp.Trajectory.Steps = oldSnapshot
			}
			resp.Status = "CASCADE_RUN_STATUS_IDLE"
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "SendUserCascadeMessage":
			sendStarted <- struct{}{}
			<-sendRelease
			mu.Lock()
			phase = "new-terminal"
			mu.Unlock()
			close(sendFinished)
			_, _ = w.Write([]byte(`{}`))
		case "GetCascadeTrajectoryGeneratorMetadata":
			_, _ = w.Write([]byte(`{"generatorMetadata":[]}`))
		case "CancelCascadeInvocation":
			_, _ = w.Write([]byte(`{}`))
		case "ListBackgroundTasks":
			_, _ = w.Write([]byte(`{"tasks":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-gen-waiter", streamCtx, streamCancel)
	s.inst.commands = newSlashCommandCatalog()
	// Cache only the first old step, making the canceled terminal snapshot
	// longer than the new waiter startSteps.
	s.syncTrajectoryAndState(context.Background(), -1, "")
	mu.Lock()
	phase = "old-term"
	mu.Unlock()
	if err := s.CancelCurrentTurn(); err != nil {
		t.Fatalf("CancelCurrentTurn err: %v", err)
	}

	// Start S before the new SendMessage: its fetch captures the old turnGen.
	blockSyncFetch.Store(true)
	syncDone := make(chan struct{})
	go func() {
		defer close(syncDone)
		s.syncTrajectoryAndState(context.Background(), -1, "")
	}()
	select {
	case <-sFetchStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("stale sync fetch did not start")
	}

	sendErr := make(chan error, 1)
	go func() { sendErr <- s.SendMessage(context.Background(), "new message") }()
	select {
	case <-sendStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("new SendMessage did not reach upstream")
	}
	close(sFetchRelease)
	select {
	case <-syncDone:
	case <-time.After(2 * time.Second):
		t.Fatal("stale sync did not finish")
	}
	// Give retries time to observe old terminal snapshot while send is blocked.
	time.Sleep(80 * time.Millisecond)
	var eventsMu sync.Mutex
	var doneSaw int
	s.OnUpdate(func(ev types.Event) {
		if ev.Type == types.EventTypeMessageDone {
			eventsMu.Lock()
			doneSaw++
			eventsMu.Unlock()
		}
	})
	select {
	case err := <-sendErr:
		t.Fatalf("new SendMessage completed before SendUserCascadeMessage returned: %v", err)
	default:
	}
	eventsMu.Lock()
	prematureDone := doneSaw
	eventsMu.Unlock()
	if prematureDone != 0 {
		t.Fatalf("old terminal snapshot emitted %d MessageDone for new turn", prematureDone)
	}

	close(sendRelease)
	select {
	case <-sendFinished:
	case <-time.After(2 * time.Second):
		t.Fatal("SendUserCascadeMessage did not finish")
	}
	// Observe new terminal state to complete the waiter normally.
	s.syncTrajectoryAndState(context.Background(), -1, "")
	select {
	case err := <-sendErr:
		if err != nil {
			t.Fatalf("SendMessage err: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SendMessage did not complete after new terminal state")
	}
}

func TestCancelSnapshotUsesSessionContextAndDoesNotHoldSyncLock(t *testing.T) {
	snapshotStarted := make(chan struct{}, 1)
	snapshotRelease := make(chan struct{})
	// Serve the initial sync fast, then block the cancel finalize snapshot.
	var getCalls atomic.Int32
	fastSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			n := getCalls.Add(1)
			if n == 1 {
				resp := UpstreamTrajectoryResp{}
				resp.Trajectory.CascadeID = "cid-ctx-cancel"
				resp.Trajectory.TrajectoryID = "traj-ctx-cancel"
				resp.Trajectory.Steps = []TrajectoryStep{testUserInputStep(t)}
				resp.Status = "CASCADE_RUN_STATUS_RUNNING"
				payload, _ := json.Marshal(resp)
				_, _ = w.Write(payload)
				return
			}
			snapshotStarted <- struct{}{}
			<-snapshotRelease
		case "CancelCascadeInvocation":
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer fastSrv.Close()
	defer close(snapshotRelease)

	streamCtx, streamCancel := context.WithCancel(context.Background())
	s := newStateTestSession(NewClient(fastSrv.URL, "tok"), "cid-ctx-cancel", streamCtx, streamCancel)
	s.cancelSnapshotTimeout = 5 * time.Second
	s.syncTrajectoryAndState(context.Background(), -1, "")

	cancelDone := make(chan error, 1)
	go func() { cancelDone <- s.CancelCurrentTurn() }()
	select {
	case <-snapshotStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("cancel snapshot did not start")
	}
	// Sync during finalize must return immediately without waiting on snapshot RPC.
	syncDone := make(chan struct{})
	go func() {
		defer close(syncDone)
		s.syncTrajectoryAndState(context.Background(), -1, "")
	}()
	select {
	case <-syncDone:
	case <-time.After(300 * time.Millisecond):
		t.Fatal("sync blocked while cancel finalize snapshot RPC was in flight")
	}
	// Session context cancellation must abort the snapshot fetch.
	streamCancel()
	select {
	case err := <-cancelDone:
		if err != nil {
			t.Fatalf("CancelCurrentTurn err: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("CancelCurrentTurn did not abort snapshot on session context cancel")
	}
}

func TestSendMessageWaitsCancelFinalizeAndNewAskSurvives(t *testing.T) {
	u1 := testUserInputStep(t)
	p1 := testPlannerDoneStep(t, "one")
	uNew := testUserInputStep(t)
	askNew := testAskStep(t, "ask-new-after-finalize")
	var (
		mu            sync.Mutex
		steps         = []TrajectoryStep{u1}
		status        = "CASCADE_RUN_STATUS_RUNNING"
		phase3Started = make(chan struct{}, 1)
		phase3Release = make(chan struct{})
		sendCalled    atomic.Bool
		sendCh        = make(chan struct{}, 1)
		rpcCalls      atomic.Int32
		getCalls      atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			n := getCalls.Add(1)
			if n == 2 {
				phase3Started <- struct{}{}
				<-phase3Release
			}
			mu.Lock()
			snapshot := append([]TrajectoryStep(nil), steps...)
			st := status
			mu.Unlock()
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-wait-finalize"
			resp.Trajectory.TrajectoryID = "traj-wait-finalize"
			resp.Trajectory.Steps = snapshot
			resp.Status = st
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "SendUserCascadeMessage":
			sendCalled.Store(true)
			mu.Lock()
			steps = []TrajectoryStep{u1, p1, uNew, askNew}
			status = "CASCADE_RUN_STATUS_RUNNING"
			mu.Unlock()
			sendCh <- struct{}{}
			_, _ = w.Write([]byte(`{}`))
		case "HandleCascadeUserInteraction":
			rpcCalls.Add(1)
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
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-wait-finalize", streamCtx, streamCancel)
	s.inst.commands = newSlashCommandCatalog()
	s.syncTrajectoryAndState(context.Background(), -1, "")

	cancelDone := make(chan error, 1)
	go func() { cancelDone <- s.CancelCurrentTurn() }()
	select {
	case <-phase3Started:
	case <-time.After(2 * time.Second):
		t.Fatal("cancel phase3 snapshot did not start")
	}
	// New SendMessage arrives during finalize; it must wait for finalize before
	// sending/creating its waiter.
	sendErr := make(chan error, 1)
	go func() { sendErr <- s.SendMessage(context.Background(), "new turn") }()
	time.Sleep(80 * time.Millisecond)
	if sendCalled.Load() {
		close(phase3Release)
		t.Fatal("SendMessage reached upstream while cancel finalize was still pending")
	}
	close(phase3Release)
	select {
	case err := <-cancelDone:
		if err != nil {
			t.Fatalf("CancelCurrentTurn err: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("CancelCurrentTurn did not finish")
	}
	select {
	case <-sendCh:
	case <-time.After(2 * time.Second):
		t.Fatal("SendMessage did not reach upstream after finalize completed")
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
	s.syncTrajectoryAndState(context.Background(), -1, "")
	s.mu.Lock()
	_, pending := s.pendingAsks["ask-new-after-finalize"]
	_, tombstoned := s.canceledAskCallIDs["ask-new-after-finalize"]
	s.mu.Unlock()
	if !pending || tombstoned {
		t.Fatalf("new turn ask pending=%v tombstoned=%v after finalize", pending, tombstoned)
	}
	if err := s.AnswerQuestion(context.Background(), types.AskUserAnswer{
		ToolUseID: "ask-new-after-finalize",
		Answers:   map[string]string{"Question?": "A"},
	}); err != nil {
		t.Fatalf("AnswerQuestion err: %v", err)
	}
	if rpcCalls.Load() != 1 {
		t.Fatalf("rpcCalls = %d, want 1", rpcCalls.Load())
	}
	evMu.Lock()
	got := append([]string(nil), askEvents...)
	evMu.Unlock()
	if len(got) == 0 || got[0] != "ask-new-after-finalize:in_progress" {
		t.Fatalf("new ask events = %#v", got)
	}
	_ = s.Close()
	select {
	case <-sendErr:
	case <-time.After(2 * time.Second):
		t.Fatal("new SendMessage did not finish after close")
	}
}

func TestMergeCancelSnapshotSplitsAtNewTurnUserInput(t *testing.T) {
	u1 := testUserInputStep(t)
	oldAsk := testAskStep(t, "ask-old-before-new-turn")
	uNew := testUserInputStep(t)
	newAsk := testAskStep(t, "ask-new-after-split")
	steps := []TrajectoryStep{u1, oldAsk, uNew, newAsk}
	s := &session{canceledAskCallIDs: make(map[string]struct{})}
	s.canceledStepBoundary = 1
	s.turnGen = 2
	s.mergeCancelSnapshotLocked(steps, 1, 1)
	if s.canceledStepBoundary != 2 {
		t.Fatalf("boundary = %d, want split at new USER_INPUT idx 2", s.canceledStepBoundary)
	}
	if _, ok := s.canceledAskCallIDs["ask-old-before-new-turn"]; !ok {
		t.Fatal("old ask before new turn USER_INPUT was not tombstoned")
	}
	if _, ok := s.canceledAskCallIDs["ask-new-after-split"]; ok {
		t.Fatal("new ask after new turn USER_INPUT was tombstoned")
	}
}

func TestCancelFallbackUnconfirmedDoesNotTreatPlannerAsEvidence(t *testing.T) {
	u1 := testUserInputStep(t)
	p1 := testPlannerDoneStep(t, "one")
	planner2 := testPlannerDoneStep(t, "canceled turn planner")
	oldAsk := testAskStep(t, "ask-old-after-planner")
	newUser := testUserInputStep(t)
	newAsk := testAskStep(t, "ask-new-after-user")
	var (
		mu     sync.Mutex
		steps  = []TrajectoryStep{u1, p1}
		status = "CASCADE_RUN_STATUS_RUNNING"
		calls  atomic.Int32
		rpc    atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			n := calls.Add(1)
			if n == 2 {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"code":"internal","message":"cancel snapshot failed"}`))
				return
			}
			mu.Lock()
			snapshot := append([]TrajectoryStep(nil), steps...)
			st := status
			mu.Unlock()
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-planner-no-evidence"
			resp.Trajectory.TrajectoryID = "traj-planner-no-evidence"
			resp.Trajectory.Steps = snapshot
			resp.Status = st
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "HandleCascadeUserInteraction":
			rpc.Add(1)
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
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-planner-no-evidence", streamCtx, streamCancel)
	s.syncTrajectoryAndState(context.Background(), -1, "")
	mu.Lock()
	steps = []TrajectoryStep{u1, p1, planner2, oldAsk}
	mu.Unlock()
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
	s.syncTrajectoryAndState(context.Background(), -1, "")
	s.mu.Lock()
	pending := len(s.pendingAsks)
	_, tombstoned := s.canceledAskCallIDs["ask-old-after-planner"]
	unconfirmed := s.cancelBoundaryUnconfirmed
	s.mu.Unlock()
	if pending != 0 || !tombstoned {
		t.Fatalf("pending=%d tombstoned=%v, want planner2+oldAsk protected under unconfirmed fallback", pending, tombstoned)
	}
	if !unconfirmed {
		t.Fatal("unconfirmed flag cleared without USER_INPUT evidence")
	}
	evMu.Lock()
	if len(askEvents) != 0 {
		evMu.Unlock()
		t.Fatalf("planner2+oldAsk emitted events: %#v", askEvents)
	}
	evMu.Unlock()

	s.mu.Lock()
	s.turnGen++
	s.mu.Unlock()
	mu.Lock()
	steps = []TrajectoryStep{u1, p1, planner2, oldAsk, newUser, newAsk}
	mu.Unlock()
	s.syncTrajectoryAndState(context.Background(), -1, "")
	s.mu.Lock()
	_, newPending := s.pendingAsks["ask-new-after-user"]
	unconfirmedAfter := s.cancelBoundaryUnconfirmed
	s.mu.Unlock()
	if !newPending || unconfirmedAfter {
		t.Fatalf("new ask pending=%v unconfirmed=%v, want USER_INPUT evidence to allow", newPending, unconfirmedAfter)
	}
	if err := s.AnswerQuestion(context.Background(), types.AskUserAnswer{
		ToolUseID: "ask-new-after-user",
		Answers:   map[string]string{"Question?": "A"},
	}); err != nil {
		t.Fatalf("AnswerQuestion err: %v", err)
	}
	if rpc.Load() != 1 {
		t.Fatalf("rpc = %d, want 1", rpc.Load())
	}
}

func TestLaggingCanceledInputDoesNotCompleteNewWaiter(t *testing.T) {
	u1 := testUserInputStep(t)
	p1 := testPlannerDoneStep(t, "one")
	u2 := testUserInputStep(t)
	p2 := testPlannerDoneStep(t, "two")
	uNew := testUserInputStep(t)
	pNew := testPlannerDoneStep(t, "new reply")
	var (
		mu           sync.Mutex
		phase        = "initial"
		oldTerminal  = []TrajectoryStep{u1, p1, u2, p2}
		newTerminal  = []TrajectoryStep{u1, p1, u2, p2, uNew, pNew}
		sendStarted  = make(chan struct{}, 1)
		sendRelease  = make(chan struct{})
		sendFinished = make(chan struct{})
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			mu.Lock()
			p := phase
			oldSnapshot := append([]TrajectoryStep(nil), oldTerminal...)
			newSnapshot := append([]TrajectoryStep(nil), newTerminal...)
			mu.Unlock()
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-lagging-input"
			resp.Trajectory.TrajectoryID = "traj-lagging-input"
			switch p {
			case "initial":
				resp.Trajectory.Steps = []TrajectoryStep{u1}
			case "new-terminal":
				resp.Trajectory.Steps = newSnapshot
			default:
				resp.Trajectory.Steps = oldSnapshot
			}
			resp.Status = "CASCADE_RUN_STATUS_IDLE"
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "SendUserCascadeMessage":
			sendStarted <- struct{}{}
			<-sendRelease
			mu.Lock()
			phase = "new-terminal"
			mu.Unlock()
			close(sendFinished)
			_, _ = w.Write([]byte(`{}`))
		case "GetCascadeTrajectoryGeneratorMetadata":
			_, _ = w.Write([]byte(`{"generatorMetadata":[]}`))
		case "CancelCascadeInvocation":
			_, _ = w.Write([]byte(`{}`))
		case "ListBackgroundTasks":
			_, _ = w.Write([]byte(`{"tasks":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-lagging-input", streamCtx, streamCancel)
	s.inst.commands = newSlashCommandCatalog()
	s.syncTrajectoryAndState(context.Background(), -1, "")
	mu.Lock()
	phase = "cancel-terminal"
	mu.Unlock()
	if err := s.CancelCurrentTurn(); err != nil {
		t.Fatalf("CancelCurrentTurn err: %v", err)
	}
	s.mu.Lock()
	boundary := s.canceledStepBoundary
	cacheLen := len(s.stepsCache)
	s.mu.Unlock()
	if boundary != 4 || cacheLen != 1 {
		t.Fatalf("boundary=%d cacheLen=%d, want cancel snapshot 4 and lagging cache 1", boundary, cacheLen)
	}

	sendErr := make(chan error, 1)
	go func() { sendErr <- s.SendMessage(context.Background(), "new turn") }()
	select {
	case <-sendStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("new SendMessage did not start")
	}
	var (
		evMu    sync.Mutex
		doneSaw int
	)
	s.OnUpdate(func(ev types.Event) {
		if ev.Type == types.EventTypeMessageDone {
			evMu.Lock()
			doneSaw++
			evMu.Unlock()
		}
	})
	// Stale canceled-turn terminal snapshot has u2 at index 2, below cancel
	// boundary 4; it must not satisfy newInputSeen for the new waiter.
	s.syncTrajectoryAndState(context.Background(), -1, "")
	select {
	case err := <-sendErr:
		t.Fatalf("new SendMessage completed early on lagging canceled input: %v", err)
	default:
	}
	evMu.Lock()
	premature := doneSaw
	evMu.Unlock()
	if premature != 0 {
		t.Fatalf("lagging canceled input emitted %d MessageDone for new waiter", premature)
	}
	close(sendRelease)
	select {
	case <-sendFinished:
	case <-time.After(2 * time.Second):
		t.Fatal("SendUserCascadeMessage did not finish")
	}
	s.syncTrajectoryAndState(context.Background(), -1, "")
	select {
	case err := <-sendErr:
		if err != nil {
			t.Fatalf("SendMessage err: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SendMessage did not complete after new terminal state")
	}
}

func TestCancelUnconfirmedNoNewTurnTombstonesUnsyncedInputAsk(t *testing.T) {
	uCanceled := testUserInputStep(t)
	oldAsk := testAskStep(t, "ask-old-unsynced-input")
	var (
		mu     sync.Mutex
		steps  []TrajectoryStep
		status = "CASCADE_RUN_STATUS_RUNNING"
		calls  atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			n := calls.Add(1)
			if n == 1 {
				// Cancel phase3 post-stop snapshot fails.
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"code":"internal","message":"snapshot failed"}`))
				return
			}
			mu.Lock()
			snapshot := append([]TrajectoryStep(nil), steps...)
			st := status
			mu.Unlock()
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-unconfirmed-no-turn"
			resp.Trajectory.TrajectoryID = "traj-unconfirmed-no-turn"
			resp.Trajectory.Steps = snapshot
			resp.Status = st
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "CancelCascadeInvocation":
			_, _ = w.Write([]byte(`{}`))
		case "HandleCascadeUserInteraction":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"code":"internal","message":"should not answer"}`))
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
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-unconfirmed-no-turn", streamCtx, streamCancel)
	if err := s.CancelCurrentTurn(); err != nil {
		t.Fatalf("CancelCurrentTurn err: %v", err)
	}
	s.mu.Lock()
	boundaryBefore := s.canceledStepBoundary
	unconfirmed := s.cancelBoundaryUnconfirmed
	cancelTurnGen := s.cancelTurnGen
	turnGen := s.turnGen
	s.mu.Unlock()
	if boundaryBefore != 0 || !unconfirmed || turnGen != cancelTurnGen {
		t.Fatalf("after failed cancel snapshot boundary=%d unconfirmed=%v turnGen=%d cancelTurnGen=%d", boundaryBefore, unconfirmed, turnGen, cancelTurnGen)
	}
	mu.Lock()
	steps = []TrajectoryStep{uCanceled, oldAsk}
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
	pending := len(s.pendingAsks)
	boundary := s.canceledStepBoundary
	_, tombstoned := s.canceledAskCallIDs["ask-old-unsynced-input"]
	s.mu.Unlock()
	if pending != 0 || !tombstoned || boundary != 2 {
		t.Fatalf("pending=%d tombstoned=%v boundary=%d, want canceled unsynced input/ask suppressed", pending, tombstoned, boundary)
	}
	evMu.Lock()
	got := append([]string(nil), askEvents...)
	evMu.Unlock()
	if len(got) != 0 {
		t.Fatalf("unsynced canceled input ask emitted events: %#v", got)
	}
}

func TestUnconfirmedCancelBaselinePreventsLaggingInputCompletingNewWaiter(t *testing.T) {
	u1 := testUserInputStep(t)
	p1 := testPlannerDoneStep(t, "one")
	u2 := testUserInputStep(t)
	p2 := testPlannerDoneStep(t, "two")
	uNew := testUserInputStep(t)
	pNew := testPlannerDoneStep(t, "new reply")
	oldTerminal := []TrajectoryStep{u1, p1, u2, p2}
	newTerminal := []TrajectoryStep{u1, p1, u2, p2, uNew, pNew}
	var (
		mu           sync.Mutex
		phase        = "initial"
		status       = "CASCADE_RUN_STATUS_IDLE"
		getCalls     atomic.Int32
		sendStarted  = make(chan struct{}, 1)
		sendRelease  = make(chan struct{})
		sendFinished = make(chan struct{})
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			n := getCalls.Add(1)
			if n == 2 {
				// Cancel phase3 snapshot fails -> unconfirmed.
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"code":"internal","message":"snapshot failed"}`))
				return
			}
			mu.Lock()
			p := phase
			st := status
			mu.Unlock()
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-baseline-unconfirmed"
			resp.Trajectory.TrajectoryID = "traj-baseline-unconfirmed"
			switch p {
			case "initial":
				resp.Trajectory.Steps = []TrajectoryStep{u1}
			case "new-terminal":
				resp.Trajectory.Steps = append([]TrajectoryStep(nil), newTerminal...)
			default:
				resp.Trajectory.Steps = append([]TrajectoryStep(nil), oldTerminal...)
			}
			resp.Status = st
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "SendUserCascadeMessage":
			sendStarted <- struct{}{}
			<-sendRelease
			mu.Lock()
			phase = "new-terminal"
			status = "CASCADE_RUN_STATUS_IDLE"
			mu.Unlock()
			close(sendFinished)
			_, _ = w.Write([]byte(`{}`))
		case "GetCascadeTrajectoryGeneratorMetadata":
			_, _ = w.Write([]byte(`{"generatorMetadata":[]}`))
		case "CancelCascadeInvocation":
			_, _ = w.Write([]byte(`{}`))
		case "ListBackgroundTasks":
			_, _ = w.Write([]byte(`{"tasks":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-baseline-unconfirmed", streamCtx, streamCancel)
	s.inst.commands = newSlashCommandCatalog()
	s.syncTrajectoryAndState(context.Background(), -1, "")
	mu.Lock()
	phase = "cancel-terminal"
	mu.Unlock()
	if err := s.CancelCurrentTurn(); err != nil {
		t.Fatalf("CancelCurrentTurn err: %v", err)
	}
	s.mu.Lock()
	if !s.cancelBoundaryUnconfirmed || s.canceledStepBoundary != 1 {
		s.mu.Unlock()
		t.Fatalf("expected unconfirmed boundary 1 after failed cancel snapshot")
	}
	s.mu.Unlock()

	sendErr := make(chan error, 1)
	go func() { sendErr <- s.SendMessage(context.Background(), "new turn") }()
	select {
	case <-sendStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("new SendMessage did not reach upstream")
	}
	// SendMessage baseline snapshot must have merged boundary=4 and cleared
	// unconfirmed, so stale u2 at index 2 is not new-turn input.
	s.mu.Lock()
	baselineBoundary := s.canceledStepBoundary
	unconfirmedAfterBaseline := s.cancelBoundaryUnconfirmed
	s.mu.Unlock()
	if baselineBoundary != 4 || unconfirmedAfterBaseline {
		t.Fatalf("after SendMessage baseline boundary=%d unconfirmed=%v, want 4/false", baselineBoundary, unconfirmedAfterBaseline)
	}
	var (
		evMu    sync.Mutex
		doneSaw int
	)
	s.OnUpdate(func(ev types.Event) {
		if ev.Type == types.EventTypeMessageDone {
			evMu.Lock()
			doneSaw++
			evMu.Unlock()
		}
	})
	s.syncTrajectoryAndState(context.Background(), -1, "")
	select {
	case err := <-sendErr:
		t.Fatalf("new SendMessage completed early on lagging canceled input: %v", err)
	default:
	}
	evMu.Lock()
	premature := doneSaw
	evMu.Unlock()
	if premature != 0 {
		t.Fatalf("lagging canceled input emitted %d MessageDone for new waiter", premature)
	}
	close(sendRelease)
	select {
	case <-sendFinished:
	case <-time.After(2 * time.Second):
		t.Fatal("SendUserCascadeMessage did not finish")
	}
	s.syncTrajectoryAndState(context.Background(), -1, "")
	select {
	case err := <-sendErr:
		if err != nil {
			t.Fatalf("SendMessage err: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SendMessage did not complete after new terminal state")
	}
}

func TestUnconfirmedBaselineFailureRequiresObservedRunningStatus(t *testing.T) {
	u1 := testUserInputStep(t)
	p1 := testPlannerDoneStep(t, "one")
	u2 := testUserInputStep(t)
	p2 := testPlannerDoneStep(t, "two")
	uNew := testUserInputStep(t)
	pNew := testPlannerDoneStep(t, "new reply")
	oldTerminal := []TrajectoryStep{u1, p1, u2, p2}
	newTerminal := []TrajectoryStep{u1, p1, u2, p2, uNew, pNew}
	var (
		mu           sync.Mutex
		phase        = "initial"
		status       = "CASCADE_RUN_STATUS_IDLE"
		getCalls     atomic.Int32
		sendStarted  = make(chan struct{}, 1)
		sendRelease  = make(chan struct{})
		sendFinished = make(chan struct{})
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			n := getCalls.Add(1)
			mu.Lock()
			p := phase
			st := status
			mu.Unlock()
			if n == 2 || (n == 3 && p == "cancel-terminal") {
				// Cancel post-stop snapshot and SendMessage baseline snapshot fail.
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"code":"internal","message":"snapshot failed"}`))
				return
			}
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-strict-unconfirmed"
			resp.Trajectory.TrajectoryID = "traj-strict-unconfirmed"
			switch p {
			case "initial":
				resp.Trajectory.Steps = []TrajectoryStep{u1}
			case "new-terminal":
				resp.Trajectory.Steps = append([]TrajectoryStep(nil), newTerminal...)
			default:
				resp.Trajectory.Steps = append([]TrajectoryStep(nil), oldTerminal...)
			}
			resp.Status = st
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "SendUserCascadeMessage":
			sendStarted <- struct{}{}
			<-sendRelease
			mu.Lock()
			phase = "new-terminal"
			status = "CASCADE_RUN_STATUS_RUNNING"
			mu.Unlock()
			close(sendFinished)
			_, _ = w.Write([]byte(`{}`))
		case "GetCascadeTrajectoryGeneratorMetadata":
			_, _ = w.Write([]byte(`{"generatorMetadata":[]}`))
		case "CancelCascadeInvocation":
			_, _ = w.Write([]byte(`{}`))
		case "ListBackgroundTasks":
			_, _ = w.Write([]byte(`{"tasks":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-strict-unconfirmed", streamCtx, streamCancel)
	s.inst.commands = newSlashCommandCatalog()
	s.syncTrajectoryAndState(context.Background(), -1, "")
	mu.Lock()
	phase = "cancel-terminal"
	mu.Unlock()
	if err := s.CancelCurrentTurn(); err != nil {
		t.Fatalf("CancelCurrentTurn err: %v", err)
	}
	sendErr := make(chan error, 1)
	go func() { sendErr <- s.SendMessage(context.Background(), "new turn") }()
	select {
	case <-sendStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("new SendMessage did not reach upstream")
	}
	s.mu.Lock()
	if !s.cancelBoundaryUnconfirmed {
		s.mu.Unlock()
		t.Fatal("expected baseline snapshot failure to keep cancel boundary unconfirmed")
	}
	s.mu.Unlock()
	var (
		evMu    sync.Mutex
		doneSaw int
	)
	s.OnUpdate(func(ev types.Event) {
		if ev.Type == types.EventTypeMessageDone {
			evMu.Lock()
			doneSaw++
			evMu.Unlock()
		}
	})
	// Old terminal IDLE snapshot with lagging u2 must not complete strict waiter.
	s.syncTrajectoryAndState(context.Background(), -1, "")
	select {
	case err := <-sendErr:
		t.Fatalf("strict waiter completed early on IDLE old terminal snapshot: %v", err)
	default:
	}
	evMu.Lock()
	if doneSaw != 0 {
		evMu.Unlock()
		t.Fatalf("strict waiter emitted premature MessageDone=%d", doneSaw)
	}
	evMu.Unlock()
	close(sendRelease)
	select {
	case <-sendFinished:
	case <-time.After(2 * time.Second):
		t.Fatal("SendUserCascadeMessage did not finish")
	}
	// New turn terminal status RUNNING satisfies strict sawRunning; then IDLE completes.
	s.syncTrajectoryAndState(context.Background(), -1, "")
	select {
	case err := <-sendErr:
		t.Fatalf("SendMessage completed while status was RUNNING: %v", err)
	default:
	}
	mu.Lock()
	status = "CASCADE_RUN_STATUS_IDLE"
	mu.Unlock()
	s.syncTrajectoryAndState(context.Background(), -1, "")
	select {
	case err := <-sendErr:
		if err != nil {
			t.Fatalf("SendMessage err: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("strict waiter did not complete after RUNNING then terminal IDLE")
	}
}
