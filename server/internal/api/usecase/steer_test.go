package usecase

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
	rootfs "mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

type fakeSteerRuntimeSession struct {
	mu            sync.Mutex
	supportsSteer bool
	steerErr      error
	steered       []string
	canceled      int
	onUpdate      func(agenttypes.Event)
}

func (f *fakeSteerRuntimeSession) SendMessage(context.Context, string) error { return nil }
func (f *fakeSteerRuntimeSession) AnswerQuestion(context.Context, agenttypes.AskUserAnswer) error {
	return nil
}
func (f *fakeSteerRuntimeSession) CurrentModel() string                      { return "test-model" }
func (f *fakeSteerRuntimeSession) SetModel(context.Context, string) error    { return nil }
func (f *fakeSteerRuntimeSession) ListModels(context.Context) (agenttypes.ModelList, error) {
	return agenttypes.ModelList{}, nil
}
func (f *fakeSteerRuntimeSession) SetMode(context.Context, string) error    { return nil }
func (f *fakeSteerRuntimeSession) SetPlanMode(context.Context, bool) error  { return nil }
func (f *fakeSteerRuntimeSession) ListModes(context.Context) (agenttypes.ModeList, error) {
	return agenttypes.ModeList{}, nil
}
func (f *fakeSteerRuntimeSession) ListCommands(context.Context) (agenttypes.CommandList, error) {
	return agenttypes.CommandList{}, nil
}
func (f *fakeSteerRuntimeSession) CancelCurrentTurn() error {
	f.mu.Lock()
	f.canceled++
	f.mu.Unlock()
	return nil
}
func (f *fakeSteerRuntimeSession) OnUpdate(fn func(agenttypes.Event)) {
	f.mu.Lock()
	f.onUpdate = fn
	f.mu.Unlock()
}
func (f *fakeSteerRuntimeSession) SessionID() string { return "fake-steer-sid" }
func (f *fakeSteerRuntimeSession) ContextWindow(context.Context) (agenttypes.ContextWindow, error) {
	return agenttypes.ContextWindow{}, nil
}
func (f *fakeSteerRuntimeSession) Close() error { return nil }

func (f *fakeSteerRuntimeSession) SupportsSteer() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.supportsSteer
}

func (f *fakeSteerRuntimeSession) SteerMessage(_ context.Context, content string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.steerErr != nil {
		return f.steerErr
	}
	f.steered = append(f.steered, content)
	return nil
}

type fakeNonSteerSession struct {
	canceled int
}

func (f *fakeNonSteerSession) SendMessage(context.Context, string) error { return nil }
func (f *fakeNonSteerSession) AnswerQuestion(context.Context, agenttypes.AskUserAnswer) error {
	return nil
}
func (f *fakeNonSteerSession) CurrentModel() string                   { return "acp-model" }
func (f *fakeNonSteerSession) SetModel(context.Context, string) error { return nil }
func (f *fakeNonSteerSession) ListModels(context.Context) (agenttypes.ModelList, error) {
	return agenttypes.ModelList{}, nil
}
func (f *fakeNonSteerSession) SetMode(context.Context, string) error   { return nil }
func (f *fakeNonSteerSession) SetPlanMode(context.Context, bool) error { return nil }
func (f *fakeNonSteerSession) ListModes(context.Context) (agenttypes.ModeList, error) {
	return agenttypes.ModeList{}, nil
}
func (f *fakeNonSteerSession) ListCommands(context.Context) (agenttypes.CommandList, error) {
	return agenttypes.CommandList{}, nil
}
func (f *fakeNonSteerSession) CancelCurrentTurn() error {
	f.canceled++
	return nil
}
func (f *fakeNonSteerSession) OnUpdate(func(agenttypes.Event)) {}
func (f *fakeNonSteerSession) SessionID() string               { return "acp-sid" }
func (f *fakeNonSteerSession) ContextWindow(context.Context) (agenttypes.ContextWindow, error) {
	return agenttypes.ContextWindow{}, nil
}
func (f *fakeNonSteerSession) Close() error { return nil }

