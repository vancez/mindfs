package agent

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mindfs/server/internal/agent/codex"
)

func int64Ptr(v int64) *int64 {
	return &v
}

func TestPoolCodexRateLimitsCachingSingleflightAndConsumeReset(t *testing.T) {
	pool := NewPool(Config{
		Agents: []Definition{
			{
				Name:     "codex",
				Command:  "codex",
				Protocol: ProtocolCodexSDK,
			},
			{
				Name:     "claude",
				Command:  "claude",
				Protocol: ProtocolClaudeSDK,
			},
		},
	})
	defer pool.CloseAll()

	baseTime := time.Date(2026, 12, 20, 7, 30, 0, 0, time.UTC)
	futureReset := baseTime.Add(3 * 24 * time.Hour)

	var timeMu sync.Mutex
	currentTime := baseTime
	pool.codexRateLimits.now = func() time.Time {
		timeMu.Lock()
		defer timeMu.Unlock()
		return currentTime
	}

	var calls atomic.Int32
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	pool.codexRateLimits.runRead = func(ctx context.Context, opts codex.OpenOptions) (codex.RateLimitStatus, error) {
		n := calls.Add(1)
		if n == 1 {
			started <- struct{}{}
			<-release
		}
		return codex.RateLimitStatus{
			UsesChatGPTPlan: true,
			Weekly: &codex.RateLimitWindow{
				UsedPercent: 40,
				ResetsAt:    int64Ptr(futureReset.Unix()),
			},
			ResetCredits: &codex.RateLimitResetCredits{AvailableCount: 2},
		}, nil
	}

	events := make(chan codex.RateLimitStatus, 8)
	pool.AddCodexRateLimitListener(func(_ string, status codex.RateLimitStatus) {
		events <- status
	})

	// Reject non-codex agent.
	if _, err := pool.CodexRateLimits(context.Background(), "claude"); err == nil {
		t.Fatalf("expected error for non-codex agent")
	}

	// Two concurrent callers share one in-flight fetch.
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, err := pool.CodexRateLimits(context.Background(), "codex")
			if err != nil {
				errs <- err
				return
			}
			if !st.UsesChatGPTPlan || st.Weekly == nil || st.Weekly.UsedPercent != 40 {
				errs <- context.DeadlineExceeded
			}
		}()
	}
	<-started
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent CodexRateLimits failed: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("calls after concurrent fetch = %d, want 1", got)
	}
	select {
	case ev := <-events:
		if ev.Weekly == nil || ev.Weekly.UsedPercent != 40 {
			t.Fatalf("unexpected initial event: %#v", ev)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for initial codex rate limit event")
	}

	// Cached hit within TTL does not call upstream again.
	if _, err := pool.CodexRateLimits(context.Background(), "codex"); err != nil {
		t.Fatalf("cached fetch failed: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("calls after cached hit = %d, want 1", got)
	}

	// ConsumeCodexRateLimitReset updates cache and broadcasts to listeners.
	nextReset := futureReset.Add(7 * 24 * time.Hour)
	pool.codexRateLimits.runConsumeReset = func(ctx context.Context, opts codex.OpenOptions, idempotencyKey, creditID string) (codex.ConsumeRateLimitResetResult, error) {
		return codex.ConsumeRateLimitResetResult{
			Outcome: "reset",
			Status: codex.RateLimitStatus{
				UsesChatGPTPlan: true,
				Weekly: &codex.RateLimitWindow{
					UsedPercent: 0,
					ResetsAt:    int64Ptr(nextReset.Unix()),
				},
				ResetCredits: &codex.RateLimitResetCredits{AvailableCount: 1},
			},
		}, nil
	}
	res, err := pool.ConsumeCodexRateLimitReset(context.Background(), "codex", "idem-1", "credit-1")
	if err != nil {
		t.Fatalf("ConsumeCodexRateLimitReset failed: %v", err)
	}
	if res.Outcome != "reset" || res.Status.Weekly == nil || res.Status.Weekly.UsedPercent != 0 {
		t.Fatalf("unexpected consume result: %#v", res)
	}
	select {
	case ev := <-events:
		if ev.Weekly == nil || ev.Weekly.UsedPercent != 0 || ev.ResetCredits.AvailableCount != 1 {
			t.Fatalf("unexpected post-reset event: %#v", ev)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for post-reset event")
	}

	// Advancing past TTL triggers a fresh upstream read.
	timeMu.Lock()
	currentTime = currentTime.Add(codexRateLimitCacheTTL + time.Second)
	timeMu.Unlock()
	if _, err := pool.CodexRateLimits(context.Background(), "codex"); err != nil {
		t.Fatalf("fetch after TTL expiry failed: %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("calls after TTL expiry = %d, want 2", got)
	}
}

func TestPoolCodexRateLimitsOverdueRetriesUntilRollover(t *testing.T) {
	pool := NewPool(Config{
		Agents: []Definition{
			{
				Name:     "codex",
				Command:  "codex",
				Protocol: ProtocolCodexSDK,
			},
		},
	})
	defer pool.CloseAll()

	baseTime := time.Date(2026, 12, 20, 12, 55, 0, 0, time.UTC)
	resetTime := time.Date(2026, 12, 20, 13, 0, 0, 0, time.UTC)
	nextResetTime := resetTime.Add(7 * 24 * time.Hour)

	var timeMu sync.Mutex
	currentTime := baseTime
	pool.codexRateLimits.now = func() time.Time {
		timeMu.Lock()
		defer timeMu.Unlock()
		return currentTime
	}
	pool.codexRateLimits.resetGrace = 10 * time.Millisecond
	pool.codexRateLimits.resetRetryInterval = 15 * time.Millisecond
	pool.codexRateLimits.resetRetryMaxAttempts = 10

	events := make(chan codex.RateLimitStatus, 16)
	pool.AddCodexRateLimitListener(func(_ string, status codex.RateLimitStatus) {
		events <- status
	})

	var calls atomic.Int32
	pool.codexRateLimits.runRead = func(ctx context.Context, opts codex.OpenOptions) (codex.RateLimitStatus, error) {
		if calls.Add(1) <= 3 {
			return codex.RateLimitStatus{
				UsesChatGPTPlan: true,
				Weekly: &codex.RateLimitWindow{
					UsedPercent: 80,
					ResetsAt:    int64Ptr(resetTime.Unix()),
				},
			}, nil
		}
		return codex.RateLimitStatus{
			UsesChatGPTPlan: true,
			Weekly: &codex.RateLimitWindow{
				UsedPercent: 0,
				ResetsAt:    int64Ptr(nextResetTime.Unix()),
			},
		}, nil
	}

	if _, err := pool.CodexRateLimits(context.Background(), "codex"); err != nil {
		t.Fatalf("initial fetch err: %v", err)
	}
	select {
	case ev := <-events:
		if ev.Weekly == nil || ev.Weekly.UsedPercent != 80 {
			t.Fatalf("unexpected initial event: %#v", ev)
		}
	case <-time.After(time.Second):
		t.Fatalf("missing initial event")
	}

	// Move past resetTime and trigger refresh that hits stale snapshots first,
	// then retries automatically until upstream rolls over to 0% used.
	timeMu.Lock()
	currentTime = resetTime.Add(10 * time.Second)
	timeMu.Unlock()

	if _, err := pool.codexRateLimitsFetch(context.Background(), "codex", true); err != nil {
		t.Fatalf("stale force refresh err: %v", err)
	}

	select {
	case ev := <-events:
		if ev.Weekly == nil || ev.Weekly.UsedPercent != 0 || ev.Weekly.ResetsAt == nil || *ev.Weekly.ResetsAt != nextResetTime.Unix() {
			t.Fatalf("expected rolled-over event, got %#v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for rolled-over codex event (calls=%d)", calls.Load())
	}
}

func TestPoolCodexRateLimitsAutoRefreshesAtScheduledReset(t *testing.T) {
	pool := NewPool(Config{
		Agents: []Definition{
			{
				Name:     "codex",
				Command:  "codex",
				Protocol: ProtocolCodexSDK,
			},
		},
	})
	defer pool.CloseAll()

	now := time.Now().UTC().Truncate(time.Second)
	soonReset := now.Add(time.Second)
	laterReset := now.Add(7 * 24 * time.Hour)

	pool.codexRateLimits.resetGrace = 0
	pool.codexRateLimits.resetRetryInterval = 20 * time.Millisecond

	events := make(chan codex.RateLimitStatus, 8)
	pool.AddCodexRateLimitListener(func(_ string, status codex.RateLimitStatus) {
		events <- status
	})

	var calls atomic.Int32
	pool.codexRateLimits.runRead = func(ctx context.Context, opts codex.OpenOptions) (codex.RateLimitStatus, error) {
		if calls.Add(1) == 1 {
			return codex.RateLimitStatus{
				UsesChatGPTPlan: true,
				Weekly: &codex.RateLimitWindow{
					UsedPercent: 65,
					ResetsAt:    int64Ptr(soonReset.Unix()),
				},
			}, nil
		}
		return codex.RateLimitStatus{
			UsesChatGPTPlan: true,
			Weekly: &codex.RateLimitWindow{
				UsedPercent: 0,
				ResetsAt:    int64Ptr(laterReset.Unix()),
			},
		}, nil
	}

	if _, err := pool.CodexRateLimits(context.Background(), "codex"); err != nil {
		t.Fatalf("initial fetch err: %v", err)
	}
	select {
	case ev := <-events:
		if ev.Weekly == nil || ev.Weekly.UsedPercent != 65 {
			t.Fatalf("unexpected initial event: %#v", ev)
		}
	case <-time.After(time.Second):
		t.Fatalf("missing initial event")
	}

	select {
	case ev := <-events:
		if ev.Weekly == nil || ev.Weekly.UsedPercent != 0 {
			t.Fatalf("unexpected rolled-over event: %#v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for scheduled auto-refresh (calls=%d)", calls.Load())
	}
}
