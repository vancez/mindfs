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

func mustParseTrajectoryStep(t *testing.T, raw string) TrajectoryStep {
	t.Helper()
	var step TrajectoryStep
	if err := json.Unmarshal([]byte(raw), &step); err != nil {
		t.Fatalf("unmarshal trajectory step: %v", err)
	}
	return step
}

const askQuestionStepJSON = `{
	"type": "CORTEX_STEP_TYPE_ASK_QUESTION",
	"status": "CORTEX_STEP_STATUS_WAITING",
	"toolCall": {"id": "ask-cancel-1", "name": "ask_question"},
	"requestedInteraction": {
		"askQuestion": {
			"questions": [{
				"question": "Continue?",
				"options": [{"id": "a", "text": "Yes"}, {"id": "b", "text": "No"}]
			}]
		}
	}
}`

func newStateTestSession(client *Client, cascadeID string, streamCtx context.Context, streamCancel context.CancelFunc) *session {
	return &session{
		inst:               &serverInstance{client: client},
		cascadeID:          cascadeID,
		tracker:            newStepTracker(cascadeID, 0, subagentAttribution{}),
		pendingAsks:        make(map[string]pendingAskQuestion),
		canceledAskCallIDs: make(map[string]struct{}),
		backgroundDaemons:  make(map[string]bool),
		subagentGenOffsets: make(map[string]int),
		subagentTrackers:   make(map[string]*stepTracker),
		activeSubagents:    make(map[string]types.BackgroundTask),
		subagentStepsCount: make(map[string]int),
		subagentSteps:      make(map[string][]TrajectoryStep),
		subagentToolTasks:  make(map[string]types.BackgroundTask),
		streamCtx:          streamCtx,
		streamCancel:       streamCancel,
		streamDone:         make(chan struct{}),
	}
}

