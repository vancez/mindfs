package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"mindfs/server/internal/agent/acp"
	"mindfs/server/internal/agent/antigravity"
)

const (
	antigravityQuotaCacheTTL             = 45 * time.Second
	antigravityQuotaTimeout              = 25 * time.Second
	antigravityQuotaResetGrace           = 5 * time.Second
	antigravityQuotaResetRetryInterval   = 5 * time.Second
	antigravityQuotaResetRetryMaxAttempt = 36
)

// AntigravityQuotaListener receives updated Antigravity quota snapshots.
type AntigravityQuotaListener func(agentName string, status AntigravityQuotaStatus)

type AntigravityQuotaBucket struct {
	ID                string  `json:"id,omitempty"`
	Name              string  `json:"name,omitempty"`
	Description       string  `json:"description,omitempty"`
	Window            string  `json:"window,omitempty"`
	RemainingFraction float64 `json:"remaining_fraction"`
	RemainingPercent  int     `json:"remaining_percent"`
	ResetTime         string  `json:"reset_time,omitempty"`
	ResetsAt          int64   `json:"resets_at,omitempty"`
}

type AntigravityQuotaGroup struct {
	Name        string                   `json:"name"`
	Description string                   `json:"description,omitempty"`
	Buckets     []AntigravityQuotaBucket `json:"buckets,omitempty"`
}

type AntigravityQuotaStatus struct {
	Available   bool                    `json:"available"`
	Description string                  `json:"description,omitempty"`
	Groups      []AntigravityQuotaGroup `json:"groups,omitempty"`
	FetchedAt   int64                   `json:"fetched_at,omitempty"`
}

type antigravityQuotaCacheEntry struct {
	agentName string
	status    AntigravityQuotaStatus
	fetchedAt time.Time
}

type antigravityQuotaOverdueState struct {
	boundary int64
	attempts int
}

type antigravityQuotaCall struct {
	done   chan struct{}
	status AntigravityQuotaStatus
	err    error
}

type antigravityQuotaStore struct {
	mu                    sync.Mutex
	cache                 map[string]antigravityQuotaCacheEntry
	inFlight              map[string]*antigravityQuotaCall
	timers                map[string]*time.Timer
	overdue               map[string]*antigravityQuotaOverdueState
	generation            map[string]uint64
	globalGeneration      uint64
	listeners             []AntigravityQuotaListener
	now                   func() time.Time
	resetGrace            time.Duration
	resetRetryInterval    time.Duration
	resetRetryMaxAttempts int
	runRPCQuota           func(ctx context.Context, opts antigravity.OpenOptions) (antigravity.QuotaStatus, error)
	runACPUsage           func(ctx context.Context, opts acp.OpenOptions) (string, bool, error)
	runCmd                func(ctx context.Context, command string, args []string, env map[string]string) ([]byte, []byte, error)
}

func newAntigravityQuotaStore() *antigravityQuotaStore {
	return &antigravityQuotaStore{
		cache:                 make(map[string]antigravityQuotaCacheEntry),
		inFlight:              make(map[string]*antigravityQuotaCall),
		timers:                make(map[string]*time.Timer),
		overdue:               make(map[string]*antigravityQuotaOverdueState),
		generation:            make(map[string]uint64),
		now:                   time.Now,
		resetGrace:            antigravityQuotaResetGrace,
		resetRetryInterval:    antigravityQuotaResetRetryInterval,
		resetRetryMaxAttempts: antigravityQuotaResetRetryMaxAttempt,
	}
}

