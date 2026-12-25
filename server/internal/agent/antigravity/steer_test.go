package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	types "mindfs/server/internal/agent/types"
)

func TestAntigravitySteerMessageUsesNextInvocationWithoutCanceling(t *testing.T) {
	var (
		mu             sync.Mutex
		sendPayloads   []map[string]any
		cancelCalls    int
		parentStatus   = "CASCADE_RUN_STATUS_IDLE"
		parentSteps    []TrajectoryStep
		firstSendSeen  = make(chan struct{})
		secondSendSeen = make(chan struct{})
	)

	userStep1 := mustParseTrajectoryStep(t, `{"type":"CORTEX_STEP_TYPE_USER_INPUT","status":"CORTEX_STEP_STATUS_DONE"}`)
	plannerStep1 := mustParseTrajectoryStep(t, `{"type":"CORTEX_STEP_TYPE_PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_DONE","plannerResponse":{"response":"Working on part 1","thinking":""}}`)
	userStep2 := mustParseTrajectoryStep(t, `{"type":"CORTEX_STEP_TYPE_USER_INPUT","status":"CORTEX_STEP_STATUS_DONE"}`)
	plannerStep2 := mustParseTrajectoryStep(t, `{"type":"CORTEX_STEP_TYPE_PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_DONE","plannerResponse":{"response":"Adjusted for steer","thinking":""}}`)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, lsServicePath)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "SendUserCascadeMessage":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			sendPayloads = append(sendPayloads, body)
			n := len(sendPayloads)
			if n == 1 {
				parentStatus = "CASCADE_RUN_STATUS_RUNNING"
				parentSteps = []TrajectoryStep{userStep1, plannerStep1}
				close(firstSendSeen)
			} else if n == 2 {
				parentStatus = "CASCADE_RUN_STATUS_IDLE"
				parentSteps = []TrajectoryStep{userStep1, plannerStep1, userStep2, plannerStep2}
				close(secondSendSeen)
			}
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		case "CancelCascadeInvocation":
			mu.Lock()
			cancelCalls++
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		case "GetCascadeTrajectory":
			mu.Lock()
			resp := UpstreamTrajectoryResp{}
			resp.Trajectory.CascadeID = "cid-steer"
			resp.Trajectory.TrajectoryID = "traj-steer"
			resp.Trajectory.Steps = append([]TrajectoryStep(nil), parentSteps...)
			resp.Status = parentStatus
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

	client := NewClient(srv.URL, "csrf-test")
	sess := newStateTestSession(client, "cid-steer", streamCtx, streamCancel)
	sess.genMetaInit = true
	// Avoid background SSE stream connecting to httptest in this unit test.
	sess.streamOnce.Do(func() { close(sess.streamDone) })

	var (
		eventsMu sync.Mutex
		chunks   []string
	)
	sess.OnUpdate(func(ev types.Event) {
		if ev.Type == types.EventTypeMessageChunk {
			if chunk, ok := ev.Data.(types.MessageChunk); ok {
				eventsMu.Lock()
				chunks = append(chunks, chunk.Content)
				eventsMu.Unlock()
			}
		}
	})

	if !sess.SupportsSteer() {
		t.Fatal("SupportsSteer() = false, want true")
	}

	turnDone := make(chan error, 1)
	go func() {
		turnDone <- sess.SendMessage(context.Background(), "start task")
	}()

	select {
	case <-firstSendSeen:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for initial SendUserCascadeMessage")
	}
	// Wait for SendMessage to mark waiter.sent=true after SendUserCascadeMessage returns.
	sentDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(sentDeadline) {
		sess.mu.Lock()
		sent := sess.activeTurn != nil && sess.activeTurn.sent
		sess.mu.Unlock()
		if sent {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Sync once so the waiter observes RUNNING before the steer arrives.
	sess.syncTrajectoryAndState(context.Background(), -1, "")

	if err := sess.SteerMessage(context.Background(), "pivot to option B"); err != nil {
		t.Fatalf("SteerMessage returned error: %v", err)
	}

	select {
	case <-secondSendSeen:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for steered SendUserCascadeMessage")
	}

	select {
	case err := <-turnDone:
		if err != nil {
			t.Fatalf("SendMessage returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for SendMessage completion")
	}

	mu.Lock()
	defer mu.Unlock()
	if cancelCalls != 0 {
		t.Fatalf("CancelCascadeInvocation called %d times, want 0", cancelCalls)
	}
	if len(sendPayloads) != 2 {
		t.Fatalf("SendUserCascadeMessage count = %d, want 2", len(sendPayloads))
	}
	if _, hasStrategy := sendPayloads[0]["deliveryStrategy"]; hasStrategy {
		t.Fatalf("initial SendUserCascadeMessage unexpectedly set deliveryStrategy: %#v", sendPayloads[0])
	}
	gotStrategy, ok := sendPayloads[1]["deliveryStrategy"].(float64)
	if !ok || int(gotStrategy) != DeliveryStrategyNextInvocation {
		t.Fatalf("steer deliveryStrategy = %#v, want %d", sendPayloads[1]["deliveryStrategy"], DeliveryStrategyNextInvocation)
	}

	eventsMu.Lock()
	joined := strings.Join(chunks, "\n")
	eventsMu.Unlock()
	if !strings.Contains(joined, "Adjusted for steer") {
		t.Fatalf("assistant chunks %q missing post-steer response", joined)
	}
}

func TestAntigravitySteerMessageReturnsNoActiveTurnWhenIdleOrCanceled(t *testing.T) {
	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()

	client := NewClient("http://127.0.0.1:1", "csrf-test")
	sess := newStateTestSession(client, "cid-idle", streamCtx, streamCancel)

	if err := sess.SteerMessage(context.Background(), "hello"); !errors.Is(err, types.ErrSteerNoActiveTurn) {
		t.Fatalf("idle err = %v, want ErrSteerNoActiveTurn", err)
	}

	sess.mu.Lock()
	sess.activeTurn = &turnWaiter{sent: false, done: make(chan error, 1)}
	sess.mu.Unlock()
	if err := sess.SteerMessage(context.Background(), "before initial send"); !errors.Is(err, types.ErrSteerNoActiveTurn) {
		t.Fatalf("unsent err = %v, want ErrSteerNoActiveTurn", err)
	}

	sess.mu.Lock()
	sess.activeTurn = &turnWaiter{sent: true, canceled: true, done: make(chan error, 1)}
	sess.mu.Unlock()
	if err := sess.SteerMessage(context.Background(), "hello"); !errors.Is(err, types.ErrSteerNoActiveTurn) {
		t.Fatalf("canceled err = %v, want ErrSteerNoActiveTurn", err)
	}
}
