package claude

import (
	"context"
	"errors"
	"sync"
	"testing"

	types "mindfs/server/internal/agent/types"

	claudeagent "github.com/roasbeef/claude-agent-sdk-go"
)

func TestClaudeSupportsSteerCapabilityGating(t *testing.T) {
	s := &session{sessionKey: "claude-cap-test"}

	if s.SupportsSteer() {
		t.Fatal("SupportsSteer() = true before system/init, want false")
	}

	// Old local CLI (2.1.220) without msg_lifecycle_v1.
	s.recordSystemInit(claudeagent.SystemMessage{
		Subtype:           "init",
		ClaudeCodeVersion: "2.1.220",
		Capabilities:      []string{"other_cap"},
	})
	if s.SupportsSteer() {
		t.Fatal("SupportsSteer() = true for 2.1.220 without msg_lifecycle_v1, want false")
	}

	// Version below 2.1.280 should stay unsupported even if capability appears.
	s.recordSystemInit(claudeagent.SystemMessage{
		Subtype:           "init",
		ClaudeCodeVersion: "2.1.220",
		Capabilities:      []string{"msg_lifecycle_v1"},
	})
	if s.SupportsSteer() {
		t.Fatal("SupportsSteer() = true for 2.1.220, want false")
	}

	// New version without msg_lifecycle_v1 must be treated as unsupported.
	s.recordSystemInit(claudeagent.SystemMessage{
		Subtype:           "init",
		ClaudeCodeVersion: "2.1.303",
		Capabilities:      []string{"some_other_cap"},
	})
	if s.SupportsSteer() {
		t.Fatal("SupportsSteer() = true without msg_lifecycle_v1, want false")
	}

	// Modern CLI (>=2.1.280 / 2.1.303) advertising msg_lifecycle_v1.
	s.recordSystemInit(claudeagent.SystemMessage{
		Subtype:           "init",
		ClaudeCodeVersion: "2.1.303",
		Capabilities:      []string{"msg_lifecycle_v1"},
	})
	if !s.SupportsSteer() {
		t.Fatal("SupportsSteer() = false for 2.1.303 with msg_lifecycle_v1, want true")
	}

	// Closed session no longer supports steer.
	_ = s.Close()
	if s.SupportsSteer() {
		t.Fatal("SupportsSteer() = true after Close(), want false")
	}
}