func TestServiceSteerMessageBypassesSendLockAndRecordsAux(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := session.NewManager(root)
	created, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "Steer"})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	svc := &Service{Registry: &commandTestRegistry{root: root, manager: manager}}

	// Hold sendLock to mimic an in-flight SendMessage turn.
	sendLock := getSessionSendLock(created.Key)
	sendLock.Lock()
	defer sendLock.Unlock()

	_, cancel := context.WithCancel(ctx)
	defer cancel()
	registerActiveTurn(root.ID, created.Key, cancel)
	defer unregisterActiveTurn(root.ID, created.Key)

	fakeSess := &fakeSteerRuntimeSession{supportsSteer: true}
	setActiveTurnSession(root.ID, created.Key, fakeSess)

	var recorded []session.SteerUserAux
	setActiveTurnMeta(root.ID, created.Key, "codex", func(steer session.SteerUserAux) (int, int, bool) {
		recorded = append(recorded, steer)
		return 2, 3, true
	})

	if !svc.SupportsSteer(root.ID, created.Key, "codex") {
		t.Fatal("SupportsSteer() = false, want true")
	}

	ts := time.Date(2026, 12, 25, 6, 15, 0, 0, time.UTC)
	out, err := svc.SteerMessage(ctx, SteerMessageInput{
		RootID:        root.ID,
		Key:           created.Key,
		Content:       "skip docs, focus on tests",
		Agent:         "codex",
		SteerID:       "steer-abc",
		UserTimestamp: ts,
	})
	if err != nil {
		t.Fatalf("SteerMessage returned error: %v", err)
	}
	if !out.Steered || out.Fallback != SteerFallbackNone {
		t.Fatalf("unexpected output: %#v", out)
	}
	if out.Steer.ID != "steer-abc" || out.Steer.Seq != 2 || out.Steer.Line != 3 || out.Steer.Status != "sent" {
		t.Fatalf("unexpected steer metadata: %#v", out.Steer)
	}
	if len(fakeSess.steered) != 1 || fakeSess.steered[0] != "skip docs, focus on tests" {
		t.Fatalf("runtime steered = %#v", fakeSess.steered)
	}
	if fakeSess.canceled != 0 {
		t.Fatalf("CancelCurrentTurn called %d times, want 0", fakeSess.canceled)
	}
	if len(recorded) != 1 || recorded[0].ID != "steer-abc" {
		t.Fatalf("recorded steer aux = %#v", recorded)
	}
}

func TestServiceSteerMessageFallbackPaths(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := session.NewManager(root)
	created, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "Fallback"})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	svc := &Service{Registry: &commandTestRegistry{root: root, manager: manager}}

	// 1. No active turn -> fallback no_active_turn.
	out, err := svc.SteerMessage(ctx, SteerMessageInput{RootID: root.ID, Key: created.Key, Content: "hi"})
	if err != nil || out.Steered || out.Fallback != SteerFallbackNoActiveTurn {
		t.Fatalf("idle fallback = (%#v, %v), want no_active_turn", out, err)
	}

	_, cancel := context.WithCancel(ctx)
	defer cancel()
	registerActiveTurn(root.ID, created.Key, cancel)
	defer unregisterActiveTurn(root.ID, created.Key)

	// 2. Non-steerer (ACP) -> fallback unsupported.
	setActiveTurnSession(root.ID, created.Key, &fakeNonSteerSession{})
	setActiveTurnMeta(root.ID, created.Key, "acp", nil)
	if svc.SupportsSteer(root.ID, created.Key, "acp") {
		t.Fatal("SupportsSteer() = true for non-steerer ACP session, want false")
	}
	out, err = svc.SteerMessage(ctx, SteerMessageInput{RootID: root.ID, Key: created.Key, Content: "hi"})
	if err != nil || out.Steered || out.Fallback != SteerFallbackUnsupported {
		t.Fatalf("non-steerer fallback = (%#v, %v), want unsupported", out, err)
	}

	// 3. Steerer with SupportsSteer()==false (e.g. old Claude CLI) -> fallback unsupported.
	fakeSess := &fakeSteerRuntimeSession{supportsSteer: false}
	setActiveTurnSession(root.ID, created.Key, fakeSess)
	setActiveTurnMeta(root.ID, created.Key, "claude", nil)
	out, err = svc.SteerMessage(ctx, SteerMessageInput{RootID: root.ID, Key: created.Key, Content: "hi"})
	if err != nil || out.Steered || out.Fallback != SteerFallbackUnsupported {
		t.Fatalf("unsupported cap fallback = (%#v, %v), want unsupported", out, err)
	}

	// 4. Steerer returning ErrSteerNoActiveTurn -> fallback no_active_turn.
	fakeSess.supportsSteer = true
	fakeSess.steerErr = agenttypes.ErrSteerNoActiveTurn
	setActiveTurnMeta(root.ID, created.Key, "claude", func(session.SteerUserAux) (int, int, bool) {
		return 2, 1, true
	})
	out, err = svc.SteerMessage(ctx, SteerMessageInput{RootID: root.ID, Key: created.Key, Content: "hi"})
	if err != nil || out.Steered || out.Fallback != SteerFallbackNoActiveTurn {
		t.Fatalf("sentinel no_active_turn fallback = (%#v, %v), want no_active_turn", out, err)
	}

	// 5. Agent mismatch -> fallback unsupported (never steer into wrong agent).
	fakeSess.steerErr = nil
	out, err = svc.SteerMessage(ctx, SteerMessageInput{RootID: root.ID, Key: created.Key, Agent: "codex", Content: "hi"})
	if err != nil || out.Steered || out.Fallback != SteerFallbackUnsupported {
		t.Fatalf("agent mismatch fallback = (%#v, %v), want unsupported", out, err)
	}

	// 6. Unexpected transport error returns error directly.
	boom := errors.New("broken pipe")
	fakeSess.steerErr = boom
	_, err = svc.SteerMessage(ctx, SteerMessageInput{RootID: root.ID, Key: created.Key, Agent: "claude", Content: "hi"})
	if !errors.Is(err, boom) {
		t.Fatalf("unexpected err = %v, want %v", err, boom)
	}
}