func (s *antigravityQuotaStore) invalidate(agentName string) {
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

func (s *antigravityQuotaStore) stopTimerLocked(key string) {
	if timer := s.timers[key]; timer != nil {
		timer.Stop()
	}
	delete(s.timers, key)
}

func (s *antigravityQuotaStore) scheduleTimerLocked(key string, delay time.Duration, fn func()) {
	s.stopTimerLocked(key)
	if delay < time.Millisecond {
		delay = time.Millisecond
	}
	s.timers[key] = time.AfterFunc(delay, fn)
}

// AddAntigravityQuotaListener registers a callback invoked whenever an
// Antigravity quota snapshot updates with fresh data.
func (p *Pool) AddAntigravityQuotaListener(fn AntigravityQuotaListener) {
	if p == nil || p.antigravityQuota == nil || fn == nil {
		return
	}
	store := p.antigravityQuota
	store.mu.Lock()
	store.listeners = append(store.listeners, fn)
	store.mu.Unlock()
}

// CachedAntigravityQuotas returns a copy of all currently cached available
// Antigravity quota snapshots keyed by agent name.
func (p *Pool) CachedAntigravityQuotas() map[string]AntigravityQuotaStatus {
	if p == nil || p.antigravityQuota == nil {
		return nil
	}
	store := p.antigravityQuota
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.cache) == 0 {
		return nil
	}
	out := make(map[string]AntigravityQuotaStatus, len(store.cache))
	for key, entry := range store.cache {
		if !entry.status.Available {
			continue
		}
		name := strings.TrimSpace(entry.agentName)
		if name == "" {
			name = key
		}
		out[name] = cloneAntigravityQuotaStatus(entry.status)
	}
	return out
}

// RefreshAntigravityQuotaAsync triggers a non-blocking quota refresh for an
// Antigravity agent. When requireActive is true, it only runs if the runtime is
// already active or a quota snapshot is cached.
func (p *Pool) RefreshAntigravityQuotaAsync(agentName string, requireActive bool) {
	if p == nil || p.antigravityQuota == nil {
		return
	}
	agentName = strings.TrimSpace(agentName)
	if agentName == "" {
		return
	}
	_, protocol, err := p.antigravityOpenOptions(agentName)
	if err != nil {
		return
	}
	if requireActive {
		key := strings.ToLower(agentName)
		store := p.antigravityQuota
		store.mu.Lock()
		_, hasCached := store.cache[key]
		store.mu.Unlock()
		if !hasCached && !p.hasActiveAntigravityRuntime(agentName, protocol) {
			return
		}
	}
	parentCtx := p.Context()
	if parentCtx.Err() != nil {
		return
	}
	go func() {
		_, _ = p.AntigravityQuota(parentCtx, agentName, true)
	}()
}

func (p *Pool) hasActiveAntigravityRuntime(agentName string, protocol Protocol) bool {
	if p == nil {
		return false
	}
	if store := p.antigravityQuota; store != nil {
		store.mu.Lock()
		hasHook := store.runRPCQuota != nil || store.runACPUsage != nil || store.runCmd != nil
		store.mu.Unlock()
		if hasHook {
			return true
		}
	}
	switch protocol {
	case ProtocolAntigravityRPC:
		return p.antigravity != nil && p.antigravity.HasInstance(agentName)
	case ProtocolACP:
		if p.acp == nil {
			return false
		}
		pids := p.acp.ProcessIDs()
		trimmed := strings.TrimSpace(agentName)
		return pids[trimmed] > 0 || pids[strings.ToLower(trimmed)] > 0
	default:
		return false
	}
}

func (p *Pool) runScheduledAntigravityQuotaRefresh(key, agentName string, expectedGlobalGen, expectedKeyGen uint64) {
	if p == nil || p.antigravityQuota == nil {
		return
	}
	parentCtx := p.Context()
	if parentCtx.Err() != nil {
		return
	}
	store := p.antigravityQuota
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

	_, protocol, err := p.antigravityOpenOptions(agentName)
	if err != nil {
		return
	}
	if !p.hasActiveAntigravityRuntime(agentName, protocol) {
		return
	}
	_, _ = p.AntigravityQuota(parentCtx, agentName, true)
}