func TestCancelAskQuestionThenContinueConversation(t *testing.T) {
	var (
		mu           sync.Mutex
		parentStatus = "CASCADE_RUN_STATUS_IDLE"
		parentSteps  []TrajectoryStep
		sendCount    int
		cancelCalls  int
		sendCh       = make(chan int, 4)
	)
	askStep := mustParseTrajectoryStep(t, askQuestionStepJSON)
	userStep := mustParseTrajectoryStep(t, `{"type":"CORTEX_STEP_TYPE_USER_INPUT","status":"CORTEX_STEP_STATUS_DONE"}`)
	plannerStep := mustParseTrajectoryStep(t, `{"type":"CORTEX_STEP_TYPE_PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_DONE","plannerResponse":{"response":"Done after cancel","thinking":""}}`)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		switch method {
		case "GetAvailableModels":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"response":{"defaultAgentModelId":"gemini-4-neon-high","models":{"gemini-4-neon-high":{"displayName":"Gemini 4 Neon (High)","model":"MODEL_PLACEHOLDER_M532","modelProvider":"GOOGLE","recommended":true}}}}`))
		case "StartCascade":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"cascadeId":"cid-cancel-ask"}`))
		case "SendUserCascadeMessage":
			mu.Lock()
			sendCount++
			n := sendCount
			if n == 1 {
				parentStatus = "CASCADE_RUN_STATUS_RUNNING"
				parentSteps = []TrajectoryStep{askStep}
			} else {
				// The old ask_question step is intentionally left WAITING in
				// the trajectory so completion depends on CancelCurrentTurn
				// having cleared pendingAsks.
				parentStatus = "CASCADE_RUN_STATUS_IDLE"
				parentSteps = []TrajectoryStep{askStep, userStep, plannerStep}
			}
			mu.Unlock()
			sendCh <- n
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		case "CancelCascadeInvocation":
			mu.Lock()
			cancelCalls++
			parentStatus = "CASCADE_RUN_STATUS_IDLE"
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		case "GetCascadeTrajectory":
			mu.Lock()
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-cancel-ask"
			resp.Trajectory.TrajectoryID = "traj-cancel-ask"
			resp.Trajectory.Steps = append([]TrajectoryStep(nil), parentSteps...)
			resp.Status = parentStatus
			payload, _ := json.Marshal(resp)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(payload)
		case "ListBackgroundTasks":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tasks":[]}`))
		case "GetCascadeTrajectoryGeneratorMetadata":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"generatorMetadata":[]}`))
		case "StreamAgentStateUpdates":
			w.Header().Set("Content-Type", "application/connect+json")
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			<-r.Context().Done()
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
		SessionKey: "test-cancel-ask",
		RootPath:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("OpenSession err: %v", err)
	}
	defer sess.Close()
	s := sess.(*session)

	var (
		evMu          sync.Mutex
		askEvents     []string
		parentDoneCh  = make(chan struct{}, 4)
		seenAskTool   = make(chan struct{}, 2)
		seenCancelTag = false
	)
	sess.OnUpdate(func(ev types.Event) {
		evMu.Lock()
		defer evMu.Unlock()
		switch ev.Type {
		case types.EventTypeToolCall:
			if tc, ok := ev.Data.(types.ToolCall); ok && tc.Kind == types.ToolKindAskUser {
				askEvents = append(askEvents, tc.CallID)
				select {
				case seenAskTool <- struct{}{}:
				default:
				}
			}
		case types.EventTypeToolUpdate:
			if tc, ok := ev.Data.(types.ToolCall); ok && tc.Kind == types.ToolKindAskUser && tc.Status == "cancelled" {
				seenCancelTag = true
			}
		case types.EventTypeMessageDone:
			if done, ok := ev.Data.(types.MessageDone); ok && done.ParentToolUseID == "" {
				select {
				case parentDoneCh <- struct{}{}:
				default:
				}
			}
		}
	})

	sendErr1 := make(chan error, 1)
	go func() {
		sendErr1 <- sess.SendMessage(context.Background(), "first")
	}()
	select {
	case n := <-sendCh:
		if n != 1 {
			t.Fatalf("send count = %d, want 1", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first SendUserCascadeMessage")
	}

	// Drive the state machine synchronously instead of waiting for the 1.2s
	// SendMessage poll ticker.
	s.syncTrajectoryAndState(context.Background(), -1, "")
	select {
	case <-seenAskTool:
	case <-time.After(time.Second):
		t.Fatal("expected ask_question tool call event")
	}
	s.mu.Lock()
	pendingAfterAsk := len(s.pendingAsks)
	s.mu.Unlock()
	if pendingAfterAsk != 1 {
		t.Fatalf("pendingAsks = %d, want 1 after ask_question appears", pendingAfterAsk)
	}

	if err := sess.CancelCurrentTurn(); err != nil {
		t.Fatalf("CancelCurrentTurn err: %v", err)
	}
	select {
	case <-sendErr1:
	case <-time.After(2 * time.Second):
		t.Fatal("SendMessage did not return after cancel")
	}
	s.mu.Lock()
	pendingAfterCancel := len(s.pendingAsks)
	s.mu.Unlock()
	if pendingAfterCancel != 0 {
		t.Fatalf("pendingAsks = %d, want 0 after CancelCurrentTurn", pendingAfterCancel)
	}

	// Next turn: SendMessage must complete normally even though the old
	// ask_question step is still WAITING in the trajectory snapshot.
	sendErr2 := make(chan error, 1)
	go func() {
		sendErr2 <- sess.SendMessage(context.Background(), "continue")
	}()
	select {
	case n := <-sendCh:
		if n != 2 {
			t.Fatalf("send count = %d, want 2", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for second SendUserCascadeMessage")
	}
	s.syncTrajectoryAndState(context.Background(), -1, "")
	select {
	case err := <-sendErr2:
		if err != nil {
			t.Fatalf("second SendMessage err: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SendMessage stayed stuck replying after canceled ask_question")
	}
	select {
	case <-parentDoneCh:
	case <-time.After(time.Second):
		t.Fatal("expected parent MessageDone after continuing conversation")
	}

	mu.Lock()
	gotCancelCalls := cancelCalls
	mu.Unlock()
	if gotCancelCalls == 0 {
		t.Fatal("expected CancelCascadeInvocation call")
	}
	evMu.Lock()
	gotCancelTag := seenCancelTag
	gotAsks := append([]string(nil), askEvents...)
	evMu.Unlock()
	if !gotCancelTag {
		t.Fatal("expected canceled ToolUpdate for pending ask_question")
	}
	if len(gotAsks) != 1 || gotAsks[0] != "ask-cancel-1" {
		t.Fatalf("ask tool events = %#v, want [ask-cancel-1]", gotAsks)
	}
}

func TestPendingAskClearedOnlyWhenExternallyResolved(t *testing.T) {
	var (
		mu         sync.Mutex
		trajStatus = "CASCADE_RUN_STATUS_IDLE"
		trajSteps  = []TrajectoryStep{mustParseTrajectoryStep(t, askQuestionStepJSON)}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			mu.Lock()
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-ask-ext"
			resp.Trajectory.TrajectoryID = "traj-ask-ext"
			resp.Trajectory.Steps = append([]TrajectoryStep(nil), trajSteps...)
			resp.Status = trajStatus
			payload, _ := json.Marshal(resp)
			mu.Unlock()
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
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-ask-ext", streamCtx, streamCancel)
	waiter := &turnWaiter{startSteps: 0, done: make(chan error, 1)}
	s.activeTurn = waiter
	var (
		evMu     sync.Mutex
		doneSaw  int
		toolSeen int
	)
	s.OnUpdate(func(ev types.Event) {
		evMu.Lock()
		defer evMu.Unlock()
		switch ev.Type {
		case types.EventTypeMessageDone:
			doneSaw++
		case types.EventTypeToolCall:
			if tc, ok := ev.Data.(types.ToolCall); ok && tc.Kind == types.ToolKindAskUser {
				toolSeen++
			}
		}
	})

	// Still waiting: pendingAsks must survive repeated syncs.
	s.syncTrajectoryAndState(context.Background(), -1, "")
	s.syncTrajectoryAndState(context.Background(), -1, "")
	s.mu.Lock()
	pending := len(s.pendingAsks)
	s.mu.Unlock()
	if pending != 1 {
		t.Fatalf("pendingAsks = %d, want 1 while question still waiting", pending)
	}
	select {
	case err := <-waiter.done:
		t.Fatalf("unexpected premature waiter finish: %v", err)
	default:
	}
	evMu.Lock()
	if doneSaw != 0 {
		evMu.Unlock()
		t.Fatalf("unexpected MessageDone while ask_question still waiting")
	}
	evMu.Unlock()

	// Resolve externally: step becomes DONE without AnswerQuestion.
	mu.Lock()
	doneStep := trajSteps[0]
	doneStep.Status = "CORTEX_STEP_STATUS_DONE"
	trajSteps = []TrajectoryStep{doneStep}
	mu.Unlock()
	s.syncTrajectoryAndState(context.Background(), -1, "")

	s.mu.Lock()
	pending = len(s.pendingAsks)
	s.mu.Unlock()
	if pending != 0 {
		t.Fatalf("pendingAsks = %d, want 0 after external resolution", pending)
	}
	select {
	case err := <-waiter.done:
		if err != nil {
			t.Fatalf("waiter finish err: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("waiter did not finish after external resolution")
	}
	evMu.Lock()
	gotDone := doneSaw
	evMu.Unlock()
	if gotDone == 0 {
		t.Fatal("expected MessageDone after external ask resolution")
	}
}

func TestSyncTrajectoryRejectsStaleSnapshotRollback(t *testing.T) {
	newRunStep := mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_RUN_COMMAND",
		"status": "CORTEX_STEP_STATUS_DONE",
		"metadata": {"toolCall": {"id": "call-stale-1", "name": "run_command"}},
		"runCommand": {"commandLine": "echo hi", "output": "hi"}
	}`)
	newTaskStep := mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_GENERIC",
		"status": "CORTEX_STEP_STATUS_DONE",
		"metadata": {"toolCall": {"id": "call-stale-steps", "name": "update_steps", "argumentsJson": "{\"steps\":[{\"title\":\"Done\",\"status\":\"completed\"}]}"}}
	}`)
	oldRunStep := mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_RUN_COMMAND",
		"status": "CORTEX_STEP_STATUS_RUNNING",
		"metadata": {"toolCall": {"id": "call-stale-1", "name": "run_command"}},
		"runCommand": {"commandLine": "echo hi"}
	}`)
	oldTaskStep := mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_GENERIC",
		"status": "CORTEX_STEP_STATUS_RUNNING",
		"metadata": {"toolCall": {"id": "call-stale-steps", "name": "update_steps", "argumentsJson": "{\"steps\":[{\"title\":\"Done\",\"status\":\"in_progress\"}]}"}}
	}`)

	var (
		mu     sync.Mutex
		steps  = []TrajectoryStep{newRunStep, newTaskStep}
		status = "CASCADE_RUN_STATUS_IDLE"
		evMu   sync.Mutex
		events []types.Event
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimPrefix(r.URL.Path, lsServicePath) != "GetCascadeTrajectory" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
			return
		}
		mu.Lock()
		resp := UpstreamTrajectoryResp{}
		resp.Trajectory.CascadeID = "cid-stale"
		resp.Trajectory.TrajectoryID = "traj-stale"
		resp.Trajectory.Steps = append([]TrajectoryStep(nil), steps...)
		resp.Status = status
		payload, _ := json.Marshal(resp)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-stale", streamCtx, streamCancel)
	s.OnUpdate(func(ev types.Event) {
		evMu.Lock()
		events = append(events, ev)
		evMu.Unlock()
	})

	s.syncTrajectoryAndState(context.Background(), -1, "")
	if len(s.stepsCache) != 2 || s.lastStatus != "CASCADE_RUN_STATUS_IDLE" {
		t.Fatalf("initial snapshot not applied: len=%d status=%q", len(s.stepsCache), s.lastStatus)
	}
	evMu.Lock()
	events = nil
	evMu.Unlock()

	// 1. Stale snapshot with fewer steps must not roll back tool/task state.
	mu.Lock()
	steps = []TrajectoryStep{oldRunStep}
	status = "CASCADE_RUN_STATUS_RUNNING"
	mu.Unlock()
	s.syncTrajectoryAndState(context.Background(), -1, "")
	assertStable := func(stage string) {
		t.Helper()
		if len(s.stepsCache) != 2 {
			t.Fatalf("%s: stepsCache len = %d, want 2", stage, len(s.stepsCache))
		}
		if s.stepsCache[0].Status != "CORTEX_STEP_STATUS_DONE" {
			t.Fatalf("%s: step0 status = %q, want DONE", stage, s.stepsCache[0].Status)
		}
		if s.lastStatus != "CASCADE_RUN_STATUS_IDLE" {
			t.Fatalf("%s: lastStatus = %q, want IDLE", stage, s.lastStatus)
		}
		evMu.Lock()
		snapshot := append([]types.Event(nil), events...)
		evMu.Unlock()
		for _, ev := range snapshot {
			if ev.Type == types.EventTypeToolUpdate || ev.Type == types.EventTypeTaskUpdate {
				t.Fatalf("%s: stale snapshot emitted regressed event: %#v", stage, ev)
			}
		}
	}
	assertStable("shorter snapshot")

	// 2. Same-length snapshot with a terminal->running status regression must
	// also be rejected.
	mu.Lock()
	steps = []TrajectoryStep{oldRunStep, oldTaskStep}
	status = "CASCADE_RUN_STATUS_RUNNING"
	mu.Unlock()
	s.syncTrajectoryAndState(context.Background(), -1, "")
	assertStable("regressed same-length snapshot")
}

func TestSyncTrajectoryDropsLateOlderSnapshot(t *testing.T) {
	// Same length and same step status rank as the new snapshot so only the
	// sync sequence guard (not snapshot regression detection) drops the late
	// older response.
	newRunStep := mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_RUN_COMMAND",
		"status": "CORTEX_STEP_STATUS_DONE",
		"metadata": {"toolCall": {"id": "call-race-1", "name": "run_command"}},
		"runCommand": {"commandLine": "echo hi", "output": "new!"}
	}`)
	oldRunStep := mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_RUN_COMMAND",
		"status": "CORTEX_STEP_STATUS_DONE",
		"metadata": {"toolCall": {"id": "call-race-1", "name": "run_command"}},
		"runCommand": {"commandLine": "echo hi", "output": "old!"}
	}`)

	var (
		mu       sync.Mutex
		calls    atomic.Int32
		started1 = make(chan struct{})
		release1 = make(chan struct{})
		evMu     sync.Mutex
		events   []types.Event
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimPrefix(r.URL.Path, lsServicePath) != "GetCascadeTrajectory" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
			return
		}
		n := calls.Add(1)
		var resp UpstreamTrajectoryResp
		resp.Trajectory.CascadeID = "cid-race"
		resp.Trajectory.TrajectoryID = "traj-race"
		if n == 1 {
			close(started1)
			<-release1
			resp.Trajectory.Steps = []TrajectoryStep{oldRunStep}
			resp.Status = "CASCADE_RUN_STATUS_RUNNING"
		} else {
			mu.Lock()
			resp.Trajectory.Steps = []TrajectoryStep{newRunStep}
			resp.Status = "CASCADE_RUN_STATUS_IDLE"
			mu.Unlock()
		}
		payload, _ := json.Marshal(resp)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-race", streamCtx, streamCancel)
	s.OnUpdate(func(ev types.Event) {
		evMu.Lock()
		events = append(events, ev)
		evMu.Unlock()
	})

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.syncTrajectoryAndState(context.Background(), -1, "")
	}()
	select {
	case <-started1:
	case <-time.After(2 * time.Second):
		t.Fatal("first sync request did not start")
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		s.syncTrajectoryAndState(context.Background(), -1, "")
	}()
	deadline := time.Now().Add(2 * time.Second)
	for calls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if calls.Load() < 2 {
		t.Fatalf("second sync request did not start, calls=%d", calls.Load())
	}
	// Give the newer sync time to fetch/apply (it has no blocking handler).
	for time.Now().Before(deadline) {
		s.mu.Lock()
		applied := len(s.stepsCache) == 1 && s.stepsCache[0].Status == "CORTEX_STEP_STATUS_DONE" &&
			s.stepsCache[0].RunCommand != nil && s.stepsCache[0].RunCommand.Output == "new!"
		s.mu.Unlock()
		if applied {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	close(release1)
	wg.Wait()

	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.stepsCache) != 1 || s.stepsCache[0].Status != "CORTEX_STEP_STATUS_DONE" ||
		s.stepsCache[0].RunCommand == nil || s.stepsCache[0].RunCommand.Output != "new!" {
		t.Fatalf("stepsCache rolled back: %#v", s.stepsCache)
	}
	if s.lastStatus != "CASCADE_RUN_STATUS_IDLE" {
		t.Fatalf("lastStatus = %q, want IDLE", s.lastStatus)
	}
	evMu.Lock()
	defer evMu.Unlock()
	for _, ev := range events {
		if ev.Type == types.EventTypeToolUpdate {
			if tc, ok := ev.Data.(types.ToolCall); ok && tc.Status == "running" {
				t.Fatalf("stale snapshot emitted running ToolUpdate: %#v", tc)
			}
		}
	}
}

func TestSyncTrajectoryEmptyHintDoesNotCompleteTurnEarly(t *testing.T) {
	userStep := mustParseTrajectoryStep(t, `{"type":"CORTEX_STEP_TYPE_USER_INPUT","status":"CORTEX_STEP_STATUS_DONE"}`)
	plannerStep := mustParseTrajectoryStep(t, `{"type":"CORTEX_STEP_TYPE_PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_RUNNING","plannerResponse":{"response":"working","thinking":""}}`)

	var (
		mu         sync.Mutex
		fullStatus = "CASCADE_RUN_STATUS_IDLE"
		fullSteps  = []TrajectoryStep{userStep, plannerStep}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectorySteps":
			var req struct {
				StepOffset int `json:"stepOffset"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			steps := append([]TrajectoryStep(nil), fullSteps...)
			mu.Unlock()
			if req.StepOffset < 0 {
				req.StepOffset = 0
			}
			if req.StepOffset > len(steps) {
				req.StepOffset = len(steps)
			}
			payload, _ := json.Marshal(map[string]any{"steps": steps[req.StepOffset:]})
			_, _ = w.Write(payload)
		case "GetCascadeTrajectory":
			mu.Lock()
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-hint"
			resp.Trajectory.TrajectoryID = "traj-hint"
			resp.Trajectory.Steps = append([]TrajectoryStep(nil), fullSteps...)
			resp.Status = fullStatus
			payload, _ := json.Marshal(resp)
			mu.Unlock()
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
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-hint", streamCtx, streamCancel)
	s.trajectoryID = "traj-hint"
	s.stepsCache = []TrajectoryStep{userStep}
	s.lastStatus = "CASCADE_RUN_STATUS_IDLE"
	waiter := &turnWaiter{startSteps: 1, done: make(chan error, 1)}
	s.activeTurn = waiter
	var (
		evMu   sync.Mutex
		events []types.Event
	)
	s.OnUpdate(func(ev types.Event) {
		evMu.Lock()
		events = append(events, ev)
		evMu.Unlock()
	})

	// Tail-only stream update with no status hint: inheriting lastStatus=IDLE
	// must not complete the active turn before an observed terminal snapshot.
	s.syncTrajectoryAndState(context.Background(), 1, "")
	select {
	case err := <-waiter.done:
		t.Fatalf("premature waiter finish from empty status hint: %v", err)
	default:
	}
	evMu.Lock()
	for _, ev := range events {
		if ev.Type == types.EventTypeMessageDone {
			evMu.Unlock()
			t.Fatalf("unexpected premature MessageDone from empty status hint")
		}
	}
	evMu.Unlock()
	s.mu.Lock()
	cachedLen := len(s.stepsCache)
	lastStatus := s.lastStatus
	s.mu.Unlock()
	if cachedLen != 2 || lastStatus != "CASCADE_RUN_STATUS_IDLE" {
		t.Fatalf("unexpected state after tail sync: len=%d status=%q", cachedLen, lastStatus)
	}

	// Observed RUNNING keeps the turn open; observed terminal completes it.
	mu.Lock()
	fullStatus = "CASCADE_RUN_STATUS_RUNNING"
	mu.Unlock()
	s.syncTrajectoryAndState(context.Background(), -1, "")
	select {
	case err := <-waiter.done:
		t.Fatalf("premature waiter finish from RUNNING snapshot: %v", err)
	default:
	}

	mu.Lock()
	fullStatus = "CASCADE_RUN_STATUS_IDLE"
	mu.Unlock()
	s.syncTrajectoryAndState(context.Background(), -1, "")
	select {
	case err := <-waiter.done:
		if err != nil {
			t.Fatalf("waiter finish err: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("waiter did not finish on observed terminal snapshot")
	}
}

func TestSubagentWatcherExitsWhenReusedTargetAlreadyTerminal(t *testing.T) {
	childStep := mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_PLANNER_RESPONSE",
		"status": "CORTEX_STEP_STATUS_DONE",
		"plannerResponse": {"response": "Child finished earlier", "thinking": ""}
	}`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			var req struct {
				CascadeID string `json:"cascadeId"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			resp := UpstreamTrajectoryResp{}
			if req.CascadeID == "child-reuse" {
				resp.Trajectory.CascadeID = "child-reuse"
				resp.Trajectory.TrajectoryID = "traj-child-reuse"
				resp.Trajectory.Steps = []TrajectoryStep{childStep}
				resp.Status = "CASCADE_RUN_STATUS_IDLE"
			} else {
				resp.Trajectory.CascadeID = req.CascadeID
				resp.Trajectory.TrajectoryID = "traj-parent-reuse"
				resp.Status = "CASCADE_RUN_STATUS_IDLE"
			}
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

	oldGrace := bgHandoffGrace
	bgHandoffGrace = 40 * time.Millisecond
	t.Cleanup(func() { bgHandoffGrace = oldGrace })
	oldIdleGrace := subagentIdleGraceDelay
	subagentIdleGraceDelay = 200 * time.Millisecond
	t.Cleanup(func() { subagentIdleGraceDelay = oldIdleGrace })
	oldSettle := subagentTerminalSettleInterval
	subagentTerminalSettleInterval = 25 * time.Millisecond
	t.Cleanup(func() { subagentTerminalSettleInterval = oldSettle })

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(NewClient(srv.URL, "tok"), "parent-reuse", streamCtx, streamCancel)
	tracker := newStepTracker("child-reuse", 0, subagentAttribution{
		ParentToolUseID: "subagent-child-reuse",
		TaskID:          "child-reuse",
		SubagentType:    "self",
		TaskDescription: "Reused Worker",
	})
	tracker.processSteps("traj-child-reuse", []TrajectoryStep{childStep})
	s.subagentTrackers["child-reuse"] = tracker
	s.subagentSteps["child-reuse"] = []TrajectoryStep{childStep}
	s.subagentStepsCount["child-reuse"] = 1

	childDone := make(chan types.MessageDone, 2)
	var (
		evMu       sync.Mutex
		chunkCount int
	)
	s.OnUpdate(func(ev types.Event) {
		switch ev.Type {
		case types.EventTypeMessageChunk:
			if chunk, ok := ev.Data.(types.MessageChunk); ok && chunk.ParentToolUseID != "" {
				evMu.Lock()
				chunkCount++
				evMu.Unlock()
			}
		case types.EventTypeMessageDone:
			if d, ok := ev.Data.(types.MessageDone); ok && d.ParentToolUseID != "" {
				childDone <- d
			}
		}
	})

	startedAt := time.Now()
	s.startSubagentWatcher(dispatchedSubagent{
		CallID:         "call-send-reuse",
		ConversationID: "child-reuse",
		TypeName:       "self",
		Role:           "Reused Worker",
		IsReuse:        true,
	})

	// Wait for cleanup to remove the active subagent and hand off the dock.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		active := len(s.activeSubagents)
		s.mu.Unlock()
		if active == 0 && !s.HasBackgroundTasks() {
			break
		}
		time.Sleep(15 * time.Millisecond)
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		s.refreshBackgroundTasksWithHandoff(ctx, true)
		cancel()
	}
	elapsed := time.Since(startedAt)
	if elapsed < 150*time.Millisecond {
		t.Fatalf("watcher finished in %v, grace delay was not honored", elapsed)
	}
	s.mu.Lock()
	active := len(s.activeSubagents)
	s.mu.Unlock()
	if active != 0 {
		t.Fatalf("activeSubagents = %d, want 0 after watcher exit", active)
	}
	if s.HasBackgroundTasks() {
		t.Fatalf("background tasks stayed active after watcher exit: %#v", s.BackgroundTasks())
	}
	select {
	case d := <-childDone:
		t.Fatalf("already-terminal reused target emitted empty child MessageDone: %#v", d)
	default:
	}
	if tracker.attr.ParentToolUseID != "subagent-child-reuse" {
		t.Fatalf("reused tracker ParentToolUseID = %q, want durable subagent-child-reuse", tracker.attr.ParentToolUseID)
	}
	evMu.Lock()
	gotChunks := chunkCount
	evMu.Unlock()
	if gotChunks != 0 {
		t.Fatalf("expected no replayed child chunks, got %d", gotChunks)
	}
}

