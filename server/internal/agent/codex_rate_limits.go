package agent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"mindfs/server/internal/agent/codex"
)

const (
	codexRateLimitCacheTTL             = 45 * time.Second
	codexRateLimitTimeout              = 25 * time.Second
	codexRateLimitResetGrace           = 5 * time.Second
	codexRateLimitResetRetryInterval   = 5 * time.Second
	codexRateLimitResetRetryMaxAttempt = 36
)

// CodexRateLimitListener receives updated Codex rate-limit snapshots.
type CodexRateLimitListener func(agentName string, status codex.RateLimitStatus)

type codexRateLimitCacheEntry struct {
	agentName string
	status    codex.RateLimitStatus
	fetchedAt time.Time
}

type codexRateLimitOverdueState struct {
	boundary int64
	attempts int
}

type codexRateLimitCall struct {
	done   chan struct{}
	status codex.RateLimitStatus
	err    error
}

type codexRateLimitStore struct {
	mu                    sync.Mutex
	cache                 map[string]codexRateLimitCacheEntry
	inFlight              map[string]*codexRateLimitCall
	timers                map[string]*time.Timer
	overdue               map[string]*codexRateLimitOverdueState
	generation            map[string]uint64
	globalGeneration      uint64
	listeners             []CodexRateLimitListener
	now                   func() time.Time
	resetGrace            time.Duration
	resetRetryInterval    time.Duration
	resetRetryMaxAttempts int
	runRead               func(ctx context.Context, opts codex.OpenOptions) (codex.RateLimitStatus, error)
	runConsumeReset       func(ctx context.Context, opts codex.OpenOptions, idempotencyKey, creditID string) (codex.ConsumeRateLimitResetResult, error)
}

func newCodexRateLimitStore() *codexRateLimitStore {
	return &codexRateLimitStore{
		cache:                 make(map[string]codexRateLimitCacheEntry),
		inFlight:              make(map[string]*codexRateLimitCall),
		timers:                make(map[string]*time.Timer),
		overdue:               make(map[string]*codexRateLimitOverdueState),
		generation:            make(map[string]uint64),
		now:                   time.Now,
		resetGrace:            codexRateLimitResetGrace,
		resetRetryInterval:    codexRateLimitResetRetryInterval,
		resetRetryMaxAttempts: codexRateLimitResetRetryMaxAttempt,
	}
}

func (s *codexRateLimitStore) invalidate(agentName string) {
	if s == nil {
		return
	}
	key := strings.ToLower(strings.TrimSpace(agentName))
	s.mu.Lock()
	defer s.mu.Unlock()
	if key == "" {
		s.globalGeneration++
		clear(s.cache)
		clear(s.overdue)
		clear(s.generation)
		for k, timer := range s.timers {
			if timer != nil {
				timer.Stop()
			}
			delete(s.timers, k)
		}
		return
	}
	s.generation[key]++
	delete(s.cache, key)
	delete(s.overdue, key)
	if timer := s.timers[key]; timer != nil {
		timer.Stop()
	}
	delete(s.timers, key)
}

func (s *codexRateLimitStore) stopTimerLocked(key string) {
	if timer := s.timers[key]; timer != nil {
		timer.Stop()
	}
	delete(s.timers, key)
}

func (s *codexRateLimitStore) scheduleTimerLocked(key string, delay time.Duration, fn func()) {
	s.stopTimerLocked(key)
	if delay < time.Millisecond {
		delay = time.Millisecond
	}
	s.timers[key] = time.AfterFunc(delay, fn)
}

// AddCodexRateLimitListener registers a callback invoked whenever a Codex
// rate-limit snapshot updates.
func (p *Pool) AddCodexRateLimitListener(fn CodexRateLimitListener) {
	if p == nil || p.codexRateLimits == nil || fn == nil {
		return
	}
	store := p.codexRateLimits
	store.mu.Lock()
	store.listeners = append(store.listeners, fn)
	store.mu.Unlock()
}

// CachedCodexRateLimits returns a copy of all currently cached Codex
// rate-limit snapshots keyed by agent name.
func (p *Pool) CachedCodexRateLimits() map[string]codex.RateLimitStatus {
	if p == nil || p.codexRateLimits == nil {
		return nil
	}
	store := p.codexRateLimits
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.cache) == 0 {
		return nil
	}
	out := make(map[string]codex.RateLimitStatus, len(store.cache))
	for key, entry := range store.cache {
		name := strings.TrimSpace(entry.agentName)
		if name == "" {
			name = key
		}
		out[name] = cloneCodexRateLimitStatus(entry.status)
	}
	return out
}