func TestDedupeExchangeAuxBufferAndAppendResponseChunkForSteer(t *testing.T) {
	items := []session.ExchangeAux{
		{Seq: 2, Line: 1, SteerUser: &session.SteerUserAux{ID: "s1", Content: "first", Status: "queued"}},
		{Seq: 2, Line: 2, Thought: "thinking"},
		{Seq: 2, Line: 2, SteerUser: &session.SteerUserAux{ID: "s1", Content: "first", Status: "sent"}},
		{Seq: 2, Line: 3, SteerUser: &session.SteerUserAux{ID: "s2", Content: "second", Status: "sent"}},
	}
	deduped := dedupeExchangeAuxBuffer(items)
	if len(deduped) != 3 {
		t.Fatalf("deduped len = %d, want 3: %#v", len(deduped), deduped)
	}
	if deduped[0].SteerUser == nil || deduped[0].SteerUser.ID != "s1" || deduped[0].SteerUser.Status != "sent" {
		t.Fatalf("deduped[0] = %#v, want s1 at first slot with latest status", deduped[0])
	}
	if deduped[2].SteerUser == nil || deduped[2].SteerUser.ID != "s2" {
		t.Fatalf("deduped[2] = %#v, want s2", deduped[2])
	}

	joined := appendResponseChunk("before steer", string(agenttypes.EventTypeSteerUser), "after steer")
	if joined != "before steer\n\nafter steer" {
		t.Fatalf("appendResponseChunk = %q, want paragraph break after steer_user", joined)
	}
}