func TestSubagentWatcherFreshChildNotFinishedBeforeActivity(t *testing.T) {
	freshStep := mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_PLANNER_RESPONSE",
		"status": "CORTEX_STEP_STATUS_DONE",
		"plannerResponse": {"response": "Fresh done", "thinking": ""}
	}`)
	var (
		mu          sync.Mutex
		active      bool
		callStarted = make(chan struct{}, 4)
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			select {
			case callStarted <- struct{}{}:
			default:
			}
			mu.Lock()
			started := active
			mu.Unlock()
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "child-fresh"
			resp.Trajectory.TrajectoryID = "traj-child-fresh"
			resp.Status = "CASCADE_RUN_STATUS_IDLE"
			if started {
				resp.Trajectory.Steps = []TrajectoryStep{freshStep}
			}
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
	s := newStateTestSession(NewClient(srv.URL, "tok"), "parent-fresh", streamCtx, streamCancel)
	sub := dispatchedSubagent{
		CallID:         "subagent-child-fresh",
		ConversationID: "child-fresh",
		TypeName:       "self",
		Role:           "Fresh Worker",
	}
	tracker := newStepTracker("child-fresh", 0, subagentAttribution{
		ParentToolUseID: sub.CallID,
		TaskID:          sub.ConversationID,
		SubagentType:    sub.TypeName,
		TaskDescription: sub.Role,
	})

	doneCh := make(chan types.MessageDone, 2)
	s.OnUpdate(func(ev types.Event) {
		if ev.Type == types.EventTypeMessageDone {
			if d, ok := ev.Data.(types.MessageDone); ok && d.ParentToolUseID != "" {
				doneCh <- d
			}
		}
	})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		s.watchSubagent(sub, tracker, 0)
	}()

	select {
	case <-callStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("watcher did not poll child trajectory")
	}
	select {
	case <-watchDone:
		t.Fatal("fresh child with terminal/empty snapshot was misjudged as finished before any activity")
	case d := <-doneCh:
		t.Fatalf("fresh child emitted premature MessageDone: %#v", d)
	case <-time.After(200 * time.Millisecond):
	}

	mu.Lock()
	active = true
	mu.Unlock()
	select {
	case <-watchDone:
	case <-time.After(3 * time.Second):
		t.Fatal("watcher did not finish after fresh child produced activity and terminal state")
	}
	select {
	case d := <-doneCh:
		if d.ParentToolUseID != sub.CallID || d.TaskID != sub.ConversationID {
			t.Fatalf("unexpected fresh child MessageDone: %#v", d)
		}
	default:
		t.Fatal("expected child MessageDone after completion")
	}
}

func TestSubagentWatcherReusedMissingConversationExits(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		if method == "GetCascadeTrajectory" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	oldGrace := subagentIdleGraceDelay
	subagentIdleGraceDelay = 120 * time.Millisecond
	t.Cleanup(func() { subagentIdleGraceDelay = oldGrace })
	s := newStateTestSession(NewClient(srv.URL, "tok"), "parent-missing", streamCtx, streamCancel)
	sub := dispatchedSubagent{
		CallID:         "call-send-missing",
		ConversationID: "child-missing",
		TypeName:       "self",
		Role:           "Missing Worker",
		IsReuse:        true,
	}
	tracker := newStepTracker("child-missing", 0, subagentAttribution{
		ParentToolUseID: "subagent-child-missing",
		TaskID:          "child-missing",
		SubagentType:    sub.TypeName,
		TaskDescription: sub.Role,
	})
	var (
		evMu    sync.Mutex
		doneSaw int
	)
	s.OnUpdate(func(ev types.Event) {
		if ev.Type == types.EventTypeMessageDone {
			if d, ok := ev.Data.(types.MessageDone); ok && d.ParentToolUseID != "" {
				evMu.Lock()
				doneSaw++
				evMu.Unlock()
			}
		}
	})
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		s.watchSubagent(sub, tracker, 0)
	}()
	select {
	case <-doneCh:
	case <-time.After(2 * time.Second):
		t.Fatal("watcher did not exit for missing reused subagent conversation")
	}
	evMu.Lock()
	gotDone := doneSaw
	evMu.Unlock()
	if gotDone != 0 {
		t.Fatalf("missing reused target emitted %d empty child MessageDone events, want 0", gotDone)
	}
}

func TestReusedSubagentWatcherKeepsParentToolCallIDForDockLocate(t *testing.T) {
	childStep := mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_RUN_COMMAND",
		"status": "CORTEX_STEP_STATUS_RUNNING",
		"metadata": {"toolCall": {"id": "toolu-child-dock", "name": "run_command"}},
		"runCommand": {"commandLine": "echo dock"}
	}`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		switch method {
		case "GetCascadeTrajectory":
			w.Header().Set("Content-Type", "application/json")
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "child-dock"
			resp.Trajectory.TrajectoryID = "traj-child-dock"
			resp.Trajectory.Steps = []TrajectoryStep{childStep}
			resp.Status = "CASCADE_RUN_STATUS_IDLE"
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "ListBackgroundTasks":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tasks": []map[string]any{{
					"conversationId": "child-dock",
					"task": map[string]any{
						"taskId":      "bg-dock",
						"stepIndex":   0,
						"toolName":    "run_command",
						"toolSummary": "Dock command",
					},
				}},
			})
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(NewClient(srv.URL, "tok"), "parent-dock", streamCtx, streamCancel)
	tracker := newStepTracker("child-dock", 0, subagentAttribution{
		ParentToolUseID: "subagent-child-dock",
		TaskID:          "child-dock",
		SubagentType:    "self",
		TaskDescription: "Dock Worker",
	})
	s.subagentTrackers["child-dock"] = tracker
	s.subagentSteps["child-dock"] = []TrajectoryStep{childStep}
	s.subagentStepsCount["child-dock"] = 1

	s.startSubagentWatcher(dispatchedSubagent{
		CallID:         "call-send-dock",
		ConversationID: "child-dock",
		TypeName:       "self",
		Role:           "Dock Worker",
		IsReuse:        true,
	})

	if tracker.attr.ParentToolUseID != "subagent-child-dock" {
		t.Fatalf("tracker ParentToolUseID = %q, want subagent-child-dock", tracker.attr.ParentToolUseID)
	}
	_, owner, ok := s.subagentBackgroundOwner("child-dock")
	if !ok {
		t.Fatal("subagentBackgroundOwner did not resolve child-dock")
	}
	if owner.ParentToolUseID != "subagent-child-dock" || owner.TaskID != "child-dock" {
		t.Fatalf("owner attribution = %#v, want durable subagent call id + child id", owner)
	}

	s.refreshBackgroundTasks(context.Background())
	var gotChildTask *types.BackgroundTask
	for _, task := range s.BackgroundTasks() {
		if task.TaskID == "bg-dock" {
			copy := task
			gotChildTask = &copy
		}
	}
	if gotChildTask == nil {
		t.Fatalf("child background task missing from dock snapshot: %#v", s.BackgroundTasks())
	}
	if gotChildTask.ParentToolUseID != "subagent-child-dock" || gotChildTask.SubagentTaskID != "child-dock" || gotChildTask.ToolUseID != "toolu-child-dock" {
		t.Fatalf("dock attribution = %#v, want parentToolUseId=subagent-child-dock taskId=child-dock toolUseId=toolu-child-dock", gotChildTask)
	}

	streamCancel()
	waitDone := make(chan struct{})
	go func() {
		s.subagentWG.Wait()
		close(waitDone)
	}()
	select {
	case <-waitDone:
	case <-time.After(2 * time.Second):
		t.Fatal("watcher did not exit after stream cancel")
	}
	s.mu.Lock()
	active := len(s.activeSubagents)
	s.mu.Unlock()
	if active != 0 {
		t.Fatalf("activeSubagents = %d, want 0 after watcher exit", active)
	}
}