// RefreshCodexRateLimitsAsync triggers a non-blocking rate-limit refresh for a
// Codex agent. When requireActive is true, it only runs if the Codex runtime is
// already active or a cached snapshot exists.
func (p *Pool) RefreshCodexRateLimitsAsync(agentName string, requireActive bool) {
	if p == nil || p.codexRateLimits == nil {
		return
	}
	agentName = strings.TrimSpace(agentName)
	if agentName == "" {
		return
	}
	if _, err := p.codexRuntimeOptions(agentName); err != nil {
		return
	}
	key := strings.ToLower(agentName)
	store := p.codexRateLimits
	if requireActive {
		store.mu.Lock()
		_, hasCached := store.cache[key]
		store.mu.Unlock()
		if !hasCached && !p.hasActiveCodexRuntime(agentName) {
			return
		}
	}
	parentCtx := p.Context()
	if parentCtx.Err() != nil {
		return
	}
	go func() {
		_, _ = p.codexRateLimitsFetch(parentCtx, agentName, true)
	}()
}

func (p *Pool) hasActiveCodexRuntime(agentName string) bool {
	if p == nil {
		return false
	}
	if store := p.codexRateLimits; store != nil {
		store.mu.Lock()
		hasHook := store.runRead != nil
		store.mu.Unlock()
		if hasHook {
			return true
		}
	}
	return p.codex != nil && p.codex.HasClient(agentName)
}

func (p *Pool) runScheduledCodexRateLimitRefresh(key, agentName string, expectedGlobalGen, expectedKeyGen uint64) {
	if p == nil || p.codexRateLimits == nil {
		return
	}
	parentCtx := p.Context()
	if parentCtx.Err() != nil {
		return
	}
	store := p.codexRateLimits
	store.mu.Lock()
	if store.globalGeneration != expectedGlobalGen || store.generation[key] != expectedKeyGen {
		store.mu.Unlock()
		return
	}
	if _, ok := store.cache[key]; !ok {
		store.mu.Unlock()
		return
	}
	store.mu.Unlock()

	if _, err := p.codexRuntimeOptions(agentName); err != nil {
		return
	}
	if !p.hasActiveCodexRuntime(agentName) {
		return
	}
	_, _ = p.codexRateLimitsFetch(parentCtx, agentName, true)
}

func (p *Pool) CodexRateLimits(ctx context.Context, agentName string) (codex.RateLimitStatus, error) {
	return p.codexRateLimitsFetch(ctx, agentName, false)
}

