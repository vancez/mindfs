package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"mindfs/server/internal/agent/logs"
	types "mindfs/server/internal/agent/types"
)

const (
	turnPollInterval     = 1200 * time.Millisecond
	bgTaskPollInterval   = 2500 * time.Millisecond
	subagentPollInterval = 1000 * time.Millisecond
	// refreshActiveStepsOffset (used as dirtyIdx) requests a tail fetch starting
	// at the earliest non-terminal cached step (falling back to the last step
	// when all steps are terminal) so parallel tool calls and background tasks
	// never miss WAITING or completion transitions while avoiding full 20MB+ fetches.
	refreshActiveStepsOffset = -2
)

var (
	// bgHandoffGrace holds the amber background-task indicator briefly when a
	// non-daemon background task finishes so the session transitions straight
	// into the blue replying indicator once the agent resumes out-of-turn.
	bgHandoffGrace = 5 * time.Second
	// subagentIdleGraceDelay gives a reused/previously-active subagent time to
	// start its new turn (or for a transient missing-conversation response to
	// clear) before the watcher treats an unchanged terminal/missing snapshot
	// as final. Any new activity cancels the grace wait.
	subagentIdleGraceDelay = 3 * time.Second
	// subagentTerminalSettleInterval waits briefly after a terminal cascade
	// status so a trailing planner text step that lands one poll late is
	// included in the child's final exchange instead of being lost or imported
	// separately.
	subagentTerminalSettleInterval = 150 * time.Millisecond
	bgHandoffPollInterval          = 400 * time.Millisecond
	autoApproveRetryDelay          = 500 * time.Millisecond
	// liveGenMetaRefreshMinInterval throttles live incremental
	// GetCascadeTrajectoryGeneratorMetadata refreshes when upstream omits
	// generatorMetadataIndex on StreamAgentStateUpdates frames.
	liveGenMetaRefreshMinInterval = 1500 * time.Millisecond
)

const (
	// defaultCancelSnapshotTimeout bounds the best-effort post-stop
	// GetCascadeTrajectory fetch used to finalize the cancel boundary.
	defaultCancelSnapshotTimeout = 500 * time.Millisecond
)

var (
	_ types.Session                 = (*session)(nil)
	_ types.EffortSetter            = (*session)(nil)
	_ types.BackgroundTaskTracker   = (*session)(nil)
	_ types.Steerer                 = (*session)(nil)
	_ types.SteerCapabilityReporter = (*session)(nil)
	_ types.SideQuestionPromoter    = (*session)(nil)
)

type session struct {
	runtime      *Runtime
	inst         *serverInstance
	agentName    string
	sessionKey   string
	rootPath     string
	cascadeID    string
	probe        bool
	sideQuestion bool

	mu                sync.Mutex
	model             string
	effort            string
	mode              string
	planMode          bool
	lastCascadeConfig json.RawMessage
	onUpdate          func(types.Event)
	contextWindow     types.ContextWindow
	activeCompact     *types.CompactNotice
	lastDropPreTokens int
	lastDropPostTokens int
	tracker           *stepTracker
	stepsCache        []TrajectoryStep
	trajectoryID      string
	lastStatus        string
	pendingAsks       map[string]pendingAskQuestion
	// cancelGen bumps on every CancelCurrentTurn so a terminal completion can
	// detect that its turn was canceled before emitting MessageDone.
	cancelGen uint64
	// canceledStepBoundary is the actual observed/upstream trajectory step
	// boundary at cancel time (max of applied cache and post-stop snapshot):
	// asks below it are from the canceled turn, while asks appended after it
	// (new user messages or out-of-turn continuations) stay answerable.
	canceledStepBoundary int
	// cancelFinalizePending is true between the cancel state transaction and
	// the post-stop boundary snapshot merge. Syncs started in that window are
	// dropped (and remembered via needPostCancelSync) instead of accepting asks
	// ahead of the true stopped boundary.
	cancelFinalizePending bool
	cancelFinalizeSeq     uint64
	cancelFinalizeCh      chan struct{}
	needPostCancelSync    bool
	// cancelBoundaryUnconfirmed is set when the post-stop snapshot failed; asks
	// need post-boundary USER_INPUT evidence before registering (planner output
	// from the canceled turn is not evidence).
	cancelBoundaryUnconfirmed bool
	// cancelTurnGen records turnGen at the cancel generation that left the
	// boundary unconfirmed; syncs with an unchanged turnGen treat USER_INPUT as
	// belonging to the canceled turn, not as post-cancel evidence.
	cancelTurnGen uint64
	// turnGen advances on every new SendMessage and cancel so snapshots fetched
	// before a lifecycle transition cannot complete a newer waiter.
	turnGen uint64
	// cancelSnapshotTimeout bounds the post-stop cancel snapshot fetch.
	cancelSnapshotTimeout time.Duration
	// canceledAskCallIDs tombstones ask_question tool calls that were canceled
	// (or observed only after cancellation). Their late in_progress/completed
	// tool updates must never overwrite the cancelled card.
	canceledAskCallIDs map[string]struct{}
	backgroundTasks    []types.BackgroundTask
	backgroundDaemons  map[string]bool
	bgHandoffUntil     time.Time
	bgTasksUnsupported bool
	// bgRefreshMu serializes background-task snapshot refreshes. Polls, child
	// watchers and turn boundaries all trigger refreshes; running them
	// concurrently lets an older upstream snapshot overwrite a newer one,
	// making dock entries disappear and reappear one by one.
	bgRefreshMu sync.Mutex
	// syncMu serializes trajectory snapshot application. The stream loop,
	// SendMessage's poll ticker, the out-of-turn poller and background-task
	// refresh kicks can all call syncTrajectoryAndState concurrently; applying
	// snapshots under this lock (plus syncSeq ordering) keeps an older fetch
	// from rolling back stepsCache/lastStatus or emitting regressed events.
	// It is never held across network RPCs or emit callbacks.
	syncMu         sync.Mutex
	appliedSyncSeq uint64
	// eventMu/eventQueue serialize event delivery without holding syncMu or
	// s.mu. Callers enqueue events in state-application order and drain them
	// after releasing state locks; a blocked callback only blocks its drainer.
	eventMu            sync.Mutex
	eventQueue         []queuedEvent
	eventDraining      bool
	genMetaOffset          int
	genMetaInit            bool
	genMetaUnsupported     bool
	sawGenMetaIndex        bool
	liveGenMetaOffset      int
	liveGenMetaRefreshing  bool
	liveGenMetaLastRefresh time.Time
	subagentGenOffsets map[string]int
	subagentTrackers   map[string]*stepTracker
	activeSubagents    map[string]types.BackgroundTask
	subagentStepsCount map[string]int
	// subagentSteps caches each child conversation's latest trajectory steps so
	// background tasks launched inside a subagent can resolve their tool card
	// call id and be located in the child session timeline.
	subagentSteps map[string][]TrajectoryStep
	// subagentToolTasks tracks commands currently running inside subagent
	// conversations so the parent background-task dock can show and locate
	// them in the child session timeline.
	subagentToolTasks   map[string]types.BackgroundTask
	activeTurn          *turnWaiter
	outOfTurnActive     bool
	outOfTurnSawContent bool
	lastIdleSteps       int
	closed              bool

	streamCtx    context.Context
	streamCancel context.CancelFunc
	streamDone   chan struct{}
	streamOnce   sync.Once
	subagentWG   sync.WaitGroup
	turnCanceler types.TurnCanceler
	debugLog     *logs.AgentLogger

	subSeq  atomic.Uint64
	syncSeq atomic.Uint64
}

type queuedEvent struct {
	event    types.Event
	hasEvent bool
	after    func()
}

type turnWaiter struct {
	sent              bool
	sawRunning        bool
	completing        bool
	canceled          bool
	startSteps        int
	startBoundary     int
	cancelUnconfirmed bool
	turnGen           uint64
	done              chan error
	doneOnce          sync.Once
}

func (w *turnWaiter) finish(err error) {
	if w == nil {
		return
	}
	w.doneOnce.Do(func() {
		w.done <- err
		close(w.done)
	})
}

// OpenSession opens, resumes, or forks a ConnectRPC Antigravity session on the shared server.
func (r *Runtime) OpenSession(ctx context.Context, opts OpenOptions) (types.Session, error) {
	if strings.TrimSpace(opts.SessionKey) == "" {
		return nil, errors.New("session key required")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	inst, err := r.EnsureInstance(ctx, opts)
	if err != nil {
		return nil, err
	}

	// Best-effort warm model catalog so StartCascade and CurrentModel have canonical IDs.
	_ = inst.models.ensureFresh(ctx, inst.client)

	modelID := strings.TrimSpace(opts.Model)
	effort := strings.TrimSpace(opts.Effort)
	resolvedEntry, hasModel := inst.models.resolve(modelID, effort)
	if modelID == "" && hasModel {
		modelID = resolvedEntry.ID
	}

	var (
		cascadeID    string
		initialStep  int
		initialSteps []TrajectoryStep
		trajID       string
		lastCfg      json.RawMessage
	)

	switch {
	case opts.SideQuestion && strings.TrimSpace(opts.ForkSessionID) != "":
		parentID := strings.TrimSpace(opts.ForkSessionID)
		_ = inst.client.LoadTrajectory(ctx, parentID)
		parentTraj, _ := inst.client.GetCascadeTrajectory(ctx, parentID)

		var forkStep *int
		if opts.ForkAtStepIndex != nil && *opts.ForkAtStepIndex >= 0 {
			si := *opts.ForkAtStepIndex
			useForkFrom := true
			if parentTraj != nil && len(parentTraj.Trajectory.Steps) > 0 {
				si, useForkFrom = resolveSideQuestionForkStepIndex(parentTraj.Trajectory.Steps, si)
			}
			if useForkFrom {
				v := si
				forkStep = &v
			}
		}
		cascadeID, err = inst.client.StartSideQuestionCascade(ctx, parentID, forkStep)
		if err != nil && forkStep != nil && shouldFallbackSideQuestionForkFrom(err) {
			log.Printf("[antigravity] StartCascade side-question forkFrom(step=%d) failed (%v); retrying with parent cascadeId=%s", *forkStep, err, parentID)
			cascadeID, err = inst.client.StartSideQuestionCascade(ctx, parentID, nil)
		}
		if err != nil {
			return nil, fmt.Errorf("start antigravity side question: %w", err)
		}
		if traj, terr := inst.client.GetCascadeTrajectory(ctx, cascadeID); terr == nil && traj != nil {
			initialSteps = traj.Trajectory.Steps
			initialStep = len(initialSteps)
			trajID = strings.TrimSpace(traj.Trajectory.TrajectoryID)
			lastCfg = extractLastCascadeConfig(traj)
		}
		if len(lastCfg) == 0 && parentTraj != nil {
			lastCfg = extractLastCascadeConfig(parentTraj)
		}

	case strings.TrimSpace(opts.ForkSessionID) != "":
		forkIdx := -1
		if opts.ForkAtStepIndex != nil {
			forkIdx = *opts.ForkAtStepIndex
		}
		cascadeID, err = inst.client.ForkConversation(ctx, opts.ForkSessionID, forkIdx)
		if err != nil {
			return nil, fmt.Errorf("fork antigravity conversation: %w", err)
		}
		if traj, terr := inst.client.GetCascadeTrajectory(ctx, cascadeID); terr == nil && traj != nil {
			initialSteps = traj.Trajectory.Steps
			initialStep = len(initialSteps)
			trajID = strings.TrimSpace(traj.Trajectory.TrajectoryID)
			lastCfg = extractLastCascadeConfig(traj)
		}

	case strings.TrimSpace(opts.ResumeSessionID) != "":
		cascadeID = strings.TrimSpace(opts.ResumeSessionID)
		_ = inst.client.LoadTrajectory(ctx, cascadeID)
		traj, terr := inst.client.GetCascadeTrajectory(ctx, cascadeID)
		if terr != nil {
			return nil, fmt.Errorf("resume antigravity conversation %s: %w", cascadeID, terr)
		}
		if traj != nil {
			initialSteps = traj.Trajectory.Steps
			initialStep = len(initialSteps)
			trajID = strings.TrimSpace(traj.Trajectory.TrajectoryID)
			lastCfg = extractLastCascadeConfig(traj)
		}

	default:
		reqEnum := ""
		if hasModel {
			reqEnum = resolvedEntry.Enum
		}
		cascadeID, err = inst.client.StartCascade(ctx, opts.RootPath, reqEnum)
		if err != nil {
			return nil, fmt.Errorf("start antigravity cascade: %w", err)
		}
		annotations := map[string]any{
			"lastUserViewTime": time.Now().UTC().Format("2006-01-02T15:04:05.999Z"),
		}
		if opts.PlanMode {
			annotations["planExecute"] = true
		}
		_ = inst.client.UpdateConversationAnnotations(ctx, cascadeID, annotations)
	}

	parentCtx := r.processCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	streamCtx, streamCancel := context.WithCancel(parentCtx)

	s := &session{
		runtime:            r,
		inst:               inst,
		agentName:          strings.TrimSpace(opts.AgentName),
		sessionKey:         opts.SessionKey,
		rootPath:           strings.TrimSpace(opts.RootPath),
		cascadeID:          cascadeID,
		probe:              opts.Probe,
		sideQuestion:       opts.SideQuestion,
		model:              modelID,
		effort:             effort,
		mode:               strings.TrimSpace(opts.Mode),
		planMode:           opts.PlanMode,
		lastCascadeConfig:  lastCfg,
		tracker:            newStepTracker(cascadeID, initialStep, subagentAttribution{}),
		stepsCache:         compactCachedTrajectorySteps(initialSteps, initialStep, initialStep, 0),
		lastIdleSteps:      initialStep,
		trajectoryID:       trajID,
		pendingAsks:        make(map[string]pendingAskQuestion),
		canceledAskCallIDs: make(map[string]struct{}),
		backgroundDaemons:  make(map[string]bool),
		subagentGenOffsets: make(map[string]int),
		subagentTrackers:   make(map[string]*stepTracker),
		activeSubagents:    make(map[string]types.BackgroundTask),
		subagentStepsCount: make(map[string]int),
		subagentSteps:      make(map[string][]TrajectoryStep),
		subagentToolTasks:  make(map[string]types.BackgroundTask),
		streamCtx:          streamCtx,
		streamCancel:       streamCancel,
		streamDone:         make(chan struct{}),
		debugLog:           logs.NewAgentLogger(opts.RootPath, opts.SessionKey, opts.AgentName),
	}

	if initialStep >= 100 {
		// Cold-attaching a long trajectory transiently decodes tens of MiB
		// before compactCachedTrajectorySteps strips historical payloads.
		// Release those freed spans back to the OS immediately instead of
		// waiting for Go's lazy scavenger.
		debug.FreeOSMemory()
	}

	if !opts.Probe {
		if initialStep == 0 {
			s.genMetaInit = true
		} else {
			seedCtx, seedCancel := context.WithTimeout(ctx, 2*time.Second)
			s.seedGeneratorMetadataOffset(seedCtx)
			seedCancel()
		}
		s.ensureStreamLoopStarted()
	} else {
		close(s.streamDone)
	}
	return s, nil
}

func (s *session) ensureStreamLoopStarted() {
	s.streamOnce.Do(func() {
		go func() {
			defer close(s.streamDone)
			s.runStreamLoop()
		}()
	})
}

func (s *session) SessionID() string {
	return s.cascadeID
}

func (s *session) ProcessID() int {
	if s == nil || s.inst == nil {
		return 0
	}
	return s.inst.pid
}

func (s *session) CurrentModel() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.model != "" {
		return s.model
	}
	if s.inst != nil && s.inst.models != nil {
		return s.inst.models.defaultModelID()
	}
	return ""
}