func TestCopyForkHistoryPreservesSteerUserAux(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := session.NewManager(root)
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "Parent", Agent: "codex"})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}
	if err := manager.AddExchangeForAgent(ctx, parent, "user", "hello", "codex", "", "", ""); err != nil {
		t.Fatalf("add user: %v", err)
	}
	if err := manager.AddExchangeForAgent(ctx, parent, "agent", "first\n\nsecond", "codex", "", "", ""); err != nil {
		t.Fatalf("add agent: %v", err)
	}
	ts := time.Date(2026, 12, 25, 7, 0, 0, 0, time.UTC)
	if err := manager.AddExchangeAux(ctx, parent.Key, session.ExchangeAux{
		Seq:  2,
		Line: 1,
		SteerUser: &session.SteerUserAux{
			ID:        "steer-fork-1",
			Content:   "pivot mid-turn",
			Status:    "sent",
			Timestamp: ts,
		},
	}); err != nil {
		t.Fatalf("add steer aux: %v", err)
	}
	reloadedParent, err := manager.Get(ctx, parent.Key, 0)
	if err != nil {
		t.Fatalf("reload parent: %v", err)
	}
	child, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "Child", Agent: "codex"})
	if err != nil {
		t.Fatalf("create child: %v", err)
	}
	copied, err := copyForkHistory(ctx, manager, reloadedParent, child, 2, "codex")
	if err != nil {
		t.Fatalf("copyForkHistory: %v", err)
	}
	if copied != 2 {
		t.Fatalf("copied = %d, want 2", copied)
	}
	childAux, err := manager.GetExchangeAux(ctx, child.Key, 0)
	if err != nil {
		t.Fatalf("get child aux: %v", err)
	}
	items := childAux[2]
	if len(items) != 1 || items[0].SteerUser == nil || items[0].SteerUser.ID != "steer-fork-1" || items[0].SteerUser.Content != "pivot mid-turn" {
		t.Fatalf("child steer aux = %#v", items)
	}
}

func TestOutOfTurnObserverPersistsSteerUserAux(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("root-oot-steer", "root-oot-steer", t.TempDir())
	manager := session.NewManager(root)
	created, err := manager.Create(ctx, session.CreateInput{
		Type:  session.TypeChat,
		Agent: "claude",
		Name:  "Out-of-turn steer",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := manager.AddExchangeForAgent(ctx, created, "user", "run background job", "claude", "", "", ""); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if err := manager.AddExchangeForAgent(ctx, created, "agent", "started", "claude", "", "", ""); err != nil {
		t.Fatalf("seed agent: %v", err)
	}

	runtimeSess := &fakeSteerRuntimeSession{supportsSteer: true}
	svc := &Service{Registry: &commandTestRegistry{root: root, manager: manager}}

	startedCh := make(chan struct{}, 1)
	doneCh := make(chan struct{}, 1)
	obs := svc.attachOutOfTurnObserver(outOfTurnConfig{
		RootID:         root.ID,
		SessionKey:     created.Key,
		Agent:          "claude",
		RootAbs:        root.RootPath,
		ManagedRootAbs: root.RootPath,
		Root:           root,
		Manager:        manager,
		Runtime:        runtimeSess,
		OnStart: func(OutOfTurnStart) {
			select {
			case startedCh <- struct{}{}:
			default:
			}
		},
		OnDone: func(error) {
			select {
			case doneCh <- struct{}{}:
			default:
			}
		},
	})
	defer deactivateOutOfTurnObserver(ctx, created.Key)
	obs.Start()

	// Start autonomous continuation with a message chunk.
	obs.Handle(agenttypes.Event{
		Type: agenttypes.EventTypeMessageChunk,
		Data: agenttypes.MessageChunk{Content: "Background job finished."},
	})
	select {
	case <-startedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for out-of-turn start")
	}

	// Wait until active turn is registered with the runtime session.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if active := getActiveTurn(root.ID, created.Key); active != nil && active.getSession() != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	out, err := svc.SteerMessage(ctx, SteerMessageInput{
		RootID:  root.ID,
		Key:     created.Key,
		Agent:   "claude",
		Content: "also summarize errors",
		SteerID: "steer-oot-1",
	})
	if err != nil || !out.Steered {
		t.Fatalf("SteerMessage during out-of-turn = (%#v, %v), want steered=true", out, err)
	}

	// Complete the out-of-turn run.
	obs.Handle(agenttypes.Event{
		Type: agenttypes.EventTypeMessageChunk,
		Data: agenttypes.MessageChunk{Content: "Error summary: none."},
	})
	obs.Handle(agenttypes.Event{
		Type: agenttypes.EventTypeMessageDone,
		Data: agenttypes.MessageDone{},
	})
	select {
	case <-doneCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for out-of-turn done")
	}

	reloaded, err := manager.Get(ctx, created.Key, 0)
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	if len(reloaded.Exchanges) != 3 {
		t.Fatalf("exchanges len = %d, want 3 (steer must not allocate a new exchange seq)", len(reloaded.Exchanges))
	}
	auxBySeq, err := manager.GetExchangeAux(ctx, created.Key, 0)
	if err != nil {
		t.Fatalf("get aux: %v", err)
	}
	items := auxBySeq[3]
	if len(items) != 1 || items[0].SteerUser == nil || items[0].SteerUser.ID != "steer-oot-1" {
		t.Fatalf("persisted out-of-turn steer aux = %#v", items)
	}
	if items[0].Line != 1 {
		t.Fatalf("steer aux line = %d, want 1", items[0].Line)
	}
}

