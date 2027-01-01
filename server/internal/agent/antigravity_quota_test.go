package agent

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mindfs/server/internal/agent/acp"
	"mindfs/server/internal/agent/antigravity"
)

const sampleAntigravityUsageJSON = `{
  "conversation_id": "",
  "status": "SUCCESS",
  "response": "Gemini Models\tWeekly Limit Remaining\t99%\t2026-12-27T04:20:33Z\n",
  "command": {
    "name": "usage",
    "data": {
      "description": "Within each group, models share a weekly limit and a 5-hour limit.",
      "groups": [
        {
          "name": "Gemini Models",
          "description": "Models within this group: Gemini Neon, Gemini Carbon",
          "buckets": [
            {
              "id": "gemini-weekly",
              "name": "Weekly Limit Remaining",
              "window": "weekly",
              "remaining_fraction": 0.9894738,
              "reset_time": "2026-12-27T04:20:33Z"
            },
            {
              "id": "gemini-5h",
              "name": "Five Hour Limit Remaining",
              "window": "5h",
              "remaining_fraction": 0.9151248,
              "reset_time": "2026-12-20T08:52:06Z"
            }
          ]
        },
        {
          "name": "Claude and GPT models",
          "description": "Models within this group: Claude Opus 5.5, Claude Sonnet 5.5",
          "buckets": [
            {
              "id": "3p-weekly",
              "name": "Weekly Limit Remaining",
              "window": "weekly",
              "remaining_fraction": 1
            },
            {
              "id": "3p-5h",
              "name": "Five Hour Limit Remaining",
              "window": "5h",
              "remaining_fraction": 1
            }
          ]
        }
      ]
    }
  }
}`

const sampleAntigravityUsageMarkdown = `### Session
- Context: 0 / 1048576 tokens (0%)
- Total tokens: 0

### Quota
- **Gemini Models**
  - Weekly Limit Remaining: 94% (resets 2026-12-27 12:20 CST)
  - Five Hour Limit Remaining: 78% (resets 2026-12-20 16:52 CST)
- **Claude and GPT models**
  - Weekly Limit Remaining: 100%
  - Five Hour Limit Remaining: 100%`

func TestParseAntigravityQuotaOutput(t *testing.T) {
	now := time.Date(2026, 12, 20, 7, 30, 0, 0, time.UTC)
	status, err := parseAntigravityQuotaOutput([]byte("warning line\n"+sampleAntigravityUsageJSON), now)
	if err != nil {
		t.Fatalf("parseAntigravityQuotaOutput returned error: %v", err)
	}
	if !status.Available {
		t.Fatalf("status.Available = false, want true")
	}
	if status.FetchedAt != now.Unix() {
		t.Fatalf("status.FetchedAt = %d, want %d", status.FetchedAt, now.Unix())
	}
	if len(status.Groups) != 2 {
		t.Fatalf("len(status.Groups) = %d, want 2", len(status.Groups))
	}
	gemini := status.Groups[0]
	if gemini.Name != "Gemini Models" || len(gemini.Buckets) != 2 {
		t.Fatalf("unexpected gemini group: %#v", gemini)
	}
	if gemini.Buckets[0].RemainingPercent != 99 || gemini.Buckets[0].Window != "weekly" {
		t.Fatalf("unexpected weekly bucket: %#v", gemini.Buckets[0])
	}
	wantReset, _ := time.Parse(time.RFC3339, "2026-12-27T04:20:33Z")
	if gemini.Buckets[0].ResetsAt != wantReset.Unix() {
		t.Fatalf("weekly ResetsAt = %d, want %d", gemini.Buckets[0].ResetsAt, wantReset.Unix())
	}
	if gemini.Buckets[1].RemainingPercent != 92 || gemini.Buckets[1].Window != "5h" {
		t.Fatalf("unexpected 5h bucket: %#v", gemini.Buckets[1])
	}
}