func (s *session) SetModel(ctx context.Context, model string) error {
	trimmed := strings.TrimSpace(model)
	if trimmed == "" {
		return nil
	}
	if s.inst != nil && s.inst.models != nil {
		_ = s.inst.models.ensureFresh(ctx, s.inst.client)
	}
	s.mu.Lock()
	s.model = trimmed
	s.mu.Unlock()
	return nil
}

func (s *session) SetEffort(ctx context.Context, effort string) error {
	norm := normalizeEffortName(effort)
	if s.inst != nil && s.inst.models != nil {
		_ = s.inst.models.ensureFresh(ctx, s.inst.client)
	}
	s.mu.Lock()
	s.effort = norm
	if norm != "" && s.inst != nil && s.inst.models != nil {
		if resolved, ok := s.inst.models.resolve(s.model, norm); ok && resolved.ID != "" {
			s.model = resolved.ID
		}
	}
	s.mu.Unlock()
	return nil
}

func (s *session) ListModels(ctx context.Context) (types.ModelList, error) {
	if s.inst == nil || s.inst.client == nil || s.inst.models == nil {
		return types.ModelList{}, errors.New("antigravity session not initialized")
	}
	if err := s.inst.models.ensureFresh(ctx, s.inst.client); err != nil {
		return types.ModelList{}, err
	}
	return s.inst.models.toModelList(s.CurrentModel()), nil
}

func (s *session) SetMode(_ context.Context, mode string) error {
	s.mu.Lock()
	s.mode = strings.TrimSpace(mode)
	s.mu.Unlock()
	return nil
}

func (s *session) SetPlanMode(ctx context.Context, enabled bool) error {
	s.mu.Lock()
	s.planMode = enabled
	cid := s.cascadeID
	client := s.inst.client
	s.mu.Unlock()

	if client != nil && cid != "" {
		_ = client.UpdateConversationAnnotations(ctx, cid, map[string]any{
			"planExecute": enabled,
		})
	}
	return nil
}

func (s *session) ListModes(_ context.Context) (types.ModeList, error) {
	s.mu.Lock()
	cur := s.mode
	s.mu.Unlock()
	if cur == "" {
		cur = "auto"
	}
	return types.ModeList{
		CurrentModeID: cur,
		Modes: []types.ModeInfo{
			{ID: "auto", Name: "Auto", Description: "Auto-approve safe workspace actions"},
			{ID: "accept-edits", Name: "Accept Edits", Description: "Approve file edits automatically"},
			{ID: "plan", Name: "Plan", Description: "Plan before editing"},
		},
	}, nil
}

func (s *session) ListCommands(ctx context.Context) (types.CommandList, error) {
	if s.inst == nil || s.inst.client == nil || s.inst.commands == nil {
		return types.CommandList{}, errors.New("antigravity session not initialized")
	}
	if err := s.inst.commands.ensureFresh(ctx, s.inst.client, s.inst.models); err != nil {
		return types.CommandList{}, err
	}
	return s.inst.commands.list(), nil
}

func (s *session) OnUpdate(onUpdate func(types.Event)) {
	s.mu.Lock()
	s.onUpdate = onUpdate
	s.mu.Unlock()
}

func (s *session) ContextWindow(_ context.Context) (types.ContextWindow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.contextWindow.Clone(), nil
}

func (s *session) HasBackgroundTasks() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.backgroundTasks) > 0
}

func (s *session) BackgroundTasks() []types.BackgroundTask {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.backgroundTasks) == 0 {
		return nil
	}
	out := make([]types.BackgroundTask, len(s.backgroundTasks))
	copy(out, s.backgroundTasks)
	return out
}

func (s *session) emitDirect(ev types.Event) {
	s.mu.Lock()
	cb := s.onUpdate
	s.mu.Unlock()
	if cb != nil {
		cb(ev)
	}
}

func (s *session) enqueueEvents(events []types.Event) {
	if len(events) == 0 {
		return
	}
	s.eventMu.Lock()
	for _, ev := range events {
		s.eventQueue = append(s.eventQueue, queuedEvent{event: ev, hasEvent: true})
	}
	s.eventMu.Unlock()
}

func (s *session) enqueueEvent(ev types.Event) {
	s.enqueueQueued(queuedEvent{event: ev, hasEvent: true})
}

func (s *session) enqueueEventWithAfter(ev types.Event, after func()) {
	s.enqueueQueued(queuedEvent{event: ev, hasEvent: true, after: after})
}

func (s *session) enqueueQueued(item queuedEvent) {
	s.eventMu.Lock()
	s.eventQueue = append(s.eventQueue, item)
	s.eventMu.Unlock()
}

// drainEvents delivers queued events in order. If another goroutine is already
// draining (possibly blocked in a slow callback), the caller returns after
// enqueueing instead of waiting on that callback.
func (s *session) drainEvents() {
	s.eventMu.Lock()
	if s.eventDraining {
		s.eventMu.Unlock()
		return
	}
	s.eventDraining = true
	s.eventMu.Unlock()
	for {
		s.eventMu.Lock()
		if len(s.eventQueue) == 0 {
			s.eventDraining = false
			s.eventMu.Unlock()
			return
		}
		item := s.eventQueue[0]
		s.eventQueue[0] = queuedEvent{}
		s.eventQueue = s.eventQueue[1:]
		s.eventMu.Unlock()
		if item.hasEvent {
			s.emitDirect(item.event)
		}
		if item.after != nil {
			item.after()
		}
	}
}

func (s *session) emit(ev types.Event) {
	s.enqueueEvent(ev)
	s.drainEvents()
}

func (s *session) cancelSnapshotDuration() time.Duration {
	if s != nil && s.cancelSnapshotTimeout > 0 {
		return s.cancelSnapshotTimeout
	}
	return defaultCancelSnapshotTimeout
}

func (s *session) scheduleSync() {
	if s == nil || s.streamCtx == nil || s.streamCtx.Err() != nil {
		return
	}
	go s.pollTrajectoryAndState(s.streamCtx)
}

// waitForCancelFinalize waits (bounded by cancelSnapshotTimeout and ctx) for a
// concurrent CancelCurrentTurn post-stop boundary finalization to finish, so a
// new turn does not race the finalize snapshot.
func (s *session) waitForCancelFinalize(ctx context.Context) error {
	if s == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	timer := time.NewTimer(s.cancelSnapshotDuration())
	defer timer.Stop()
	for {
		s.mu.Lock()
		pending := s.cancelFinalizePending
		ch := s.cancelFinalizeCh
		s.mu.Unlock()
		if !pending || ch == nil {
			return nil
		}
		var streamDone <-chan struct{}
		if s.streamCtx != nil {
			streamDone = s.streamCtx.Done()
		}
		select {
		case <-ch:
			continue
		case <-ctx.Done():
			return ctx.Err()
		case <-streamDone:
			return errors.New("antigravity session closed")
		case <-timer.C:
			return nil
		}
	}
}

// resolveCancelBaseline performs a bounded best-effort offline snapshot when a
// previous cancel boundary could not be confirmed, so a new SendMessage turn
// starts from a trustworthy boundary instead of treating lagging canceled-turn
// USER_INPUT steps as new-turn activity.
func (s *session) resolveCancelBaseline(ctx context.Context) {
	if s == nil || ctx == nil {
		return
	}
	s.mu.Lock()
	unconfirmed := s.cancelBoundaryUnconfirmed && !s.cancelFinalizePending
	baseBoundary := s.canceledStepBoundary
	cancelGen := s.cancelGen
	turnGen := s.turnGen
	s.mu.Unlock()
	if !unconfirmed {
		return
	}
	steps, ok := s.fetchCancelTrajectorySnapshot(ctx)
	if !ok {
		return
	}
	s.syncMu.Lock()
	s.mu.Lock()
	if s.cancelBoundaryUnconfirmed && s.cancelGen == cancelGen && s.turnGen == turnGen {
		s.mergeCancelSnapshotLocked(steps, baseBoundary, turnGen)
		s.cancelBoundaryUnconfirmed = false
	}
	s.mu.Unlock()
	s.syncMu.Unlock()
}

func (s *session) SendMessage(ctx context.Context, content string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	s.ensureStreamLoopStarted()

	turnCtx, turnID := s.turnCanceler.Begin(ctx)
	defer s.turnCanceler.End(turnID)
	if err := s.waitForCancelFinalize(turnCtx); err != nil {
		return err
	}
	s.resolveCancelBaseline(turnCtx)

	// Warm slash commands when user invokes a /command.
	if strings.HasPrefix(strings.TrimSpace(content), "/") && s.inst.commands != nil {
		_ = s.inst.commands.ensureFresh(turnCtx, s.inst.client, s.inst.models)
	}
	if s.inst.models != nil {
		_ = s.inst.models.ensureFresh(turnCtx, s.inst.client)
	}
	if err := turnCtx.Err(); err != nil {
		return err
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errors.New("antigravity session closed")
	}
	modelID := s.model
	effort := s.effort
	baseCfg := s.lastCascadeConfig
	startSteps := len(s.stepsCache)
	startBoundary := startSteps
	if s.canceledStepBoundary > startBoundary {
		startBoundary = s.canceledStepBoundary
	}
	s.turnGen++
	waiter := &turnWaiter{
		startSteps:        startSteps,
		startBoundary:     startBoundary,
		cancelUnconfirmed: s.cancelBoundaryUnconfirmed,
		canceled:          turnCtx.Err() != nil,
		turnGen:           s.turnGen,
		done:              make(chan error, 1),
	}
	s.activeTurn = waiter
	s.outOfTurnActive = false
	s.outOfTurnSawContent = false
	s.bgHandoffUntil = time.Time{}
	s.activeCompact = nil
	s.lastDropPreTokens = 0
	s.lastDropPostTokens = 0
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		if s.activeTurn == waiter {
			s.activeTurn = nil
		}
		s.mu.Unlock()
	}()

	var cascadeCfg map[string]any
	if s.inst.models != nil {
		if entry, ok := s.inst.models.resolve(modelID, effort); ok {
			cascadeCfg = buildCascadeConfig(entry, baseCfg)
		}
	}
	items := s.inst.commands.buildMessageItems(content)

	if s.debugLog != nil {
		if raw, merr := json.Marshal(map[string]any{
			"event":   "send_message",
			"cascade": s.cascadeID,
			"model":   modelID,
			"effort":  effort,
			"len":     len(content),
		}); merr == nil {
			s.debugLog.AppendRaw(raw)
		}
	}
	s.mu.Lock()
	needSeedGenMeta := !s.genMetaInit && !s.genMetaUnsupported
	s.mu.Unlock()
	if needSeedGenMeta {
		seedCtx, seedCancel := context.WithTimeout(turnCtx, 2*time.Second)
		s.seedGeneratorMetadataOffset(seedCtx)
		seedCancel()
	}
	if err := turnCtx.Err(); err != nil {
		waiter.finish(err)
		return err
	}
	if err := s.inst.client.SendUserCascadeMessage(turnCtx, s.cascadeID, items, cascadeCfg); err != nil {
		waiter.finish(err)
		return err
	}
	s.mu.Lock()
	waiter.sent = true
	s.mu.Unlock()

	// Poll once quickly after send in case the response completes faster than stream frames.
	pollTicker := time.NewTicker(turnPollInterval)
	defer pollTicker.Stop()

	for {
		select {
		case err := <-waiter.done:
			return err
		case <-turnCtx.Done():
			_ = s.cancelUpstreamInvocation()
			return turnCtx.Err()
		case <-s.streamCtx.Done():
			return errors.New("antigravity session closed")
		case <-pollTicker.C:
			s.pollTrajectoryAndState(turnCtx)
		}
	}
}

func (s *session) SupportsSteer() bool {
	if s == nil || s.inst == nil || s.inst.client == nil {
		return false
	}
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	return !closed
}