func TestActiveTurnSessionAccessesAreRaceFree(t *testing.T) {
	_, cancel := context.WithCancel(context.Background())
	defer cancel()
	registerActiveTurn("root-race", "sess-race", cancel)
	defer unregisterActiveTurn("root-race", "sess-race")

	s1 := &fakeSteerRuntimeSession{supportsSteer: true}
	s2 := &fakeSteerRuntimeSession{supportsSteer: true}
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			if i%2 == 0 {
				setActiveTurnSession("root-race", "sess-race", s1)
			} else {
				setActiveTurnSession("root-race", "sess-race", s2)
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			_ = InterruptSessionForEdit("root-race", "sess-race")
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			cancelActiveSessionTurn("root-race", "sess-race")
		}
	}()
	wg.Wait()
}

func TestSteerMessageRecordFailurePersistsFallbackOrErrors(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("root-fb", "root-fb", t.TempDir())
	manager := session.NewManager(root)
	created, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "RecordFB", Agent: "codex"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	svc := &Service{Registry: &commandTestRegistry{root: root, manager: manager}}

	_, cancel := context.WithCancel(ctx)
	defer cancel()
	registerActiveTurn(root.ID, created.Key, cancel)
	defer unregisterActiveTurn(root.ID, created.Key)

	// 1. Active turn without onSteer (like RunTransientSlashCommand) returns unsupported before calling runtime.
	fakeSess := &fakeSteerRuntimeSession{supportsSteer: true}
	setActiveTurnSession(root.ID, created.Key, fakeSess)
	out, err := svc.SteerMessage(ctx, SteerMessageInput{RootID: root.ID, Key: created.Key, Content: "no hook"})
	if err != nil || out.Steered || out.Fallback != SteerFallbackUnsupported {
		t.Fatalf("missing onSteer = (%#v, %v), want unsupported", out, err)
	}
	if len(fakeSess.steered) != 0 {
		t.Fatalf("runtime should not be called without onSteer, got %#v", fakeSess.steered)
	}

	// 2. When runtime accepted steer, onSteer returns ok=false, and no agent exchange exists,
	// SteerMessage returns Steered=true alongside ErrSteerAuxPersist so callers never re-queue
	// an already-delivered steer message.
	setActiveTurnMeta(root.ID, created.Key, "codex", func(session.SteerUserAux) (int, int, bool) {
		return 0, 0, false
	})
	out, err = svc.SteerMessage(ctx, SteerMessageInput{RootID: root.ID, Key: created.Key, Content: "cannot persist", SteerID: "st-aux-err"})
	if !errors.Is(err, ErrSteerAuxPersist) {
		t.Fatalf("err = %v, want ErrSteerAuxPersist", err)
	}
	if !out.Steered || out.Steer.ID != "st-aux-err" || out.Steer.Content != "cannot persist" {
		t.Fatalf("out = %#v, want Steered=true with delivered steer metadata", out)
	}

	// 3. When an agent exchange exists and recordSteer returns ok=false, fallback persists onto latest agent exchange.
	if err := manager.AddExchangeForAgent(ctx, created, "user", "hi", "codex", "", "", ""); err != nil {
		t.Fatalf("add user: %v", err)
	}
	if err := manager.AddExchangeForAgent(ctx, created, "agent", "line 1\nline 2", "codex", "", "", ""); err != nil {
		t.Fatalf("add agent: %v", err)
	}
	out, err = svc.SteerMessage(ctx, SteerMessageInput{RootID: root.ID, Key: created.Key, Content: "fallback persisted", SteerID: "st-fb-1"})
	if err != nil || !out.Steered {
		t.Fatalf("fallback persist = (%#v, %v), want steered=true", out, err)
	}
	if out.Steer.Seq != 2 || out.Steer.Line != 2 {
		t.Fatalf("fallback steer seq/line = (%d, %d), want (2, 2)", out.Steer.Seq, out.Steer.Line)
	}
	aux, err := manager.GetExchangeAux(ctx, created.Key, 0)
	if err != nil {
		t.Fatalf("get aux: %v", err)
	}
	if len(aux[2]) != 1 || aux[2][0].SteerUser == nil || aux[2][0].SteerUser.ID != "st-fb-1" {
		t.Fatalf("fallback persisted aux = %#v", aux[2])
	}
}