func TestParseAntigravityUsageMarkdown(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 20, 15, 30, 0, 0, loc)
	status, err := parseAntigravityUsageMarkdown(sampleAntigravityUsageMarkdown, now)
	if err != nil {
		t.Fatalf("parseAntigravityUsageMarkdown returned error: %v", err)
	}
	if !status.Available {
		t.Fatalf("status.Available = false, want true")
	}
	if len(status.Groups) != 2 {
		t.Fatalf("len(status.Groups) = %d, want 2", len(status.Groups))
	}
	gemini := status.Groups[0]
	if gemini.Name != "Gemini Models" || len(gemini.Buckets) != 2 {
		t.Fatalf("unexpected gemini group: %#v", gemini)
	}
	if gemini.Buckets[0].ID != "gemini-weekly" || gemini.Buckets[0].Window != "weekly" || gemini.Buckets[0].RemainingPercent != 94 {
		t.Fatalf("unexpected weekly bucket: %#v", gemini.Buckets[0])
	}
	wantWeekly := time.Date(2026, 12, 27, 12, 20, 0, 0, loc).Unix()
	if gemini.Buckets[0].ResetsAt != wantWeekly {
		t.Fatalf("weekly ResetsAt = %d, want %d", gemini.Buckets[0].ResetsAt, wantWeekly)
	}
	if gemini.Buckets[1].ID != "gemini-5h" || gemini.Buckets[1].Window != "5h" || gemini.Buckets[1].RemainingPercent != 78 {
		t.Fatalf("unexpected 5h bucket: %#v", gemini.Buckets[1])
	}
	claude := status.Groups[1]
	if claude.Name != "Claude and GPT models" || len(claude.Buckets) != 2 {
		t.Fatalf("unexpected claude group: %#v", claude)
	}
	if claude.Buckets[0].ID != "3p-weekly" || claude.Buckets[0].RemainingPercent != 100 || claude.Buckets[0].ResetsAt != 0 {
		t.Fatalf("unexpected claude weekly bucket: %#v", claude.Buckets[0])
	}
}