// PromoteSideQuestion promotes a native Antigravity side-question cascade into
// a standalone top-level cascade via ForkConversation(sideID, -1) so upstream
// emits the promoted <fork_notice> clearing the side-question guardrail.
func (s *session) PromoteSideQuestion(ctx context.Context) (string, error) {
	if s == nil || s.inst == nil || s.inst.client == nil {
		return "", errors.New("antigravity client unavailable")
	}
	s.mu.Lock()
	closed := s.closed
	cid := strings.TrimSpace(s.cascadeID)
	s.mu.Unlock()
	if closed {
		return "", errors.New("antigravity session closed")
	}
	if cid == "" {
		return "", errors.New("antigravity cascade id empty")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return s.inst.client.ForkConversation(ctx, cid, -1)
}

// resolveSideQuestionForkStepIndex snaps a requested step index in the parent
// cascade to a valid turn boundary for StartCascade(CORTEX_TRAJECTORY_TYPE_SIDE_QUESTION).
// If requested targets the latest turn (or no valid earlier boundary exists),
// useForkFrom is false so StartCascade uses baseTrajectoryIdentifier.cascadeId.
func resolveSideQuestionForkStepIndex(steps []TrajectoryStep, requested int) (int, bool) {
	n := len(steps)
	if n == 0 {
		return requested, requested >= 0
	}
	if requested < 0 || requested >= n-1 {
		return n - 1, false
	}
	end := requested
	for end+1 < n && steps[end+1].Type != "CORTEX_STEP_TYPE_USER_INPUT" {
		end++
	}
	for end >= 0 && steps[end].Type == "CORTEX_STEP_TYPE_USER_INPUT" {
		end--
	}
	if end < 0 || end >= n-1 {
		return n - 1, false
	}
	return end, true
}

func shouldFallbackSideQuestionForkFrom(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	lower := strings.ToLower(err.Error())
	for _, needle := range []string{
		"subagent",
		"forking is not supported",
		"turn boundary",
		"forkfrom",
		"fork_from",
		"invalid step",
		"step index",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

// SteerMessage sends a MESSAGE_DELIVERY_STRATEGY_NEXT_INVOCATION user message
// while a turn is active, without creating a new waiter or canceling the
// running invocation. Existing trajectory sync surfaces subsequent steps.
func (s *session) SteerMessage(ctx context.Context, content string) error {
	if s == nil || s.inst == nil || s.inst.client == nil {
		return types.ErrSteerUnsupported
	}
	if ctx == nil {
		ctx = context.Background()
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return types.ErrSteerNoActiveTurn
	}
	active := (s.activeTurn != nil && s.activeTurn.sent && !s.activeTurn.canceled && !s.activeTurn.completing) || s.outOfTurnActive
	if !active {
		s.mu.Unlock()
		return types.ErrSteerNoActiveTurn
	}
	modelID := s.model
	effort := s.effort
	baseCfg := s.lastCascadeConfig
	cid := s.cascadeID
	s.mu.Unlock()

	var cascadeCfg map[string]any
	if s.inst.models != nil {
		if entry, ok := s.inst.models.resolve(modelID, effort); ok {
			cascadeCfg = buildCascadeConfig(entry, baseCfg)
		}
	}
	var items []map[string]any
	if s.inst.commands != nil {
		items = s.inst.commands.buildMessageItems(content)
	} else {
		items = []map[string]any{{"text": content}}
	}

	if s.debugLog != nil {
		if raw, merr := json.Marshal(map[string]any{
			"event":            "steer_message",
			"cascade":          cid,
			"model":            modelID,
			"effort":           effort,
			"deliveryStrategy": DeliveryStrategyNextInvocation,
			"len":              len(content),
		}); merr == nil {
			s.debugLog.AppendRaw(raw)
		}
	}

	if err := s.inst.client.SendUserCascadeMessageWithDeliveryStrategy(ctx, cid, items, cascadeCfg, DeliveryStrategyNextInvocation); err != nil {
		return err
	}
	s.scheduleSync()
	return nil
}

func (s *session) CancelCurrentTurn() error {
	s.turnCanceler.Cancel()

	// Phase 1: state transaction only (no RPCs under syncMu). Capture pending
	// asks, tombstone cached WAITING asks and mark syncs started in the
	// finalize window so they cannot accept asks ahead of the stopped boundary.
	s.syncMu.Lock()
	s.mu.Lock()
	s.cancelGen++
	s.turnGen++
	cancelTurnGen := s.turnGen
	s.cancelTurnGen = cancelTurnGen
	if s.activeTurn != nil {
		s.activeTurn.canceled = true
	}
	if len(s.stepsCache) > s.canceledStepBoundary {
		s.canceledStepBoundary = len(s.stepsCache)
	}
	baseBoundary := s.canceledStepBoundary
	pending := make([]pendingAskQuestion, 0, len(s.pendingAsks))
	for key, ask := range s.pendingAsks {
		if ask.CascadeID != "" && ask.CascadeID != s.cascadeID {
			continue
		}
		pending = append(pending, ask)
		callID := firstNonEmpty(ask.CallID, key)
		s.markCanceledAskLocked(callID)
		delete(s.pendingAsks, key)
	}
	for idx, step := range s.stepsCache {
		if stepIsWaitingAskQuestion(step) {
			s.markCanceledAskLocked(stepCallID(step, idx))
		}
	}
	s.cancelFinalizeSeq++
	finalizeSeq := s.cancelFinalizeSeq
	finalizeCh := make(chan struct{})
	s.cancelFinalizeCh = finalizeCh
	s.cancelFinalizePending = true
	s.needPostCancelSync = false
	s.mu.Unlock()

	sort.Slice(pending, func(i, j int) bool { return pending[i].CallID < pending[j].CallID })
	events := make([]types.Event, 0, len(pending))
	for _, ask := range pending {
		events = append(events, canceledAskEvent(s.cascadeID, ask.CallID))
	}
	// Enqueue while holding syncMu so no later sync can enqueue stale ask
	// events ahead of the cancelled updates; delivery happens outside the lock.
	s.enqueueEvents(events)
	s.syncMu.Unlock()

	// Phase 2: surface the cancelled cards immediately, then stop upstream.
	s.drainEvents()
	err := s.cancelUpstreamInvocation()

	// Phase 3: best-effort post-stop snapshot extends the boundary/tombstones
	// after the upstream invocation has actually stopped. No syncMu is held
	// across this RPC; syncs during finalize are dropped and re-run afterwards.
	baseCtx := s.streamCtx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	snapSteps, snapOK := s.fetchCancelTrajectorySnapshot(baseCtx)

	s.syncMu.Lock()
	s.mu.Lock()
	needSync := false
	if s.cancelFinalizeSeq == finalizeSeq {
		if snapOK {
			s.mergeCancelSnapshotLocked(snapSteps, baseBoundary, cancelTurnGen)
			s.cancelBoundaryUnconfirmed = false
		} else {
			s.cancelBoundaryUnconfirmed = true
		}
		if s.pendingAsks == nil {
			s.pendingAsks = make(map[string]pendingAskQuestion)
		}
		needSync = s.needPostCancelSync
		s.needPostCancelSync = false
		s.cancelFinalizePending = false
		s.cancelFinalizeCh = nil
	}
	s.mu.Unlock()
	s.syncMu.Unlock()
	close(finalizeCh)
	if needSync {
		s.scheduleSync()
	}
	return err
}

// fetchCancelTrajectorySnapshot captures the upstream trajectory after
// cancelUpstreamInvocation. Failures return ok=false so callers can mark the
// cancel boundary unconfirmed and require post-cancel evidence before asks.
func (s *session) fetchCancelTrajectorySnapshot(baseCtx context.Context) ([]TrajectoryStep, bool) {
	if s == nil || s.inst == nil || s.inst.client == nil || strings.TrimSpace(s.cascadeID) == "" {
		return nil, false
	}
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(baseCtx, s.cancelSnapshotDuration())
	defer cancel()
	resp, err := s.inst.client.GetCascadeTrajectory(ctx, s.cascadeID)
	if err != nil || resp == nil {
		return nil, false
	}
	return resp.Trajectory.Steps, true
}

// mergeCancelSnapshotLocked finalizes the cancel step boundary from the
// post-stop snapshot. If a new SendMessage turn started while the snapshot was
// in flight, only steps before that turn's first USER_INPUT are marked stale;
// asks after the new input remain answerable. Without a turn change, the
// stopped snapshot extends the boundary and tombstones all WAITING asks it
// contains (out-of-turn continuations during this window share the same
// trajectory shape and are documented as a residual race).
func (s *session) mergeCancelSnapshotLocked(snapSteps []TrajectoryStep, baseBoundary int, cancelTurnGen uint64) {
	snapLen := len(snapSteps)
	effectiveBoundary := snapLen
	if s.turnGen != cancelTurnGen {
		if splitIdx := firstUserInputStepIndexAtOrAfter(snapSteps, baseBoundary); splitIdx >= 0 {
			effectiveBoundary = splitIdx
		}
	}
	if effectiveBoundary < baseBoundary {
		effectiveBoundary = baseBoundary
	}
	if effectiveBoundary > s.canceledStepBoundary {
		s.canceledStepBoundary = effectiveBoundary
	}
	limit := effectiveBoundary
	if limit > len(snapSteps) {
		limit = len(snapSteps)
	}
	for idx := 0; idx < limit; idx++ {
		if stepIsWaitingAskQuestion(snapSteps[idx]) {
			s.markCanceledAskLocked(stepCallID(snapSteps[idx], idx))
		}
	}
}

func (s *session) cancelUpstreamInvocation() error {
	if s == nil || s.inst == nil || s.inst.client == nil {
		return nil
	}
	s.mu.Lock()
	hasDaemon := false
	for _, isDaemon := range s.backgroundDaemons {
		if isDaemon {
			hasDaemon = true
			break
		}
	}
	cid := s.cascadeID
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return s.inst.client.CancelCascadeInvocation(ctx, cid, !hasDaemon)
}

func (s *session) AnswerQuestion(ctx context.Context, answer types.AskUserAnswer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	requestedKey := strings.TrimSpace(answer.ToolUseID)
	s.mu.Lock()
	if requestedKey != "" && s.isCanceledAskLocked(requestedKey) {
		s.mu.Unlock()
		return errors.New("ask_question was cancelled")
	}
	var pending pendingAskQuestion
	var matchedKey string
	askStillWaiting := func(item pendingAskQuestion) bool {
		steps := s.stepsCache
		if item.CascadeID != "" && item.CascadeID != s.cascadeID {
			steps = s.subagentSteps[item.CascadeID]
		}
		if item.StepIndex >= 0 && item.StepIndex < len(steps) &&
			stepCallID(steps[item.StepIndex], item.StepIndex) == item.CallID &&
			!stepIsWaitingAskQuestion(steps[item.StepIndex]) {
			return false
		}
		return true
	}
	if requestedKey != "" {
		if item, ok := s.pendingAsks[requestedKey]; ok {
			if !askStillWaiting(item) {
				delete(s.pendingAsks, requestedKey)
				s.mu.Unlock()
				return errors.New("ask_question is no longer pending")
			}
			pending = item
			matchedKey = requestedKey
		}
	}
	if matchedKey == "" && len(s.pendingAsks) == 1 {
		for k, item := range s.pendingAsks {
			if !askStillWaiting(item) {
				delete(s.pendingAsks, k)
				s.mu.Unlock()
				return errors.New("ask_question is no longer pending")
			}
			pending = item
			matchedKey = k
			break
		}
	}
	s.mu.Unlock()

	if matchedKey == "" {
		return types.ErrAskUserUnsupported
	}

	targetCascadeID := firstNonEmpty(pending.CascadeID, s.cascadeID)
	interaction := buildAskQuestionInteractionResponse(pending, answer)
	if err := s.inst.client.HandleCascadeUserInteraction(ctx, targetCascadeID, interaction); err != nil {
		return fmt.Errorf("submit ask_question interaction: %w", err)
	}

	s.syncMu.Lock()
	s.mu.Lock()
	canceled := s.isCanceledAskLocked(pending.CallID)
	delete(s.pendingAsks, matchedKey)
	s.mu.Unlock()
	if canceled {
		s.syncMu.Unlock()
		// CancelCurrentTurn already emitted the cancelled card (or suppressed
		// this stale ask); never overwrite it with a late completed update.
		return errors.New("ask_question was cancelled")
	}
	doneTC := types.ToolCall{
		CallID:  pending.CallID,
		Title:   "Ask User Question",
		Status:  "completed",
		Kind:    types.ToolKindAskUser,
		RawType: "ask_question",
	}
	if pending.Attr.ParentToolUseID != "" || pending.Attr.TaskID != "" {
		doneTC.Meta = map[string]any{}
		if pending.Attr.ParentToolUseID != "" {
			doneTC.Meta["parentToolUseId"] = pending.Attr.ParentToolUseID
		}
		if pending.Attr.TaskID != "" {
			doneTC.Meta["taskId"] = pending.Attr.TaskID
		}
		if pending.Attr.SubagentType != "" {
			doneTC.Meta["subagentType"] = pending.Attr.SubagentType
		}
		if pending.Attr.TaskDescription != "" {
			doneTC.Meta["taskDescription"] = pending.Attr.TaskDescription
		}
	}
	s.enqueueEvent(types.Event{
		Type:      types.EventTypeToolUpdate,
		SessionID: s.cascadeID,
		Data:      doneTC,
	})
	s.syncMu.Unlock()
	s.drainEvents()
	return nil
}

func (s *session) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	active := s.activeTurn
	s.activeTurn = nil
	s.mu.Unlock()

	if active != nil {
		active.finish(errors.New("antigravity session closed"))
	}
	if s.streamCancel != nil {
		s.streamCancel()
	}
	if s.streamDone != nil {
		select {
		case <-s.streamDone:
		case <-time.After(2 * time.Second):
		}
	}
	s.subagentWG.Wait()
	return nil
}

func (s *session) runStreamLoop() {
	go func() {
		for {
			s.mu.Lock()
			fastPoll := !s.bgHandoffUntil.IsZero() || s.outOfTurnActive
			s.mu.Unlock()
			interval := bgTaskPollInterval
			if fastPoll {
				interval = bgHandoffPollInterval
			}
			timer := time.NewTimer(interval)
			select {
			case <-s.streamCtx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			s.mu.Lock()
			shouldPoll := s.activeTurn != nil || s.outOfTurnActive || len(s.backgroundTasks) > 0 || !s.bgHandoffUntil.IsZero() || len(s.activeSubagents) > 0
			s.mu.Unlock()
			if shouldPoll {
				pollCtx, cancel := context.WithTimeout(s.streamCtx, 3*time.Second)
				s.refreshBackgroundTasksWithHandoff(pollCtx, true)
				cancel()
				s.mu.Lock()
				checkTrajectory := s.activeTurn == nil && (s.outOfTurnActive || len(s.backgroundTasks) > 0 || !s.bgHandoffUntil.IsZero() || len(s.activeSubagents) > 0)
				s.mu.Unlock()
				if checkTrajectory {
					// Catch out-of-turn continuations and completion promptly even if stream reconnects.
					s.pollTrajectoryAndState(s.streamCtx)
				}
			}
		}
	}()

	backoff := 500 * time.Millisecond
	for {
		if s.streamCtx.Err() != nil {
			return
		}
		startedAt := time.Now()
		frames := s.consumeStateStreamOnce()
		if s.streamCtx.Err() != nil {
			return
		}
		if frames > 0 && time.Since(startedAt) >= 2*time.Second {
			backoff = 500 * time.Millisecond
		} else {
			backoff *= 2
			if backoff > 10*time.Second {
				backoff = 10 * time.Second
			}
		}
		timer := time.NewTimer(backoff)
		select {
		case <-s.streamCtx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// earliestActiveStepOffset returns the smallest step index >= baseIdx in steps
// that is not yet in a terminal status, falling back to len(steps)-1 when every
// step from baseIdx onward is terminal. Stale GENERIC steps that stayed RUNNING
// across a prior IDLE boundary (idleFloor) are skipped so long sessions with
// backgrounded generic tool steps do not drag every tail fetch back to earlier
// turns, while earlier parallel tool calls in the current turn remain covered.
func earliestActiveStepOffset(steps []TrajectoryStep, baseIdx int, idleFloor int) int {
	if len(steps) == 0 {
		return -1
	}
	if baseIdx < 0 {
		baseIdx = 0
	}
	if baseIdx >= len(steps) {
		return len(steps) - 1
	}
	for i := baseIdx; i < len(steps); i++ {
		if isTerminalStepStatus(steps[i].Status) {
			continue
		}
		if i < idleFloor && isStaleBackgroundGenericStep(steps[i]) {
			continue
		}
		return i
	}
	return len(steps) - 1
}

func isStaleBackgroundGenericStep(step TrajectoryStep) bool {
	return step.Type == "CORTEX_STEP_TYPE_GENERIC_TOOL_CALL" &&
		step.Status == "CORTEX_STEP_STATUS_RUNNING" &&
		step.RequestedInteraction == nil
}

// isStaleContextUsageIndex reports whether a live stream contextWindowUsage
// frame belongs to a generator metadata entry older than the latest already
// consumed from GetCascadeTrajectoryGeneratorMetadata (consumedOffset is
// exclusive, so the latest consumed 0-based index is consumedOffset-1).
// When sawIndex is true, an omitted generatorMetadataIndex represents proto3
// zero (index 0), which is stale once consumedOffset >= 2.
func isStaleContextUsageIndex(cwu *UpstreamContextWindowUsage, consumedOffset int, sawIndex bool) bool {
	if cwu == nil || consumedOffset <= 0 {
		return false
	}
	if cwu.GeneratorMetadataIndex != nil {
		return int(*cwu.GeneratorMetadataIndex) < consumedOffset-1
	}
	return sawIndex && consumedOffset >= 2
}

// applyContextWindowLocked merges an incoming ContextWindow into
// s.contextWindow under s.mu, updates compaction drop bookkeeping, and enqueues
// any resulting Compact / ContextUpdate events into s.eventQueue while s.mu is
// still held. Callers must call s.drainEvents() after releasing s.mu when true.
func (s *session) applyContextWindowLocked(cw types.ContextWindow, fromMetadata bool) bool {
	if cw.TotalTokens <= 0 && cw.ModelContextWindow <= 0 && cw.Breakdown == nil {
		return false
	}
	var compactBackfill *types.CompactNotice
	prevTokens := s.contextWindow.TotalTokens
	if fromMetadata {
		cw = mergeContextWindow(s.contextWindow, cw)
	} else {
		cw = cw.PreserveBreakdownFrom(s.contextWindow)
	}
	changed := !cw.Equal(s.contextWindow)
	s.contextWindow = cw.Clone()
	if cw.TotalTokens > 0 && prevTokens > 0 && cw.TotalTokens < prevTokens {
		if s.activeCompact != nil && s.activeCompact.PostTokens == 0 {
			if s.activeCompact.PreTokens == 0 {
				s.activeCompact.PreTokens = prevTokens
			}
			s.activeCompact.PostTokens = cw.TotalTokens
			if s.activeCompact.Status != "running" {
				noticeCopy := *s.activeCompact
				compactBackfill = &noticeCopy
			}
		} else if s.activeCompact == nil {
			s.lastDropPreTokens = prevTokens
			s.lastDropPostTokens = cw.TotalTokens
		}
	} else if cw.TotalTokens > 0 && s.lastDropPreTokens > 0 && cw.TotalTokens > s.lastDropPostTokens {
		// Context grew again without a checkpoint consuming the
		// earlier drop; clear it so estimation jitter cannot be
		// misattributed to a later checkpoint.
		s.lastDropPreTokens = 0
		s.lastDropPostTokens = 0
	}
	enqueued := false
	if compactBackfill != nil {
		s.enqueueEvent(types.Event{
			Type:      types.EventTypeCompact,
			SessionID: s.cascadeID,
			Data:      *compactBackfill,
		})
		enqueued = true
	}
	if changed {
		s.enqueueEvent(types.Event{
			Type:      types.EventTypeContextUpdate,
			SessionID: s.cascadeID,
			Data: types.ContextUpdate{
				ContextWindow: cw,
			},
		})
		enqueued = true
	}
	return enqueued
}

func (s *session) applyStreamEstimateFallback(cwu *UpstreamContextWindowUsage, onlyIfEmptyOrCompacting bool) {
	if cwu == nil {
		return
	}
	cw := types.ContextWindow{
		TotalTokens:        int(cwu.EstimatedTokensUsed),
		ModelContextWindow: int(cwu.MaxContextTokens),
	}
	if cw.TotalTokens <= 0 && cw.ModelContextWindow <= 0 {
		return
	}
	s.mu.Lock()
	consumed := s.genMetaOffset
	if s.liveGenMetaOffset > consumed {
		consumed = s.liveGenMetaOffset
	}
	if isStaleContextUsageIndex(cwu, consumed, s.sawGenMetaIndex) {
		s.mu.Unlock()
		return
	}
	if onlyIfEmptyOrCompacting && s.contextWindow.TotalTokens > 0 && !(s.activeCompact != nil && s.activeCompact.PostTokens == 0) {
		s.mu.Unlock()
		return
	}
	enqueued := s.applyContextWindowLocked(cw, false)
	s.mu.Unlock()
	if enqueued {
		s.drainEvents()
	}
}

// refreshLiveGeneratorMetadata fetches newly added generatorMetadata entries
// incrementally (without advancing s.genMetaOffset, which turn-end token usage
// consumption owns) so live context-window updates use the exact same
// authoritative source + token breakdown as MessageDone without jumping between
// the stream's local heuristic estimate and chatStartMetadata.
func (s *session) refreshLiveGeneratorMetadata(fallback *UpstreamContextWindowUsage) {
	if s == nil || s.inst == nil || s.inst.client == nil || s.cascadeID == "" {
		s.applyStreamEstimateFallback(fallback, false)
		return
	}
	s.mu.Lock()
	if s.closed || s.genMetaUnsupported {
		unsupported := s.genMetaUnsupported
		closed := s.closed
		s.mu.Unlock()
		if !closed && unsupported {
			s.applyStreamEstimateFallback(fallback, false)
		}
		return
	}
	if s.liveGenMetaRefreshing {
		s.mu.Unlock()
		return
	}
	if fallback != nil && fallback.GeneratorMetadataIndex == nil &&
		!s.liveGenMetaLastRefresh.IsZero() &&
		time.Since(s.liveGenMetaLastRefresh) < liveGenMetaRefreshMinInterval {
		s.mu.Unlock()
		return
	}
	offset := s.genMetaOffset
	if s.liveGenMetaOffset > offset {
		offset = s.liveGenMetaOffset
	}
	s.liveGenMetaRefreshing = true
	s.liveGenMetaLastRefresh = time.Now()
	cid := s.cascadeID
	s.mu.Unlock()

	go func() {
		defer func() {
			s.mu.Lock()
			s.liveGenMetaRefreshing = false
			s.mu.Unlock()
		}()
		baseCtx := s.streamCtx
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		callCtx, cancel := context.WithTimeout(baseCtx, 2*time.Second)
		entries, err := s.inst.client.GetCascadeTrajectoryGeneratorMetadata(callCtx, cid, offset)
		cancel()
		if err != nil {
			var rpcErr *RPCError
			if errors.As(err, &rpcErr) && rpcErr.IsUnimplemented() {
				s.mu.Lock()
				s.genMetaUnsupported = true
				s.mu.Unlock()
			}
			if baseCtx.Err() == nil {
				s.applyStreamEstimateFallback(fallback, false)
			}
			return
		}
		if len(entries) == 0 {
			if baseCtx.Err() == nil {
				s.applyStreamEstimateFallback(fallback, true)
			}
			return
		}
		s.mu.Lock()
		steps := append([]TrajectoryStep(nil), s.stepsCache...)
		s.mu.Unlock()
		_, metaCW := aggregateGeneratorMetadataUsage(entries, steps)

		enqueued := false
		s.mu.Lock()
		if nextOffset := offset + len(entries); nextOffset > s.liveGenMetaOffset {
			s.liveGenMetaOffset = nextOffset
		}
		s.genMetaInit = true
		if metaCW.TotalTokens > 0 || metaCW.ModelContextWindow > 0 || metaCW.Breakdown != nil {
			enqueued = s.applyContextWindowLocked(metaCW, true)
		}
		s.mu.Unlock()
		if enqueued {
			s.drainEvents()
		}
	}()
}

// applyStreamContextWindowUsage applies a live StreamAgentStateUpdates
// contextWindowUsage frame atomically with s.eventQueue ordering: staleness
// checks, s.contextWindow updates, and event enqueueing all happen under s.mu
// so a delayed stream frame can never be delivered after MessageDone. When the
// session has an active LS client that supports generatorMetadata, live updates
// refresh incrementally from GetCascadeTrajectoryGeneratorMetadata (at most
// once per model call, or rate-limited when index is omitted) so live totals
// and breakdown match turn-end MessageDone without heuristic jumps.
func (s *session) applyStreamContextWindowUsage(cwu *UpstreamContextWindowUsage) {
	if cwu == nil {
		return
	}
	cw := types.ContextWindow{
		TotalTokens:        int(cwu.EstimatedTokensUsed),
		ModelContextWindow: int(cwu.MaxContextTokens),
	}
	if cw.TotalTokens <= 0 && cw.ModelContextWindow <= 0 {
		return
	}
	s.mu.Lock()
	if cwu.GeneratorMetadataIndex != nil {
		s.sawGenMetaIndex = true
	}
	consumed := s.genMetaOffset
	if s.liveGenMetaOffset > consumed {
		consumed = s.liveGenMetaOffset
	}
	if isStaleContextUsageIndex(cwu, consumed, s.sawGenMetaIndex) {
		s.mu.Unlock()
		return
	}
	canUseLiveMeta := s.inst != nil && s.inst.client != nil && s.cascadeID != "" && !s.genMetaUnsupported
	if canUseLiveMeta {
		if cwu.GeneratorMetadataIndex != nil && int(*cwu.GeneratorMetadataIndex) < s.liveGenMetaOffset {
			// Authoritative generatorMetadata for this model call has already
			// been applied; suppress the stream's higher heuristic estimate so
			// the displayed context count stays steady.
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()
		s.refreshLiveGeneratorMetadata(cwu)
		return
	}
	enqueued := s.applyContextWindowLocked(cw, false)
	s.mu.Unlock()
	if enqueued {
		s.drainEvents()
	}
}

type streamSyncHint struct {
	dirtyIdx   int
	liveStatus string
}

func (s *session) consumeStateStreamOnce() int {
	subID := fmt.Sprintf("mindfs-%s-%d", s.sessionKey, time.Now().UnixNano())
	resp, err := s.inst.client.StreamAgentStateUpdates(s.streamCtx, s.cascadeID, subID)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()

	var frames atomic.Int64
	var (
		pendingMu  sync.Mutex
		pending    streamSyncHint
		hasPending bool
	)
	wake := make(chan struct{}, 1)
	readerDone := make(chan struct{})

	enqueueHint := func(hint streamSyncHint) {
		pendingMu.Lock()
		if !hasPending {
			pending = hint
			hasPending = true
		} else {
			// Coalesce while a sync is in flight: keep the earliest non-negative
			// dirty step index (or full refresh -1 if explicitly requested) and
			// the latest non-empty status hint.
			if hint.dirtyIdx == -1 || pending.dirtyIdx == -1 {
				pending.dirtyIdx = -1
			} else if hint.dirtyIdx >= 0 && (pending.dirtyIdx < 0 || hint.dirtyIdx < pending.dirtyIdx) {
				pending.dirtyIdx = hint.dirtyIdx
			}
			if hint.liveStatus != "" {
				pending.liveStatus = hint.liveStatus
			}
		}
		pendingMu.Unlock()
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	takePending := func() (streamSyncHint, bool) {
		pendingMu.Lock()
		defer pendingMu.Unlock()
		if !hasPending {
			return streamSyncHint{}, false
		}
		hint := pending
		pending = streamSyncHint{}
		hasPending = false
		return hint, true
	}

	// Read frames on a dedicated goroutine so live context-window updates are
	// consumed promptly without queuing behind slow trajectory RPCs. The sync
	// worker below coalesces hints into at most one follow-up sync.
	go func() {
		defer close(readerDone)
		for {
			flag, body, err := readConnectEnvelope(resp.Body)
			if err != nil {
				return
			}
			if flag&0x02 != 0 {
				return
			}
			var state UpstreamAgentStateUpdate
			if err := json.Unmarshal(body, &state); err != nil {
				continue
			}
			frame := frames.Add(1)

			if cwu := state.Update.ContextWindowUsage; cwu != nil {
				s.applyStreamContextWindowUsage(cwu)
			}

			liveStatus := strings.TrimSpace(state.Update.Status)
			dirtyIdx := -1
			if mtu := state.Update.MainTrajectoryUpdate; mtu != nil && mtu.StepsUpdate != nil {
				for _, idx := range mtu.StepsUpdate.Indices {
					iv := int(idx)
					if dirtyIdx < 0 || iv < dirtyIdx {
						dirtyIdx = iv
					}
				}
			}
			if dirtyIdx < 0 {
				dirtyIdx = refreshActiveStepsOffset
			}
			if frame > 1 || liveStatus != "" {
				enqueueHint(streamSyncHint{dirtyIdx: dirtyIdx, liveStatus: liveStatus})
			}
		}
	}()

	drainPending := func() {
		for {
			hint, ok := takePending()
			if !ok || s.streamCtx.Err() != nil {
				return
			}
			s.syncTrajectoryAndState(s.streamCtx, hint.dirtyIdx, hint.liveStatus)
		}
	}

	for {
		select {
		case <-wake:
			drainPending()
		case <-readerDone:
			drainPending()
			return int(frames.Load())
		case <-s.streamCtx.Done():
			_ = resp.Body.Close()
			<-readerDone
			return int(frames.Load())
		}
	}
}

// pollTrajectoryAndState refreshes trajectory state using the lightweight
// summary status check. Whenever we already have a cached trajectory and a
// known status (including RUNNING -> IDLE completion transitions), it fetches
// only from the earliest active step instead of downloading the full
// trajectory JSON. Unsupported status RPCs or cold sessions fall back to a
// full GetCascadeTrajectory fetch.
func (s *session) pollTrajectoryAndState(ctx context.Context) {
	if s == nil || s.inst == nil || s.inst.client == nil {
		s.syncTrajectoryAndState(ctx, -1, "")
		return
	}
	if ctx == nil || ctx.Err() != nil {
		return
	}
	s.mu.Lock()
	cachedLen := len(s.stepsCache)
	cachedTrajID := s.trajectoryID
	s.mu.Unlock()

	statusCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	status, ok, err := s.inst.client.GetCascadeTrajectoryStatus(statusCtx, s.cascadeID)
	cancel()
	if err == nil && ok && status != "" && cachedLen > 0 && cachedTrajID != "" {
		s.syncTrajectoryAndState(ctx, refreshActiveStepsOffset, status)
		return
	}
	if err != nil {
		status = ""
	}
	s.syncTrajectoryAndState(ctx, -1, status)
}

func (s *session) syncTrajectoryAndState(ctx context.Context, dirtyIdx int, hintedStatus string) {
	s.syncTrajectoryAndStateInternal(ctx, dirtyIdx, hintedStatus, true)
}

func (s *session) syncTrajectoryAndStateInternal(ctx context.Context, dirtyIdx int, hintedStatus string, allowRetry bool) {
	if ctx == nil || ctx.Err() != nil {
		return
	}
	seq := s.syncSeq.Add(1)
	fetchCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	hintedStatus = strings.TrimSpace(hintedStatus)

	// Capture lifecycle generations under syncMu before the HTTP fetch so a
	// snapshot fetched across a cancel or new SendMessage turn is recognised
	// as stale at application time. No network RPC runs under syncMu.
	s.syncMu.Lock()
	s.mu.Lock()
	if s.cancelFinalizePending {
		s.needPostCancelSync = true
		s.mu.Unlock()
		s.syncMu.Unlock()
		return
	}
	cachedLen := len(s.stepsCache)
	cachedTrajID := s.trajectoryID
	fetchCancelGen := s.cancelGen
	fetchTurnGen := s.turnGen
	baseIdx := 0
	if s.tracker != nil {
		baseIdx = s.tracker.baseStepIdx
	}
	idleFloor := s.lastIdleSteps
	if s.activeTurn != nil && s.activeTurn.startBoundary > idleFloor {
		idleFloor = s.activeTurn.startBoundary
	}
	activeOffset := earliestActiveStepOffset(s.stepsCache, baseIdx, idleFloor)
	s.mu.Unlock()
	s.syncMu.Unlock()

	var (
		steps          []TrajectoryStep
		trajectoryID   string
		status         string
		statusObserved bool
		lastCfg        json.RawMessage
		fromTail       bool
		tailSteps      []TrajectoryStep
	)

	fetchDirtyIdx := dirtyIdx
	if fetchDirtyIdx == refreshActiveStepsOffset {
		fetchDirtyIdx = activeOffset
	} else if fetchDirtyIdx >= 0 && activeOffset >= 0 && activeOffset < fetchDirtyIdx {
		// Never skip an earlier non-terminal step (e.g. an earlier parallel
		// tool call that just entered WAITING or finished).
		fetchDirtyIdx = activeOffset
	}

	// Fast incremental tail fetch when we already have a cached trajectory.
	// Using GetCascadeTrajectorySteps even across status transitions (such as
	// RUNNING -> IDLE) avoids downloading a multi-megabyte full trajectory just
	// to finish a turn. Fall back to GetCascadeTrajectory if the tail RPC fails
	// or returns fewer steps than expected (e.g. unsupported upstream).
	if fetchDirtyIdx >= 0 && fetchDirtyIdx <= cachedLen && cachedLen > 0 && cachedTrajID != "" {
		tail, err := s.inst.client.GetCascadeTrajectorySteps(fetchCtx, s.cascadeID, fetchDirtyIdx)
		if err == nil && fetchDirtyIdx+len(tail) >= cachedLen {
			fromTail = true
			tailSteps = tail
			trajectoryID = cachedTrajID
			status = hintedStatus
			// An empty hint is not an observed status: lastStatus may still be a
			// terminal status from a previous turn and must not complete the
			// active turn early.
			statusObserved = hintedStatus != ""
		} else if err != nil {
			log.Printf("[antigravity] tail_sync.fallback cascade=%s offset=%d status=%s err=%v", s.cascadeID, fetchDirtyIdx, hintedStatus, err)
		}
	}

	if !fromTail {
		resp, err := s.inst.client.GetCascadeTrajectory(fetchCtx, s.cascadeID)
		if err != nil || resp == nil {
			if err != nil {
				log.Printf("[antigravity] full_sync.error cascade=%s status=%s err=%v", s.cascadeID, hintedStatus, err)
			}
			return
		}
		steps = resp.Trajectory.Steps
		trajectoryID = strings.TrimSpace(resp.Trajectory.TrajectoryID)
		status = firstNonEmpty(strings.TrimSpace(resp.Status), hintedStatus)
		statusObserved = status != ""
		lastCfg = extractLastCascadeConfig(resp)
	}

	// Serialize snapshot application. Concurrent callers can finish out of
	// order, so drop a result whose sync started before an already-applied
	// one, and reject snapshots that regress the cached trajectory.
	s.syncMu.Lock()
	if seq < s.appliedSyncSeq {
		s.syncMu.Unlock()
		return
	}

	s.mu.Lock()
	if s.cancelFinalizePending || fetchCancelGen != s.cancelGen || fetchTurnGen != s.turnGen {
		finalizePending := s.cancelFinalizePending
		if finalizePending || fetchCancelGen != s.cancelGen {
			s.needPostCancelSync = true
		}
		s.mu.Unlock()
		s.syncMu.Unlock()
		if allowRetry {
			s.syncTrajectoryAndStateInternal(ctx, dirtyIdx, hintedStatus, false)
			return
		}
		if !finalizePending {
			s.scheduleSync()
		}
		return
	}
	curSteps := s.stepsCache
	curTrajID := s.trajectoryID
	curStatus := s.lastStatus
	s.mu.Unlock()

	if fromTail {
		if curTrajID != cachedTrajID || fetchDirtyIdx > len(curSteps) {
			s.syncMu.Unlock()
			return
		}
		merged := make([]TrajectoryStep, fetchDirtyIdx+len(tailSteps))
		copy(merged, curSteps[:fetchDirtyIdx])
		copy(merged[fetchDirtyIdx:], tailSteps)
		steps = merged
		trajectoryID = curTrajID
		if status == "" {
			// Inherited cached status is kept for out-of-turn bookkeeping only;
			// statusObserved stays false so it cannot trigger MessageDone.
			status = curStatus
		}
	}

	if sameTrajectory(curTrajID, trajectoryID) && trajectorySnapshotRegressed(curSteps, steps) {
		s.syncMu.Unlock()
		return
	}
	s.appliedSyncSeq = seq

	s.mu.Lock()
	s.stepsCache = steps
	if trajectoryID != "" {
		s.trajectoryID = trajectoryID
	}
	if statusObserved && status != "" {
		s.lastStatus = status
	}
	if len(lastCfg) > 0 {
		s.lastCascadeConfig = lastCfg
	}
	if s.cancelBoundaryUnconfirmed && s.turnGen == s.cancelTurnGen {
		// No new SendMessage turn started after the unconfirmed cancel: this
		// snapshot can only contain canceled-turn steps (including its lagging
		// USER_INPUT), so extend the boundary over it and tombstone its WAITING
		// asks instead of treating its input as post-cancel evidence.
		oldBoundary := s.canceledStepBoundary
		if len(steps) > s.canceledStepBoundary {
			s.canceledStepBoundary = len(steps)
		}
		if oldBoundary < 0 {
			oldBoundary = 0
		}
		for idx := oldBoundary; idx < len(steps); idx++ {
			if stepIsWaitingAskQuestion(steps[idx]) {
				s.markCanceledAskLocked(stepCallID(steps[idx], idx))
			}
		}
	}
	diff := s.tracker.processSteps(s.trajectoryID, steps)
	compactIdleFloor := s.lastIdleSteps
	if s.activeTurn != nil && s.activeTurn.startBoundary > compactIdleFloor {
		compactIdleFloor = s.activeTurn.startBoundary
	}
	compactBaseIdx := 0
	if s.tracker != nil {
		compactBaseIdx = s.tracker.baseStepIdx
	}
	s.stepsCache = compactCachedTrajectorySteps(s.stepsCache, compactBaseIdx, compactIdleFloor, keepFullTailSteps)
	unconfirmedCancel := s.cancelBoundaryUnconfirmed
	for _, ask := range diff.PendingAskQuestions {
		if s.askIsStaleLocked(steps, ask) ||
			(unconfirmedCancel && !hasPostCancelActivityEvidenceBefore(steps, s.canceledStepBoundary, ask.StepIndex)) {
			s.markCanceledAskLocked(ask.CallID)
			continue
		}
		s.pendingAsks[ask.CallID] = ask
	}
	if unconfirmedCancel && hasPostCancelActivityEvidenceBefore(steps, s.canceledStepBoundary, len(steps)) {
		s.cancelBoundaryUnconfirmed = false
	}
	var supersededEvents []types.Event
	for _, ask := range s.prunePendingAsksLocked(steps) {
		supersededEvents = append(supersededEvents, canceledAskEvent(s.cascadeID, ask.CallID))
	}
	hasPendingAsk := s.hasParentPendingAskLocked()
	diffEvents := make([]types.Event, 0, len(diff.Events))
	for _, ev := range diff.Events {
		if callID, ok := askToolEventCallID(ev); ok && s.isCanceledAskLocked(callID) {
			continue
		}
		if ev.Type == types.EventTypeCompact {
			if notice, ok := ev.Data.(types.CompactNotice); ok {
				ev.Data = s.enrichCompactNoticeLocked(notice)
			}
		}
		diffEvents = append(diffEvents, ev)
	}
	waiter := s.activeTurn
	emitTurnStart := false
	clearHeldBg := false
	skipOrphanTerminalEvents := false
	hasDiffAssistant := len(diffEvents) > 0 && hasAssistantOrToolEvent(diffEvents)
	if waiter != nil {
		genMatches := waiterMatchesSnapshot(waiter, fetchTurnGen, s.turnGen, fetchCancelGen, s.cancelGen)
		inputFloor := waiter.startBoundary
		if s.canceledStepBoundary > inputFloor {
			inputFloor = s.canceledStepBoundary
		}
		newInputSeen := firstUserInputStepIndexAtOrAfter(steps, inputFloor) >= 0
		legacyWait := waiter.turnGen == 0
		if waiter.cancelUnconfirmed {
			// Baseline cancel snapshot failed: require an explicitly observed
			// RUNNING status from the new turn instead of trusting USER_INPUT
			// that may belong to the lagging canceled turn.
			if genMatches && status == "CASCADE_RUN_STATUS_RUNNING" {
				waiter.sawRunning = true
			}
		} else if genMatches && (status == "CASCADE_RUN_STATUS_RUNNING" || newInputSeen || (legacyWait && len(steps) > waiter.startSteps)) {
			waiter.sawRunning = true
		}
	} else if !s.outOfTurnActive {
		hasContinuationSignal := !s.bgHandoffUntil.IsZero() ||
			len(s.backgroundTasks) > 0 ||
			len(steps) > s.lastIdleSteps ||
			hasDiffAssistant
		if status == "CASCADE_RUN_STATUS_RUNNING" && hasContinuationSignal {
			s.outOfTurnActive = true
			s.outOfTurnSawContent = hasDiffAssistant
			emitTurnStart = true
			clearHeldBg = !s.bgHandoffUntil.IsZero() && len(s.backgroundTasks) > 0
			s.bgHandoffUntil = time.Time{}
			if clearHeldBg {
				s.backgroundTasks = nil
				s.backgroundDaemons = make(map[string]bool)
			}
		} else if hasDiffAssistant {
			if !isTerminalCascadeStatus(status) || hasSubstantiveAssistantEvent(diffEvents) {
				s.outOfTurnActive = true
				s.outOfTurnSawContent = true
				emitTurnStart = true
				clearHeldBg = !s.bgHandoffUntil.IsZero() && len(s.backgroundTasks) > 0
				s.bgHandoffUntil = time.Time{}
				if clearHeldBg {
					s.backgroundTasks = nil
					s.backgroundDaemons = make(map[string]bool)
				}
			} else {
				// Terminal cascade status with only a background tool status update:
				// avoid emitting a spurious empty out-of-turn turn that flashes "completed".
				skipOrphanTerminalEvents = true
				if s.hasNonDaemonBackgroundTasksLocked() && s.bgHandoffUntil.IsZero() {
					s.bgHandoffUntil = time.Now().Add(bgHandoffGrace)
				}
			}
		}
	} else if hasDiffAssistant {
		s.outOfTurnSawContent = true
	}
	outOfTurn := s.outOfTurnActive

	emitBatch := make([]types.Event, 0, len(supersededEvents)+len(diffEvents)+2)
	emitBatch = append(emitBatch, supersededEvents...)
	if emitTurnStart {
		emitBatch = append(emitBatch, types.Event{
			Type:      types.EventTypeTurnStart,
			SessionID: s.cascadeID,
		})
		if clearHeldBg {
			emitBatch = append(emitBatch, types.Event{
				Type:      types.EventTypeBackgroundTasks,
				SessionID: s.cascadeID,
				Data: types.BackgroundTasksUpdate{
					Tasks: []types.BackgroundTask{},
				},
			})
		}
	}
	for _, ev := range diffEvents {
		if skipOrphanTerminalEvents && hasAssistantOrToolEvent([]types.Event{ev}) {
			// Let tool-card status updates through: a background command (or
			// subagent card) that finishes while the cascade is idle must still
			// reach the timeline card with its final status/output. The
			// out-of-turn observer folds updates for already-persisted calls
			// into their aux record without opening a phantom turn.
			if ev.Type != types.EventTypeToolUpdate {
				continue
			}
		}
		emitBatch = append(emitBatch, ev)
	}

	const (
		completionNone = iota
		completionKindWaiter
		completionKindOutOfTurn
	)
	completionKind := completionNone
	var completionWaiter *turnWaiter
	completionCancelGen := fetchCancelGen
	completionTurnGen := fetchTurnGen
	sawContentForCompletion := false
	if statusObserved && status != "" && isTerminalCascadeStatus(status) && !hasPendingAsk {
		if waiter != nil && waiter.sawRunning &&
			waiterMatchesSnapshot(waiter, fetchTurnGen, s.turnGen, fetchCancelGen, s.cancelGen) {
			if !waiter.completing {
				waiter.completing = true
				s.lastIdleSteps = len(steps)
				completionKind = completionKindWaiter
				completionWaiter = waiter
				completionCancelGen = fetchCancelGen
				completionTurnGen = fetchTurnGen
			}
		} else if waiter == nil && outOfTurn {
			stillOutOfTurn := s.outOfTurnActive
			sawContent := s.outOfTurnSawContent
			s.outOfTurnActive = false
			s.outOfTurnSawContent = false
			s.lastIdleSteps = len(steps)
			if stillOutOfTurn {
				completionKind = completionKindOutOfTurn
				sawContentForCompletion = sawContent
			}
		} else if waiter == nil {
			if len(steps) > s.lastIdleSteps {
				s.lastIdleSteps = len(steps)
			}
		}
	}
	autoApproves := append([]autoApproveInteraction(nil), diff.AutoApproveSteps...)
	newSubagents := append([]dispatchedSubagent(nil), diff.NewSubagents...)
	s.mu.Unlock()

	// Enqueue built events while still holding syncMu so event order matches
	// state-application order relative to CancelCurrentTurn/AnswerQuestion.
	s.enqueueEvents(emitBatch)
	s.syncMu.Unlock()

	if len(emitBatch) > 0 {
		s.drainEvents()
	}
	for _, approve := range autoApproves {
		item := approve
		go func() {
			aCtx, aCancel := context.WithTimeout(s.streamCtx, 5*time.Second)
			err := s.inst.client.HandleCascadeUserInteraction(aCtx, s.cascadeID, buildAutoApproveInteraction(item))
			aCancel()
			if err != nil && s.streamCtx.Err() == nil {
				log.Printf("[antigravity] auto_approve.error cascade=%s step=%d err=%v", s.cascadeID, item.StepIndex, err)
				timer := time.NewTimer(autoApproveRetryDelay)
				select {
				case <-s.streamCtx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
				s.tracker.clearHandledWaitStep(item.StepIndex, item.Sig)
				s.scheduleSync()
				return
			}
			if err == nil && s.streamCtx.Err() == nil {
				s.tracker.finishWaitStepAutoApprove(item.StepIndex, item.Sig)
				s.scheduleSync()
			}
		}()
	}
	for _, sub := range newSubagents {
		s.startSubagentWatcher(sub)
	}

	switch completionKind {
	case completionKindWaiter:
		s.refreshBackgroundTasks(fetchCtx)
		tokenUsage, metaCW, genEntries := s.consumeTurnTokenUsageWithEntries(fetchCtx)
		s.syncMu.Lock()
		s.mu.Lock()
		// Merge against the current s.contextWindow under lock (not the
		// pre-RPC snapshot) so a failed/empty metadata fetch never rolls back
		// newer live context updates, and enqueue MessageDone under s.mu so no
		// stale stream context_update can interleave behind it.
		doneCW := mergeContextWindow(s.contextWindow, metaCW)
		if doneCW.TotalTokens > 0 || doneCW.ModelContextWindow > 0 {
			s.contextWindow = doneCW.Clone()
		}
		compactFinal := s.finalizeActiveCompactLocked(genEntries, doneCW)
		stillValid := s.activeTurn == completionWaiter && !completionWaiter.canceled &&
			s.cancelGen == completionCancelGen &&
			(completionWaiter.turnGen == 0 || s.turnGen == completionTurnGen)
		if stillValid {
			if compactFinal != nil {
				s.enqueueEvent(types.Event{
					Type:      types.EventTypeCompact,
					SessionID: s.cascadeID,
					Data:      *compactFinal,
				})
			}
			waiterToFinish := completionWaiter
			s.enqueueEventWithAfter(types.Event{
				Type:      types.EventTypeMessageDone,
				SessionID: s.cascadeID,
				Data: types.MessageDone{
					ContextWindow: doneCW,
					TokenUsage:    tokenUsage,
				},
			}, func() {
				waiterToFinish.finish(nil)
			})
		}
		s.mu.Unlock()
		s.syncMu.Unlock()
		if stillValid {
			s.drainEvents()
		}
	case completionKindOutOfTurn:
		s.refreshBackgroundTasks(fetchCtx)
		var tokenUsage *types.TokenUsage
		var metaCW types.ContextWindow
		var genEntries []UpstreamGeneratorMetadata
		if sawContentForCompletion {
			tokenUsage, metaCW, genEntries = s.consumeTurnTokenUsageWithEntries(fetchCtx)
		}
		s.syncMu.Lock()
		s.mu.Lock()
		doneCW := mergeContextWindow(s.contextWindow, metaCW)
		if doneCW.TotalTokens > 0 || doneCW.ModelContextWindow > 0 {
			s.contextWindow = doneCW.Clone()
		}
		compactFinal := s.finalizeActiveCompactLocked(genEntries, doneCW)
		if compactFinal != nil {
			s.enqueueEvent(types.Event{
				Type:      types.EventTypeCompact,
				SessionID: s.cascadeID,
				Data:      *compactFinal,
			})
		}
		s.enqueueEvent(types.Event{
			Type:      types.EventTypeMessageDone,
			SessionID: s.cascadeID,
			Data: types.MessageDone{
				ContextWindow: doneCW,
				TokenUsage:    tokenUsage,
			},
		})
		s.mu.Unlock()
		s.syncMu.Unlock()
		s.drainEvents()
	}
}

// waiterMatchesSnapshot validates the waiter generation against a snapshot.
// Real SendMessage waiters carry a non-zero turnGen; manually constructed
// waiters (turnGen 0, used in tests) only require cancel-generation match.
func waiterMatchesSnapshot(waiter *turnWaiter, fetchTurnGen, currentTurnGen, fetchCancelGen, currentCancelGen uint64) bool {
	if waiter == nil || waiter.canceled || currentCancelGen != fetchCancelGen {
		return false
	}
	if waiter.turnGen == 0 {
		return true
	}
	return waiter.turnGen == fetchTurnGen
}

func firstUserInputStepIndexAtOrAfter(steps []TrajectoryStep, from int) int {
	if from < 0 {
		from = 0
	}
	for i := from; i < len(steps); i++ {
		if steps[i].Type == "CORTEX_STEP_TYPE_USER_INPUT" {
			return i
		}
	}
	return -1
}

// hasPostCancelActivityEvidenceBefore reports whether a new USER_INPUT exists
// in [boundary, before). PLANNER_RESPONSE alone is not evidence: an unsynced
// planner+ask from the canceled turn has the same shape. Out-of-turn asks
// without a USER_INPUT are a documented limitation under unconfirmed fallback.
func hasPostCancelActivityEvidenceBefore(steps []TrajectoryStep, boundary, before int) bool {
	idx := firstUserInputStepIndexAtOrAfter(steps, boundary)
	return idx >= 0 && idx < before
}

func sameTrajectory(currentID, incomingID string) bool {
	return currentID == "" || incomingID == "" || currentID == incomingID
}

func antigravityStepStatusRank(status string) int {
	status = strings.TrimSpace(status)
	if status == "" {
		return 0
	}
	if isTerminalStepStatus(status) {
		return 2
	}
	return 1
}

func stepProgressRegressed(prev, next TrajectoryStep) bool {
	if prev.Type != "" && next.Type != "" && prev.Type != next.Type {
		return false
	}
	return antigravityStepStatusRank(next.Status) < antigravityStepStatusRank(prev.Status)
}

// trajectorySnapshotRegressed reports whether incoming is an older/partial
// snapshot relative to cached (steps are append-only and step status only
// progresses toward terminal), so stale responses never roll back cached state.
func trajectorySnapshotRegressed(cached, incoming []TrajectoryStep) bool {
	if len(incoming) < len(cached) {
		return true
	}
	for i := range cached {
		if stepProgressRegressed(cached[i], incoming[i]) {
			return true
		}
	}
	return false
}

func stepIsWaitingAskQuestion(step TrajectoryStep) bool {
	return step.Status == "CORTEX_STEP_STATUS_WAITING" &&
		step.RequestedInteraction != nil &&
		step.RequestedInteraction.AskQuestion != nil &&
		len(step.RequestedInteraction.AskQuestion.Questions) > 0
}

func pendingAskStillWaiting(steps []TrajectoryStep, ask pendingAskQuestion) bool {
	if ask.StepIndex < 0 || ask.StepIndex >= len(steps) {
		return false
	}
	step := steps[ask.StepIndex]
	if !stepIsWaitingAskQuestion(step) {
		return false
	}
	if ask.CallID != "" && stepCallID(step, ask.StepIndex) != ask.CallID {
		return false
	}
	return true
}

func latestUserInputStepIndex(steps []TrajectoryStep) int {
	for i := len(steps) - 1; i >= 0; i-- {
		if steps[i].Type == "CORTEX_STEP_TYPE_USER_INPUT" {
			return i
		}
	}
	return -1
}

// askIsStaleLocked classifies an ask from a snapshot:
//   - tombstoned call ids (canceled pending asks or asks found in the
//     cancel-time upstream snapshot) are always stale;
//   - steps below the cancel step boundary belong to the canceled turn;
//   - asks followed by a newer USER_INPUT in the same snapshot belong to an
//     older turn and are superseded.
//
// Any ask at/after the boundary is new activity (new user turn or out-of-turn
// continuation) and remains registerable/answerable.
func (s *session) askIsStaleLocked(steps []TrajectoryStep, ask pendingAskQuestion) bool {
	if s.isCanceledAskLocked(ask.CallID) {
		return true
	}
	if s.canceledStepBoundary > 0 && ask.StepIndex < s.canceledStepBoundary {
		return true
	}
	latestInputIdx := latestUserInputStepIndex(steps)
	return latestInputIdx >= 0 && ask.StepIndex < latestInputIdx
}

func (s *session) hasParentPendingAskLocked() bool {
	for _, ask := range s.pendingAsks {
		if ask.CascadeID == "" || ask.CascadeID == s.cascadeID {
			return true
		}
	}
	return false
}

func (s *session) prunePendingAsksLocked(steps []TrajectoryStep) []pendingAskQuestion {
	var superseded []pendingAskQuestion
	for key, ask := range s.pendingAsks {
		if ask.CascadeID != "" && ask.CascadeID != s.cascadeID {
			continue
		}
		if s.askIsStaleLocked(steps, ask) {
			wasCanceled := s.isCanceledAskLocked(key)
			s.markCanceledAskLocked(key)
			delete(s.pendingAsks, key)
			if !wasCanceled {
				superseded = append(superseded, pendingAskQuestion{CallID: firstNonEmpty(ask.CallID, key)})
			}
			continue
		}
		if !pendingAskStillWaiting(steps, ask) {
			if ask.StepIndex < 0 || ask.StepIndex >= len(steps) ||
				(ask.CallID != "" && stepCallID(steps[ask.StepIndex], ask.StepIndex) != ask.CallID) {
				s.markCanceledAskLocked(firstNonEmpty(ask.CallID, key))
			}
			delete(s.pendingAsks, key)
		}
	}
	return superseded
}

func canceledAskEvent(cascadeID, callID string) types.Event {
	return types.Event{
		Type:      types.EventTypeToolUpdate,
		SessionID: cascadeID,
		Data: types.ToolCall{
			CallID:  callID,
			Title:   "Ask User Question",
			Status:  "cancelled",
			Kind:    types.ToolKindAskUser,
			RawType: "ask_question",
		},
	}
}

func (s *session) markCanceledAskLocked(callID string) {
	callID = strings.TrimSpace(callID)
	if callID == "" {
		return
	}
	if s.canceledAskCallIDs == nil {
		s.canceledAskCallIDs = make(map[string]struct{})
	}
	s.canceledAskCallIDs[callID] = struct{}{}
}

func (s *session) isCanceledAskLocked(callID string) bool {
	callID = strings.TrimSpace(callID)
	if callID == "" || s.canceledAskCallIDs == nil {
		return false
	}
	_, ok := s.canceledAskCallIDs[callID]
	return ok
}

// isConclusiveNotFoundError matches only an explicit HTTP 404 / not_found RPC
// status. Looser "not found" substring checks misclassify transient errors and
// unrelated failure messages as a permanently missing conversation.
func isConclusiveNotFoundError(err error) bool {
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) || rpcErr == nil {
		return false
	}
	return rpcErr.StatusCode == 404 || strings.EqualFold(strings.TrimSpace(rpcErr.Code), "not_found")
}

func askToolEventCallID(ev types.Event) (string, bool) {
	if ev.Type != types.EventTypeToolCall && ev.Type != types.EventTypeToolUpdate {
		return "", false
	}
	tc, ok := ev.Data.(types.ToolCall)
	if !ok {
		return "", false
	}
	if tc.Kind != types.ToolKindAskUser && !strings.EqualFold(strings.TrimSpace(tc.RawType), "ask_question") {
		return "", false
	}
	callID := strings.TrimSpace(tc.CallID)
	if callID == "" {
		return "", false
	}
	return callID, true
}

func mergeContextWindow(primary, fallback types.ContextWindow) types.ContextWindow {
	if fallback.TotalTokens <= 0 && fallback.ModelContextWindow <= 0 && fallback.Breakdown == nil {
		return primary.Clone()
	}
	// Generator-metadata snapshots (fallback) are authoritative at turn
	// completion: prefer their totals/breakdown and use PreserveBreakdownFrom
	// when fallback carries updated totals without a breakdown so post-compact
	// totals clear stale pre-compact breakdowns instead of mismatching them.
	out := fallback.Clone()
	if out.TotalTokens <= 0 && primary.TotalTokens > 0 {
		out.TotalTokens = primary.TotalTokens
	}
	if out.ModelContextWindow <= 0 && primary.ModelContextWindow > 0 {
		out.ModelContextWindow = primary.ModelContextWindow
	}
	if out.Breakdown == nil {
		out = out.PreserveBreakdownFrom(primary)
	}
	if out.Breakdown != nil {
		if out.Breakdown.ModelContextWindow <= 0 && out.ModelContextWindow > 0 {
			out.Breakdown.ModelContextWindow = out.ModelContextWindow
		}
		if out.Breakdown.TotalTokens <= 0 && out.TotalTokens > 0 {
			out.Breakdown.TotalTokens = out.TotalTokens
		}
	}
	return out
}

func (s *session) seedGeneratorMetadataOffset(ctx context.Context) {
	if s == nil || s.inst == nil || s.inst.client == nil || s.cascadeID == "" {
		return
	}
	s.mu.Lock()
	if s.genMetaInit || s.genMetaUnsupported {
		s.mu.Unlock()
		return
	}
	cid := s.cascadeID
	s.mu.Unlock()

	entries, err := s.inst.client.GetCascadeTrajectoryGeneratorMetadata(ctx, cid, 0)
	if err != nil {
		var rpcErr *RPCError
		if errors.As(err, &rpcErr) && rpcErr.IsUnimplemented() {
			s.mu.Lock()
			s.genMetaUnsupported = true
			s.mu.Unlock()
		}
		return
	}
	s.mu.Lock()
	steps := append([]TrajectoryStep(nil), s.stepsCache...)
	s.mu.Unlock()
	_, metaCW := aggregateGeneratorMetadataUsage(entries, steps)
	s.mu.Lock()
	if !s.genMetaInit {
		s.genMetaOffset = len(entries)
		if s.liveGenMetaOffset < s.genMetaOffset {
			s.liveGenMetaOffset = s.genMetaOffset
		}
		s.genMetaInit = true
	}
	if metaCW.TotalTokens > 0 || metaCW.ModelContextWindow > 0 || metaCW.Breakdown != nil {
		s.contextWindow = mergeContextWindow(s.contextWindow, metaCW)
	}
	s.mu.Unlock()
}

func (s *session) consumeTurnTokenUsage(ctx context.Context) (*types.TokenUsage, types.ContextWindow) {
	usage, cw, _ := s.consumeTurnTokenUsageWithEntries(ctx)
	return usage, cw
}

func (s *session) consumeTurnTokenUsageWithEntries(ctx context.Context) (*types.TokenUsage, types.ContextWindow, []UpstreamGeneratorMetadata) {
	if s == nil || s.inst == nil || s.inst.client == nil || s.cascadeID == "" {
		return nil, types.ContextWindow{}, nil
	}
	s.mu.Lock()
	if s.genMetaUnsupported {
		s.mu.Unlock()
		return nil, types.ContextWindow{}, nil
	}
	cid := s.cascadeID
	offset := s.genMetaOffset
	s.mu.Unlock()

	callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	entries, err := s.inst.client.GetCascadeTrajectoryGeneratorMetadata(callCtx, cid, offset)
	if err != nil {
		var rpcErr *RPCError
		if errors.As(err, &rpcErr) && rpcErr.IsUnimplemented() {
			s.mu.Lock()
			s.genMetaUnsupported = true
			s.mu.Unlock()
		}
		return nil, types.ContextWindow{}, nil
	}
	s.mu.Lock()
	s.genMetaOffset = offset + len(entries)
	if s.liveGenMetaOffset < s.genMetaOffset {
		s.liveGenMetaOffset = s.genMetaOffset
	}
	s.genMetaInit = true
	steps := append([]TrajectoryStep(nil), s.stepsCache...)
	s.mu.Unlock()
	usage, cw := aggregateGeneratorMetadataUsage(entries, steps)
	return usage, cw, entries
}

func (s *session) enrichCompactNoticeLocked(notice types.CompactNotice) types.CompactNotice {
	if s.activeCompact != nil && s.activeCompact.ID == notice.ID {
		notice = types.MergeCompactNotice(*s.activeCompact, notice)
	}
	isRunning := strings.EqualFold(notice.Status, "running")
	if isRunning {
		if notice.PreTokens == 0 && s.contextWindow.TotalTokens > 0 {
			notice.PreTokens = s.contextWindow.TotalTokens
		}
		s.lastDropPreTokens = 0
		s.lastDropPostTokens = 0
	} else if notice.PreTokens == 0 {
		if s.lastDropPreTokens > 0 {
			notice.PreTokens = s.lastDropPreTokens
			if notice.PostTokens == 0 && s.lastDropPostTokens > 0 {
				notice.PostTokens = s.lastDropPostTokens
			}
			s.lastDropPreTokens = 0
			s.lastDropPostTokens = 0
		} else if s.contextWindow.TotalTokens > 0 {
			notice.PreTokens = s.contextWindow.TotalTokens
		}
	} else if notice.PostTokens == 0 && s.lastDropPostTokens > 0 && s.lastDropPostTokens < notice.PreTokens {
		notice.PostTokens = s.lastDropPostTokens
		s.lastDropPreTokens = 0
		s.lastDropPostTokens = 0
	}
	if strings.EqualFold(notice.Status, "error") {
		s.activeCompact = nil
	} else {
		noticeCopy := notice
		s.activeCompact = &noticeCopy
	}
	return notice
}

func (s *session) finalizeActiveCompactLocked(entries []UpstreamGeneratorMetadata, doneCW types.ContextWindow) *types.CompactNotice {
	if s.activeCompact == nil {
		s.lastDropPreTokens = 0
		s.lastDropPostTokens = 0
		return nil
	}
	compact := *s.activeCompact
	s.activeCompact = nil
	s.lastDropPreTokens = 0
	s.lastDropPostTokens = 0
	if compact.Status == "running" || compact.Status == "error" || compact.PostTokens > 0 {
		return nil
	}
	dropPre, dropPost := extractCompactTokensFromGeneratorMetadata(entries, compact.PreTokens)
	if dropPre > 0 && (compact.PreTokens == 0 || dropPre > compact.PreTokens) {
		compact.PreTokens = dropPre
	}
	if dropPost > 0 {
		compact.PostTokens = dropPost
	} else if doneCW.TotalTokens > 0 && (compact.PreTokens == 0 || doneCW.TotalTokens < compact.PreTokens) {
		compact.PostTokens = doneCW.TotalTokens
	}
	if compact.PostTokens <= 0 {
		return nil
	}
	return &compact
}

func (s *session) consumeSubagentTokenUsage(ctx context.Context, childCascadeID string) (*types.TokenUsage, types.ContextWindow) {
	if s == nil || s.inst == nil || s.inst.client == nil || strings.TrimSpace(childCascadeID) == "" {
		return nil, types.ContextWindow{}
	}
	s.mu.Lock()
	if s.genMetaUnsupported {
		s.mu.Unlock()
		return nil, types.ContextWindow{}
	}
	offset := s.subagentGenOffsets[childCascadeID]
	s.mu.Unlock()

	callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	entries, err := s.inst.client.GetCascadeTrajectoryGeneratorMetadata(callCtx, childCascadeID, offset)
	if err != nil {
		var rpcErr *RPCError
		if errors.As(err, &rpcErr) && rpcErr.IsUnimplemented() {
			s.mu.Lock()
			s.genMetaUnsupported = true
			s.mu.Unlock()
		}
		return nil, types.ContextWindow{}
	}
	s.mu.Lock()
	s.subagentGenOffsets[childCascadeID] = offset + len(entries)
	steps := append([]TrajectoryStep(nil), s.subagentSteps[childCascadeID]...)
	s.mu.Unlock()
	return aggregateGeneratorMetadataUsage(entries, steps)
}

func (s *session) hasNonDaemonBackgroundTasksLocked() bool {
	for _, t := range s.backgroundTasks {
		if !s.backgroundDaemons[t.TaskID] {
			return true
		}
	}
	return false
}

// emitOutOfTurnStartIfNeeded transitions an idle session straight into an
// active out-of-turn reply as soon as the upstream cascade starts running.
// TurnStart is emitted before clearing any held background-task handoff state
// so the UI switches atomically from amber (background) to blue (replying).
func (s *session) emitOutOfTurnStartIfNeeded(status string) {
	if status != "CASCADE_RUN_STATUS_RUNNING" {
		return
	}
	s.mu.Lock()
	if s.activeTurn != nil || s.outOfTurnActive {
		s.mu.Unlock()
		return
	}
	if s.bgHandoffUntil.IsZero() && len(s.backgroundTasks) == 0 && len(s.stepsCache) <= s.lastIdleSteps {
		s.mu.Unlock()
		return
	}
	s.outOfTurnActive = true
	clearHeldBg := !s.bgHandoffUntil.IsZero() && len(s.backgroundTasks) > 0
	s.bgHandoffUntil = time.Time{}
	if clearHeldBg {
		s.backgroundTasks = nil
		s.backgroundDaemons = make(map[string]bool)
	}
	s.mu.Unlock()

	s.emit(types.Event{
		Type:      types.EventTypeTurnStart,
		SessionID: s.cascadeID,
	})
	if clearHeldBg {
		s.emit(types.Event{
			Type:      types.EventTypeBackgroundTasks,
			SessionID: s.cascadeID,
			Data: types.BackgroundTasksUpdate{
				Tasks: []types.BackgroundTask{},
			},
		})
	}
}

func (s *session) refreshBackgroundTasks(ctx context.Context) {
	s.refreshBackgroundTasksWithHandoff(ctx, false)
}

func (s *session) mergeActiveSubagentTasksLocked(base []types.BackgroundTask) []types.BackgroundTask {
	if len(s.activeSubagents) == 0 {
		return base
	}
	subTasks := make([]types.BackgroundTask, 0, len(s.activeSubagents))
	for _, task := range s.activeSubagents {
		subTasks = append(subTasks, task)
	}
	sort.Slice(subTasks, func(i, j int) bool {
		return subTasks[i].TaskID < subTasks[j].TaskID
	})
	seen := make(map[string]bool, len(base))
	for _, t := range base {
		seen[t.TaskID] = true
	}
	for _, t := range subTasks {
		if !seen[t.TaskID] {
			base = append(base, t)
		}
	}
	return base
}

// backgroundTaskCallID resolves the timeline tool-card call id for a
// background task. ListBackgroundTasks reports the step index (0-based, though
// some builds may report a 1-based index), so prefer the step whose tool name
// matches and fall back to the positional index before the synthetic step id.
func backgroundTaskCallID(steps []TrajectoryStep, stepIndex int, toolName string) string {
	matches := func(idx int) bool {
		if idx < 0 || idx >= len(steps) {
			return false
		}
		return extractStepToolName(steps[idx]) != "" &&
			(toolName == "" || strings.EqualFold(extractStepToolName(steps[idx]), toolName))
	}
	for _, idx := range []int{stepIndex, stepIndex - 1} {
		if matches(idx) {
			return stepCallID(steps[idx], idx)
		}
	}
	for _, idx := range []int{stepIndex, stepIndex - 1} {
		if idx >= 0 && idx < len(steps) {
			return stepCallID(steps[idx], idx)
		}
	}
	return fmt.Sprintf("step-%d", stepIndex)
}

func (s *session) refreshBackgroundTasksWithHandoff(ctx context.Context, allowHandoff bool) {
	if s == nil || s.inst == nil || s.inst.client == nil {
		return
	}
	s.bgRefreshMu.Lock()
	defer s.bgRefreshMu.Unlock()
	s.mu.Lock()
	unsupported := s.bgTasksUnsupported
	cid := s.cascadeID
	steps := s.stepsCache
	s.mu.Unlock()
	if cid == "" {
		return
	}

	next := make([]types.BackgroundTask, 0)
	daemons := make(map[string]bool)
	if !unsupported {
		rawTasks, err := s.inst.client.ListBackgroundTasks(ctx)
		if err != nil {
			var rpcErr *RPCError
			if errors.As(err, &rpcErr) && rpcErr.IsUnimplemented() {
				s.mu.Lock()
				s.bgTasksUnsupported = true
				s.mu.Unlock()
			} else {
				return
			}
		} else {
			for _, t := range rawTasks {
				desc := firstNonEmpty(t.ToolSummary, t.Description, t.ToolName)
				if t.ConversationID == cid {
					next = append(next, types.BackgroundTask{
						TaskID:      t.TaskID,
						ToolUseID:   backgroundTaskCallID(steps, t.StepIndex, t.ToolName),
						TaskType:    t.ToolName,
						Description: desc,
					})
					if t.IsDaemon {
						daemons[t.TaskID] = true
					}
					continue
				}
				// Background task launched inside a subagent conversation:
				// surface it in the parent dock with subagent attribution so
				// the user can identify and jump to the subagent's command.
				subSteps, owner, ok := s.subagentBackgroundOwner(t.ConversationID)
				if !ok {
					continue
				}
				next = append(next, types.BackgroundTask{
					TaskID:              t.TaskID,
					ToolUseID:           backgroundTaskCallID(subSteps, t.StepIndex, t.ToolName),
					TaskType:            t.ToolName,
					Description:         desc,
					ParentToolUseID:     owner.ParentToolUseID,
					SubagentTaskID:      owner.TaskID,
					SubagentDescription: owner.Description,
				})
				if t.IsDaemon {
					daemons[t.TaskID] = true
				}
			}
		}
	}

	now := time.Now()
	kickSync := false
	changed := false
	s.mu.Lock()
	next = s.mergeActiveSubagentTasksLocked(next)
	next = s.mergeSubagentToolTasksLocked(next)
	next = stableBackgroundTaskOrder(next)
	if allowHandoff && len(next) == 0 && s.activeTurn == nil && !s.outOfTurnActive && s.hasNonDaemonBackgroundTasksLocked() {
		if s.bgHandoffUntil.IsZero() {
			s.bgHandoffUntil = now.Add(bgHandoffGrace)
			kickSync = true
		} else if !now.Before(s.bgHandoffUntil) {
			s.bgHandoffUntil = time.Time{}
			changed = !backgroundTasksSliceEqual(s.backgroundTasks, next)
			s.backgroundTasks = next
			s.backgroundDaemons = daemons
		}
	} else {
		s.bgHandoffUntil = time.Time{}
		changed = !backgroundTasksSliceEqual(s.backgroundTasks, next)
		s.backgroundTasks = next
		s.backgroundDaemons = daemons
	}
	s.mu.Unlock()

	if kickSync && s.streamCtx != nil && s.streamCtx.Err() == nil {
		go s.pollTrajectoryAndState(s.streamCtx)
	}
	if changed {
		s.emit(types.Event{
			Type:      types.EventTypeBackgroundTasks,
			SessionID: s.cascadeID,
			Data: types.BackgroundTasksUpdate{
				Tasks: next,
			},
		})
	}
}

// stableBackgroundTaskOrder keeps the upstream order deterministic so
// unchanged snapshots never re-emit just because a poll returned rows in a
// different order (which makes dock rows flicker).
func stableBackgroundTaskOrder(tasks []types.BackgroundTask) []types.BackgroundTask {
	if len(tasks) < 2 {
		return tasks
	}
	sort.SliceStable(tasks, func(i, j int) bool {
		leftOwner := 0
		rightOwner := 0
		if strings.TrimSpace(tasks[i].SubagentTaskID) != "" {
			leftOwner = 1
		}
		if strings.TrimSpace(tasks[j].SubagentTaskID) != "" {
			rightOwner = 1
		}
		if leftOwner != rightOwner {
			return leftOwner < rightOwner
		}
		if tasks[i].TaskID != tasks[j].TaskID {
			return tasks[i].TaskID < tasks[j].TaskID
		}
		return tasks[i].ToolUseID < tasks[j].ToolUseID
	})
	return tasks
}

type subagentBackgroundOwner struct {
	ParentToolUseID string
	TaskID          string
	Description     string
}

// subagentBackgroundOwner resolves a child conversation to its subagent
// attribution (parent invoke_subagent card call id, task id and label).
func (s *session) subagentBackgroundOwner(conversationID string) ([]TrajectoryStep, subagentBackgroundOwner, bool) {
	conversationID = strings.TrimSpace(conversationID)
	if conversationID == "" {
		return nil, subagentBackgroundOwner{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if tracker := s.subagentTrackers[conversationID]; tracker != nil {
		attr := tracker.attr
		owner := subagentBackgroundOwner{
			ParentToolUseID: strings.TrimSpace(attr.ParentToolUseID),
			TaskID:          strings.TrimSpace(attr.TaskID),
			Description:     firstNonEmpty(attr.TaskDescription, attr.SubagentType),
		}
		if owner.TaskID == "" {
			owner.TaskID = conversationID
		}
		return s.subagentSteps[conversationID], owner, true
	}
	if active, ok := s.activeSubagents[conversationID]; ok && strings.TrimSpace(active.TaskID) != "" {
		owner := subagentBackgroundOwner{
			ParentToolUseID: strings.TrimSpace(active.ToolUseID),
			TaskID:          strings.TrimPrefix(strings.TrimSpace(active.TaskID), "subagent:"),
			Description:     strings.TrimSpace(active.Description),
		}
		return s.subagentSteps[conversationID], owner, true
	}
	return nil, subagentBackgroundOwner{}, false
}

const subagentToolBackgroundTaskPrefix = "subagent-tool:"

func subagentToolBackgroundTaskID(callID string) string {
	return subagentToolBackgroundTaskPrefix + strings.TrimSpace(callID)
}

func isTerminalAntigravityToolStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "complete", "completed", "failed", "error", "canceled", "cancelled":
		return true
	default:
		return false
	}
}

// recordSubagentToolBackgroundEvents mirrors commands running inside a
// subagent conversation into the parent background-task list, attributed to
// that subagent so clients can label and jump to the child timeline card.
func (s *session) recordSubagentToolBackgroundEvents(attr subagentAttribution, events []types.Event) bool {
	if len(events) == 0 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.subagentToolTasks == nil {
		s.subagentToolTasks = make(map[string]types.BackgroundTask)
	}
	changed := false
	for _, ev := range events {
		tc, ok := ev.Data.(types.ToolCall)
		if !ok {
			continue
		}
		callID := strings.TrimSpace(tc.CallID)
		if callID == "" {
			continue
		}
		taskID := subagentToolBackgroundTaskID(callID)
		switch ev.Type {
		case types.EventTypeToolCall:
			if tc.Kind != types.ToolKindExecute || isTerminalAntigravityToolStatus(tc.Status) {
				continue
			}
			task := types.BackgroundTask{
				TaskID:              taskID,
				ToolUseID:           callID,
				TaskType:            "run_command",
				Description:         firstNonEmpty(tc.Title, attr.TaskDescription, tc.RawType),
				ParentToolUseID:     strings.TrimSpace(attr.ParentToolUseID),
				SubagentTaskID:      firstNonEmpty(attr.TaskID, attr.ParentToolUseID),
				SubagentDescription: firstNonEmpty(attr.TaskDescription, attr.SubagentType),
			}
			if prev, exists := s.subagentToolTasks[taskID]; !exists || prev != task {
				s.subagentToolTasks[taskID] = task
				changed = true
			}
		case types.EventTypeToolUpdate:
			if !isTerminalAntigravityToolStatus(tc.Status) {
				continue
			}
			if _, exists := s.subagentToolTasks[taskID]; exists {
				delete(s.subagentToolTasks, taskID)
				changed = true
			}
		}
	}
	return changed
}

func (s *session) mergeSubagentToolTasksLocked(base []types.BackgroundTask) []types.BackgroundTask {
	if len(s.subagentToolTasks) == 0 {
		return base
	}
	extra := make([]types.BackgroundTask, 0, len(s.subagentToolTasks))
	for _, task := range s.subagentToolTasks {
		extra = append(extra, task)
	}
	sort.Slice(extra, func(i, j int) bool {
		return extra[i].TaskID < extra[j].TaskID
	})
	seen := make(map[string]bool, len(base))
	seenToolUse := make(map[string]bool, len(base))
	seenRawSubagent := make(map[string]bool, len(base))
	for _, task := range base {
		seen[task.TaskID] = true
		if callID := strings.TrimSpace(task.ToolUseID); callID != "" {
			seenToolUse[callID] = true
		}
		// Track subagents that already have an upstream-reported task so the
		// synthetic step mirror is not shown alongside it (even before the
		// child steps cache resolves the upstream task's tool-call id).
		if !strings.HasPrefix(task.TaskID, subagentToolBackgroundTaskPrefix) {
			if subagentTaskID := strings.TrimSpace(task.SubagentTaskID); subagentTaskID != "" {
				seenRawSubagent[subagentTaskID] = true
			}
		}
	}
	for _, task := range extra {
		if seen[task.TaskID] {
			continue
		}
		if callID := strings.TrimSpace(task.ToolUseID); callID != "" && seenToolUse[callID] {
			continue
		}
		if subagentTaskID := strings.TrimSpace(task.SubagentTaskID); subagentTaskID != "" && seenRawSubagent[subagentTaskID] {
			continue
		}
		base = append(base, task)
	}
	return base
}

func (s *session) clearSubagentToolTasksLocked(subagentTaskID string) {
	if len(s.subagentToolTasks) == 0 {
		return
	}
	subagentTaskID = strings.TrimSpace(subagentTaskID)
	for id, task := range s.subagentToolTasks {
		if strings.TrimSpace(task.SubagentTaskID) == subagentTaskID {
			delete(s.subagentToolTasks, id)
		}
	}
}

func (s *session) startSubagentWatcher(sub dispatchedSubagent) {
	if strings.TrimSpace(sub.ConversationID) == "" {
		return
	}
	s.mu.Lock()
	if _, exists := s.activeSubagents[sub.ConversationID]; exists {
		s.mu.Unlock()
		return
	}
	tracker := s.subagentTrackers[sub.ConversationID]
	prevSteps := s.subagentStepsCount[sub.ConversationID]
	durableParentToolUseID := "subagent-" + sub.ConversationID
	if tracker == nil {
		parentToolUseID := sub.CallID
		if sub.IsReuse {
			// Reopened after the parent session restarted: the child session
			// was materialized with the durable invoke_subagent call id, not
			// the send_message call id.
			parentToolUseID = durableParentToolUseID
		}
		attr := subagentAttribution{
			ParentToolUseID: parentToolUseID,
			TaskID:          sub.ConversationID,
			SubagentType:    sub.TypeName,
			TaskDescription: sub.Role,
		}
		tracker = newStepTracker(s.cascadeID, 0, attr)
		s.subagentTrackers[sub.ConversationID] = tracker
	} else {
		// Reusing an existing subagent via send_message: keep the durable
		// parent tool-call id ("subagent-<cid>") that the child session was
		// materialized with and that its ParentToolCallID carries. Overwriting
		// it with the send_message call id broke dock click-to-locate matching
		// against the child session. Only fill it when missing.
		if strings.TrimSpace(tracker.attr.ParentToolUseID) == "" {
			if sub.IsReuse {
				tracker.attr.ParentToolUseID = durableParentToolUseID
			} else {
				tracker.attr.ParentToolUseID = sub.CallID
			}
		}
	}
	desc := firstNonEmpty(tracker.attr.TaskDescription, sub.Role, sub.TypeName, "Subagent")
	s.activeSubagents[sub.ConversationID] = types.BackgroundTask{
		TaskID:      "subagent:" + sub.ConversationID,
		ToolUseID:   sub.CallID,
		TaskType:    "subagent",
		Description: desc,
	}
	nextBg := s.mergeActiveSubagentTasksLocked(append([]types.BackgroundTask(nil), s.backgroundTasks...))
	bgChanged := !backgroundTasksSliceEqual(s.backgroundTasks, nextBg)
	if bgChanged {
		s.backgroundTasks = nextBg
		s.bgHandoffUntil = time.Time{}
	}
	s.mu.Unlock()

	if bgChanged {
		s.emit(types.Event{
			Type:      types.EventTypeBackgroundTasks,
			SessionID: s.cascadeID,
			Data: types.BackgroundTasksUpdate{
				Tasks: nextBg,
			},
		})
	}

	s.subagentWG.Add(1)
	go func() {
		defer s.subagentWG.Done()
		s.watchSubagent(sub, tracker, prevSteps)
	}()
}

func (s *session) subagentHasPendingBackgroundTasks(ctx context.Context, conversationID string) bool {
	if s == nil || s.inst == nil || s.inst.client == nil {
		return false
	}
	conversationID = strings.TrimSpace(conversationID)
	if conversationID == "" {
		return false
	}
	tasks, err := s.inst.client.ListBackgroundTasks(ctx)
	if err != nil {
		return false
	}
	for _, t := range tasks {
		if strings.EqualFold(strings.TrimSpace(t.ConversationID), conversationID) && !t.IsDaemon {
			return true
		}
	}
	return false
}

func (s *session) watchSubagent(sub dispatchedSubagent, tracker *stepTracker, prevSteps int) {
	attr := tracker.attr
	var (
		cwMu sync.Mutex
		cw   types.ContextWindow
	)
	var cleanupOnce sync.Once
	cleanup := func() {
		cleanupOnce.Do(func() {
			s.mu.Lock()
			delete(s.activeSubagents, sub.ConversationID)
			s.clearSubagentToolTasksLocked(sub.ConversationID)
			for key, ask := range s.pendingAsks {
				if ask.CascadeID == sub.ConversationID {
					delete(s.pendingAsks, key)
				}
			}
			s.mu.Unlock()
			if s.streamCtx != nil && s.streamCtx.Err() == nil {
				rCtx, rCancel := context.WithTimeout(s.streamCtx, 3*time.Second)
				s.refreshBackgroundTasksWithHandoff(rCtx, true)
				rCancel()
			}
		})
	}
	defer cleanup()
	trackerHadActivity := len(tracker.cursors) > 0 || len(tracker.spawnedSubagents) > 0 || tracker.hasHandledWaitSteps()
	hadPriorActivity := prevSteps > 0 || sub.IsReuse || trackerHadActivity
	// A child that already had activity before this watch (or a reused
	// send_message target) is allowed to complete on a terminal snapshot even
	// if nothing new arrives; a freshly spawned child must produce activity
	// first so an initial terminal/IDLE snapshot is not misread as completion.
	sawActivity := hadPriorActivity
	watchProgressed := false
	emittedChildContent := false
	watchStarted := time.Now()
	missingSince := time.Time{}
	lastStepsLen := 0
	stableTerminalPolls := 0
	pendingBgWait := false

	subCtx, cancelSub := context.WithCancel(s.streamCtx)
	defer cancelSub()

	// Subscribe to StreamAgentStateUpdates for low-latency child updates, with ticker fallback.
	wakeCh := make(chan struct{}, 1)

	syncOnce := func() (done bool, failed bool, terminalPending bool) {
		ctx, cancel := context.WithTimeout(s.streamCtx, 10*time.Second)
		defer cancel()
		resp, err := s.inst.client.GetCascadeTrajectory(ctx, sub.ConversationID)
		if err != nil || resp == nil {
			if err != nil && isConclusiveNotFoundError(err) {
				if missingSince.IsZero() {
					missingSince = time.Now()
				}
				// A transient 404 (or a freshly-spawned / reused child whose
				// trajectory is briefly missing) gets a bounded grace window;
				// any successful response clears it.
				if time.Since(missingSince) < subagentIdleGraceDelay {
					return false, true, true
				}
				return true, true, false
			}
			return false, false, false
		}
		missingSince = time.Time{}
		stepsLen := len(resp.Trajectory.Steps)
		stepsGrew := stepsLen > lastStepsLen
		if stepsGrew {
			lastStepsLen = stepsLen
		}
		s.mu.Lock()
		if s.subagentSteps == nil {
			s.subagentSteps = make(map[string][]TrajectoryStep)
		}
		s.subagentSteps[sub.ConversationID] = compactCachedTrajectorySteps(
			append([]TrajectoryStep(nil), resp.Trajectory.Steps...),
			len(resp.Trajectory.Steps),
			len(resp.Trajectory.Steps),
			0,
		)
		s.mu.Unlock()
		diff := tracker.processSteps(resp.Trajectory.TrajectoryID, resp.Trajectory.Steps)
		s.mu.Lock()
		if s.pendingAsks == nil {
			s.pendingAsks = make(map[string]pendingAskQuestion)
		}
		for _, ask := range diff.PendingAskQuestions {
			if s.isCanceledAskLocked(ask.CallID) {
				continue
			}
			ask.CascadeID = sub.ConversationID
			s.pendingAsks[ask.CallID] = ask
		}
		hasSubPendingAsk := false
		for key, ask := range s.pendingAsks {
			if ask.CascadeID != sub.ConversationID {
				continue
			}
			if !pendingAskStillWaiting(resp.Trajectory.Steps, ask) {
				delete(s.pendingAsks, key)
				continue
			}
			hasSubPendingAsk = true
		}
		s.mu.Unlock()
		status := strings.TrimSpace(resp.Status)
		if len(diff.Events) > 0 {
			emittedChildContent = true
		}
		if len(diff.Events) > 0 || len(resp.Trajectory.Steps) > prevSteps || status == "CASCADE_RUN_STATUS_RUNNING" {
			sawActivity = true
		}
		if len(diff.Events) > 0 || status == "CASCADE_RUN_STATUS_RUNNING" {
			watchProgressed = true
		}
		if len(resp.Trajectory.Steps) > prevSteps {
			s.mu.Lock()
			s.subagentStepsCount[sub.ConversationID] = len(resp.Trajectory.Steps)
			s.mu.Unlock()
		}
		if s.recordSubagentToolBackgroundEvents(attr, diff.Events) && s.streamCtx != nil && s.streamCtx.Err() == nil {
			go func() {
				rCtx, rCancel := context.WithTimeout(s.streamCtx, 3*time.Second)
				defer rCancel()
				s.refreshBackgroundTasksWithHandoff(rCtx, false)
			}()
		}
		for _, ev := range diff.Events {
			s.emit(ev)
		}
		for _, approve := range diff.AutoApproveSteps {
			item := approve
			go func() {
				aCtx, aCancel := context.WithTimeout(subCtx, 5*time.Second)
				err := s.inst.client.HandleCascadeUserInteraction(aCtx, sub.ConversationID, buildAutoApproveInteraction(item))
				aCancel()
				if err != nil && subCtx.Err() == nil {
					log.Printf("[antigravity] subagent auto_approve.error cascade=%s step=%d err=%v", sub.ConversationID, item.StepIndex, err)
					timer := time.NewTimer(autoApproveRetryDelay)
					select {
					case <-subCtx.Done():
						timer.Stop()
						return
					case <-timer.C:
					}
					tracker.clearHandledWaitStep(item.StepIndex, item.Sig)
					select {
					case wakeCh <- struct{}{}:
					default:
					}
					return
				}
				if err == nil && subCtx.Err() == nil {
					tracker.finishWaitStepAutoApprove(item.StepIndex, item.Sig)
					select {
					case wakeCh <- struct{}{}:
					default:
					}
				}
			}()
		}
		// Recursively watch nested subagents if the child spawns grandchildren.
		for _, childSub := range diff.NewSubagents {
			s.startSubagentWatcher(childSub)
		}

		if status != "" && isTerminalCascadeStatus(status) && sawActivity && !hasSubPendingAsk {
			failed := status == "CASCADE_RUN_STATUS_ERROR"
			// A child that handed a command to the upstream background task
			// runner goes IDLE while it waits for the task notification, then
			// resumes. Do not treat that pause as completion while a task for
			// this conversation is still listed upstream.
			if s.subagentHasPendingBackgroundTasks(ctx, sub.ConversationID) {
				pendingBgWait = true
				stableTerminalPolls = 0
				return false, failed, true
			}
			// Terminal status can become visible one poll before the trailing
			// planner text step. Wait for a stable snapshot before finishing so
			// the final reply stays inside the child's live exchange.
			if len(diff.Events) > 0 || stepsGrew {
				stableTerminalPolls = 0
				return false, failed, true
			}
			// A reused/previously-active child can be observed terminal for a
			// moment before its new send_message turn starts; give it a short
			// idle grace before treating the unchanged terminal snapshot as the
			// final state so a reuse to an ended/missing conversation still
			// exits and cleans up.
			if !watchProgressed && time.Since(watchStarted) < subagentIdleGraceDelay {
				return false, failed, true
			}
			// After a background-task pause, allow one extra poll for the
			// resumed child run to transition back to RUNNING.
			if pendingBgWait && stableTerminalPolls < 1 {
				stableTerminalPolls++
				return false, failed, true
			}
			return true, failed, false
		}
		stableTerminalPolls = 0
		pendingBgWait = false
		return false, false, false
	}

	go func() {
		subID := fmt.Sprintf("mindfs-sub-%s-%d", sub.ConversationID, s.subSeq.Add(1))
		resp, err := s.inst.client.StreamAgentStateUpdates(subCtx, sub.ConversationID, subID)
		if err != nil {
			return
		}
		defer resp.Body.Close()
		sawSubGenMetaIndex := false
		for {
			flag, body, err := readConnectEnvelope(resp.Body)
			if err != nil || flag&0x02 != 0 {
				return
			}
			var state UpstreamAgentStateUpdate
			if json.Unmarshal(body, &state) == nil {
				if cwu := state.Update.ContextWindowUsage; cwu != nil {
					if cwu.GeneratorMetadataIndex != nil {
						sawSubGenMetaIndex = true
					}
					s.mu.Lock()
					consumed := s.subagentGenOffsets[sub.ConversationID]
					s.mu.Unlock()
					if !isStaleContextUsageIndex(cwu, consumed, sawSubGenMetaIndex) {
						nextCW := types.ContextWindow{
							TotalTokens:        int(cwu.EstimatedTokensUsed),
							ModelContextWindow: int(cwu.MaxContextTokens),
						}
						cwMu.Lock()
						nextCW = nextCW.PreserveBreakdownFrom(cw)
						changed := !nextCW.Equal(cw) && (nextCW.TotalTokens > 0 || nextCW.ModelContextWindow > 0)
						if changed {
							cw = nextCW.Clone()
						}
						cwMu.Unlock()
						if changed {
							s.emit(types.Event{
								Type:      types.EventTypeContextUpdate,
								SessionID: s.cascadeID,
								Data: types.ContextUpdate{
									ContextWindow:   nextCW,
									ParentToolUseID: attr.ParentToolUseID,
									TaskID:          attr.TaskID,
									SubagentType:    attr.SubagentType,
									TaskDescription: attr.TaskDescription,
								},
							})
						}
					}
				}
			}
			select {
			case wakeCh <- struct{}{}:
			default:
			}
		}
	}()

	ticker := time.NewTicker(subagentPollInterval)
	defer ticker.Stop()

	finishChild := func(failed bool) {
		cleanup()
		usageCtx := s.streamCtx
		if usageCtx == nil {
			usageCtx = context.Background()
		}
		// Always consume generator metadata so silent turns still advance
		// subagentGenOffsets; only an actually-contentful turn emits the child
		// MessageDone.
		childUsage, metaCW := s.consumeSubagentTokenUsage(usageCtx, sub.ConversationID)
		if emittedChildContent {
			cwMu.Lock()
			finalCW := cw
			cwMu.Unlock()
			finalCW = mergeContextWindow(finalCW, metaCW)
			s.emit(types.Event{
				Type:      types.EventTypeMessageDone,
				SessionID: s.cascadeID,
				Data: types.MessageDone{
					ContextWindow:   finalCW,
					TokenUsage:      childUsage,
					ParentToolUseID: attr.ParentToolUseID,
					TaskID:          attr.TaskID,
					SubagentType:    attr.SubagentType,
					TaskDescription: attr.TaskDescription,
				},
			})
		}
		if !sub.IsReuse {
			termStatus := "completed"
			if failed {
				termStatus = "failed"
			}
			s.emit(types.Event{
				Type:      types.EventTypeToolUpdate,
				SessionID: s.cascadeID,
				Data: types.ToolCall{
					CallID:  sub.CallID,
					Title:   sub.Role,
					Status:  termStatus,
					Kind:    types.ToolKindTask,
					RawType: "claude_task",
					Meta: map[string]any{
						"parentToolUseId": sub.CallID,
						"taskId":          sub.ConversationID,
						"subagentType":    sub.TypeName,
						"taskDescription": sub.Role,
					},
				},
			})
		}
	}

	var settleTimer *time.Timer
	var settleC <-chan time.Time
	armSettle := func() {
		if settleC != nil {
			return
		}
		if settleTimer == nil {
			settleTimer = time.NewTimer(subagentTerminalSettleInterval)
		} else {
			settleTimer.Reset(subagentTerminalSettleInterval)
		}
		settleC = settleTimer.C
	}
	defer func() {
		if settleTimer != nil {
			settleTimer.Stop()
		}
	}()
	handleSync := func() bool {
		done, failed, pending := syncOnce()
		if done {
			finishChild(failed)
			return true
		}
		if pending {
			armSettle()
		}
		return false
	}

	if handleSync() {
		return
	}

	for {
		select {
		case <-s.streamCtx.Done():
			return
		case <-wakeCh:
			if handleSync() {
				return
			}
		case <-ticker.C:
			if handleSync() {
				return
			}
		case <-settleC:
			settleC = nil
			if handleSync() {
				return
			}
		}
	}
}

func extractLastCascadeConfig(resp *UpstreamTrajectoryResp) json.RawMessage {
	if resp == nil || len(resp.Trajectory.ExecutorMetadatas) == 0 {
		return nil
	}
	for i := len(resp.Trajectory.ExecutorMetadatas) - 1; i >= 0; i-- {
		cfg := resp.Trajectory.ExecutorMetadatas[i].CascadeConfig
		if len(cfg) > 0 {
			return cfg
		}
	}
	return nil
}

func hasAssistantOrToolEvent(events []types.Event) bool {
	for _, ev := range events {
		switch ev.Type {
		case types.EventTypeMessageChunk,
			types.EventTypeThoughtChunk,
			types.EventTypeToolCall,
			types.EventTypeToolUpdate,
			types.EventTypeTaskUpdate,
			types.EventTypePlanUpdate:
			return true
		}
	}
	return false
}

func hasSubstantiveAssistantEvent(events []types.Event) bool {
	for _, ev := range events {
		switch ev.Type {
		case types.EventTypeMessageChunk,
			types.EventTypePlanUpdate:
			return true
		}
	}
	return false
}

func backgroundTasksSliceEqual(a, b []types.BackgroundTask) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Log diagnostic helper keeping package imports clean.
var _ = log.Printf