func (p *Pool) codexRateLimitsFetch(ctx context.Context, agentName string, forceRefresh bool) (codex.RateLimitStatus, error) {
	if p == nil {
		return codex.RateLimitStatus{}, errors.New("agent pool not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	agentName = strings.TrimSpace(agentName)
	if agentName == "" {
		agentName = "codex"
	}

	opts, err := p.codexRuntimeOptions(agentName)
	if err != nil {
		return codex.RateLimitStatus{}, err
	}

	store := p.codexRateLimits
	if store == nil {
		return codex.RateLimitStatus{}, errors.New("codex rate limit store not initialized")
	}

	key := strings.ToLower(agentName)
	nowFn := store.now
	if nowFn == nil {
		nowFn = time.Now
	}

	store.mu.Lock()
	if !forceRefresh {
		if entry, ok := store.cache[key]; ok && nowFn().Sub(entry.fetchedAt) < codexRateLimitCacheTTL {
			status := cloneCodexRateLimitStatus(entry.status)
			store.mu.Unlock()
			return status, nil
		}
	}

	call, existing := store.inFlight[key]
	if !existing {
		call = &codexRateLimitCall{done: make(chan struct{})}
		store.inFlight[key] = call
		globalGen := store.globalGeneration
		keyGen := store.generation[key]
		readFn := store.runRead
		if readFn == nil && p.codex != nil {
			readFn = p.codex.ReadRateLimits
		}
		parentCtx := p.Context()
		go func() {
			runCtx, cancel := context.WithTimeout(parentCtx, codexRateLimitTimeout)
			defer cancel()

			var status codex.RateLimitStatus
			var fetchErr error
			if readFn == nil {
				fetchErr = errors.New("codex runtime not initialized")
			} else {
				status, fetchErr = readFn(runCtx, opts)
			}
			fetchNow := nowFn()

			var listeners []CodexRateLimitListener
			var notifyStatus codex.RateLimitStatus
			shouldNotify := false

			store.mu.Lock()
			staleGeneration := store.globalGeneration != globalGen || store.generation[key] != keyGen || parentCtx.Err() != nil
			if fetchErr == nil {
				if !staleGeneration {
					listeners, notifyStatus, shouldNotify = p.recordCodexRateLimitLocked(store, key, agentName, status, fetchNow, globalGen, keyGen)
				}
			} else if !staleGeneration {
				p.rescheduleCodexOverdueOnErrorLocked(store, key, agentName, globalGen, keyGen)
			}

			call.status = status
			call.err = fetchErr
			if store.inFlight[key] == call {
				delete(store.inFlight, key)
			}
			close(call.done)
			store.mu.Unlock()

			if shouldNotify {
				for _, fn := range listeners {
					fn(agentName, cloneCodexRateLimitStatus(notifyStatus))
				}
			}
		}()
	}
	store.mu.Unlock()

	select {
	case <-ctx.Done():
		return codex.RateLimitStatus{}, ctx.Err()
	case <-call.done:
		return cloneCodexRateLimitStatus(call.status), call.err
	}
}

func (p *Pool) ConsumeCodexRateLimitReset(ctx context.Context, agentName, idempotencyKey, creditID string) (codex.ConsumeRateLimitResetResult, error) {
	if p == nil {
		return codex.ConsumeRateLimitResetResult{}, errors.New("agent pool not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	agentName = strings.TrimSpace(agentName)
	if agentName == "" {
		agentName = "codex"
	}
	opts, err := p.codexRuntimeOptions(agentName)
	if err != nil {
		return codex.ConsumeRateLimitResetResult{}, err
	}

	store := p.codexRateLimits
	var consumeFn func(ctx context.Context, opts codex.OpenOptions, idempotencyKey, creditID string) (codex.ConsumeRateLimitResetResult, error)
	if store != nil {
		store.mu.Lock()
		consumeFn = store.runConsumeReset
		store.mu.Unlock()
	}
	if consumeFn == nil && p.codex != nil {
		consumeFn = p.codex.ConsumeRateLimitReset
	}
	if consumeFn == nil {
		return codex.ConsumeRateLimitResetResult{}, errors.New("codex runtime not initialized")
	}

	result, err := consumeFn(ctx, opts, idempotencyKey, creditID)
	if err != nil {
		return codex.ConsumeRateLimitResetResult{}, err
	}

	if store != nil {
		key := strings.ToLower(agentName)
		nowFn := store.now
		if nowFn == nil {
			nowFn = time.Now
		}
		now := nowFn()
		store.mu.Lock()
		listeners, notifyStatus, shouldNotify := p.recordCodexRateLimitLocked(store, key, agentName, result.Status, now, store.globalGeneration, store.generation[key])
		store.mu.Unlock()
		if shouldNotify {
			for _, fn := range listeners {
				fn(agentName, cloneCodexRateLimitStatus(notifyStatus))
			}
		}
	}
	return result, nil
}

func (p *Pool) recordCodexRateLimitLocked(
	store *codexRateLimitStore,
	key, agentName string,
	status codex.RateLimitStatus,
	now time.Time,
	globalGen, keyGen uint64,
) ([]CodexRateLimitListener, codex.RateLimitStatus, bool) {
	prevEntry, hasPrev := store.cache[key]
	overdueAt := overdueCodexResetAt(status, now)
	isUnchangedOverdue := overdueAt > 0 && hasPrev && codexRateLimitDataEqual(prevEntry.status, status)

	var listeners []CodexRateLimitListener
	var notifyStatus codex.RateLimitStatus
	shouldNotify := false
	if !isUnchangedOverdue && (!hasPrev || !codexRateLimitDataEqual(prevEntry.status, status)) {
		shouldNotify = true
		notifyStatus = cloneCodexRateLimitStatus(status)
		if len(store.listeners) > 0 {
			listeners = append([]CodexRateLimitListener(nil), store.listeners...)
		}
	}

	store.cache[key] = codexRateLimitCacheEntry{
		agentName: agentName,
		status:    cloneCodexRateLimitStatus(status),
		fetchedAt: now,
	}
	p.scheduleCodexRateLimitRefreshLocked(store, key, agentName, status, now, overdueAt, isUnchangedOverdue, globalGen, keyGen)
	return listeners, notifyStatus, shouldNotify
}

func (p *Pool) scheduleCodexRateLimitRefreshLocked(
	store *codexRateLimitStore,
	key, agentName string,
	status codex.RateLimitStatus,
	now time.Time,
	overdueAt int64,
	countAttempt bool,
	globalGen, keyGen uint64,
) {
	if !status.UsesChatGPTPlan {
		delete(store.overdue, key)
		store.stopTimerLocked(key)
		return
	}
	retryInterval := store.resetRetryInterval
	if retryInterval <= 0 {
		retryInterval = codexRateLimitResetRetryInterval
	}
	maxAttempts := store.resetRetryMaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = codexRateLimitResetRetryMaxAttempt
	}
	if overdueAt > 0 {
		state := store.overdue[key]
		if state == nil || state.boundary != overdueAt {
			state = &codexRateLimitOverdueState{boundary: overdueAt}
			store.overdue[key] = state
		}
		if countAttempt {
			state.attempts++
		}
		if state.attempts >= maxAttempts {
			store.stopTimerLocked(key)
			return
		}
		store.scheduleTimerLocked(key, retryInterval, func() {
			p.runScheduledCodexRateLimitRefresh(key, agentName, globalGen, keyGen)
		})
		return
	}

	delete(store.overdue, key)
	nextFuture := futureCodexResetAt(status, now)
	if nextFuture <= 0 {
		store.stopTimerLocked(key)
		return
	}
	grace := store.resetGrace
	if grace < 0 {
		grace = 0
	}
	delay := time.Unix(nextFuture, 0).Add(grace).Sub(now)
	store.scheduleTimerLocked(key, delay, func() {
		p.runScheduledCodexRateLimitRefresh(key, agentName, globalGen, keyGen)
	})
}

func (p *Pool) rescheduleCodexOverdueOnErrorLocked(
	store *codexRateLimitStore,
	key, agentName string,
	globalGen, keyGen uint64,
) {
	state := store.overdue[key]
	if state == nil {
		return
	}
	retryInterval := store.resetRetryInterval
	if retryInterval <= 0 {
		retryInterval = codexRateLimitResetRetryInterval
	}
	maxAttempts := store.resetRetryMaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = codexRateLimitResetRetryMaxAttempt
	}
	state.attempts++
	if state.attempts >= maxAttempts {
		store.stopTimerLocked(key)
		return
	}
	store.scheduleTimerLocked(key, retryInterval, func() {
		p.runScheduledCodexRateLimitRefresh(key, agentName, globalGen, keyGen)
	})
}

func overdueCodexResetAt(status codex.RateLimitStatus, now time.Time) int64 {
	if !status.UsesChatGPTPlan || status.Weekly == nil || status.Weekly.ResetsAt == nil {
		return 0
	}
	ts := *status.Weekly.ResetsAt
	if ts <= 0 || ts > now.Unix() {
		return 0
	}
	return ts
}

func futureCodexResetAt(status codex.RateLimitStatus, now time.Time) int64 {
	if !status.UsesChatGPTPlan || status.Weekly == nil || status.Weekly.ResetsAt == nil {
		return 0
	}
	ts := *status.Weekly.ResetsAt
	if ts <= now.Unix() {
		return 0
	}
	return ts
}

func codexRateLimitDataEqual(a, b codex.RateLimitStatus) bool {
	if a.UsesChatGPTPlan != b.UsesChatGPTPlan {
		return false
	}
	if (a.Weekly == nil) != (b.Weekly == nil) {
		return false
	}
	if a.Weekly != nil {
		if a.Weekly.UsedPercent != b.Weekly.UsedPercent ||
			!int64PtrEqual(a.Weekly.WindowDurationMins, b.Weekly.WindowDurationMins) ||
			!int64PtrEqual(a.Weekly.ResetsAt, b.Weekly.ResetsAt) {
			return false
		}
	}
	if (a.ResetCredits == nil) != (b.ResetCredits == nil) {
		return false
	}
	if a.ResetCredits != nil {
		if a.ResetCredits.AvailableCount != b.ResetCredits.AvailableCount ||
			len(a.ResetCredits.Credits) != len(b.ResetCredits.Credits) {
			return false
		}
		for i := range a.ResetCredits.Credits {
			ca, cb := a.ResetCredits.Credits[i], b.ResetCredits.Credits[i]
			if ca.ID != cb.ID ||
				ca.ResetType != cb.ResetType ||
				ca.Status != cb.Status ||
				ca.GrantedAt != cb.GrantedAt ||
				!int64PtrEqual(ca.ExpiresAt, cb.ExpiresAt) ||
				ca.Title != cb.Title ||
				ca.Description != cb.Description {
				return false
			}
		}
	}
	return true
}

func int64PtrEqual(a, b *int64) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func cloneCodexRateLimitStatus(in codex.RateLimitStatus) codex.RateLimitStatus {
	out := codex.RateLimitStatus{
		UsesChatGPTPlan: in.UsesChatGPTPlan,
	}
	if in.Weekly != nil {
		w := *in.Weekly
		if w.WindowDurationMins != nil {
			v := *w.WindowDurationMins
			w.WindowDurationMins = &v
		}
		if w.ResetsAt != nil {
			v := *w.ResetsAt
			w.ResetsAt = &v
		}
		out.Weekly = &w
	}
	if in.ResetCredits != nil {
		rc := codex.RateLimitResetCredits{
			AvailableCount: in.ResetCredits.AvailableCount,
		}
		if len(in.ResetCredits.Credits) > 0 {
			rc.Credits = make([]codex.RateLimitResetCredit, len(in.ResetCredits.Credits))
			for i, c := range in.ResetCredits.Credits {
				cloned := c
				if c.ExpiresAt != nil {
					v := *c.ExpiresAt
					cloned.ExpiresAt = &v
				}
				rc.Credits[i] = cloned
			}
		}
		out.ResetCredits = &rc
	}
	return out
}
