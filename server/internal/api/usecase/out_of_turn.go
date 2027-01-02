package usecase

import (
	"context"
	"log"
	"strings"
	"sync"
	"time"

	"mindfs/server/internal/agent"
	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

// OutOfTurnStart describes an autonomous assistant turn triggered outside a
// user SendMessage call (for example, when a Claude local_bash background task
// finishes and injects a task-notification continuation).
type OutOfTurnStart struct {
	SessionTitle    string
	BaseExchangeSeq int
}

type outOfTurnConfig struct {
	RootID              string
	SessionKey          string
	Agent               string
	Model               string
	Mode                string
	Effort              string
	FastService         string
	RootAbs             string
	ManagedRootAbs      string
	Root                fs.RootInfo
	Manager             *session.Manager
	Pool                *agent.Pool
	Watcher             *fs.SharedFileWatcher
	Runtime             agenttypes.Session
	InitialSubagents    *claudeSubagentRouter
	OnBackgroundTasks   func([]agenttypes.BackgroundTask)
	OnStart             func(OutOfTurnStart)
	OnUpdate            func(agenttypes.Event)
	OnDone              func(error)
	OnSilentDone        func()
	OnSubSessionCreated func(*session.Session)
	OnSubSessionUpdate  func(sessionKey string, update agenttypes.Event)
}

var (
	outOfTurnObserversMu sync.Mutex
	outOfTurnObservers   = make(map[string]*outOfTurnObserver)
)

type outOfTurnRun struct {
	mu                    sync.Mutex
	persistMu             sync.Mutex
	session               *session.Session
	plannedAssistantSeq   int
	persisted             bool
	willNotPersist        bool
	persistedAssistantSeq int
	responseText          string
	auxBuffer             []session.ExchangeAux
	thoughtBuffer         strings.Builder
	currentThoughtID      string
	seenToolCalls         map[string]bool
	seenCompactIDs        map[string]bool
	blockTiming           blockTimingTracker
	lastUpdateType        string
	lastContextWindow     agenttypes.ContextWindow
	turnTokenUsage        *agenttypes.TokenUsage
	claudeSubagents       *claudeSubagentRouter
	finishUse             func()
	// done is closed exactly once when finishRun completes; deactivate waits
	// on it to avoid interleaving a user turn with a mid-flight run.
	done chan struct{}
	// finished is guarded by the observer mu and makes finishRun idempotent.
	finished bool
}

type outOfTurnObserver struct {
	service     *Service
	cfg         outOfTurnConfig
	mu          sync.Mutex
	paused      bool
	deactivated bool
	buffered    []agenttypes.Event
	// queue holds unpaused events waiting to be processed by the active
	// drainer. A single drainer at a time owns all run state, so replayed and
	// live events are both serialized and processed in arrival order.
	queue           []agenttypes.Event
	draining        bool
	claudeSubagents *claudeSubagentRouter
	run             *outOfTurnRun
}

// supportsOutOfTurnObserver reports whether a runtime session emits explicit
// MessageDone boundaries for autonomous turns outside SendMessage.
func supportsOutOfTurnObserver(sess agenttypes.Session) bool {
	if sess == nil {
		return false
	}
	_, ok := sess.(agenttypes.BackgroundTaskTracker)
	return ok
}

func (s *Service) attachOutOfTurnObserver(cfg outOfTurnConfig) *outOfTurnObserver {
	if cfg.InitialSubagents != nil {
		cfg.InitialSubagents.SetCallbacks(cfg.OnSubSessionCreated, cfg.OnSubSessionUpdate)
	}
	obs := &outOfTurnObserver{
		service:         s,
		cfg:             cfg,
		paused:          true,
		claudeSubagents: cfg.InitialSubagents,
	}
	outOfTurnObserversMu.Lock()
	if prev := outOfTurnObservers[cfg.SessionKey]; prev != nil {
		prev.markDeactivatedLocked()
	}
	outOfTurnObservers[cfg.SessionKey] = obs
	outOfTurnObserversMu.Unlock()

	cfg.Runtime.OnUpdate(obs.Handle)
	return obs
}

// StartOutOfTurnObserver unpauses the observer installed after a turn finished
// and processes any asynchronous events buffered while the turn was finalizing.
func StartOutOfTurnObserver(sessionKey string) {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return
	}
	outOfTurnObserversMu.Lock()
	obs := outOfTurnObservers[sessionKey]
	outOfTurnObserversMu.Unlock()
	if obs != nil {
		obs.Start()
	}
}