func (p *Pool) AntigravityQuota(ctx context.Context, agentName string, forceRefresh bool) (AntigravityQuotaStatus, error) {
	if p == nil {
		return AntigravityQuotaStatus{}, errors.New("agent pool not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	agentName = strings.TrimSpace(agentName)
	if agentName == "" {
		agentName = "antigravity"
	}

	opts, protocol, err := p.antigravityOpenOptions(agentName)
	if err != nil {
		return AntigravityQuotaStatus{}, err
	}

	store := p.antigravityQuota
	if store == nil {
		return AntigravityQuotaStatus{}, errors.New("antigravity quota store not initialized")
	}

	key := strings.ToLower(agentName)
	nowFn := store.now
	if nowFn == nil {
		nowFn = time.Now
	}

	store.mu.Lock()
	if !forceRefresh {
		if entry, ok := store.cache[key]; ok && nowFn().Sub(entry.fetchedAt) < antigravityQuotaCacheTTL {
			status := cloneAntigravityQuotaStatus(entry.status)
			store.mu.Unlock()
			return status, nil
		}
	}

	call, existing := store.inFlight[key]
	if !existing {
		call = &antigravityQuotaCall{done: make(chan struct{})}
		store.inFlight[key] = call
		globalGen := store.globalGeneration
		keyGen := store.generation[key]
		rpcRunner := store.runRPCQuota
		if rpcRunner == nil && protocol == ProtocolAntigravityRPC && p.antigravity != nil {
			rpcRunner = p.antigravity.FetchQuota
		}
		acpRunner := store.runACPUsage
		if acpRunner == nil && protocol == ProtocolACP && p.acp != nil {
			acpRunner = p.acp.RunUsageCommand
		}
		cmdRunner := store.runCmd
		if cmdRunner == nil {
			cmdRunner = acp.RunCommand
		}
		parentCtx := p.Context()
		go func() {
			runCtx, cancel := context.WithTimeout(parentCtx, antigravityQuotaTimeout)
			defer cancel()

			status, fetchErr := fetchAntigravityQuotaWithRPC(runCtx, opts, nowFn, rpcRunner, acpRunner, cmdRunner)
			fetchNow := nowFn()

			var listeners []AntigravityQuotaListener
			var notifyStatus AntigravityQuotaStatus
			shouldNotify := false

			store.mu.Lock()
			staleGeneration := store.globalGeneration != globalGen || store.generation[key] != keyGen || parentCtx.Err() != nil
			if fetchErr == nil {
				if status.FetchedAt == 0 {
					status.FetchedAt = fetchNow.Unix()
				}
				if !staleGeneration {
					prevEntry, hasPrev := store.cache[key]
					overdueAt := earliestOverdueAntigravityResetAt(status, fetchNow)
					isUnchangedOverdue := overdueAt > 0 && hasPrev && prevEntry.status.Available && antigravityQuotaDataEqual(prevEntry.status, status)
					if isUnchangedOverdue {
						// Upstream has not rolled over the expired window yet: keep
						// the previous fetched_at so the UI does not advance its
						// "updated at" timestamp before the quota actually updates.
						status.FetchedAt = prevEntry.status.FetchedAt
					} else if status.Available {
						if !hasPrev || !antigravityQuotaDataEqual(prevEntry.status, status) || status.FetchedAt != prevEntry.status.FetchedAt {
							shouldNotify = true
							notifyStatus = cloneAntigravityQuotaStatus(status)
							if len(store.listeners) > 0 {
								listeners = append([]AntigravityQuotaListener(nil), store.listeners...)
							}
						}
					}

					store.cache[key] = antigravityQuotaCacheEntry{
						agentName: agentName,
						status:    cloneAntigravityQuotaStatus(status),
						fetchedAt: fetchNow,
					}
					p.scheduleAntigravityQuotaRefreshLocked(store, key, agentName, status, fetchNow, overdueAt, isUnchangedOverdue, globalGen, keyGen)
				}
			} else if !staleGeneration {
				p.rescheduleOverdueOnErrorLocked(store, key, agentName, globalGen, keyGen)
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
					fn(agentName, cloneAntigravityQuotaStatus(notifyStatus))
				}
			}
		}()
	}
	store.mu.Unlock()

	select {
	case <-ctx.Done():
		return AntigravityQuotaStatus{}, ctx.Err()
	case <-call.done:
		return cloneAntigravityQuotaStatus(call.status), call.err
	}
}

func (p *Pool) scheduleAntigravityQuotaRefreshLocked(
	store *antigravityQuotaStore,
	key, agentName string,
	status AntigravityQuotaStatus,
	now time.Time,
	overdueAt int64,
	countAttempt bool,
	globalGen, keyGen uint64,
) {
	if !status.Available {
		delete(store.overdue, key)
		store.stopTimerLocked(key)
		return
	}
	retryInterval := store.resetRetryInterval
	if retryInterval <= 0 {
		retryInterval = antigravityQuotaResetRetryInterval
	}
	maxAttempts := store.resetRetryMaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = antigravityQuotaResetRetryMaxAttempt
	}
	if overdueAt > 0 {
		state := store.overdue[key]
		if state == nil || state.boundary != overdueAt {
			state = &antigravityQuotaOverdueState{boundary: overdueAt}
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
			p.runScheduledAntigravityQuotaRefresh(key, agentName, globalGen, keyGen)
		})
		return
	}

	delete(store.overdue, key)
	nextFuture := earliestFutureAntigravityResetAt(status, now)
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
		p.runScheduledAntigravityQuotaRefresh(key, agentName, globalGen, keyGen)
	})
}