func TestClaudeSteerMessageBypassesSendMuAndUsesPriorityNextOriginHuman(t *testing.T) {
	var (
		mu         sync.Mutex
		gotPrompt  string
		gotOptions claudeagent.StreamSendOptions
		callCount  int
	)
	s := &session{
		sessionKey: "claude-steer-test",
		sendWithOptions: func(_ context.Context, prompt string, opts claudeagent.StreamSendOptions) error {
			mu.Lock()
			callCount++
			gotPrompt = prompt
			gotOptions = opts
			mu.Unlock()
			return nil
		},
	}
	s.recordSystemInit(claudeagent.SystemMessage{
		Subtype:           "init",
		ClaudeCodeVersion: "2.1.303",
		Capabilities:      []string{"msg_lifecycle_v1"},
	})

	// Simulate an active SendMessage holding sendMu and awaiting a turn waiter.
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	waiter := make(chan error, 1)
	s.enqueueTurn(waiter)
	// Before the initial prompt is written to the wire, steer must wait/fallback.
	if err := s.SteerMessage(context.Background(), "too early"); !errors.Is(err, types.ErrSteerNoActiveTurn) {
		t.Fatalf("pre-prompt steer err = %v, want ErrSteerNoActiveTurn", err)
	}
	s.markTurnPromptSent(waiter)

	if err := s.SteerMessage(context.Background(), "also run go vet"); err != nil {
		t.Fatalf("SteerMessage returned error: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if callCount != 1 {
		t.Fatalf("sendWithOptions call count = %d, want 1", callCount)
	}
	if gotPrompt != "also run go vet" {
		t.Fatalf("prompt = %q, want %q", gotPrompt, "also run go vet")
	}
	if gotOptions.Priority == nil || *gotOptions.Priority != claudeagent.UserMessagePriorityNext {
		t.Fatalf("priority = %v, want %q", gotOptions.Priority, claudeagent.UserMessagePriorityNext)
	}
	if gotOptions.Origin == nil || gotOptions.Origin.Kind != claudeagent.MessageOriginKindHuman {
		t.Fatalf("origin = %#v, want human", gotOptions.Origin)
	}
	s.turnMu.Lock()
	turnCount := len(s.turns)
	interrupted := s.turnInterrupted
	s.turnMu.Unlock()
	if turnCount != 1 {
		t.Fatalf("pending turn waiters = %d, want 1 (SteerMessage must not enqueue a waiter)", turnCount)
	}
	if interrupted {
		t.Fatal("turnInterrupted = true, want false (SteerMessage must not interrupt)")
	}
}

func TestClaudeSteerMessageErrorsWhenUnsupportedOrIdle(t *testing.T) {
	s := &session{
		sessionKey: "claude-steer-errors",
		sendWithOptions: func(_ context.Context, _ string, _ claudeagent.StreamSendOptions) error {
			return nil
		},
	}

	// Unsupported when no msg_lifecycle_v1 capability.
	if err := s.SteerMessage(context.Background(), "hi"); !errors.Is(err, types.ErrSteerUnsupported) {
		t.Fatalf("err = %v, want ErrSteerUnsupported", err)
	}

	// Capable, but no active turn.
	s.recordSystemInit(claudeagent.SystemMessage{
		Subtype:           "init",
		ClaudeCodeVersion: "2.1.303",
		Capabilities:      []string{"msg_lifecycle_v1"},
	})
	if err := s.SteerMessage(context.Background(), "hi"); !errors.Is(err, types.ErrSteerNoActiveTurn) {
		t.Fatalf("err = %v, want ErrSteerNoActiveTurn", err)
	}

	// Active out-of-turn continuation allows steer.
	s.setOutOfTurnActive(true)
	if err := s.SteerMessage(context.Background(), "follow up"); err != nil {
		t.Fatalf("SteerMessage during out-of-turn returned error: %v", err)
	}

	// Transport closed maps to ErrSteerNoActiveTurn so callers fall back safely.
	s.sendWithOptions = func(_ context.Context, _ string, _ claudeagent.StreamSendOptions) error {
		return &claudeagent.ErrTransportClosed{}
	}
	if err := s.SteerMessage(context.Background(), "after close"); !errors.Is(err, types.ErrSteerNoActiveTurn) {
		t.Fatalf("closed transport err = %v, want ErrSteerNoActiveTurn", err)
	}

	// handleResultMessage clears outOfTurnActive BEFORE emitting MessageDone.
	var activeDuringDone bool
	s.OnUpdate(func(ev types.Event) {
		if ev.Type == types.EventTypeMessageDone {
			activeDuringDone = s.hasActiveTurn()
		}
	})
	s.setOutOfTurnActive(true)
	s.handleResultMessage(claudeagent.ResultMessage{Result: "done"}, nil)
	if activeDuringDone {
		t.Fatal("hasActiveTurn() was still true when MessageDone was emitted")
	}
}

func TestClaudeEOFFlushesDeltasBeforeClearingOutOfTurnActive(t *testing.T) {
	s := &session{
		sessionKey: "claude-eof-oot-test",
		sendWithOptions: func(_ context.Context, _ string, _ claudeagent.StreamSendOptions) error {
			return nil
		},
	}
	s.recordSystemInit(claudeagent.SystemMessage{
		Subtype:           "init",
		ClaudeCodeVersion: "2.1.303",
		Capabilities:      []string{"msg_lifecycle_v1"},
	})

	var (
		events           []types.EventType
		activeDuringDone bool
	)
	s.OnUpdate(func(ev types.Event) {
		events = append(events, ev.Type)
		if ev.Type == types.EventTypeMessageDone {
			activeDuringDone = s.hasActiveTurn()
		}
	})

	// Simulate an out-of-turn stream with buffered trailing text and thinking
	// deltas that reaches EOF without a ResultMessage.
	s.setOutOfTurnActive(true)
	s.pendingThinking.WriteString("trailing thought")
	s.pendingText.WriteString("trailing answer")

	s.finishConsumeMessagesEOF()

	if activeDuringDone {
		t.Fatal("hasActiveTurn() was still true when EOF MessageDone was emitted")
	}
	if s.isOutOfTurnActive() {
		t.Fatal("outOfTurnActive remained true after EOF flush (stale flag would keep steer open)")
	}
	if s.hasActiveTurn() {
		t.Fatal("hasActiveTurn() = true after EOF, want false")
	}
	if err := s.SteerMessage(context.Background(), "late steer"); !errors.Is(err, types.ErrSteerNoActiveTurn) {
		t.Fatalf("SteerMessage after EOF err = %v, want ErrSteerNoActiveTurn", err)
	}
	if len(events) != 3 || events[0] != types.EventTypeMessageChunk || events[1] != types.EventTypeThoughtChunk || events[2] != types.EventTypeMessageDone {
		t.Fatalf("EOF events = %v, want [message_chunk thought_chunk message_done]", events)
	}
}