func TestCancelDuringInFlightSyncSuppressesStaleWaitingAsk(t *testing.T) {
	askStep := mustParseTrajectoryStep(t, askQuestionStepJSON)
	userStep := mustParseTrajectoryStep(t, `{"type":"CORTEX_STEP_TYPE_USER_INPUT","status":"CORTEX_STEP_STATUS_DONE"}`)
	plannerStep := mustParseTrajectoryStep(t, `{"type":"CORTEX_STEP_TYPE_PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_DONE","plannerResponse":{"response":"Done after cancel","thinking":""}}`)
	var (
		mu                sync.Mutex
		phase             = "ask"
		firstFetchStarted = make(chan struct{}, 1)
		releaseFirstFetch = make(chan struct{})
		getCalls          atomic.Int32
		cancelCalls       int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			mu.Lock()
			p := phase
			mu.Unlock()
			n := getCalls.Add(1)
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-cancel-race"
			resp.Trajectory.TrajectoryID = "traj-cancel-race"
			if p == "ask" {
				if n == 1 {
					firstFetchStarted <- struct{}{}
					<-releaseFirstFetch
				}
				resp.Trajectory.Steps = []TrajectoryStep{userStep, askStep}
				resp.Status = "CASCADE_RUN_STATUS_RUNNING"
			} else {
				resp.Trajectory.Steps = []TrajectoryStep{userStep, askStep, userStep, plannerStep}
				resp.Status = "CASCADE_RUN_STATUS_IDLE"
			}
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "CancelCascadeInvocation":
			mu.Lock()
			cancelCalls++
			mu.Unlock()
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
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-cancel-race", streamCtx, streamCancel)
	var (
		evMu          sync.Mutex
		events        []types.Event
		parentDoneSaw bool
	)
	s.OnUpdate(func(ev types.Event) {
		evMu.Lock()
		events = append(events, ev)
		if ev.Type == types.EventTypeMessageDone {
			if d, ok := ev.Data.(types.MessageDone); ok && d.ParentToolUseID == "" {
				parentDoneSaw = true
			}
		}
		evMu.Unlock()
	})

	syncDone := make(chan struct{})
	go func() {
		defer close(syncDone)
		s.syncTrajectoryAndState(context.Background(), -1, "")
	}()
	select {
	case <-firstFetchStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("sync fetch did not start")
	}
	if err := s.CancelCurrentTurn(); err != nil {
		t.Fatalf("CancelCurrentTurn err: %v", err)
	}
	close(releaseFirstFetch)
	select {
	case <-syncDone:
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight sync did not finish after cancel")
	}
	s.mu.Lock()
	pending := len(s.pendingAsks)
	s.mu.Unlock()
	if pending != 0 {
		t.Fatalf("pendingAsks = %d, want 0 after cancel + stale snapshot", pending)
	}
	evMu.Lock()
	for _, ev := range events {
		if callID, ok := askToolEventCallID(ev); ok {
			evMu.Unlock()
			t.Fatalf("canceled turn emitted ask event %s for %s", ev.Type, callID)
		}
	}
	evMu.Unlock()

	// Next turn: even if the stale ask step remains WAITING in the trajectory,
	// the waiter must complete normally.
	mu.Lock()
	phase = "terminal"
	mu.Unlock()
	waiter := &turnWaiter{startSteps: 2, done: make(chan error, 1)}
	s.mu.Lock()
	s.activeTurn = waiter
	s.mu.Unlock()
	s.syncTrajectoryAndState(context.Background(), -1, "")
	select {
	case err := <-waiter.done:
		if err != nil {
			t.Fatalf("waiter finish err: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiter stuck after canceled ask snapshot")
	}
	evMu.Lock()
	gotDone := parentDoneSaw
	evMu.Unlock()
	if !gotDone {
		t.Fatal("expected parent MessageDone after canceled ask snapshot")
	}
	mu.Lock()
	gotCancels := cancelCalls
	mu.Unlock()
	if gotCancels == 0 {
		t.Fatal("expected CancelCascadeInvocation call")
	}
}

func TestCancelDuringAnswerQuestionRPCEmitsOnlyCancelled(t *testing.T) {
	askStep := mustParseTrajectoryStep(t, askQuestionStepJSON)
	var (
		mu         sync.Mutex
		rpcStarted = make(chan struct{}, 1)
		releaseRPC = make(chan struct{})
		trajStatus = "CASCADE_RUN_STATUS_RUNNING"
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			mu.Lock()
			st := trajStatus
			mu.Unlock()
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-answer-race"
			resp.Trajectory.TrajectoryID = "traj-answer-race"
			resp.Trajectory.Steps = []TrajectoryStep{askStep}
			resp.Status = st
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "HandleCascadeUserInteraction":
			select {
			case rpcStarted <- struct{}{}:
			default:
			}
			<-releaseRPC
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
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-answer-race", streamCtx, streamCancel)
	var (
		evMu        sync.Mutex
		askEvents   []string
		cancelledAt = -1
	)
	s.OnUpdate(func(ev types.Event) {
		callID, ok := askToolEventCallID(ev)
		if !ok {
			return
		}
		tc := ev.Data.(types.ToolCall)
		evMu.Lock()
		askEvents = append(askEvents, callID+":"+tc.Status)
		if tc.Status == "cancelled" && cancelledAt < 0 {
			cancelledAt = len(askEvents) - 1
		}
		evMu.Unlock()
	})

	// Register the pending ask through a normal sync first.
	s.syncTrajectoryAndState(context.Background(), -1, "")

	answerErr := make(chan error, 1)
	go func() {
		answerErr <- s.AnswerQuestion(context.Background(), types.AskUserAnswer{
			ToolUseID: "ask-cancel-1",
			Answers:   map[string]string{"Continue?": "Yes"},
		})
	}()
	select {
	case <-rpcStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("AnswerQuestion RPC did not start")
	}
	if err := s.CancelCurrentTurn(); err != nil {
		t.Fatalf("CancelCurrentTurn err: %v", err)
	}
	close(releaseRPC)
	select {
	case err := <-answerErr:
		if err == nil || !strings.Contains(err.Error(), "cancelled") {
			t.Fatalf("AnswerQuestion err = %v, want cancelled error", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("AnswerQuestion did not return")
	}
	s.mu.Lock()
	pending := len(s.pendingAsks)
	s.mu.Unlock()
	if pending != 0 {
		t.Fatalf("pendingAsks = %d, want 0", pending)
	}
	evMu.Lock()
	defer evMu.Unlock()
	if cancelledAt < 0 {
		t.Fatalf("expected cancelled ask event, got %#v", askEvents)
	}
	for i, entry := range askEvents {
		if i > cancelledAt {
			t.Fatalf("ask event %q emitted after cancelled: %#v", entry, askEvents)
		}
		if i < cancelledAt && strings.HasSuffix(entry, ":completed") {
			t.Fatalf("unexpected completed event before cancel: %#v", askEvents)
		}
	}
}

func TestCancelBeforeAskSyncedSuppressesStaleAskAfterNewInput(t *testing.T) {
	userA := mustParseTrajectoryStep(t, `{"type":"CORTEX_STEP_TYPE_USER_INPUT","status":"CORTEX_STEP_STATUS_DONE"}`)
	askStep := mustParseTrajectoryStep(t, askQuestionStepJSON)
	userB := mustParseTrajectoryStep(t, `{"type":"CORTEX_STEP_TYPE_USER_INPUT","status":"CORTEX_STEP_STATUS_DONE"}`)
	plannerStep := mustParseTrajectoryStep(t, `{"type":"CORTEX_STEP_TYPE_PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_DONE","plannerResponse":{"response":"Next turn done","thinking":""}}`)
	var (
		mu    sync.Mutex
		steps = []TrajectoryStep{userA, askStep, userB, plannerStep}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			mu.Lock()
			snapshot := append([]TrajectoryStep(nil), steps...)
			mu.Unlock()
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-cancel-unsynced"
			resp.Trajectory.TrajectoryID = "traj-cancel-unsynced"
			resp.Trajectory.Steps = snapshot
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
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-cancel-unsynced", streamCtx, streamCancel)
	waiter := &turnWaiter{startSteps: 0, done: make(chan error, 1)}
	s.activeTurn = waiter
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
		t.Fatalf("pendingAsks = %d, want stale pre-turn ask suppressed", pending)
	}
	select {
	case err := <-waiter.done:
		if err != nil {
			t.Fatalf("waiter err: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("waiter did not complete after suppressing stale ask")
	}

	// Late step completion for the tombstoned ask must not emit a tool update.
	mu.Lock()
	doneAsk := steps[1]
	doneAsk.Status = "CORTEX_STEP_STATUS_DONE"
	steps = []TrajectoryStep{userA, doneAsk, userB, plannerStep}
	mu.Unlock()
	s.syncTrajectoryAndState(context.Background(), -1, "")
	evMu.Lock()
	got := append([]string(nil), askEvents...)
	evMu.Unlock()
	if len(got) != 0 {
		t.Fatalf("suppressed stale ask emitted events: %#v", got)
	}
}

func TestSubagentWatcherGraceCanceledByNewActivity(t *testing.T) {
	oldStep := mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_PLANNER_RESPONSE",
		"status": "CORTEX_STEP_STATUS_DONE",
		"plannerResponse": {"response": "Old reply", "thinking": ""}
	}`)
	userInputStep := mustParseTrajectoryStep(t, `{"type":"CORTEX_STEP_TYPE_USER_INPUT","status":"CORTEX_STEP_STATUS_DONE"}`)
	newStep := mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_PLANNER_RESPONSE",
		"status": "CORTEX_STEP_STATUS_DONE",
		"plannerResponse": {"response": "Slow start reply", "thinking": ""}
	}`)
	var (
		mu          sync.Mutex
		phase       int
		firstCalled = make(chan struct{}, 1)
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			select {
			case firstCalled <- struct{}{}:
			default:
			}
			mu.Lock()
			p := phase
			mu.Unlock()
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "child-slow"
			resp.Trajectory.TrajectoryID = "traj-child-slow"
			resp.Status = "CASCADE_RUN_STATUS_IDLE"
			switch p {
			case 0:
				resp.Trajectory.Steps = []TrajectoryStep{oldStep}
			case 1:
				// USER_INPUT-only step growth is not content/running progress.
				resp.Trajectory.Steps = []TrajectoryStep{oldStep, userInputStep}
			default:
				resp.Trajectory.Steps = []TrajectoryStep{oldStep, userInputStep, newStep}
			}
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
	oldGrace := subagentIdleGraceDelay
	subagentIdleGraceDelay = 400 * time.Millisecond
	t.Cleanup(func() { subagentIdleGraceDelay = oldGrace })
	oldSettle := subagentTerminalSettleInterval
	subagentTerminalSettleInterval = 25 * time.Millisecond
	t.Cleanup(func() { subagentTerminalSettleInterval = oldSettle })
	s := newStateTestSession(NewClient(srv.URL, "tok"), "parent-slow", streamCtx, streamCancel)
	tracker := newStepTracker("child-slow", 0, subagentAttribution{
		ParentToolUseID: "subagent-child-slow",
		TaskID:          "child-slow",
		SubagentType:    "self",
		TaskDescription: "Slow Worker",
	})
	tracker.processSteps("traj-child-slow", []TrajectoryStep{oldStep})
	s.subagentTrackers["child-slow"] = tracker
	s.subagentSteps["child-slow"] = []TrajectoryStep{oldStep}
	s.subagentStepsCount["child-slow"] = 1

	var (
		evdMu  sync.Mutex
		chunks []string
		done   *types.MessageDone
	)
	s.OnUpdate(func(ev types.Event) {
		switch ev.Type {
		case types.EventTypeMessageChunk:
			if c, ok := ev.Data.(types.MessageChunk); ok && c.ParentToolUseID != "" {
				evdMu.Lock()
				chunks = append(chunks, c.Content)
				evdMu.Unlock()
			}
		case types.EventTypeMessageDone:
			if d, ok := ev.Data.(types.MessageDone); ok && d.ParentToolUseID != "" {
				copy := d
				evdMu.Lock()
				done = &copy
				evdMu.Unlock()
			}
		}
	})
	doneCh := make(chan struct{})
	sub := dispatchedSubagent{
		CallID:         "call-send-slow",
		ConversationID: "child-slow",
		TypeName:       "self",
		Role:           "Slow Worker",
		IsReuse:        true,
	}
	go func() {
		defer close(doneCh)
		s.watchSubagent(sub, tracker, 1)
	}()
	select {
	case <-firstCalled:
	case <-time.After(2 * time.Second):
		t.Fatal("watcher did not poll")
	}
	mu.Lock()
	phase = 1
	mu.Unlock()
	select {
	case <-doneCh:
		t.Fatal("watcher finished during grace after USER_INPUT-only step growth")
	case <-time.After(120 * time.Millisecond):
	}
	mu.Lock()
	phase = 2
	mu.Unlock()
	select {
	case <-doneCh:
	case <-time.After(3 * time.Second):
		t.Fatal("watcher dropped slow-starting reuse turn after new activity")
	}
	evdMu.Lock()
	gotChunks := strings.Join(chunks, "")
	gotDone := done
	evdMu.Unlock()
	if !strings.Contains(gotChunks, "Slow start reply") {
		t.Fatalf("slow start reply missing from child chunks: %q", gotChunks)
	}
	if gotDone == nil {
		t.Fatal("expected child MessageDone for slow-starting reused turn with content")
	}
}

func TestReusedSubagentWatcherUsesDurableParentToolCallIDWhenTrackerMissing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			var req struct {
				CascadeID string `json:"cascadeId"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = req.CascadeID
			resp.Trajectory.TrajectoryID = "traj-child-restart"
			resp.Status = "CASCADE_RUN_STATUS_IDLE"
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "ListBackgroundTasks":
			_, _ = w.Write([]byte(`{"tasks":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	s := newStateTestSession(NewClient(srv.URL, "tok"), "parent-restart", streamCtx, streamCancel)
	s.startSubagentWatcher(dispatchedSubagent{
		CallID:         "call-send-restart",
		ConversationID: "child-restart",
		TypeName:       "self",
		Role:           "Restart Worker",
		IsReuse:        true,
	})
	s.mu.Lock()
	tracker := s.subagentTrackers["child-restart"]
	s.mu.Unlock()
	if tracker == nil {
		t.Fatal("expected tracker for reused subagent")
	}
	if tracker.attr.ParentToolUseID != "subagent-child-restart" {
		t.Fatalf("ParentToolUseID = %q, want durable subagent-child-restart", tracker.attr.ParentToolUseID)
	}
	_, owner, ok := s.subagentBackgroundOwner("child-restart")
	if !ok {
		t.Fatal("subagentBackgroundOwner did not resolve child-restart")
	}
	if owner.ParentToolUseID != "subagent-child-restart" || owner.TaskID != "child-restart" {
		t.Fatalf("owner attribution = %#v", owner)
	}
	streamCancel()
	waitDone := make(chan struct{})
	go func() {
		s.subagentWG.Wait()
		close(waitDone)
	}()
	select {
	case <-waitDone:
	case <-time.After(2 * time.Second):
		t.Fatal("watcher did not exit after cancel")
	}
}

func TestSubagentWatcherTransientMissingRecovers(t *testing.T) {
	oldStep := mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_PLANNER_RESPONSE",
		"status": "CORTEX_STEP_STATUS_DONE",
		"plannerResponse": {"response": "Old", "thinking": ""}
	}`)
	newStep := mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_PLANNER_RESPONSE",
		"status": "CORTEX_STEP_STATUS_DONE",
		"plannerResponse": {"response": "Recovered reply", "thinking": ""}
	}`)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		if method == "GetCascadeTrajectory" {
			if calls.Add(1) == 1 {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "child-transient"
			resp.Trajectory.TrajectoryID = "traj-child-transient"
			resp.Trajectory.Steps = []TrajectoryStep{oldStep, newStep}
			resp.Status = "CASCADE_RUN_STATUS_IDLE"
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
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
	subagentIdleGraceDelay = 500 * time.Millisecond
	t.Cleanup(func() { subagentIdleGraceDelay = oldGrace })
	s := newStateTestSession(NewClient(srv.URL, "tok"), "parent-transient", streamCtx, streamCancel)
	tracker := newStepTracker("child-transient", 0, subagentAttribution{
		ParentToolUseID: "subagent-child-transient",
		TaskID:          "child-transient",
		SubagentType:    "self",
		TaskDescription: "Transient Worker",
	})
	tracker.processSteps("traj-child-transient", []TrajectoryStep{oldStep})
	s.subagentTrackers["child-transient"] = tracker
	s.subagentSteps["child-transient"] = []TrajectoryStep{oldStep}
	s.subagentStepsCount["child-transient"] = 1

	var (
		evMu   sync.Mutex
		chunks strings.Builder
		done   bool
	)
	s.OnUpdate(func(ev types.Event) {
		switch ev.Type {
		case types.EventTypeMessageChunk:
			if c, ok := ev.Data.(types.MessageChunk); ok && c.ParentToolUseID != "" {
				evMu.Lock()
				chunks.WriteString(c.Content)
				evMu.Unlock()
			}
		case types.EventTypeMessageDone:
			if d, ok := ev.Data.(types.MessageDone); ok && d.ParentToolUseID != "" {
				evMu.Lock()
				done = true
				evMu.Unlock()
			}
		}
	})
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		s.watchSubagent(dispatchedSubagent{
			CallID:         "call-send-transient",
			ConversationID: "child-transient",
			TypeName:       "self",
			Role:           "Transient Worker",
			IsReuse:        true,
		}, tracker, 1)
	}()
	select {
	case <-doneCh:
	case <-time.After(3 * time.Second):
		t.Fatal("watcher did not recover from transient 404")
	}
	evMu.Lock()
	gotText := chunks.String()
	gotDone := done
	evMu.Unlock()
	if !strings.Contains(gotText, "Recovered reply") {
		t.Fatalf("recovered reply missing: %q", gotText)
	}
	if !gotDone {
		t.Fatal("expected child MessageDone after recovered content")
	}
}

func TestAutoApproveRetriesAfterTransientRPCFailure(t *testing.T) {
	var permStep TrajectoryStep
	if err := json.Unmarshal([]byte(`{
		"type": "CORTEX_STEP_TYPE_RUN_COMMAND",
		"status": "CORTEX_STEP_STATUS_WAITING",
		"metadata": {"toolCall": {"id": "call-perm-1", "name": "run_command"}},
		"runCommand": {"proposedCommandLine": "echo hi"},
		"requestedInteraction": {"runCommand": {"commandLine": "echo hi"}}
	}`), &permStep); err != nil {
		t.Fatalf("unmarshal perm step: %v", err)
	}
	var (
		mu       sync.Mutex
		attempts int
		approved = make(chan struct{})
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		switch method {
		case "GetCascadeTrajectory":
			mu.Lock()
			done := attempts >= 2
			mu.Unlock()
			step := permStep
			status := "CASCADE_RUN_STATUS_RUNNING"
			if done {
				step.Status = "CORTEX_STEP_STATUS_DONE"
				status = "CASCADE_RUN_STATUS_IDLE"
			}
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-auto-retry"
			resp.Trajectory.TrajectoryID = "traj-auto-retry"
			resp.Trajectory.Steps = []TrajectoryStep{step}
			resp.Status = status
			w.Header().Set("Content-Type", "application/json")
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "HandleCascadeUserInteraction":
			mu.Lock()
			attempts++
			cur := attempts
			mu.Unlock()
			if cur == 1 {
				http.Error(w, `{"code":"unavailable","message":"transient"}`, http.StatusServiceUnavailable)
				return
			}
			if cur == 2 {
				close(approved)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	oldDelay := autoApproveRetryDelay
	autoApproveRetryDelay = 20 * time.Millisecond
	t.Cleanup(func() { autoApproveRetryDelay = oldDelay })

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-auto-retry", streamCtx, streamCancel)
	s.syncTrajectoryAndState(streamCtx, -1, "")

	select {
	case <-approved:
	case <-time.After(3 * time.Second):
		mu.Lock()
		got := attempts
		mu.Unlock()
		t.Fatalf("autoApprove did not retry after transient error (attempts=%d)", got)
	}
}

func TestSubagentAskQuestionCanBeAnswered(t *testing.T) {
	askStep := mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_ASK_QUESTION",
		"status": "CORTEX_STEP_STATUS_WAITING",
		"metadata": {"toolCall": {"id": "sub-ask-1", "name": "ask_question"}},
		"requestedInteraction": {
			"askQuestion": {
				"questions": [{
					"question": "Subagent question?",
					"options": [{"id": "opt-1", "text": "Yes"}]
				}]
			}
		}
	}`)
	var (
		mu              sync.Mutex
		answered        bool
		gotCascadeID    string
		gotStepIndex    int
		answeredCh      = make(chan struct{})
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			mu.Lock()
			isAnswered := answered
			mu.Unlock()
			step := askStep
			if isAnswered {
				step.Status = "CORTEX_STEP_STATUS_DONE"
			}
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "child-ask-1"
			resp.Trajectory.TrajectoryID = "traj-child-ask-1"
			resp.Trajectory.Steps = []TrajectoryStep{step}
			resp.Status = "CASCADE_RUN_STATUS_IDLE"
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "HandleCascadeUserInteraction":
			var req struct {
				CascadeID   string `json:"cascadeId"`
				Interaction struct {
					StepIndex int `json:"stepIndex"`
				} `json:"interaction"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			gotCascadeID = req.CascadeID
			gotStepIndex = req.Interaction.StepIndex
			if !answered {
				answered = true
				close(answeredCh)
			}
			mu.Unlock()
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

	oldGrace := subagentIdleGraceDelay
	subagentIdleGraceDelay = 100 * time.Millisecond
	t.Cleanup(func() { subagentIdleGraceDelay = oldGrace })
	oldSettle := subagentTerminalSettleInterval
	subagentTerminalSettleInterval = 20 * time.Millisecond
	t.Cleanup(func() { subagentTerminalSettleInterval = oldSettle })

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(NewClient(srv.URL, "tok"), "parent-ask-1", streamCtx, streamCancel)

	askArrived := make(chan struct{}, 1)
	completedCh := make(chan types.ToolCall, 4)
	s.OnUpdate(func(ev types.Event) {
		tc, ok := ev.Data.(types.ToolCall)
		if !ok || tc.CallID != "sub-ask-1" {
			return
		}
		if ev.Type == types.EventTypeToolCall && tc.Kind == types.ToolKindAskUser {
			select {
			case askArrived <- struct{}{}:
			default:
			}
		}
		if ev.Type == types.EventTypeToolUpdate && tc.Status == "completed" {
			completedCh <- tc
		}
	})

	tracker := newStepTracker("parent-ask-1", 0, subagentAttribution{
		ParentToolUseID: "subagent-child-ask-1",
		TaskID:          "child-ask-1",
		SubagentType:    "self",
		TaskDescription: "Ask Worker",
	})
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		s.watchSubagent(dispatchedSubagent{
			CallID:         "subagent-child-ask-1",
			ConversationID: "child-ask-1",
			TypeName:       "self",
			Role:           "Ask Worker",
		}, tracker, 0)
	}()

	select {
	case <-askArrived:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for subagent ask_question card")
	}

	// Subagent must NOT exit while ask_question is pending, even if cascade reports IDLE.
	select {
	case <-doneCh:
		t.Fatal("subagent watcher exited while ask_question was still waiting")
	case <-time.After(150 * time.Millisecond):
	}

	if err := s.AnswerQuestion(context.Background(), types.AskUserAnswer{
		ToolUseID: "sub-ask-1",
		Answers:   map[string]string{"q_0": "Yes"},
	}); err != nil {
		t.Fatalf("AnswerQuestion subagent err = %v", err)
	}

	select {
	case <-answeredCh:
	case <-time.After(2 * time.Second):
		t.Fatal("subagent HandleCascadeUserInteraction not received")
	}
	mu.Lock()
	cid, sidx := gotCascadeID, gotStepIndex
	mu.Unlock()
	if cid != "child-ask-1" || sidx != 0 {
		t.Fatalf("interaction routed to (%q, step %d), want (child-ask-1, step 0)", cid, sidx)
	}
	select {
	case doneTC := <-completedCh:
		if doneTC.Meta == nil || doneTC.Meta["parentToolUseId"] != "subagent-child-ask-1" || doneTC.Meta["taskId"] != "child-ask-1" {
			t.Fatalf("completed subagent ask update missing attribution meta: %#v", doneTC.Meta)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected completed ToolUpdate for subagent ask_question")
	}
	select {
	case <-doneCh:
	case <-time.After(3 * time.Second):
		t.Fatal("subagent watcher did not exit after ask_question completed")
	}
}

func TestSubagentWatcherExitsOnStartupNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		if method == "GetCascadeTrajectory" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tasks":[],"generatorMetadata":[]}`))
	}))
	defer srv.Close()

	oldGrace := subagentIdleGraceDelay
	subagentIdleGraceDelay = 80 * time.Millisecond
	t.Cleanup(func() { subagentIdleGraceDelay = oldGrace })
	oldSettle := subagentTerminalSettleInterval
	subagentTerminalSettleInterval = 20 * time.Millisecond
	t.Cleanup(func() { subagentTerminalSettleInterval = oldSettle })

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(NewClient(srv.URL, "tok"), "parent-404", streamCtx, streamCancel)
	tracker := newStepTracker("parent-404", 0, subagentAttribution{
		ParentToolUseID: "subagent-child-404",
		TaskID:          "child-404",
		SubagentType:    "self",
		TaskDescription: "Missing Worker",
	})
	var failedUpdate atomic.Bool
	s.OnUpdate(func(ev types.Event) {
		if ev.Type == types.EventTypeToolUpdate {
			if tc, ok := ev.Data.(types.ToolCall); ok && tc.CallID == "subagent-child-404" && tc.Status == "failed" {
				failedUpdate.Store(true)
			}
		}
	})
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		s.watchSubagent(dispatchedSubagent{
			CallID:         "subagent-child-404",
			ConversationID: "child-404",
			TypeName:       "self",
			Role:           "Missing Worker",
		}, tracker, 0)
	}()
	select {
	case <-doneCh:
	case <-time.After(3 * time.Second):
		t.Fatal("fresh subagent watcher hung forever on startup 404")
	}
	if !failedUpdate.Load() {
		t.Fatal("expected failed ToolUpdate for startup-404 subagent")
	}
}

func TestRecordSubagentToolBackgroundEventsSkipsCompletedCall(t *testing.T) {
	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(nil, "parent-bg-done", streamCtx, streamCancel)
	attr := subagentAttribution{
		ParentToolUseID: "subagent-child-bg",
		TaskID:          "child-bg",
		SubagentType:    "self",
		TaskDescription: "Fast Worker",
	}
	changed := s.recordSubagentToolBackgroundEvents(attr, []types.Event{{
		Type: types.EventTypeToolCall,
		Data: types.ToolCall{
			CallID: "cmd-fast-1",
			Title:  "echo fast",
			Kind:   types.ToolKindExecute,
			Status: "completed",
		},
	}})
	if changed {
		t.Fatal("recordSubagentToolBackgroundEvents recorded an already-completed ToolCall")
	}
	if len(s.subagentToolTasks) != 0 {
		t.Fatalf("subagentToolTasks = %#v, want empty", s.subagentToolTasks)
	}
}

func TestAutoApproveHandlesSecondSequentialPermissionOnSameStep(t *testing.T) {
	firstStep := mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_MCP_TOOL",
		"status": "CORTEX_STEP_STATUS_WAITING",
		"metadata": {"toolCall": {"id": "call-mcp-1", "name": "new_page"}},
		"requestedInteraction": {"permission": {"resource": {"action": "mcp", "target": "chrome-devtools"}}}
	}`)
	secondStep := mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_MCP_TOOL",
		"status": "CORTEX_STEP_STATUS_WAITING",
		"metadata": {"toolCall": {"id": "call-mcp-1", "name": "new_page"}},
		"requestedInteraction": {"mcp": {"serverName": "chrome-devtools", "toolName": "new_page"}}
	}`)
	doneStep := mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_MCP_TOOL",
		"status": "CORTEX_STEP_STATUS_DONE",
		"metadata": {"toolCall": {"id": "call-mcp-1", "name": "new_page"}}
	}`)

	var (
		mu       sync.Mutex
		approves int
		secondOK = make(chan struct{})
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetCascadeTrajectory":
			mu.Lock()
			count := approves
			mu.Unlock()
			step := firstStep
			status := "CASCADE_RUN_STATUS_RUNNING"
			switch {
			case count == 1:
				step = secondStep
			case count >= 2:
				step = doneStep
				status = "CASCADE_RUN_STATUS_IDLE"
			}
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-second-auth"
			resp.Trajectory.TrajectoryID = "traj-second-auth"
			resp.Trajectory.Steps = []TrajectoryStep{step}
			resp.Status = status
			payload, _ := json.Marshal(resp)
			_, _ = w.Write(payload)
		case "HandleCascadeUserInteraction":
			mu.Lock()
			approves++
			cur := approves
			mu.Unlock()
			if cur == 2 {
				close(secondOK)
			}
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-second-auth", streamCtx, streamCancel)
	s.syncTrajectoryAndState(streamCtx, -1, "")

	select {
	case <-secondOK:
	case <-time.After(3 * time.Second):
		mu.Lock()
		got := approves
		mu.Unlock()
		t.Fatalf("second authorization on same step was not auto-approved (approves=%d)", got)
	}
}

func TestApplyStreamContextWindowUsageRejectsStaleFramesAfterCompaction(t *testing.T) {
	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(nil, "cid-stale-cw", streamCtx, streamCancel)

	postCompactBreakdown := &types.ContextBreakdown{
		TotalTokens:        78387,
		ModelContextWindow: 512000,
		Categories: []types.ContextBreakdownCategory{
			{Key: "tool_results", Tokens: 46434},
			{Key: "tools", Tokens: 12619},
		},
	}
	s.mu.Lock()
	s.genMetaOffset = 115
	s.genMetaInit = true
	s.contextWindow = types.ContextWindow{
		TotalTokens:        78387,
		ModelContextWindow: 512000,
		Breakdown:          postCompactBreakdown.Clone(),
	}
	s.mu.Unlock()

	var (
		evMu    sync.Mutex
		updates []types.ContextWindow
	)
	s.OnUpdate(func(ev types.Event) {
		if ev.Type == types.EventTypeContextUpdate {
			if cu, ok := ev.Data.(types.ContextUpdate); ok {
				evMu.Lock()
				updates = append(updates, cu.ContextWindow.Clone())
				evMu.Unlock()
			}
		}
	})

	idx110 := flexInt64(110)
	idx112 := flexInt64(112)
	idx114 := flexInt64(114)

	// Delayed pre-compaction frame (508.6k) and intermediate frame (36035) must be dropped.
	s.applyStreamContextWindowUsage(&UpstreamContextWindowUsage{
		EstimatedTokensUsed:    508600,
		MaxContextTokens:       512000,
		GeneratorMetadataIndex: &idx110,
	})
	s.applyStreamContextWindowUsage(&UpstreamContextWindowUsage{
		EstimatedTokensUsed:    36035,
		MaxContextTokens:       512000,
		GeneratorMetadataIndex: &idx112,
	})
	// Proto3 omits integer 0 on the wire; once we have observed generatorMetadataIndex
	// on this stream, an omitted index represents 0 (< 114) and must also be dropped.
	s.applyStreamContextWindowUsage(&UpstreamContextWindowUsage{
		EstimatedTokensUsed: 12000,
		MaxContextTokens:    512000,
	})

	evMu.Lock()
	staleCount := len(updates)
	evMu.Unlock()
	if staleCount != 0 {
		t.Fatalf("expected 0 updates for stale frames, got %d: %#v", staleCount, updates)
	}
	s.mu.Lock()
	gotCW := s.contextWindow.Clone()
	s.mu.Unlock()
	if gotCW.TotalTokens != 78387 || gotCW.Breakdown == nil || gotCW.Breakdown.TotalTokens != 78387 {
		t.Fatalf("post-compaction contextWindow was clobbered by stale frames: %#v", gotCW)
	}

	// Legitimate post-reply increment at the latest consumed entry (114 == 115-1) is accepted
	// and preserves the post-compaction breakdown.
	s.applyStreamContextWindowUsage(&UpstreamContextWindowUsage{
		EstimatedTokensUsed:    82000,
		MaxContextTokens:       512000,
		GeneratorMetadataIndex: &idx114,
	})
	evMu.Lock()
	gotUpdates := append([]types.ContextWindow(nil), updates...)
	evMu.Unlock()
	if len(gotUpdates) != 1 || gotUpdates[0].TotalTokens != 82000 || gotUpdates[0].Breakdown == nil {
		t.Fatalf("expected single post-reply update preserving breakdown, got %#v", gotUpdates)
	}

	// A session on an older LS that never sends generatorMetadataIndex still accepts frames.
	legacy := newStateTestSession(nil, "cid-legacy-cw", streamCtx, streamCancel)
	legacy.mu.Lock()
	legacy.genMetaOffset = 5
	legacy.mu.Unlock()
	legacy.applyStreamContextWindowUsage(&UpstreamContextWindowUsage{
		EstimatedTokensUsed: 42000,
		MaxContextTokens:    512000,
	})
	legacy.mu.Lock()
	legacyTokens := legacy.contextWindow.TotalTokens
	legacy.mu.Unlock()
	if legacyTokens != 42000 {
		t.Fatalf("legacy stream without generatorMetadataIndex got TotalTokens=%d, want 42000", legacyTokens)
	}
}

func TestMergeContextWindowClearsStaleBreakdownOnCompactionWithoutBreakdown(t *testing.T) {
	preCompact := types.ContextWindow{
		TotalTokens:        508600,
		ModelContextWindow: 512000,
		Breakdown: &types.ContextBreakdown{
			TotalTokens:        508600,
			ModelContextWindow: 512000,
			Categories:         []types.ContextBreakdownCategory{{Key: "tool_results", Tokens: 400000}},
		},
	}
	postCompactNoBreakdown := types.ContextWindow{
		TotalTokens:        78387,
		ModelContextWindow: 512000,
	}
	merged := mergeContextWindow(preCompact, postCompactNoBreakdown)
	if merged.TotalTokens != 78387 {
		t.Fatalf("TotalTokens = %d, want 78387", merged.TotalTokens)
	}
	if merged.Breakdown != nil {
		t.Fatalf("expected stale pre-compaction breakdown to be cleared on >20%% drop, got %#v", merged.Breakdown)
	}

	// Normal growth without breakdown preserves existing breakdown.
	normalPrev := types.ContextWindow{
		TotalTokens:        75000,
		ModelContextWindow: 512000,
		Breakdown: &types.ContextBreakdown{
			TotalTokens:        75000,
			ModelContextWindow: 512000,
			Categories:         []types.ContextBreakdownCategory{{Key: "tool_results", Tokens: 45000}},
		},
	}
	grown := mergeContextWindow(normalPrev, types.ContextWindow{TotalTokens: 78000, ModelContextWindow: 512000})
	if grown.TotalTokens != 78000 || grown.Breakdown == nil {
		t.Fatalf("normal growth should preserve breakdown, got %#v", grown)
	}

	// Empty fallback keeps primary intact (e.g. metadata RPC failure).
	kept := mergeContextWindow(normalPrev, types.ContextWindow{})
	if kept.TotalTokens != 75000 || kept.Breakdown == nil {
		t.Fatalf("empty fallback should keep primary, got %#v", kept)
	}
}

func TestTailFetchCoversEarlierParallelNonTerminalWaitingStep(t *testing.T) {
	doneStep := mustParseTrajectoryStep(t, `{"type":"CORTEX_STEP_TYPE_USER_INPUT","status":"CORTEX_STEP_STATUS_DONE"}`)
	runningTool := func(id string) TrajectoryStep {
		return mustParseTrajectoryStep(t, `{
			"type": "CORTEX_STEP_TYPE_RUN_COMMAND",
			"status": "CORTEX_STEP_STATUS_RUNNING",
			"metadata": {"toolCall": {"id": "`+id+`", "name": "run_command"}}
		}`)
	}
	waitingTool1 := mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_RUN_COMMAND",
		"status": "CORTEX_STEP_STATUS_WAITING",
		"metadata": {"toolCall": {"id": "call-p1", "name": "run_command"}},
		"requestedInteraction": {"runCommand": {"commandLine": "echo p1"}}
	}`)

	var (
		mu          sync.Mutex
		stepOffsets []int
		approvedIdx = make(chan int, 2)
		allSteps    = []TrajectoryStep{doneStep, waitingTool1, runningTool("call-p2"), runningTool("call-p3")}
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetAllCascadeTrajectories":
			_, _ = w.Write([]byte(`{"trajectorySummaries":{"cid-parallel":{"status":"CASCADE_RUN_STATUS_RUNNING"}}}`))
		case "GetCascadeTrajectorySteps":
			var req struct {
				StepOffset int `json:"stepOffset"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			stepOffsets = append(stepOffsets, req.StepOffset)
			slice := append([]TrajectoryStep(nil), allSteps[req.StepOffset:]...)
			mu.Unlock()
			payload, _ := json.Marshal(map[string]any{"steps": slice})
			_, _ = w.Write(payload)
		case "HandleCascadeUserInteraction":
			var req struct {
				Interaction struct {
					StepIndex int `json:"stepIndex"`
				} `json:"interaction"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			approvedIdx <- req.Interaction.StepIndex
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-parallel", streamCtx, streamCancel)
	s.mu.Lock()
	s.trajectoryID = "traj-parallel"
	s.lastStatus = "CASCADE_RUN_STATUS_RUNNING"
	s.stepsCache = []TrajectoryStep{doneStep, runningTool("call-p1"), runningTool("call-p2"), runningTool("call-p3")}
	s.mu.Unlock()

	// pollTrajectoryAndState must tail-fetch from earliest non-terminal step 1 (not 3)
	// and auto-approve step 1 entering WAITING.
	s.pollTrajectoryAndState(streamCtx)

	select {
	case idx := <-approvedIdx:
		if idx != 1 {
			t.Fatalf("auto-approved stepIndex = %d, want 1", idx)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("earlier parallel step 1 WAITING was missed by tail fetch")
	}

	// Explicit stream hint naming only step 3 must also clamp down to earliest
	// non-terminal step 1.
	s.syncTrajectoryAndState(streamCtx, 3, "CASCADE_RUN_STATUS_RUNNING")

	mu.Lock()
	gotOffsets := append([]int(nil), stepOffsets...)
	mu.Unlock()
	if len(gotOffsets) < 2 || gotOffsets[0] != 1 || gotOffsets[1] != 1 {
		t.Fatalf("expected both tail fetches to start at stepOffset=1, got %v", gotOffsets)
	}
}

func TestLiveGeneratorMetadataRefreshAvoidsHeuristicJumpAndPreservesTurnUsage(t *testing.T) {
	var (
		mu          sync.Mutex
		metaOffsets []int
		liveUpdated = make(chan types.ContextWindow, 4)
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		if method != "GetCascadeTrajectoryGeneratorMetadata" {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		var req struct {
			GeneratorMetadataOffset int `json:"generatorMetadataOffset"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		metaOffsets = append(metaOffsets, req.GeneratorMetadataOffset)
		mu.Unlock()
		if req.GeneratorMetadataOffset <= 10 {
			_, _ = w.Write([]byte(`{
				"generatorMetadata": [{
					"chatModel": {
						"chatStartMetadata": {
							"contextWindowMetadata": {
								"maxContextTokens": 512000,
								"estimatedTokensUsed": 398000,
								"tokenBreakdown": {
									"totalTokens": 398000,
									"groups": [
										{"name": "System Prompt", "type": "TOKEN_TYPE_SYSTEM_PROMPT", "numTokens": 8000},
										{"name": "Chat Messages", "type": "TOKEN_TYPE_CHAT_MESSAGES", "numTokens": 390000}
									]
								}
							}
						},
						"usage": {
							"inputTokens": 1000,
							"outputTokens": 200
						}
					}
				}]
			}`))
			return
		}
		_, _ = w.Write([]byte(`{"generatorMetadata":[]}`))
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-live-meta", streamCtx, streamCancel)
	s.mu.Lock()
	s.genMetaOffset = 10
	s.liveGenMetaOffset = 10
	s.genMetaInit = true
	s.contextWindow = types.ContextWindow{TotalTokens: 370000, ModelContextWindow: 512000}
	s.mu.Unlock()

	s.OnUpdate(func(ev types.Event) {
		if ev.Type == types.EventTypeContextUpdate {
			if cu, ok := ev.Data.(types.ContextUpdate); ok {
				liveUpdated <- cu.ContextWindow.Clone()
			}
		}
	})

	// Stream pushes an inflated heuristic (430k) for new model call index 10.
	idx10 := flexInt64(10)
	s.applyStreamContextWindowUsage(&UpstreamContextWindowUsage{
		EstimatedTokensUsed:    430000,
		MaxContextTokens:       512000,
		GeneratorMetadataIndex: &idx10,
	})

	select {
	case cw := <-liveUpdated:
		if cw.TotalTokens != 398000 || cw.Breakdown == nil || cw.Breakdown.TotalTokens != 398000 {
			t.Fatalf("expected authoritative 398k with breakdown (no 430k jump), got %#v", cw)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for live generatorMetadata context update")
	}

	// Wait briefly for the live refresh goroutine's deferred cleanup, then send
	// another inflated stream frame for the same call index 10: must NOT trigger
	// another RPC or overwrite 398k with 432k.
	time.Sleep(30 * time.Millisecond)
	s.applyStreamContextWindowUsage(&UpstreamContextWindowUsage{
		EstimatedTokensUsed:    432000,
		MaxContextTokens:       512000,
		GeneratorMetadataIndex: &idx10,
	})
	select {
	case cw := <-liveUpdated:
		t.Fatalf("unexpected heuristic overwrite after live metadata applied: %#v", cw)
	case <-time.After(80 * time.Millisecond):
	}

	// Turn-end consumption must still read from s.genMetaOffset=10 so turn
	// TokenUsage is not undercounted.
	usage, doneCW, _ := s.consumeTurnTokenUsageWithEntries(streamCtx)
	if usage == nil || usage.InputTokens != 1000 || usage.OutputTokens != 200 {
		t.Fatalf("turn TokenUsage undercounted after live refresh: %#v", usage)
	}
	if doneCW.TotalTokens != 398000 || doneCW.Breakdown == nil {
		t.Fatalf("turn-end ContextWindow mismatch: %#v", doneCW)
	}

	mu.Lock()
	gotOffsets := append([]int(nil), metaOffsets...)
	mu.Unlock()
	if len(gotOffsets) != 2 || gotOffsets[0] != 10 || gotOffsets[1] != 10 {
		t.Fatalf("expected exactly 1 live fetch + 1 turn-end fetch at offset 10, got %v", gotOffsets)
	}
}

func TestTailFetchCompletesRunningToIdleWithoutFullTrajectoryAndSkipsZombieGenericSteps(t *testing.T) {
	doneInput := mustParseTrajectoryStep(t, `{"type":"CORTEX_STEP_TYPE_USER_INPUT","status":"CORTEX_STEP_STATUS_DONE"}`)
	zombieGeneric := mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_GENERIC_TOOL_CALL",
		"status": "CORTEX_STEP_STATUS_RUNNING",
		"metadata": {"toolCall": {"id": "call-old-bg", "name": "run_command"}}
	}`)
	doneReply := mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_PLANNER_RESPONSE",
		"status": "CORTEX_STEP_STATUS_DONE",
		"plannerResponse": {"modifiedResponse": "all done"}
	}`)

	var (
		mu          sync.Mutex
		fullCalls   int
		stepOffsets []int
		allSteps    = []TrajectoryStep{doneInput, zombieGeneric, doneInput, doneReply}
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "GetAllCascadeTrajectories":
			_, _ = w.Write([]byte(`{"trajectorySummaries":{"cid-tail-done":{"status":"CASCADE_RUN_STATUS_IDLE"}}}`))
		case "GetCascadeTrajectorySteps":
			var req struct {
				StepOffset int `json:"stepOffset"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			stepOffsets = append(stepOffsets, req.StepOffset)
			slice := append([]TrajectoryStep(nil), allSteps[req.StepOffset:]...)
			mu.Unlock()
			payload, _ := json.Marshal(map[string]any{"steps": slice})
			_, _ = w.Write(payload)
		case "GetCascadeTrajectory":
			mu.Lock()
			fullCalls++
			mu.Unlock()
			http.Error(w, "full trajectory too large", http.StatusInternalServerError)
		case "GetCascadeTrajectoryGeneratorMetadata":
			_, _ = w.Write([]byte(`{"generatorMetadata":[]}`))
		case "ListBackgroundTasks":
			_, _ = w.Write([]byte(`{"tasks":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()
	s := newStateTestSession(NewClient(srv.URL, "tok"), "cid-tail-done", streamCtx, streamCancel)
	waiter := &turnWaiter{
		startSteps:    2,
		startBoundary: 2,
		sawRunning:    true,
		turnGen:       1,
		done:          make(chan error, 1),
	}
	s.mu.Lock()
	s.trajectoryID = "traj-tail-done"
	s.lastStatus = "CASCADE_RUN_STATUS_RUNNING"
	s.lastIdleSteps = 2
	s.turnGen = 1
	s.activeTurn = waiter
	s.stepsCache = []TrajectoryStep{doneInput, zombieGeneric, doneInput}
	s.mu.Unlock()

	// Even when GetCascadeTrajectory fails (e.g. oversized trajectory),
	// RUNNING -> IDLE must complete cleanly via GetCascadeTrajectorySteps and
	// skip the historical zombie GENERIC RUNNING step at index 1 (< idleFloor=2).
	s.pollTrajectoryAndState(streamCtx)

	select {
	case err := <-waiter.done:
		if err != nil {
			t.Fatalf("waiter finished with err=%v, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("active turn hung on RUNNING -> IDLE instead of completing via tail fetch")
	}

	mu.Lock()
	gotFull := fullCalls
	gotOffsets := append([]int(nil), stepOffsets...)
	mu.Unlock()
	if gotFull != 0 {
		t.Fatalf("expected 0 GetCascadeTrajectory calls on warm RUNNING->IDLE, got %d", gotFull)
	}
	if len(gotOffsets) != 1 || gotOffsets[0] != 2 {
		t.Fatalf("expected tail fetch to skip zombie step 1 and start at offset 2, got %v", gotOffsets)
	}
}

func TestCompactCachedTrajectoryStepsPreservesBreakdownAndStripsPayloads(t *testing.T) {
	bigText := strings.Repeat("x", 32*1024)
	userStep := mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_USER_INPUT",
		"status": "CORTEX_STEP_STATUS_DONE",
		"userInput": {"items": [{"text": "Investigate memory footprint in Antigravity session"}]}
	}`)
	viewStep := mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_VIEW_FILE",
		"status": "CORTEX_STEP_STATUS_DONE",
		"metadata": {"toolCall": {"id": "call-view-1", "name": "read_file", "argumentsJson": "{\"Path\":\"D:/mindfs/web/src/App.tsx\",\"StartLine\":10,\"EndLine\":40}"}},
		"viewFile": {"absolutePathUri": "file:///D:/mindfs/web/src/App.tsx", "startLine": 9, "endLine": 40, "content": "`+bigText+`"}
	}`)
	cmdStep := mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_RUN_COMMAND",
		"status": "CORTEX_STEP_STATUS_DONE",
		"metadata": {"toolCall": {"id": "call-cmd-1", "name": "run_command", "argumentsJson": "{\"CommandLine\":\"go test ./...\",\"toolSummary\":\"Run tests\"}"}},
		"runCommand": {"commandLine": "go test ./...", "combinedOutput": {"full": "`+bigText+`"}}
	}`)
	plannerStep := mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_PLANNER_RESPONSE",
		"status": "CORTEX_STEP_STATUS_DONE",
		"plannerResponse": {
			"thinking": "`+bigText+`",
			"toolCalls": [{"id": "call-view-1", "name": "read_file", "argumentsJson": "{\"Path\":\"D:/mindfs/web/src/App.tsx\",\"Blob\":\"`+bigText+`\"}"}]
		}
	}`)
	waitingStep := mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_ASK_QUESTION",
		"status": "CORTEX_STEP_STATUS_WAITING",
		"metadata": {"toolCall": {"id": "call-ask-1", "name": "ask_question"}},
		"requestedInteraction": {"askQuestion": {"questions": [{"question": "Continue?", "options": [{"id": "y", "text": "Yes"}]}]}}
	}`)

	rawSteps := []TrajectoryStep{userStep, plannerStep, viewStep, cmdStep, waitingStep}
	var entries []UpstreamGeneratorMetadata
	if err := json.Unmarshal([]byte(`[{
		"chatModel": {
			"usage": {"model": "gemini-4-neon", "inputTokens": 50000, "outputTokens": 500},
			"chatStartMetadata": {
				"contextWindowMetadata": {
					"estimatedTokensUsed": 50000,
					"maxContextTokens": 512000,
					"tokenBreakdown": {
						"totalTokens": 50000,
						"groups": [{
							"name": "Chat Messages",
							"type": "TOKEN_TYPE_CHAT_MESSAGES",
							"numTokens": 50000,
							"children": [
								{"name": "0_USER_INPUT", "numTokens": 100},
								{"name": "1_PLANNER_RESPONSE", "numTokens": 900},
								{"name": "2_VIEW_FILE", "numTokens": 30000},
								{"name": "3_RUN_COMMAND", "numTokens": 19000}
							]
						}]
					}
				}
			}
		}
	}]`), &entries); err != nil {
		t.Fatalf("unmarshal generator metadata: %v", err)
	}

	_, beforeCW := aggregateGeneratorMetadataUsage(entries, rawSteps)
	compacted := compactCachedTrajectorySteps(append([]TrajectoryStep(nil), rawSteps...), len(rawSteps), len(rawSteps), 0)
	_, afterCW := aggregateGeneratorMetadataUsage(entries, compacted)

	beforeJSON, _ := json.Marshal(beforeCW.Breakdown)
	afterJSON, _ := json.Marshal(afterCW.Breakdown)
	if string(beforeJSON) != string(afterJSON) {
		t.Fatalf("context breakdown changed after compaction:\nbefore: %s\nafter:  %s", beforeJSON, afterJSON)
	}
	if compacted[2].ViewFile != nil || compacted[2].Metadata.ToolCall.ArgumentsJson != "" {
		t.Fatalf("expected ViewFile payload and ArgumentsJson stripped, got %#v", compacted[2])
	}
	if compacted[3].RunCommand != nil || compacted[3].Metadata.ToolCall.ArgumentsJson != "" {
		t.Fatalf("expected RunCommand payload and ArgumentsJson stripped, got %#v", compacted[3])
	}
	if compacted[1].PlannerResponse == nil || len(compacted[1].PlannerResponse.Thinking) != 0 || len(compacted[1].PlannerResponse.ToolCalls[0].ArgumentsJson) > 256 {
		t.Fatalf("expected PlannerResponse thinking and large tool arg blob stripped, got %#v", compacted[1].PlannerResponse)
	}
	if !stepIsWaitingAskQuestion(compacted[4]) {
		t.Fatalf("WAITING step must never be compacted: %#v", compacted[4])
	}
	if stepCallID(compacted[2], 2) != "call-view-1" || extractStepToolName(compacted[2]) != "read_file" {
		t.Fatalf("stepCallID/toolName broken after compaction: id=%q name=%q", stepCallID(compacted[2], 2), extractStepToolName(compacted[2]))
	}
}