func (p *Pool) rescheduleOverdueOnErrorLocked(
	store *antigravityQuotaStore,
	key, agentName string,
	globalGen, keyGen uint64,
) {
	state := store.overdue[key]
	if state == nil {
		return
	}
	retryInterval := store.resetRetryInterval
	if retryInterval <= 0 {
		retryInterval = antigravityQuotaResetRetryInterval
	}
	maxAttempts := store.resetRetryMaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = antigravityQuotaResetRetryMaxAttempt
	}
	state.attempts++
	if state.attempts >= maxAttempts {
		store.stopTimerLocked(key)
		return
	}
	store.scheduleTimerLocked(key, retryInterval, func() {
		p.runScheduledAntigravityQuotaRefresh(key, agentName, globalGen, keyGen)
	})
}

func earliestOverdueAntigravityResetAt(status AntigravityQuotaStatus, now time.Time) int64 {
	nowUnix := now.Unix()
	var earliest int64
	for _, group := range status.Groups {
		for _, bucket := range group.Buckets {
			if bucket.ResetsAt <= 0 || bucket.ResetsAt > nowUnix {
				continue
			}
			if earliest == 0 || bucket.ResetsAt < earliest {
				earliest = bucket.ResetsAt
			}
		}
	}
	return earliest
}

func earliestFutureAntigravityResetAt(status AntigravityQuotaStatus, now time.Time) int64 {
	nowUnix := now.Unix()
	var earliest int64
	for _, group := range status.Groups {
		for _, bucket := range group.Buckets {
			if bucket.ResetsAt <= nowUnix {
				continue
			}
			if earliest == 0 || bucket.ResetsAt < earliest {
				earliest = bucket.ResetsAt
			}
		}
	}
	return earliest
}

func antigravityQuotaDataEqual(a, b AntigravityQuotaStatus) bool {
	if a.Available != b.Available || a.Description != b.Description || len(a.Groups) != len(b.Groups) {
		return false
	}
	for i := range a.Groups {
		ga, gb := a.Groups[i], b.Groups[i]
		if ga.Name != gb.Name || ga.Description != gb.Description || len(ga.Buckets) != len(gb.Buckets) {
			return false
		}
		for j := range ga.Buckets {
			ba, bb := ga.Buckets[j], gb.Buckets[j]
			if ba.ID != bb.ID ||
				ba.Name != bb.Name ||
				ba.Description != bb.Description ||
				ba.Window != bb.Window ||
				ba.RemainingPercent != bb.RemainingPercent ||
				ba.ResetTime != bb.ResetTime ||
				ba.ResetsAt != bb.ResetsAt {
				return false
			}
		}
	}
	return true
}