// deactivateOutOfTurnObserver detaches any idle observer for sessionKey. If an
// out-of-turn continuation is already mid-flight, it waits for that run to
// persist and complete before returning so the next user turn never interleaves
// with it.
func deactivateOutOfTurnObserver(ctx context.Context, sessionKey string) {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return
	}
	outOfTurnObserversMu.Lock()
	obs := outOfTurnObservers[sessionKey]
	delete(outOfTurnObservers, sessionKey)
	outOfTurnObserversMu.Unlock()
	if obs == nil {
		return
	}
	done := obs.deactivate()
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-ctx.Done():
	}
}

func (o *outOfTurnObserver) markDeactivatedLocked() {
	o.mu.Lock()
	o.deactivated = true
	o.buffered = nil
	o.mu.Unlock()
}

func (o *outOfTurnObserver) deactivate() <-chan struct{} {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.deactivated = true
	o.buffered = nil
	if o.run != nil {
		// Keep the queue so a queued MessageDone can still finish the run.
		return o.run.done
	}
	o.queue = nil
	return nil
}

func (o *outOfTurnObserver) Start() {
	o.mu.Lock()
	if o.deactivated || !o.paused {
		o.mu.Unlock()
		return
	}
	o.paused = false
	if len(o.buffered) > 0 {
		// Replay buffered events ahead of any live event appended after
		// unpausing so emission order is preserved.
		o.queue = append(o.queue, o.buffered...)
		o.buffered = nil
	}
	if o.draining {
		o.mu.Unlock()
		return
	}
	o.draining = true
	o.mu.Unlock()
	o.drain()
}

