package usecase

import (
	"testing"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
)

func TestBlockTimingTrackerThoughtLifecycle(t *testing.T) {
	var tracker blockTimingTracker
	t0 := time.UnixMilli(1_700_000_000_000)

	chunk1 := agenttypes.ThoughtChunk{ID: "thought-1", Content: "step 1"}
	tracker.OnThoughtChunk(&chunk1, t0)
	if chunk1.StartedAt != t0.UnixMilli() {
		t.Fatalf("chunk1.StartedAt = %d, want %d", chunk1.StartedAt, t0.UnixMilli())
	}
	if chunk1.DurationMs != 0 {
		t.Fatalf("chunk1.DurationMs = %d, want 0", chunk1.DurationMs)
	}

	chunk2 := agenttypes.ThoughtChunk{ID: "thought-1", Content: "step 2"}
	tracker.OnThoughtChunk(&chunk2, t0.Add(1500*time.Millisecond))
	if chunk2.StartedAt != t0.UnixMilli() {
		t.Fatalf("chunk2.StartedAt = %d, want %d", chunk2.StartedAt, t0.UnixMilli())
	}
	if chunk2.DurationMs != 1500 {
		t.Fatalf("chunk2.DurationMs = %d, want 1500", chunk2.DurationMs)
	}

	finalDur := tracker.FinishThought(t0.Add(2750 * time.Millisecond))
	if finalDur != 2750 {
		t.Fatalf("FinishThought = %d, want 2750", finalDur)
	}
	if again := tracker.FinishThought(t0.Add(4000 * time.Millisecond)); again != 0 {
		t.Fatalf("second FinishThought = %d, want 0", again)
	}
}

func TestBlockTimingTrackerToolLifecycleAndAskUserExclusion(t *testing.T) {
	var tracker blockTimingTracker
	t0 := time.UnixMilli(1_700_000_010_000)

	// Normal tool: running -> complete computes duration from start.
	start := agenttypes.ToolCall{CallID: "call-1", Kind: agenttypes.ToolKindExecute, Status: "running"}
	tracker.OnToolEvent(&start, t0)
	if start.StartedAt != t0.UnixMilli() || start.DurationMs != 0 {
		t.Fatalf("start = %+v, want startedAt=%d durationMs=0", start, t0.UnixMilli())
	}

	done := agenttypes.ToolCall{CallID: "call-1", Kind: agenttypes.ToolKindExecute, Status: "complete"}
	tracker.OnToolEvent(&done, t0.Add(2345*time.Millisecond))
	if done.StartedAt != t0.UnixMilli() || done.DurationMs != 2345 {
		t.Fatalf("done = %+v, want startedAt=%d durationMs=2345", done, t0.UnixMilli())
	}

	// Repeated terminal update freezes duration at the first terminal measurement.
	doneAgain := agenttypes.ToolCall{CallID: "call-1", Kind: agenttypes.ToolKindExecute, Status: "complete"}
	tracker.OnToolEvent(&doneAgain, t0.Add(9000*time.Millisecond))
	if doneAgain.DurationMs != 2345 {
		t.Fatalf("doneAgain.DurationMs = %d, want frozen 2345", doneAgain.DurationMs)
	}

	// Native durationMs takes precedence over wall-clock diff.
	native := agenttypes.ToolCall{
		CallID:     "call-native",
		Kind:       agenttypes.ToolKindSearch,
		Status:     "complete",
		StartedAt:  t0.Add(-5 * time.Second).UnixMilli(),
		DurationMs: 1850,
	}
	tracker.OnToolEvent(&native, t0)
	if native.DurationMs != 1850 || native.StartedAt != t0.Add(-5*time.Second).UnixMilli() {
		t.Fatalf("native = %+v, want native startedAt and durationMs=1850", native)
	}

	// meta["durationMs"] is picked up when DurationMs is unset.
	metaTimed := agenttypes.ToolCall{
		CallID: "call-meta",
		Kind:   agenttypes.ToolKindOther,
		Status: "complete",
		Meta:   map[string]any{"durationMs": 3200},
	}
	tracker.OnToolEvent(&metaTimed, t0)
	if metaTimed.DurationMs != 3200 {
		t.Fatalf("metaTimed.DurationMs = %d, want 3200", metaTimed.DurationMs)
	}

	// ask_user calls are never timed.
	ask := agenttypes.ToolCall{
		CallID:     "call-ask",
		Kind:       agenttypes.ToolKindAskUser,
		Status:     "complete",
		StartedAt:  t0.UnixMilli(),
		DurationMs: 5000,
	}
	tracker.OnToolEvent(&ask, t0.Add(5*time.Second))
	if ask.StartedAt != 0 || ask.DurationMs != 0 {
		t.Fatalf("ask = %+v, want zero timing fields", ask)
	}
}

func TestMergeBufferedAndSilentToolCallTiming(t *testing.T) {
	base := agenttypes.ToolCall{
		CallID:    "call-merge",
		Kind:      agenttypes.ToolKindExecute,
		Status:    "running",
		StartedAt: 1000,
	}
	next := agenttypes.ToolCall{
		CallID:     "call-merge",
		Kind:       agenttypes.ToolKindExecute,
		Status:     "complete",
		StartedAt:  1200,
		DurationMs: 2500,
	}
	merged := mergeBufferedToolCall(base, next)
	if merged.StartedAt != 1000 || merged.DurationMs != 2500 {
		t.Fatalf("merged = %+v, want startedAt=1000 durationMs=2500", merged)
	}

	existing := agenttypes.ToolCall{
		CallID:    "call-silent",
		Kind:      agenttypes.ToolKindExecute,
		Status:    "running",
		StartedAt: time.Now().Add(-1500 * time.Millisecond).UnixMilli(),
	}
	mergeSilentToolCallUpdate(&existing, agenttypes.ToolCall{
		CallID: "call-silent",
		Status: "complete",
	})
	if existing.DurationMs < 1400 {
		t.Fatalf("silent settled DurationMs = %d, want >= 1400", existing.DurationMs)
	}
}