func fetchAntigravityQuotaWithRPC(
	ctx context.Context,
	opts acp.OpenOptions,
	nowFn func() time.Time,
	rpcRunner func(ctx context.Context, opts antigravity.OpenOptions) (antigravity.QuotaStatus, error),
	acpRunner func(ctx context.Context, opts acp.OpenOptions) (string, bool, error),
	cmdRunner func(ctx context.Context, command string, args []string, env map[string]string) ([]byte, []byte, error),
) (AntigravityQuotaStatus, error) {
	if rpcRunner != nil {
		if q, err := rpcRunner(ctx, antigravity.OpenOptions{
			AgentName: opts.AgentName,
			Command:   opts.Command,
			Args:      append([]string(nil), opts.Args...),
			Env:       cloneEnv(opts.Env),
		}); err == nil && q.Available {
			return convertAntigravityRPCQuota(q), nil
		}
	}
	return fetchAntigravityQuota(ctx, opts, nowFn, acpRunner, cmdRunner)
}

func convertAntigravityRPCQuota(in antigravity.QuotaStatus) AntigravityQuotaStatus {
	out := AntigravityQuotaStatus{
		Available:   in.Available,
		Description: in.Description,
		FetchedAt:   in.FetchedAt,
	}
	if len(in.Groups) == 0 {
		return out
	}
	out.Groups = make([]AntigravityQuotaGroup, 0, len(in.Groups))
	for _, g := range in.Groups {
		buckets := make([]AntigravityQuotaBucket, 0, len(g.Buckets))
		for _, b := range g.Buckets {
			buckets = append(buckets, AntigravityQuotaBucket{
				ID:                b.ID,
				Name:              b.Name,
				Description:       b.Description,
				Window:            b.Window,
				RemainingFraction: b.RemainingFraction,
				RemainingPercent:  b.RemainingPercent,
				ResetTime:         b.ResetTime,
				ResetsAt:          b.ResetsAt,
			})
		}
		out.Groups = append(out.Groups, AntigravityQuotaGroup{
			Name:        g.Name,
			Description: g.Description,
			Buckets:     buckets,
		})
	}
	return out
}

func fetchAntigravityQuota(
	ctx context.Context,
	opts acp.OpenOptions,
	nowFn func() time.Time,
	acpRunner func(ctx context.Context, opts acp.OpenOptions) (string, bool, error),
	cmdRunner func(ctx context.Context, command string, args []string, env map[string]string) ([]byte, []byte, error),
) (AntigravityQuotaStatus, error) {
	// Prefer querying "/usage" over the shared long-lived ACP process. This
	// avoids spawning a fresh `agy usage --json` subprocess (and its MCP
	// servers) on every refresh, cutting latency from ~8s to <1s and preventing
	// Windows subprocess console flashes.
	if acpRunner != nil {
		if markdown, supported, err := acpRunner(ctx, opts); err == nil && supported {
			if status, parseErr := parseAntigravityUsageMarkdown(markdown, nowFn()); parseErr == nil {
				return status, nil
			}
		}
	}

	stdout, stderr, runErr := cmdRunner(ctx, opts.Command, []string{"usage", "--json"}, opts.Env)
	if runErr != nil {
		return AntigravityQuotaStatus{}, formatAntigravityQuotaCommandError(runErr, stdout, stderr)
	}
	return parseAntigravityQuotaOutput(stdout, nowFn())
}

func (p *Pool) antigravityOpenOptions(agentName string) (acp.OpenOptions, Protocol, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return acp.OpenOptions{}, "", errors.New("agent pool closed")
	}
	def, ok := p.cfg.GetAgent(agentName)
	if !ok {
		return acp.OpenOptions{}, "", errors.New("agent not configured: " + agentName)
	}
	if !isAntigravityAgent(agentName, def) {
		return acp.OpenOptions{}, "", errors.New("agent does not support antigravity quota: " + agentName)
	}
	protocol := def.Protocol
	if protocol == "" {
		protocol = DefaultProtocol(agentName)
	}
	command := strings.TrimSpace(def.Command)
	if command == "" {
		command = "agy"
	}
	cwd := def.ResolveCwd(os.TempDir())
	if strings.TrimSpace(cwd) == "" {
		cwd = os.TempDir()
	}
	return acp.OpenOptions{
		AgentName: agentName,
		Command:   command,
		Args:      def.BuildArgs(cwd),
		Env:       cloneEnv(def.Env),
		Cwd:       cwd,
	}, protocol, nil
}