func (o *outOfTurnObserver) subagentRouter() *claudeSubagentRouter {
	o.mu.Lock()
	if o.claudeSubagents != nil {
		router := o.claudeSubagents
		o.mu.Unlock()
		return router
	}
	o.mu.Unlock()
	if o.cfg.Manager == nil {
		return nil
	}
	current, err := o.cfg.Manager.Get(context.Background(), o.cfg.SessionKey, 0)
	if err != nil || current == nil {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.claudeSubagents == nil {
		o.claudeSubagents = newClaudeSubagentRouter(subagentSessionInput{
			RootID:      o.cfg.RootID,
			Parent:      current,
			Agent:       o.cfg.Agent,
			Model:       o.cfg.Model,
			Mode:        o.cfg.Mode,
			Effort:      o.cfg.Effort,
			FastService: o.cfg.FastService,
			RootAbs:     o.cfg.RootAbs,
			Manager:     o.cfg.Manager,
			OnCreated:   o.cfg.OnSubSessionCreated,
			OnUpdate:    o.cfg.OnSubSessionUpdate,
		})
	}
	return o.claudeSubagents
}

// Handle buffers events while paused and otherwise appends them to the
// observer's FIFO queue. If no goroutine is draining the queue the caller
// becomes the drainer, keeping a single event stream synchronous while
// concurrent callers (Start replay plus live stream events) are serialized in
// arrival order.
func (o *outOfTurnObserver) Handle(update agenttypes.Event) {
	o.mu.Lock()
	if o.deactivated && o.run == nil {
		o.mu.Unlock()
		return
	}
	if o.paused {
		o.buffered = append(o.buffered, update)
		o.mu.Unlock()
		return
	}
	o.queue = append(o.queue, update)
	if o.draining {
		o.mu.Unlock()
		return
	}
	o.draining = true
	o.mu.Unlock()
	o.drain()
}

// drain processes queued events one at a time until the queue is empty. Only
// the drainer mutates run state, so per-run buffers never race between replay
// and live delivery.
func (o *outOfTurnObserver) drain() {
	for {
		o.mu.Lock()
		if len(o.queue) == 0 {
			o.draining = false
			o.mu.Unlock()
			return
		}
		update := o.queue[0]
		o.queue[0] = agenttypes.Event{}
		o.queue = o.queue[1:]
		o.mu.Unlock()
		o.processEvent(update)
	}
}

func (o *outOfTurnObserver) processEvent(update agenttypes.Event) {
	o.mu.Lock()
	if o.deactivated && o.run == nil {
		o.mu.Unlock()
		return
	}
	o.mu.Unlock()

	if update.Type == agenttypes.EventTypeBackgroundTasks {
		if bg, ok := update.Data.(agenttypes.BackgroundTasksUpdate); ok && o.cfg.OnBackgroundTasks != nil {
			o.cfg.OnBackgroundTasks(bg.Tasks)
		}
		return
	}

	update = normalizeAgentUpdatePaths(o.cfg.Root, update)

	// Route subagent events directly to the persistent subagent router even
	// while the parent session is idle waiting for background subagents.
	if router := o.subagentRouter(); router != nil && router.Handle(context.Background(), update) {
		return
	}

	o.mu.Lock()
	if o.deactivated && o.run == nil {
		o.mu.Unlock()
		return
	}
	run := o.run
	if run == nil && !o.deactivated && (update.Type == agenttypes.EventTypeToolUpdate || update.Type == agenttypes.EventTypeToolCall) {
		o.mu.Unlock()
		if o.applySilentToolUpdate(update) {
			return
		}
		o.mu.Lock()
		if o.deactivated && o.run == nil {
			o.mu.Unlock()
			return
		}
		run = o.run
	}
	if run == nil && !o.deactivated && update.Type == agenttypes.EventTypeContextUpdate {
		o.mu.Unlock()
		o.applySilentContextUpdate(update)
		return
	}
	if run == nil {
		if o.deactivated || !isOutOfTurnStartEvent(update) {
			o.mu.Unlock()
			return
		}
		run = o.beginRunLocked()
		if run == nil {
			o.mu.Unlock()
			return
		}
	}
	o.mu.Unlock()

	o.processRunEvent(run, update)
}

// applySilentContextUpdate persists and forwards a context_update that arrives
// while the session is idle (for example Claude's post-turn GetContextUsage
// breakdown snapshot) without opening a phantom out-of-turn run.
func (o *outOfTurnObserver) applySilentContextUpdate(update agenttypes.Event) {
	contextUpdate, ok := update.Data.(agenttypes.ContextUpdate)
	if !ok || contextUpdate.ContextWindow.TotalTokens <= 0 {
		return
	}
	effectiveCW := contextUpdate.ContextWindow.Clone()
	if o.cfg.Manager != nil {
		if current, err := o.cfg.Manager.Get(context.Background(), o.cfg.SessionKey, 0); err == nil && current != nil {
			if err := o.cfg.Manager.UpdateLastContextWindow(context.Background(), current, contextUpdate.ContextWindow); err != nil {
				log.Printf("[session/out_of_turn] persist.silent_context_window.error root=%s session=%s err=%v", o.cfg.RootID, o.cfg.SessionKey, err)
			} else if current.LastContextWindow.TotalTokens > 0 {
				effectiveCW = current.LastContextWindow.Clone()
			}
		}
	}
	if o.cfg.OnUpdate != nil {
		contextUpdate.ContextWindow = effectiveCW
		silent := update
		silent.Data = contextUpdate
		silent.Silent = true
		o.cfg.OnUpdate(silent)
	}
}

// applySilentToolUpdate folds a status update for a tool call that an earlier
// turn already persisted (for example an Antigravity background command
// finishing while the session is idle) into its aux record and forwards it to
// clients without opening an out-of-turn run. Returns false when no persisted
// call matches, so genuine out-of-turn tool updates still start a turn.
func (o *outOfTurnObserver) applySilentToolUpdate(update agenttypes.Event) bool {
	merged, folded := o.foldToolUpdateIntoPersistedAux(update)
	if !folded {
		return false
	}
	if o.cfg.Watcher != nil {
		o.cfg.Watcher.MarkSessionActive(o.cfg.SessionKey)
	}
	if o.cfg.OnUpdate != nil {
		silent := update
		silent.Type = agenttypes.EventTypeToolUpdate
		silent.Data = merged
		silent.Silent = true
		o.cfg.OnUpdate(compactAgentUpdate(silent))
	}
	return true
}

// foldToolUpdateIntoPersistedAux applies a tool update that belongs to a card
// persisted by an earlier turn (for example a completed subagent or background
// command) to its existing aux entry, so a continuation turn updates the
// original card instead of rendering a duplicate block. Returns the merged
// tool call (including derived duration/timing) and true when a persisted call
// matched.
func (o *outOfTurnObserver) foldToolUpdateIntoPersistedAux(update agenttypes.Event) (agenttypes.ToolCall, bool) {
	if o.cfg.Manager == nil {
		return agenttypes.ToolCall{}, false
	}
	toolCall, ok := update.Data.(agenttypes.ToolCall)
	if !ok || strings.TrimSpace(toolCall.CallID) == "" {
		return agenttypes.ToolCall{}, false
	}
	return foldPersistedToolUpdate(context.Background(), o.cfg.Manager, o.cfg.SessionKey, toolCall)
}

// foldPersistedToolUpdate applies a tool state update onto an existing
// persisted aux card for callID and returns the merged tool call. Returns
// false when the call has no persisted aux entry yet, so callers can append
// it as a new card instead.
func foldPersistedToolUpdate(ctx context.Context, manager *session.Manager, sessionKey string, toolCall agenttypes.ToolCall) (agenttypes.ToolCall, bool) {
	if manager == nil || strings.TrimSpace(toolCall.CallID) == "" {
		return agenttypes.ToolCall{}, false
	}
	var merged agenttypes.ToolCall
	found := false
	err := manager.UpdateExchangeAuxToolCall(ctx, sessionKey, toolCall.CallID, func(existing *agenttypes.ToolCall) {
		found = true
		mergeSilentToolCallUpdate(existing, toolCall)
		merged = *existing
	})
	if err != nil || !found {
		return agenttypes.ToolCall{}, false
	}
	return merged, true
}

// mergeSilentToolCallUpdate applies a settled tool call state onto the
// persisted aux copy, mirroring the frontend's tool-call merge semantics.
func mergeSilentToolCallUpdate(existing *agenttypes.ToolCall, incoming agenttypes.ToolCall) {
	if existing == nil {
		return
	}
	if incoming.Kind != "" {
		existing.Kind = incoming.Kind
	}
	if incoming.Title != "" && (existing.Title == "" || existing.Title == existing.RawType || incoming.Title != incoming.RawType) {
		existing.Title = incoming.Title
	}
	if incoming.RawType != "" {
		existing.RawType = incoming.RawType
	}
	if len(incoming.Content) > 0 {
		existing.Content = append([]agenttypes.ToolCallContentItem(nil), incoming.Content...)
	}
	if len(incoming.Locations) > 0 {
		existing.Locations = append([]agenttypes.ToolCallLocation(nil), incoming.Locations...)
	}
	if incoming.Status != "" {
		// Never regress a settled card back to a running state.
		if !isTerminalToolCallStatus(existing.Status) || isTerminalToolCallStatus(incoming.Status) {
			existing.Status = incoming.Status
		}
	}
	if incoming.StartedAt > 0 && (existing.StartedAt <= 0 || incoming.StartedAt < existing.StartedAt) {
		existing.StartedAt = incoming.StartedAt
	}
	if incoming.DurationMs > 0 {
		existing.DurationMs = incoming.DurationMs
	} else if existing.DurationMs <= 0 && existing.Kind != agenttypes.ToolKindAskUser && isTerminalToolCallStatus(existing.Status) {
		if metaDur := extractMetaDurationMs(incoming.Meta); metaDur > 0 {
			existing.DurationMs = metaDur
		} else if existing.StartedAt > 0 {
			if dur := time.Now().UnixMilli() - existing.StartedAt; dur > 0 {
				existing.DurationMs = dur
			}
		}
	}
	if len(incoming.Meta) > 0 {
		if existing.Meta == nil {
			existing.Meta = make(map[string]any, len(incoming.Meta))
		}
		for key, value := range incoming.Meta {
			existing.Meta[key] = value
		}
	}
}

func isOutOfTurnStartEvent(update agenttypes.Event) bool {
	switch update.Type {
	case agenttypes.EventTypeTurnStart,
		agenttypes.EventTypeMessageChunk,
		agenttypes.EventTypeThoughtChunk,
		agenttypes.EventTypeToolCall,
		agenttypes.EventTypeTodoUpdate,
		agenttypes.EventTypeTaskUpdate,
		agenttypes.EventTypePlanUpdate,
		agenttypes.EventTypeCompact:
		return true
	case agenttypes.EventTypeToolUpdate:
		return !isClaudeParentTaskLifecycle(update)
	default:
		return false
	}
}

func (o *outOfTurnObserver) beginRunLocked() *outOfTurnRun {
	current, err := o.cfg.Manager.Get(context.Background(), o.cfg.SessionKey, 0)
	if err != nil || current == nil {
		log.Printf("[session/out_of_turn] load.error root=%s session=%s err=%v", o.cfg.RootID, o.cfg.SessionKey, err)
		return nil
	}
	baseSeq := session.MaxExchangeSeq(current.Exchanges)
	_, turnCancel := context.WithCancel(context.Background())
	registerActiveTurn(o.cfg.RootID, o.cfg.SessionKey, turnCancel)

	finishUse := func() {}
	if o.cfg.Pool != nil {
		finishUse = o.cfg.Pool.BeginSessionUse(agentPoolSessionKey(o.cfg.SessionKey, o.cfg.Agent))
	}

	if o.claudeSubagents == nil {
		o.claudeSubagents = newClaudeSubagentRouter(subagentSessionInput{
			RootID:      o.cfg.RootID,
			Parent:      current,
			Agent:       o.cfg.Agent,
			Model:       o.cfg.Model,
			Mode:        o.cfg.Mode,
			Effort:      o.cfg.Effort,
			FastService: o.cfg.FastService,
			RootAbs:     o.cfg.RootAbs,
			Manager:     o.cfg.Manager,
			OnCreated:   o.cfg.OnSubSessionCreated,
			OnUpdate:    o.cfg.OnSubSessionUpdate,
		})
	}
	run := &outOfTurnRun{
		session:             current,
		plannedAssistantSeq: baseSeq + 1,
		auxBuffer:           make([]session.ExchangeAux, 0, 8),
		seenToolCalls:       make(map[string]bool),
		finishUse:           finishUse,
		claudeSubagents:     o.claudeSubagents,
		done:                make(chan struct{}),
	}
	o.run = run
	// Install meta/onSteer before exposing the runtime session so SteerMessage
	// never observes an active session without its steer persistence hook.
	setActiveTurnMeta(o.cfg.RootID, o.cfg.SessionKey, o.cfg.Agent, func(steer session.SteerUserAux) (int, int, bool) {
		run.mu.Lock()
		if run.willNotPersist {
			run.mu.Unlock()
			return 0, 0, false
		}
		flushOutOfTurnThoughtLocked(run)
		line := currentAssistantLine(run.responseText)
		isPersisted := run.persisted
		finalSeq := run.persistedAssistantSeq
		steerCopy := steer
		if !isPersisted {
			run.auxBuffer = append(run.auxBuffer, session.ExchangeAux{
				Seq:       run.plannedAssistantSeq,
				Line:      line,
				SteerUser: &steerCopy,
			})
			run.lastUpdateType = string(agenttypes.EventTypeSteerUser)
			run.mu.Unlock()
			return run.plannedAssistantSeq, line, true
		}
		run.mu.Unlock()
		if finalSeq <= 0 || o.cfg.Manager == nil {
			return finalSeq, line, false
		}
		run.persistMu.Lock()
		defer run.persistMu.Unlock()
		if err := o.cfg.Manager.AddExchangeAux(context.Background(), o.cfg.SessionKey, session.ExchangeAux{
			Seq:       finalSeq,
			Line:      line,
			SteerUser: &steerCopy,
		}); err != nil {
			log.Printf("[session/out_of_turn] steer.persist_late.error root=%s session=%s err=%v", o.cfg.RootID, o.cfg.SessionKey, err)
			return finalSeq, line, false
		}
		return finalSeq, line, true
	})
	setActiveTurnSession(o.cfg.RootID, o.cfg.SessionKey, o.cfg.Runtime)

	if o.cfg.OnStart != nil {
		o.cfg.OnStart(OutOfTurnStart{
			SessionTitle:    current.Name,
			BaseExchangeSeq: baseSeq,
		})
	}
	log.Printf("[session/out_of_turn] start root=%s session=%s agent=%s base_seq=%d", o.cfg.RootID, o.cfg.SessionKey, o.cfg.Agent, baseSeq)
	return run
}

func flushOutOfTurnThoughtLocked(run *outOfTurnRun) {
	thought := run.thoughtBuffer.String()
	if strings.TrimSpace(thought) == "" {
		run.thoughtBuffer.Reset()
		run.currentThoughtID = ""
		run.blockTiming.ResetThought()
		return
	}
	thoughtID := run.currentThoughtID
	thoughtDurationMs := run.blockTiming.FinishThought(time.Now())
	run.thoughtBuffer.Reset()
	run.currentThoughtID = ""
	run.auxBuffer = append(run.auxBuffer, session.ExchangeAux{
		Seq:               run.plannedAssistantSeq,
		Line:              currentAssistantLine(run.responseText),
		Thought:           thought,
		ThoughtID:         thoughtID,
		ThoughtDurationMs: thoughtDurationMs,
	})
}

func (o *outOfTurnObserver) processRunEvent(run *outOfTurnRun, update agenttypes.Event) {
	// Never mutate a run that already finished (for example an event delivered
	// late through a stale run reference); resolving runs happens under the
	// observer queue so this can only be stale in defensive cases.
	o.mu.Lock()
	stale := run == nil || o.run != run || run.finished
	o.mu.Unlock()
	if stale {
		return
	}
	if update.Type == agenttypes.EventTypeTurnStart {
		return
	}
	flushThought := func() {
		run.mu.Lock()
		flushOutOfTurnThoughtLocked(run)
		run.mu.Unlock()
	}

	// A tool update mentioning a call that this run has not created belongs to
	// a card persisted by an earlier turn. Fold it into that card's aux record
	// and forward it as a silent update so the continuation turn does not
	// render a duplicate block for the same tool call.
	foldedToolUpdate := false
	toolCallSeenBefore := false
	if update.Type == agenttypes.EventTypeToolUpdate || update.Type == agenttypes.EventTypeToolCall {
		if toolCall, ok := update.Data.(agenttypes.ToolCall); ok {
			callID := strings.TrimSpace(toolCall.CallID)
			run.mu.Lock()
			seen := run.seenToolCalls[callID]
			run.mu.Unlock()
			toolCallSeenBefore = seen
			if callID != "" && !seen {
				if merged, ok := o.foldToolUpdateIntoPersistedAux(update); ok {
					foldedToolUpdate = true
					update.Data = merged
				}
			}
		}
	}

	run.mu.Lock()
	now := time.Now()
	switch update.Type {
	case agenttypes.EventTypeThoughtChunk:
		if chunk, ok := update.Data.(agenttypes.ThoughtChunk); ok && chunk.Content != "" {
			if run.currentThoughtID == "" {
				run.currentThoughtID = "thought-" + randomHex(8)
			}
			chunk.ID = run.currentThoughtID
			run.blockTiming.OnThoughtChunk(&chunk, now)
			update.Data = chunk
			run.thoughtBuffer.WriteString(chunk.Content)
		}
	default:
		if !foldedToolUpdate && isThoughtBoundary(update, run.seenToolCalls) {
			flushOutOfTurnThoughtLocked(run)
		}
	}
	if (update.Type == agenttypes.EventTypeToolCall || update.Type == agenttypes.EventTypeToolUpdate) && !foldedToolUpdate {
		if toolCall, ok := update.Data.(agenttypes.ToolCall); ok {
			run.blockTiming.OnToolEvent(&toolCall, now)
			update.Data = toolCall
		}
	}
	run.mu.Unlock()

	clientUpdate := compactAgentUpdate(update)
	if update.Type == agenttypes.EventTypeToolCall || update.Type == agenttypes.EventTypeToolUpdate {
		if toolCall, ok := update.Data.(agenttypes.ToolCall); ok && toolCall.IsWriteOperation() {
			for _, path := range toolCall.GetAffectedPaths() {
				if o.cfg.Watcher == nil {
					continue
				}
				recordPath := relatedFileRecordPath(o.cfg.ManagedRootAbs, o.cfg.RootAbs, path)
				if update.Type == agenttypes.EventTypeToolCall && toolCall.Status == "running" {
					o.cfg.Watcher.RecordPendingWrite(o.cfg.SessionKey, recordPath)
				}
				if update.Type == agenttypes.EventTypeToolUpdate || toolCall.Status == "complete" {
					o.cfg.Watcher.RecordSessionFile(o.cfg.SessionKey, recordPath)
					o.cfg.Watcher.NotifyFileChanged(recordPath)
				}
			}
		}
		if toolCall, ok := update.Data.(agenttypes.ToolCall); ok {
			o.service.ensureSubagentSessions(context.Background(), subagentSessionInput{
				RootID:      o.cfg.RootID,
				Parent:      run.session,
				Agent:       o.cfg.Agent,
				Model:       o.cfg.Model,
				Mode:        o.cfg.Mode,
				Effort:      o.cfg.Effort,
				FastService: o.cfg.FastService,
				RootAbs:     o.cfg.RootAbs,
				Pool:        o.cfg.Pool,
				Manager:     o.cfg.Manager,
				ToolCall:    toolCall,
				OnCreated:   o.cfg.OnSubSessionCreated,
				OnUpdate:    o.cfg.OnSubSessionUpdate,
			})
			if shouldPersistToolCallAux(toolCall) && !foldedToolUpdate {
				toolCallCopy := toolCall
				run.mu.Lock()
				run.auxBuffer = append(run.auxBuffer, session.ExchangeAux{
					Seq:      run.plannedAssistantSeq,
					Line:     currentAssistantLine(run.responseText),
					ToolCall: &toolCallCopy,
				})
				run.mu.Unlock()
				_ = o.cfg.Manager.UpsertPendingExchangeAux(context.Background(), o.cfg.SessionKey, session.ExchangeAux{ToolCall: &toolCallCopy})
			}
		}
	}
	run.mu.Lock()
	if update.Type == agenttypes.EventTypePlanUpdate {
		if plan, ok := update.Data.(agenttypes.PlanUpdate); ok && strings.TrimSpace(plan.Content) != "" {
			planCopy := plan
			run.auxBuffer = append(run.auxBuffer, session.ExchangeAux{
				Seq:  run.plannedAssistantSeq,
				Line: currentAssistantLine(run.responseText),
				Plan: &planCopy,
			})
		}
	}
	if update.Type == agenttypes.EventTypeTodoUpdate {
		if todo, ok := update.Data.(agenttypes.TodoUpdate); ok && len(todo.Items) > 0 {
			todoCopy := todo
			run.auxBuffer = append(run.auxBuffer, session.ExchangeAux{
				Seq:  run.plannedAssistantSeq,
				Line: currentAssistantLine(run.responseText),
				Todo: &todoCopy,
			})
		}
	}
	if update.Type == agenttypes.EventTypeTaskUpdate {
		if tasks, ok := update.Data.(agenttypes.TaskListUpdate); ok {
			tasksCopy := agenttypes.TaskListUpdate{Items: append([]agenttypes.TaskItem(nil), tasks.Items...)}
			run.auxBuffer = append(run.auxBuffer, session.ExchangeAux{
				Seq:   run.plannedAssistantSeq,
				Line:  currentAssistantLine(run.responseText),
				Tasks: &tasksCopy,
			})
		}
	}
	compactSeenBefore := false
	if update.Type == agenttypes.EventTypeCompact {
		if compact, ok := update.Data.(agenttypes.CompactNotice); ok {
			cid := strings.TrimSpace(compact.ID)
			if cid != "" {
				if run.seenCompactIDs == nil {
					run.seenCompactIDs = make(map[string]bool)
				}
				compactSeenBefore = run.seenCompactIDs[cid]
				run.seenCompactIDs[cid] = true
			}
			compactCopy := compact
			run.auxBuffer = append(run.auxBuffer, session.ExchangeAux{
				Seq:     run.plannedAssistantSeq,
				Line:    currentAssistantLine(run.responseText),
				Compact: &compactCopy,
			})
		}
	}
	if update.Type == agenttypes.EventTypeMessageChunk {
		if chunk, ok := update.Data.(agenttypes.MessageChunk); ok {
			needSep := chunk.Content != "" && needsResponseParagraphSeparator(run.responseText, run.lastUpdateType)
			run.responseText = appendResponseChunk(run.responseText, run.lastUpdateType, chunk.Content)
			run.lastUpdateType = string(update.Type)
			if needSep {
				chunk.Content = "\n\n" + chunk.Content
				clientUpdate.Data = chunk
			}
		}
	} else if update.Type == agenttypes.EventTypeContextUpdate {
		// Compaction refreshes arrive as context_update before the run's
		// message_done; keep the latest value so the persisted context window
		// reflects the post-compact size while preserving breakdown across
		// normal token growth.
		if contextUpdate, ok := update.Data.(agenttypes.ContextUpdate); ok && contextUpdate.ContextWindow.TotalTokens > 0 {
			run.lastContextWindow = contextUpdate.ContextWindow.PreserveBreakdownFrom(run.lastContextWindow)
		}
	} else if update.Type == agenttypes.EventTypeMessageDone {
		if done, ok := update.Data.(agenttypes.MessageDone); ok {
			if done.ContextWindow.TotalTokens > 0 {
				run.lastContextWindow = done.ContextWindow.PreserveBreakdownFrom(run.lastContextWindow)
			}
			run.turnTokenUsage = done.TokenUsage
		}
	} else if isResponseParagraphBoundary(update, foldedToolUpdate, toolCallSeenBefore || compactSeenBefore) {
		run.lastUpdateType = string(update.Type)
	}
	run.mu.Unlock()
	if foldedToolUpdate {
		clientUpdate.Type = agenttypes.EventTypeToolUpdate
		clientUpdate.Silent = true
	}
	if o.cfg.Watcher != nil {
		o.cfg.Watcher.MarkSessionActive(o.cfg.SessionKey)
	}
	if o.cfg.OnUpdate != nil {
		o.cfg.OnUpdate(clientUpdate)
	}
	if update.Type == agenttypes.EventTypeMessageDone {
		flushThought()
		o.finishRun(run)
	}
}

func (o *outOfTurnObserver) finishRun(run *outOfTurnRun) {
	if run == nil {
		return
	}
	o.mu.Lock()
	if run.finished || o.run != run {
		o.mu.Unlock()
		return
	}
	run.finished = true
	o.mu.Unlock()

	ctx := context.Background()
	if run.claudeSubagents != nil {
		run.claudeSubagents.FinishExcept(activeBackgroundSubagentIDs(o.cfg.Runtime))
	}

	run.mu.Lock()
	flushOutOfTurnThoughtLocked(run)
	finalResponseText := run.responseText
	finalContextWindow := run.lastContextWindow
	finalTokenUsage := run.turnTokenUsage
	hasContent := strings.TrimSpace(finalResponseText) != "" || len(run.auxBuffer) > 0
	if !hasContent {
		run.willNotPersist = true
	}
	run.mu.Unlock()
	if !hasContent {
		unregisterActiveTurn(o.cfg.RootID, o.cfg.SessionKey)
		log.Printf("[session/out_of_turn] silent_done root=%s session=%s agent=%s", o.cfg.RootID, o.cfg.SessionKey, o.cfg.Agent)
		o.cfg.Manager.ClearPendingExchangeAux(ctx, o.cfg.SessionKey)
		if finalContextWindow.TotalTokens > 0 {
			if err := o.cfg.Manager.UpdateLastContextWindow(ctx, run.session, finalContextWindow); err != nil {
				log.Printf("[session/out_of_turn] persist.context_window.error root=%s session=%s err=%v", o.cfg.RootID, o.cfg.SessionKey, err)
			}
		}
		if run.finishUse != nil {
			run.finishUse()
		}
		o.completeRun(run)
		if o.cfg.OnSilentDone != nil {
			o.cfg.OnSilentDone()
		} else if o.cfg.OnDone != nil {
			o.cfg.OnDone(nil)
		}
		return
	}

	resolvedModel := resolveRuntimeModel(run.session, o.cfg.Runtime, o.cfg.Model)
	resolvedEffort := resolveRuntimeEffort(o.cfg.Agent, run.session, o.cfg.Effort)
	resolvedFastService := resolveRuntimeFastService(o.cfg.Agent, run.session, o.cfg.FastService)
	modelDisplayName := o.service.resolveExchangeModelDisplayName(o.cfg.Agent, resolvedModel)
	exchangeCtx := session.WithExchangeModelDisplayName(ctx, modelDisplayName)
	agentExchangeCtx := session.WithExchangeTokenUsage(exchangeCtx, finalTokenUsage)

	var persistErr error
	if err := o.cfg.Manager.AddExchangeForAgent(agentExchangeCtx, run.session, "agent", finalResponseText, o.cfg.Agent, o.cfg.Mode, resolvedEffort, resolvedFastService); err != nil {
		log.Printf("[session/out_of_turn] persist.agent.error root=%s session=%s err=%v", o.cfg.RootID, o.cfg.SessionKey, err)
		persistErr = err
	}
	actualSeq := session.MaxExchangeSeq(run.session.Exchanges)
	run.persistMu.Lock()
	run.mu.Lock()
	flushOutOfTurnThoughtLocked(run)
	if persistErr == nil {
		run.persisted = true
		run.persistedAssistantSeq = actualSeq
	} else {
		run.willNotPersist = true
	}
	auxToPersist := append([]session.ExchangeAux(nil), run.auxBuffer...)
	run.mu.Unlock()
	if persistErr == nil && finalContextWindow.TotalTokens > 0 {
		if err := o.cfg.Manager.UpdateLastContextWindow(ctx, run.session, finalContextWindow); err != nil {
			log.Printf("[session/out_of_turn] persist.context_window.error root=%s session=%s err=%v", o.cfg.RootID, o.cfg.SessionKey, err)
		}
	}
	if persistErr == nil {
		for _, aux := range dedupeExchangeAuxBuffer(auxToPersist) {
			if actualSeq > 0 {
				aux.Seq = actualSeq
			}
			aux = hydratePendingToolCallAux(ctx, o.cfg.Manager, o.cfg.SessionKey, aux)
			if err := o.cfg.Manager.AddExchangeAux(ctx, o.cfg.SessionKey, aux); err != nil {
				log.Printf("[session/out_of_turn] persist.aux.error root=%s session=%s err=%v", o.cfg.RootID, o.cfg.SessionKey, err)
				persistErr = err
				break
			}
		}
	}
	run.persistMu.Unlock()
	if persistErr == nil {
		if err := o.cfg.Manager.UpdateAgentState(ctx, run.session, o.cfg.Agent, contextLineCount(run.session.Exchanges), o.cfg.Runtime.SessionID()); err != nil {
			log.Printf("[session/out_of_turn] persist.agent_state.error root=%s session=%s err=%v", o.cfg.RootID, o.cfg.SessionKey, err)
		}
	}
	log.Printf("[session/out_of_turn] done root=%s session=%s agent=%s text_len=%d aux=%d err=%v", o.cfg.RootID, o.cfg.SessionKey, o.cfg.Agent, len(finalResponseText), len(auxToPersist), persistErr)

	o.cfg.Manager.ClearPendingExchangeAux(ctx, o.cfg.SessionKey)
	if run.finishUse != nil {
		run.finishUse()
	}
	unregisterActiveTurn(o.cfg.RootID, o.cfg.SessionKey)

	o.completeRun(run)

	if o.cfg.OnDone != nil {
		o.cfg.OnDone(persistErr)
	}
}

// completeRun detaches run from the observer and closes its completion
// channel. It is called exactly once by the goroutine that marked run
// finished, so late/stale finish attempts can never close a newer run's
// completion channel.
func (o *outOfTurnObserver) completeRun(run *outOfTurnRun) {
	o.mu.Lock()
	if o.run == run {
		o.run = nil
	}
	done := run.done
	o.mu.Unlock()
	if done != nil {
		close(done)
	}
}