func TestParseAntigravityQuotaOutputUnavailable(t *testing.T) {
	status, err := parseAntigravityQuotaOutput([]byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[]}}}`), time.Unix(1700000000, 0))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if status.Available {
		t.Fatalf("status.Available = true, want false")
	}
}

func TestPoolAntigravityQuotaPrefersACPUsageOverCLI(t *testing.T) {
	pool := NewPool(Config{
		Agents: []Definition{
			{
				Name:     "antigravity",
				Command:  "agy",
				Protocol: ProtocolACP,
				Args:     []string{"acp"},
			},
		},
	})
	defer pool.CloseAll()

	var acpCalls, cliCalls atomic.Int32
	pool.antigravityQuota.runACPUsage = func(ctx context.Context, opts acp.OpenOptions) (string, bool, error) {
		acpCalls.Add(1)
		return sampleAntigravityUsageMarkdown, true, nil
	}
	pool.antigravityQuota.runCmd = func(ctx context.Context, command string, args []string, env map[string]string) ([]byte, []byte, error) {
		cliCalls.Add(1)
		return []byte(sampleAntigravityUsageJSON), nil, nil
	}

	status, err := pool.AntigravityQuota(context.Background(), "antigravity", false)
	if err != nil {
		t.Fatalf("AntigravityQuota failed: %v", err)
	}
	if !status.Available || len(status.Groups) != 2 || status.Groups[0].Buckets[1].RemainingPercent != 78 {
		t.Fatalf("unexpected status from ACP /usage: %#v", status)
	}
	if acpCalls.Load() != 1 || cliCalls.Load() != 0 {
		t.Fatalf("calls acp=%d cli=%d, want acp=1 cli=0", acpCalls.Load(), cliCalls.Load())
	}
}

func TestPoolAntigravityQuotaCachingAndSingleflight(t *testing.T) {
	pool := NewPool(Config{
		Agents: []Definition{
			{
				Name:     "antigravity",
				Command:  "agy",
				Protocol: ProtocolACP,
				Args:     []string{"acp"},
			},
			{
				Name:     "codex",
				Command:  "codex",
				Protocol: ProtocolCodexSDK,
			},
		},
	})
	defer pool.CloseAll()

	var currentTime time.Time = time.Date(2026, 12, 20, 7, 30, 0, 0, time.UTC)
	var timeMu sync.Mutex
	pool.antigravityQuota.now = func() time.Time {
		timeMu.Lock()
		defer timeMu.Unlock()
		return currentTime
	}

	// Simulate ACP without /usage so the CLI fallback path is exercised.
	pool.antigravityQuota.runACPUsage = func(ctx context.Context, opts acp.OpenOptions) (string, bool, error) {
		return "", false, nil
	}

	var calls atomic.Int32
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	pool.antigravityQuota.runCmd = func(ctx context.Context, command string, args []string, env map[string]string) ([]byte, []byte, error) {
		if command != "agy" || len(args) != 2 || args[0] != "usage" || args[1] != "--json" {
			t.Errorf("unexpected command invocation: %q %v", command, args)
		}
		n := calls.Add(1)
		if n == 1 {
			started <- struct{}{}
			<-release
		}
		return []byte(sampleAntigravityUsageJSON), nil, nil
	}

	// Reject non-antigravity agent.
	if _, err := pool.AntigravityQuota(context.Background(), "codex", false); err == nil {
		t.Fatalf("expected error for non-antigravity agent")
	}

	// Two concurrent callers share one in-flight command execution.
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, err := pool.AntigravityQuota(context.Background(), "antigravity", false)
			if err != nil {
				errs <- err
				return
			}
			if !st.Available || len(st.Groups) != 2 {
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
		t.Fatalf("concurrent AntigravityQuota failed: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("calls after concurrent fetch = %d, want 1", got)
	}

	// Cached hit within TTL does not invoke command again.
	if _, err := pool.AntigravityQuota(context.Background(), "antigravity", false); err != nil {
		t.Fatalf("cached fetch failed: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("calls after cached fetch = %d, want 1", got)
	}

	// Force refresh bypasses cache.
	if _, err := pool.AntigravityQuota(context.Background(), "antigravity", true); err != nil {
		t.Fatalf("forced refresh failed: %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("calls after forced refresh = %d, want 2", got)
	}

	// SetAgentEnv invalidates cache.
	if err := pool.SetAgentEnv("antigravity", map[string]string{"FOO": "bar"}); err != nil {
		t.Fatalf("SetAgentEnv failed: %v", err)
	}
	if _, err := pool.AntigravityQuota(context.Background(), "antigravity", false); err != nil {
		t.Fatalf("fetch after env invalidation failed: %v", err)
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("calls after env invalidation = %d, want 3", got)
	}

	// Advancing past TTL triggers a new fetch.
	timeMu.Lock()
	currentTime = currentTime.Add(antigravityQuotaCacheTTL + time.Second)
	timeMu.Unlock()
	if _, err := pool.AntigravityQuota(context.Background(), "antigravity", false); err != nil {
		t.Fatalf("fetch after TTL expiry failed: %v", err)
	}
	if got := calls.Load(); got != 4 {
		t.Fatalf("calls after TTL expiry = %d, want 4", got)
	}
}

func TestPoolAntigravityQuotaPrefersConnectRPC(t *testing.T) {
	pool := NewPool(Config{
		Agents: []Definition{
			{
				Name:     "antigravity",
				Command:  "agy",
				Protocol: ProtocolAntigravityRPC,
			},
		},
	})
	defer pool.CloseAll()

	var rpcCalls atomic.Int32
	pool.antigravityQuota.runRPCQuota = func(ctx context.Context, opts antigravity.OpenOptions) (antigravity.QuotaStatus, error) {
		rpcCalls.Add(1)
		return antigravity.QuotaStatus{
			Available: true,
			FetchedAt: 1700000000,
			Groups: []antigravity.QuotaGroup{
				{
					Name: "Gemini Models",
					Buckets: []antigravity.QuotaBucket{
						{
							ID:                "gemini-5h",
							Name:              "Five Hour Limit Remaining",
							Window:            "5h",
							RemainingFraction: 0.88,
							RemainingPercent:  88,
						},
					},
				},
			},
		}, nil
	}
	pool.antigravityQuota.runCmd = func(ctx context.Context, command string, args []string, env map[string]string) ([]byte, []byte, error) {
		t.Fatalf("unexpected CLI fallback when ConnectRPC quota succeeded")
		return nil, nil, nil
	}

	status, err := pool.AntigravityQuota(context.Background(), "antigravity", false)
	if err != nil {
		t.Fatalf("AntigravityQuota err: %v", err)
	}
	if !status.Available || len(status.Groups) != 1 || status.Groups[0].Buckets[0].RemainingPercent != 88 {
		t.Fatalf("unexpected quota status: %#v", status)
	}
	if got := rpcCalls.Load(); got != 1 {
		t.Fatalf("rpcCalls = %d, want 1", got)
	}
}

func TestPoolAntigravityQuotaOverduePreservesFetchedAtAndRetriesUntilRollover(t *testing.T) {
	pool := NewPool(Config{
		Agents: []Definition{
			{
				Name:     "antigravity",
				Command:  "agy",
				Protocol: ProtocolAntigravityRPC,
			},
		},
	})
	defer pool.CloseAll()

	baseTime := time.Date(2026, 12, 20, 12, 55, 0, 0, time.UTC)
	resetTime := time.Date(2026, 12, 20, 13, 0, 0, 0, time.UTC)
	nextResetTime := time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC)

	var timeMu sync.Mutex
	currentTime := baseTime
	pool.antigravityQuota.now = func() time.Time {
		timeMu.Lock()
		defer timeMu.Unlock()
		return currentTime
	}
	pool.antigravityQuota.resetGrace = 10 * time.Millisecond
	pool.antigravityQuota.resetRetryInterval = 15 * time.Millisecond
	pool.antigravityQuota.resetRetryMaxAttempts = 10

	type quotaEvent struct {
		agent  string
		status AntigravityQuotaStatus
	}
	events := make(chan quotaEvent, 16)
	pool.AddAntigravityQuotaListener(func(agentName string, status AntigravityQuotaStatus) {
		events <- quotaEvent{agent: agentName, status: status}
	})

	var calls atomic.Int32
	pool.antigravityQuota.runRPCQuota = func(ctx context.Context, opts antigravity.OpenOptions) (antigravity.QuotaStatus, error) {
		n := calls.Add(1)
		timeMu.Lock()
		now := currentTime
		timeMu.Unlock()
		switch {
		case n <= 3:
			// Call 1: initial fetch before reset.
			// Calls 2 & 3: stale pre-rollover snapshots returned after resetTime elapsed.
			return antigravity.QuotaStatus{
				Available: true,
				FetchedAt: now.Unix(),
				Groups: []antigravity.QuotaGroup{
					{
						Name: "Gemini Models",
						Buckets: []antigravity.QuotaBucket{
							{
								ID:                "gemini-5h",
								Name:              "Five Hour Limit Remaining",
								Window:            "5h",
								RemainingFraction: 0.60,
								RemainingPercent:  60,
								ResetTime:         resetTime.Format(time.RFC3339),
								ResetsAt:          resetTime.Unix(),
							},
						},
					},
				},
			}, nil
		default:
			// Call 4+: upstream finally rolled over to 100% and a new 5h window.
			return antigravity.QuotaStatus{
				Available: true,
				FetchedAt: now.Unix(),
				Groups: []antigravity.QuotaGroup{
					{
						Name: "Gemini Models",
						Buckets: []antigravity.QuotaBucket{
							{
								ID:                "gemini-5h",
								Name:              "Five Hour Limit Remaining",
								Window:            "5h",
								RemainingFraction: 1.0,
								RemainingPercent:  100,
								ResetTime:         nextResetTime.Format(time.RFC3339),
								ResetsAt:          nextResetTime.Unix(),
							},
						},
					},
				},
			}, nil
		}
	}

	// 1. Initial fetch before reset -> notifies once with baseTime.
	st1, err := pool.AntigravityQuota(context.Background(), "antigravity", false)
	if err != nil {
		t.Fatalf("initial AntigravityQuota err: %v", err)
	}
	if st1.FetchedAt != baseTime.Unix() || st1.Groups[0].Buckets[0].RemainingPercent != 60 {
		t.Fatalf("unexpected initial status: %#v", st1)
	}
	select {
	case ev := <-events:
		if ev.agent != "antigravity" || ev.status.FetchedAt != baseTime.Unix() || ev.status.Groups[0].Buckets[0].RemainingPercent != 60 {
			t.Fatalf("unexpected initial event: %#v", ev)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for initial quota event")
	}

	// 2. Advance clock past resetTime and trigger a force refresh that hits stale upstream snapshot.
	staleFetchTime := resetTime.Add(10 * time.Second)
	timeMu.Lock()
	currentTime = staleFetchTime
	timeMu.Unlock()

	st2, err := pool.AntigravityQuota(context.Background(), "antigravity", true)
	if err != nil {
		t.Fatalf("stale force refresh err: %v", err)
	}
	// Stale unchanged overdue snapshot MUST preserve previous FetchedAt.
	if st2.FetchedAt != baseTime.Unix() {
		t.Fatalf("stale overdue FetchedAt = %d, want preserved %d", st2.FetchedAt, baseTime.Unix())
	}
	if st2.Groups[0].Buckets[0].RemainingPercent != 60 {
		t.Fatalf("stale overdue percent = %d, want 60", st2.Groups[0].Buckets[0].RemainingPercent)
	}

	// 3. Background retries should keep polling without emitting stale events,
	// then emit a single atomic update once call #4 returns the rolled-over snapshot.
	rolloverTime := resetTime.Add(25 * time.Second)
	timeMu.Lock()
	currentTime = rolloverTime
	timeMu.Unlock()

	select {
	case ev := <-events:
		if ev.status.Groups[0].Buckets[0].RemainingPercent != 100 {
			t.Fatalf("expected rolled-over percent=100, got stale event: %#v", ev)
		}
		if ev.status.Groups[0].Buckets[0].ResetsAt != nextResetTime.Unix() {
			t.Fatalf("expected rolled-over ResetsAt=%d, got %d", nextResetTime.Unix(), ev.status.Groups[0].Buckets[0].ResetsAt)
		}
		if ev.status.FetchedAt != rolloverTime.Unix() {
			t.Fatalf("expected rolled-over FetchedAt=%d, got %d", rolloverTime.Unix(), ev.status.FetchedAt)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for rolled-over quota event (calls=%d)", calls.Load())
	}

	// Cached snapshot should now reflect the rolled-over state.
	cached := pool.CachedAntigravityQuotas()
	got, ok := cached["antigravity"]
	if !ok || got.Groups[0].Buckets[0].RemainingPercent != 100 || got.FetchedAt != rolloverTime.Unix() {
		t.Fatalf("unexpected cached snapshot after rollover: %#v", cached)
	}
}

func TestPoolAntigravityQuotaAutoRefreshesAtScheduledReset(t *testing.T) {
	pool := NewPool(Config{
		Agents: []Definition{
			{
				Name:     "antigravity",
				Command:  "agy",
				Protocol: ProtocolAntigravityRPC,
			},
		},
	})
	defer pool.CloseAll()

	now := time.Now().UTC().Truncate(time.Second)
	// Schedule reset 1s in the future with 0 grace so the real timer fires quickly.
	soonReset := now.Add(time.Second)
	laterReset := now.Add(5 * time.Hour)

	pool.antigravityQuota.resetGrace = 0
	pool.antigravityQuota.resetRetryInterval = 20 * time.Millisecond

	events := make(chan AntigravityQuotaStatus, 8)
	pool.AddAntigravityQuotaListener(func(_ string, status AntigravityQuotaStatus) {
		events <- status
	})

	var calls atomic.Int32
	pool.antigravityQuota.runRPCQuota = func(ctx context.Context, opts antigravity.OpenOptions) (antigravity.QuotaStatus, error) {
		if calls.Add(1) == 1 {
			return antigravity.QuotaStatus{
				Available: true,
				FetchedAt: now.Unix(),
				Groups: []antigravity.QuotaGroup{
					{
						Name: "Gemini Models",
						Buckets: []antigravity.QuotaBucket{
							{
								ID:                "gemini-5h",
								Window:            "5h",
								RemainingFraction: 0.4,
								RemainingPercent:  40,
								ResetsAt:          soonReset.Unix(),
							},
						},
					},
				},
			}, nil
		}
		return antigravity.QuotaStatus{
			Available: true,
			FetchedAt: time.Now().Unix(),
			Groups: []antigravity.QuotaGroup{
				{
					Name: "Gemini Models",
					Buckets: []antigravity.QuotaBucket{
						{
							ID:                "gemini-5h",
							Window:            "5h",
							RemainingFraction: 1.0,
							RemainingPercent:  100,
							ResetsAt:          laterReset.Unix(),
						},
					},
				},
			},
		}, nil
	}

	if _, err := pool.AntigravityQuota(context.Background(), "antigravity", false); err != nil {
		t.Fatalf("initial fetch err: %v", err)
	}
	// Drain initial event.
	select {
	case ev := <-events:
		if ev.Groups[0].Buckets[0].RemainingPercent != 40 {
			t.Fatalf("unexpected initial percent: %d", ev.Groups[0].Buckets[0].RemainingPercent)
		}
	case <-time.After(time.Second):
		t.Fatalf("missing initial event")
	}

	// Scheduled reset timer should automatically trigger and push the 100% snapshot.
	select {
	case ev := <-events:
		if ev.Groups[0].Buckets[0].RemainingPercent != 100 {
			t.Fatalf("unexpected rolled-over percent: %d", ev.Groups[0].Buckets[0].RemainingPercent)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for scheduled auto-refresh (calls=%d)", calls.Load())
	}
}