func isAntigravityAgent(agentName string, def Definition) bool {
	if strings.EqualFold(strings.TrimSpace(agentName), "antigravity") {
		return true
	}
	base := filepath.Base(strings.ReplaceAll(strings.TrimSpace(def.Command), "\\", "/"))
	base = strings.TrimSuffix(strings.ToLower(base), strings.ToLower(filepath.Ext(base)))
	return base == "agy"
}

var (
	antigravityMarkdownGroupPattern  = regexp.MustCompile(`^-\s+\*\*(.+?)\*\*\s*$`)
	antigravityMarkdownBucketPattern = regexp.MustCompile(`^-\s+(.+?):\s+(\d+(?:\.\d+)?)%(?:\s*\(resets\s+(.+?)\))?\s*$`)
)

func parseAntigravityUsageMarkdown(markdown string, now time.Time) (AntigravityQuotaStatus, error) {
	trimmed := strings.TrimSpace(markdown)
	if trimmed == "" {
		return AntigravityQuotaStatus{}, errors.New("empty /usage output")
	}

	result := AntigravityQuotaStatus{
		FetchedAt: now.Unix(),
	}

	lines := strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n")
	inQuotaSection := false
	sawQuotaHeading := false
	var groups []AntigravityQuotaGroup
	currentGroupIdx := -1

	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			heading := strings.TrimSpace(strings.TrimLeft(line, "#"))
			if strings.EqualFold(heading, "Quota") {
				inQuotaSection = true
				sawQuotaHeading = true
				currentGroupIdx = -1
			} else if inQuotaSection {
				inQuotaSection = false
			}
			continue
		}
		if !inQuotaSection {
			continue
		}

		if match := antigravityMarkdownGroupPattern.FindStringSubmatch(line); len(match) == 2 {
			groups = append(groups, AntigravityQuotaGroup{
				Name: strings.TrimSpace(match[1]),
			})
			currentGroupIdx = len(groups) - 1
			continue
		}

		if currentGroupIdx >= 0 {
			if match := antigravityMarkdownBucketPattern.FindStringSubmatch(line); len(match) >= 3 {
				name := strings.TrimSpace(match[1])
				percentFloat, err := strconv.ParseFloat(strings.TrimSpace(match[2]), 64)
				if err != nil {
					continue
				}
				if percentFloat < 0 {
					percentFloat = 0
				} else if percentFloat > 100 {
					percentFloat = 100
				}
				percent := int(math.Round(percentFloat))
				window := inferAntigravityQuotaWindow(name)
				resetText := ""
				if len(match) >= 4 {
					resetText = strings.TrimSpace(match[3])
				}
				resetsAt := parseAntigravityResetTimestamp(resetText, now.Location())
				resetISO := resetText
				if resetsAt > 0 {
					resetISO = time.Unix(resetsAt, 0).UTC().Format(time.RFC3339)
				}
				groupName := groups[currentGroupIdx].Name
				groups[currentGroupIdx].Buckets = append(groups[currentGroupIdx].Buckets, AntigravityQuotaBucket{
					ID:                inferAntigravityBucketID(groupName, window, name),
					Name:              name,
					Window:            window,
					RemainingFraction: percentFloat / 100.0,
					RemainingPercent:  percent,
					ResetTime:         resetISO,
					ResetsAt:          resetsAt,
				})
			}
		}
	}

	filtered := make([]AntigravityQuotaGroup, 0, len(groups))
	for _, group := range groups {
		if len(group.Buckets) > 0 {
			filtered = append(filtered, group)
		}
	}
	if len(filtered) > 0 {
		result.Available = true
		result.Groups = filtered
		return result, nil
	}
	if sawQuotaHeading {
		return result, nil
	}
	return AntigravityQuotaStatus{}, errors.New("quota section not found in /usage output")
}

