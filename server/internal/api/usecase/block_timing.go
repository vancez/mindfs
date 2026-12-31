package usecase

import (
	"encoding/json"
	"strings"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
)

// blockTimingTracker stamps server-side start timestamps and durations onto
// streamed thinking blocks and tool calls. Native values provided by an agent
// backend (e.g. Antigravity step metadata or Codex dynamicToolCall durationMs)
// take precedence when present.
type blockTimingTracker struct {
	thoughtStartedAt time.Time
	toolStartedAt    map[string]time.Time
	toolDurationMs   map[string]int64
}

func (t *blockTimingTracker) OnThoughtChunk(chunk *agenttypes.ThoughtChunk, now time.Time) {
	if t == nil || chunk == nil {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}
	if t.thoughtStartedAt.IsZero() {
		if chunk.StartedAt > 0 {
			t.thoughtStartedAt = time.UnixMilli(chunk.StartedAt)
		} else {
			t.thoughtStartedAt = now
		}
	}
	chunk.StartedAt = t.thoughtStartedAt.UnixMilli()
	if elapsed := now.Sub(t.thoughtStartedAt).Milliseconds(); elapsed > chunk.DurationMs {
		chunk.DurationMs = elapsed
	}
}

func (t *blockTimingTracker) FinishThought(now time.Time) int64 {
	if t == nil || t.thoughtStartedAt.IsZero() {
		return 0
	}
	if now.IsZero() {
		now = time.Now()
	}
	durationMs := now.Sub(t.thoughtStartedAt).Milliseconds()
	t.thoughtStartedAt = time.Time{}
	if durationMs < 0 {
		return 0
	}
	return durationMs
}

func (t *blockTimingTracker) ResetThought() {
	if t == nil {
		return
	}
	t.thoughtStartedAt = time.Time{}
}

func (t *blockTimingTracker) ResetAll() {
	if t == nil {
		return
	}
	t.thoughtStartedAt = time.Time{}
	t.toolStartedAt = nil
	t.toolDurationMs = nil
}

func (t *blockTimingTracker) OnToolEvent(tc *agenttypes.ToolCall, now time.Time) {
	if t == nil || tc == nil {
		return
	}
	if tc.Kind == agenttypes.ToolKindAskUser {
		tc.StartedAt = 0
		tc.DurationMs = 0
		return
	}
	if now.IsZero() {
		now = time.Now()
	}
	callID := strings.TrimSpace(tc.CallID)
	if callID == "" {
		if tc.StartedAt <= 0 {
			tc.StartedAt = now.UnixMilli()
		}
		if isTerminalToolStatus(tc.Status) && tc.DurationMs <= 0 {
			if metaDur := extractMetaDurationMs(tc.Meta); metaDur > 0 {
				tc.DurationMs = metaDur
			}
		}
		return
	}
	if t.toolStartedAt == nil {
		t.toolStartedAt = make(map[string]time.Time)
	}
	startedAt, seen := t.toolStartedAt[callID]
	if !seen {
		if tc.StartedAt > 0 {
			startedAt = time.UnixMilli(tc.StartedAt)
		} else {
			startedAt = now
		}
		t.toolStartedAt[callID] = startedAt
	} else if tc.StartedAt > 0 && tc.StartedAt < startedAt.UnixMilli() {
		startedAt = time.UnixMilli(tc.StartedAt)
		t.toolStartedAt[callID] = startedAt
	}
	tc.StartedAt = startedAt.UnixMilli()

	if !isTerminalToolStatus(tc.Status) {
		return
	}
	if t.toolDurationMs == nil {
		t.toolDurationMs = make(map[string]int64)
	}
	if tc.DurationMs > 0 {
		t.toolDurationMs[callID] = tc.DurationMs
		return
	}
	if metaDur := extractMetaDurationMs(tc.Meta); metaDur > 0 {
		tc.DurationMs = metaDur
		t.toolDurationMs[callID] = metaDur
		return
	}
	if prevDur, ok := t.toolDurationMs[callID]; ok && prevDur > 0 {
		tc.DurationMs = prevDur
		return
	}
	if dur := now.Sub(startedAt).Milliseconds(); dur > 0 {
		tc.DurationMs = dur
		t.toolDurationMs[callID] = dur
	}
}

func extractMetaDurationMs(meta map[string]any) int64 {
	if len(meta) == 0 {
		return 0
	}
	raw, ok := meta["durationMs"]
	if !ok || raw == nil {
		return 0
	}
	switch v := raw.(type) {
	case int:
		if v > 0 {
			return int64(v)
		}
	case int64:
		if v > 0 {
			return v
		}
	case float64:
		if v > 0 {
			return int64(v)
		}
	case json.Number:
		if n, err := v.Int64(); err == nil && n > 0 {
			return n
		}
	}
	return 0
}