type blockingSteerRuntimeSession struct {
	fakeSteerRuntimeSession
	onSteerCall func()
}

func (b *blockingSteerRuntimeSession) SteerMessage(ctx context.Context, content string) error {
	if b.onSteerCall != nil {
		b.onSteerCall()
	}
	return b.fakeSteerRuntimeSession.SteerMessage(ctx, content)
}

func TestSteerMessageTOCTOUTurnRotationAndRuntimeReplacement(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("root-toctou", "root-toctou", t.TempDir())
	manager := session.NewManager(root)
	created, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "TOCTOU", Agent: "codex"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	svc := &Service{Registry: &commandTestRegistry{root: root, manager: manager}}

	// Case A: While runtime steer is in flight, turn 1 finishes and turn 2 starts on the SAME runtime session.
	var turn1Recorded, turn2Recorded []session.SteerUserAux
	var sessA *blockingSteerRuntimeSession
	sessA = &blockingSteerRuntimeSession{
		fakeSteerRuntimeSession: fakeSteerRuntimeSession{supportsSteer: true},
		onSteerCall: func() {
			// Simulate turn 1 unregistering and turn 2 starting on the same runtime session.
			_, cancel2 := context.WithCancel(ctx)
			registerActiveTurn(root.ID, created.Key, cancel2)
			setActiveTurnMeta(root.ID, created.Key, "codex", func(steer session.SteerUserAux) (int, int, bool) {
				turn2Recorded = append(turn2Recorded, steer)
				return 4, 1, true
			})
			setActiveTurnSession(root.ID, created.Key, sessA)
		},
	}
	_, cancel1 := context.WithCancel(ctx)
	defer cancel1()
	registerActiveTurn(root.ID, created.Key, cancel1)
	defer unregisterActiveTurn(root.ID, created.Key)
	setActiveTurnMeta(root.ID, created.Key, "codex", func(steer session.SteerUserAux) (int, int, bool) {
		turn1Recorded = append(turn1Recorded, steer)
		return 2, 1, true
	})
	setActiveTurnSession(root.ID, created.Key, sessA)

	out, err := svc.SteerMessage(ctx, SteerMessageInput{RootID: root.ID, Key: created.Key, Agent: "codex", Content: "rotated turn", SteerID: "st-rot"})
	if err != nil || !out.Steered || out.Steer.Seq != 4 {
		t.Fatalf("turn rotation steer = (%#v, %v), want steered on turn 2 (seq=4)", out, err)
	}
	if len(turn1Recorded) != 0 || len(turn2Recorded) != 1 {
		t.Fatalf("turn1=%d turn2=%d, want 0 and 1", len(turn1Recorded), len(turn2Recorded))
	}

	// Case B: Runtime session replaced during in-flight steer -> returns fallback no_active_turn.
	replacement := &fakeSteerRuntimeSession{supportsSteer: true}
	sessB := &blockingSteerRuntimeSession{
		fakeSteerRuntimeSession: fakeSteerRuntimeSession{supportsSteer: true},
		onSteerCall: func() {
			setActiveTurnSession(root.ID, created.Key, replacement)
		},
	}
	registerActiveTurn(root.ID, created.Key, cancel1)
	setActiveTurnMeta(root.ID, created.Key, "codex", func(session.SteerUserAux) (int, int, bool) {
		return 6, 1, true
	})
	setActiveTurnSession(root.ID, created.Key, sessB)

	out, err = svc.SteerMessage(ctx, SteerMessageInput{RootID: root.ID, Key: created.Key, Agent: "codex", Content: "replaced runtime"})
	if err != nil || out.Steered || out.Fallback != SteerFallbackNoActiveTurn {
		t.Fatalf("replaced runtime steer = (%#v, %v), want fallback no_active_turn", out, err)
	}
}