func inferAntigravityQuotaWindow(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	switch {
	case strings.Contains(lower, "five hour") || strings.Contains(lower, "5-hour") || strings.Contains(lower, "5 hour") || strings.Contains(lower, "5h"):
		return "5h"
	case strings.Contains(lower, "weekly") || strings.Contains(lower, "week"):
		return "weekly"
	default:
		return ""
	}
}

func inferAntigravityBucketID(groupName, window, bucketName string) string {
	lowerGroup := strings.ToLower(strings.TrimSpace(groupName))
	prefix := "quota"
	switch {
	case strings.Contains(lowerGroup, "gemini"):
		prefix = "gemini"
	case strings.Contains(lowerGroup, "claude") || strings.Contains(lowerGroup, "gpt"):
		prefix = "3p"
	}
	suffix := window
	if suffix == "" {
		suffix = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(bucketName), " ", "-"))
	}
	return prefix + "-" + suffix
}

func parseAntigravityResetTimestamp(raw string, localLoc *time.Location) int64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if localLoc == nil {
		localLoc = time.Local
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if parsed, err := time.Parse(layout, raw); err == nil {
			return parsed.Unix()
		}
	}
	fields := strings.Fields(raw)
	if len(fields) >= 2 {
		dateTimePart := fields[0] + " " + fields[1]
		for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02 15:04"} {
			if len(fields) >= 3 {
				tzToken := strings.ToUpper(strings.TrimSpace(fields[2]))
				if tzToken == "UTC" || tzToken == "GMT" || tzToken == "Z" {
					if parsed, err := time.ParseInLocation(layout, dateTimePart, time.UTC); err == nil {
						return parsed.Unix()
					}
				}
				if parsed, err := time.ParseInLocation(layout+" MST", dateTimePart+" "+fields[2], localLoc); err == nil {
					// Go creates a zero-offset synthetic zone when MST doesn't
					// match localLoc's abbreviation; fall back to localLoc
					// because `agy acp` renders reset timestamps in local time.
					_, offset := parsed.Zone()
					_, localOffset := time.Now().In(localLoc).Zone()
					if offset == localOffset {
						return parsed.Unix()
					}
				}
			}
			if parsed, err := time.ParseInLocation(layout, dateTimePart, localLoc); err == nil {
				return parsed.Unix()
			}
		}
	}
	return 0
}

