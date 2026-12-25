package codex

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	types "mindfs/server/internal/agent/types"

	codexsdk "github.com/fanwenlin/codex-go-sdk/codex"
)

func TestCodexSteerMessageAndFallbackErrors(t *testing.T) {
	var gotContent string
	s := &session{
		sessionKey: "codex-steer-test",
		steerFn: func(_ context.Context, content string) error {
			gotContent = content
			return nil
		},
	}

	if !s.SupportsSteer() {
		t.Fatal("SupportsSteer() = false, want true")
	}
	if err := s.SteerMessage(context.Background(), "switch to table-driven tests"); err != nil {
		t.Fatalf("SteerMessage returned error: %v", err)
	}
	if gotContent != "switch to table-driven tests" {
		t.Fatalf("content = %q, want %q", gotContent, "switch to table-driven tests")
	}

	// SDK ErrNoActiveTurn maps to types.ErrSteerNoActiveTurn.
	s.steerFn = func(_ context.Context, _ string) error {
		return fmt.Errorf("turn/steer: %w", codexsdk.ErrNoActiveTurn)
	}
	if err := s.SteerMessage(context.Background(), "late"); !errors.Is(err, types.ErrSteerNoActiveTurn) {
		t.Fatalf("err = %v, want ErrSteerNoActiveTurn", err)
	}

	// Raw JSON-RPC -32600 error also maps to types.ErrSteerNoActiveTurn.
	s.steerFn = func(_ context.Context, _ string) error {
		return &codexsdk.RPCError{Code: -32600, Message: "no active turn to steer"}
	}
	if err := s.SteerMessage(context.Background(), "late rpc"); !errors.Is(err, types.ErrSteerNoActiveTurn) {
		t.Fatalf("err = %v, want ErrSteerNoActiveTurn for -32600", err)
	}

	// JSON-RPC -32601 (method not found) maps to types.ErrSteerUnsupported.
	s.steerFn = func(_ context.Context, _ string) error {
		return &codexsdk.RPCError{Code: -32601, Message: "Method not found"}
	}
	if err := s.SteerMessage(context.Background(), "old server"); !errors.Is(err, types.ErrSteerUnsupported) {
		t.Fatalf("err = %v, want ErrSteerUnsupported for -32601", err)
	}

	// Closed app-server RPCError maps to types.ErrSteerNoActiveTurn.
	s.steerFn = func(_ context.Context, _ string) error {
		return &codexsdk.RPCError{Message: "app server exec is closed"}
	}
	if err := s.SteerMessage(context.Background(), "closed server"); !errors.Is(err, types.ErrSteerNoActiveTurn) {
		t.Fatalf("err = %v, want ErrSteerNoActiveTurn for closed rpc error", err)
	}

	// Non-fallback error propagates as-is.
	wantErr := errors.New("transport broken")
	s.steerFn = func(_ context.Context, _ string) error {
		return wantErr
	}
	if err := s.SteerMessage(context.Background(), "boom"); !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want %v", err, wantErr)
	}

	// Uninitialized session reports unsupported.
	empty := &session{sessionKey: "empty"}
	if empty.SupportsSteer() {
		t.Fatal("empty.SupportsSteer() = true, want false")
	}
	if err := empty.SteerMessage(context.Background(), "hi"); !errors.Is(err, types.ErrSteerUnsupported) {
		t.Fatalf("empty err = %v, want ErrSteerUnsupported", err)
	}
}

func TestCodexSupportsSteerConcurrentThreadSwapIsRaceFree(t *testing.T) {
	s := &session{sessionKey: "codex-race-test"}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			s.mu.Lock()
			if i%2 == 0 {
				s.steerFn = func(context.Context, string) error { return nil }
			} else {
				s.steerFn = nil
			}
			s.mu.Unlock()
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			_ = s.SupportsSteer()
		}
	}()
	wg.Wait()
}