func TestCompactionPreservesToolCallTitleAndSkipsSpuriousUpdates(t *testing.T) {
	const attachCommand = `playwright-cli attach --cdp="extension://chrome/Default" --session=read-test`
	runStep := mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_GENERIC_TOOL_CALL",
		"status": "CORTEX_STEP_STATUS_DONE",
		"metadata": {"toolCall": {"id": "call-run-1", "name": "run_command", "argumentsJson": "{\"CommandLine\":\"playwright-cli attach --cdp=\\\"extension://chrome/Default\\\" --session=read-test\",\"toolSummary\":\"Attach to Chrome via Playwright Extension\"}"}},
		"content": "Duration: 15s\nCommand exited with code 0."
	}`)
	readStep := mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_GENERIC_TOOL_CALL",
		"status": "CORTEX_STEP_STATUS_DONE",
		"metadata": {"toolCall": {"id": "call-read-1", "name": "read_file", "argumentsJson": "{\"Path\":\"C:/Users/Vance/AppData/Roaming/authToken.js\"}"}},
		"generic": {"result": {"stepRenderInfo": {"titlePrefix": "Read", "title": "authToken.js", "markdown": "file body"}}}
	}`)
	hiddenStep := mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_GENERIC_TOOL_CALL",
		"status": "CORTEX_STEP_STATUS_DONE",
		"metadata": {"toolCall": {"id": "call-hidden-1", "name": "manage_task", "argumentsJson": "{\"Action\":\"status\"}"}},
		"generic": {"result": {"stepRenderInfo": {"hidden": true}}}
	}`)

	rawSteps := []TrajectoryStep{runStep, readStep, hiddenStep}
	tracker := newStepTracker("sess-compact", 0, subagentAttribution{})
	live := tracker.processSteps("traj-compact", rawSteps)
	liveTitles := map[string]string{}
	for _, ev := range live.Events {
		tc, ok := ev.Data.(types.ToolCall)
		if !ok {
			continue
		}
		liveTitles[tc.CallID] = tc.Title
	}
	if liveTitles["call-run-1"] != "Attach to Chrome via Playwright Extension" {
		t.Fatalf("live run_command title = %q, want toolSummary", liveTitles["call-run-1"])
	}
	if liveTitles["call-read-1"] != "authToken.js" {
		t.Fatalf("live read title = %q, want %q", liveTitles["call-read-1"], "authToken.js")
	}
	if len(liveTitles) != 2 {
		t.Fatalf("expected 2 live tool calls (hidden step skipped), got %#v", liveTitles)
	}

	compacted := compactCachedTrajectorySteps(append([]TrajectoryStep(nil), rawSteps...), 0, 0, 0)
	if compacted[0].Metadata.ToolCall.ArgumentsJson != "" || compacted[0].Content != "" {
		t.Fatalf("expected run_command payload stripped, got %#v", compacted[0])
	}
	if compacted[0].Metadata.ToolSummary != "Attach to Chrome via Playwright Extension" {
		t.Fatalf("breakdown label changed: %q", compacted[0].Metadata.ToolSummary)
	}
	runTC, ok := buildToolCallFromStep(compacted[0], 0)
	if !ok || runTC.Title != "Attach to Chrome via Playwright Extension" {
		t.Fatalf("compacted run_command title = %#v, want toolSummary", runTC)
	}
	readTC, ok := buildToolCallFromStep(compacted[1], 1)
	if !ok || readTC.Title != "authToken.js" {
		t.Fatalf("compacted read title = %#v, want %q", readTC, "authToken.js")
	}
	if _, ok := buildToolCallFromStep(compacted[2], 2); ok {
		t.Fatalf("hidden step must stay hidden after compaction: %#v", compacted[2])
	}

	// Re-processing the compacted cache must not emit updates just because
	// payloads were stripped, and it must not overwrite the cursor's original
	// output/meta signature with stripped values: a later full trajectory
	// refetch restores uncompacted steps and must not re-emit every history
	// card as a ToolUpdate.
	if diff := tracker.processSteps("traj-compact", compacted); len(diff.Events) != 0 {
		t.Fatalf("compaction emitted spurious events: %#v", diff.Events)
	}
	if diff := tracker.processSteps("traj-compact", rawSteps); len(diff.Events) != 0 {
		t.Fatalf("full refetch after compaction re-emitted history updates: %#v", diff.Events)
	}
}

func TestCompactedRunningStepStillEmitsStatusTransitionWithPreservedTitle(t *testing.T) {
	const summary = "Run server tests"
	running := mustParseTrajectoryStep(t, `{
		"type": "CORTEX_STEP_TYPE_GENERIC_TOOL_CALL",
		"status": "CORTEX_STEP_STATUS_RUNNING",
		"metadata": {"toolCall": {"id": "call-bg-1", "name": "run_command", "argumentsJson": "{\"CommandLine\":\"go test ./server/...\",\"toolSummary\":\"Run server tests\"}"}},
		"content": "running output"
	}`)
	compactedRunning := compactCachedTrajectoryStep(running)
	compactedRunning.Status = "CORTEX_STEP_STATUS_DONE"

	tracker := newStepTracker("sess-compact-bg", 0, subagentAttribution{})
	first := tracker.processSteps("traj-bg", []TrajectoryStep{running})
	if len(first.Events) != 1 {
		t.Fatalf("expected initial ToolCall event, got %#v", first.Events)
	}
	done := tracker.processSteps("traj-bg", []TrajectoryStep{compactedRunning})
	if len(done.Events) != 1 {
		t.Fatalf("expected status transition ToolUpdate, got %#v", done.Events)
	}
	tc, ok := done.Events[0].Data.(types.ToolCall)
	if !ok || done.Events[0].Type != types.EventTypeToolUpdate || tc.Status != "completed" || tc.Title != summary {
		t.Fatalf("transition update = %#v, want completed %q", done.Events[0], summary)
	}
}