type rawAntigravityUsageResponse struct {
	Status   string `json:"status"`
	Response string `json:"response"`
	Error    string `json:"error"`
	Command  *struct {
		Name string `json:"name"`
		Data *struct {
			Description string `json:"description"`
			Groups      []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				Buckets     []struct {
					ID                string  `json:"id"`
					Name              string  `json:"name"`
					Description       string  `json:"description"`
					Window            string  `json:"window"`
					RemainingFraction float64 `json:"remaining_fraction"`
					ResetTime         string  `json:"reset_time"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

func parseAntigravityQuotaOutput(stdout []byte, now time.Time) (AntigravityQuotaStatus, error) {
	payload, err := extractJSONObjectBytes(stdout)
	if err != nil {
		return AntigravityQuotaStatus{}, fmt.Errorf("parse agy usage output: %w", err)
	}
	var raw rawAntigravityUsageResponse
	if err := json.Unmarshal(payload, &raw); err != nil {
		return AntigravityQuotaStatus{}, fmt.Errorf("decode agy usage json: %w", err)
	}
	if status := strings.TrimSpace(raw.Status); status != "" && !strings.EqualFold(status, "SUCCESS") {
		detail := firstNonEmptyString(raw.Error, raw.Response, status)
		return AntigravityQuotaStatus{}, errors.New(detail)
	}

	result := AntigravityQuotaStatus{
		FetchedAt: now.Unix(),
	}
	if raw.Command == nil || raw.Command.Data == nil {
		return result, nil
	}

	result.Description = strings.TrimSpace(raw.Command.Data.Description)
	groups := make([]AntigravityQuotaGroup, 0, len(raw.Command.Data.Groups))
	for _, rawGroup := range raw.Command.Data.Groups {
		buckets := make([]AntigravityQuotaBucket, 0, len(rawGroup.Buckets))
		for _, rawBucket := range rawGroup.Buckets {
			fraction := rawBucket.RemainingFraction
			if math.IsNaN(fraction) || math.IsInf(fraction, 0) {
				fraction = 0
			}
			if fraction < 0 {
				fraction = 0
			} else if fraction > 1 {
				fraction = 1
			}
			resetTime := strings.TrimSpace(rawBucket.ResetTime)
			resetsAt := parseAntigravityResetTimestamp(resetTime, now.Location())
			buckets = append(buckets, AntigravityQuotaBucket{
				ID:                strings.TrimSpace(rawBucket.ID),
				Name:              strings.TrimSpace(rawBucket.Name),
				Description:       strings.TrimSpace(rawBucket.Description),
				Window:            strings.TrimSpace(rawBucket.Window),
				RemainingFraction: fraction,
				RemainingPercent:  int(math.Round(fraction * 100)),
				ResetTime:         resetTime,
				ResetsAt:          resetsAt,
			})
		}
		if len(buckets) == 0 {
			continue
		}
		groups = append(groups, AntigravityQuotaGroup{
			Name:        strings.TrimSpace(rawGroup.Name),
			Description: strings.TrimSpace(rawGroup.Description),
			Buckets:     buckets,
		})
	}
	if len(groups) > 0 {
		result.Available = true
		result.Groups = groups
	}
	return result, nil
}

func extractJSONObjectBytes(stdout []byte) ([]byte, error) {
	trimmed := bytes.TrimSpace(stdout)
	if len(trimmed) == 0 {
		return nil, errors.New("empty output")
	}
	if json.Valid(trimmed) {
		return trimmed, nil
	}
	lines := bytes.Split(trimmed, []byte{'\n'})
	for i := len(lines) - 1; i >= 0; i-- {
		candidate := bytes.TrimSpace(lines[i])
		if len(candidate) > 0 && candidate[0] == '{' && json.Valid(candidate) {
			return candidate, nil
		}
	}
	start := bytes.IndexByte(trimmed, '{')
	end := bytes.LastIndexByte(trimmed, '}')
	if start >= 0 && end > start {
		candidate := bytes.TrimSpace(trimmed[start : end+1])
		if json.Valid(candidate) {
			return candidate, nil
		}
	}
	return nil, errors.New("no valid JSON object found")
}

func formatAntigravityQuotaCommandError(err error, stdout, stderr []byte) error {
	if payload, extractErr := extractJSONObjectBytes(stdout); extractErr == nil {
		var raw rawAntigravityUsageResponse
		if json.Unmarshal(payload, &raw) == nil {
			if msg := firstNonEmptyString(raw.Error, raw.Response); msg != "" {
				return errors.New(msg)
			}
		}
	}
	if msg := strings.TrimSpace(string(stderr)); msg != "" {
		return fmt.Errorf("%s (%w)", msg, err)
	}
	if msg := strings.TrimSpace(string(stdout)); msg != "" {
		return fmt.Errorf("%s (%w)", msg, err)
	}
	return err
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func cloneAntigravityQuotaStatus(in AntigravityQuotaStatus) AntigravityQuotaStatus {
	out := in
	if len(in.Groups) == 0 {
		out.Groups = nil
		return out
	}
	out.Groups = make([]AntigravityQuotaGroup, len(in.Groups))
	for i, group := range in.Groups {
		clonedGroup := group
		if len(group.Buckets) > 0 {
			clonedGroup.Buckets = append([]AntigravityQuotaBucket(nil), group.Buckets...)
		} else {
			clonedGroup.Buckets = nil
		}
		out.Groups[i] = clonedGroup
	}
	return out
}
