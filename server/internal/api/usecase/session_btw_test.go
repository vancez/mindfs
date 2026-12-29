package usecase

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	agenttypes "mindfs/server/internal/agent/types"
	rootfs "mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

type btwTestRegistry struct {
	*commandTestRegistry
	pool      *agent.Pool
	importers map[string]agenttypes.ExternalSessionImporter
}

func (r *btwTestRegistry) GetAgentPool() *agent.Pool { return r.pool }

func (r *btwTestRegistry) GetExternalSessionImporter(agentName string) (agenttypes.ExternalSessionImporter, error) {
	if imp, ok := r.importers[agentName]; ok && imp != nil {
		return imp, nil
	}
	return nil, errors.New("importer not found: " + agentName)
}

type mockBTWImporter struct {
	agentName    string
	resolveFn    func(ctx context.Context, in agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error)
	importFn     func(ctx context.Context, in agenttypes.ImportExternalSessionInput) (agenttypes.ImportedExternalSession, error)
	resolveCalls []agenttypes.ResolveForkPointInput
	mu           sync.Mutex
}

func (m *mockBTWImporter) AgentName() string { return m.agentName }

func (m *mockBTWImporter) ListExternalSessions(context.Context, agenttypes.ListExternalSessionsInput) (agenttypes.ListExternalSessionsResult, error) {
	return agenttypes.ListExternalSessionsResult{}, nil
}

func (m *mockBTWImporter) ImportExternalSession(ctx context.Context, in agenttypes.ImportExternalSessionInput) (agenttypes.ImportedExternalSession, error) {
	if m.importFn != nil {
		return m.importFn(ctx, in)
	}
	return agenttypes.ImportedExternalSession{}, nil
}

func (m *mockBTWImporter) ResolveForkPointByAgentTurnIndex(ctx context.Context, in agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error) {
	m.mu.Lock()
	m.resolveCalls = append(m.resolveCalls, in)
	m.mu.Unlock()
	if m.resolveFn != nil {
		return m.resolveFn(ctx, in)
	}
	return agenttypes.ResolveForkPointOutput{}, errors.New("resolveFn not configured")
}

type mockBTWAgentSession struct {
	sessionID string
	model     string
	mu        sync.Mutex
	onUpdate  func(agenttypes.Event)
	prompts   []string
	sendFn    func(ctx context.Context, content string, emit func(agenttypes.Event)) error
	ctxWin    agenttypes.ContextWindow
	closed    bool
}

func (s *mockBTWAgentSession) SendMessage(ctx context.Context, content string) error {
	s.mu.Lock()
	s.prompts = append(s.prompts, content)
	onUpdate := s.onUpdate
	sendFn := s.sendFn
	ctxWin := s.ctxWin
	s.mu.Unlock()
	emit := func(ev agenttypes.Event) {
		s.mu.Lock()
		cb := s.onUpdate
		s.mu.Unlock()
		if cb != nil {
			cb(ev)
		} else if onUpdate != nil {
			onUpdate(ev)
		}
	}
	if sendFn != nil {
		return sendFn(ctx, content, emit)
	}
	emit(agenttypes.Event{Type: agenttypes.EventTypeMessageChunk, Data: agenttypes.MessageChunk{Content: "concise side answer"}})
	emit(agenttypes.Event{Type: agenttypes.EventTypeMessageDone, Data: agenttypes.MessageDone{ContextWindow: ctxWin}})
	return nil
}

func (s *mockBTWAgentSession) AnswerQuestion(context.Context, agenttypes.AskUserAnswer) error {
	return nil
}
func (s *mockBTWAgentSession) CurrentModel() string                       { return s.model }
func (s *mockBTWAgentSession) SetModel(context.Context, string) error     { return nil }
func (s *mockBTWAgentSession) ListModels(context.Context) (agenttypes.ModelList, error) {
	return agenttypes.ModelList{}, nil
}
func (s *mockBTWAgentSession) SetMode(context.Context, string) error     { return nil }
func (s *mockBTWAgentSession) SetPlanMode(context.Context, bool) error   { return nil }
func (s *mockBTWAgentSession) ListModes(context.Context) (agenttypes.ModeList, error) {
	return agenttypes.ModeList{}, nil
}
func (s *mockBTWAgentSession) ListCommands(context.Context) (agenttypes.CommandList, error) {
	return agenttypes.CommandList{}, nil
}
func (s *mockBTWAgentSession) CancelCurrentTurn() error { return nil }
func (s *mockBTWAgentSession) OnUpdate(cb func(agenttypes.Event)) {
	s.mu.Lock()
	s.onUpdate = cb
	s.mu.Unlock()
}
func (s *mockBTWAgentSession) SessionID() string { return s.sessionID }
func (s *mockBTWAgentSession) ContextWindow(context.Context) (agenttypes.ContextWindow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ctxWin, nil
}
func (s *mockBTWAgentSession) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return nil
}

func seedParentTurns(t *testing.T, ctx context.Context, m *session.Manager, agentName, model, mode, effort, fastService string, planMode bool, turns int) *session.Session {
	t.Helper()
	parent, err := m.Create(ctx, session.CreateInput{
		Type:     session.TypeChat,
		Agent:    agentName,
		Model:    model,
		Name:     "Main Task",
		PlanMode: planMode,
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= turns; i++ {
		if err := m.AddExchangeForAgent(ctx, parent, "user", fmt.Sprintf("main question %d", i), agentName, mode, effort, fastService); err != nil {
			t.Fatal(err)
		}
		if err := m.AddExchangeForAgent(ctx, parent, "agent", fmt.Sprintf("main answer %d", i), agentName, mode, effort, fastService); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.UpdateAgentState(ctx, parent, agentName, turns*2, "native-parent-"+agentName); err != nil {
		t.Fatal(err)
	}
	if err := m.UpdateLastContextWindow(ctx, parent, agenttypes.ContextWindow{TotalTokens: 4200, ModelContextWindow: 200000}); err != nil {
		t.Fatal(err)
	}
	parent, err = m.Get(ctx, parent.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	return parent
}

func TestCreateBTWSessionAllSupportedAgentsAndFirstTurnPrompt(t *testing.T) {
	cases := []struct {
		name         string
		agentName    string
		protocol     agent.Protocol
		model        string
		mode         string
		effort       string
		fastService  string
		planMode     bool
		forkPoint    agenttypes.ResolveForkPointOutput
	}{
		{
			name:      "claude",
			agentName: "claude",
			protocol:  agent.ProtocolClaudeSDK,
			model:     "claude-sonnet-4-6",
			mode:      "default",
			effort:    "high",
			planMode:  true,
			forkPoint: agenttypes.ResolveForkPointOutput{
				Kind:              agenttypes.ForkPointClaudeMessageUUID,
				AgentSessionID:    "native-parent-claude",
				ClaudeMessageUUID: "msg-uuid-turn-2",
			},
		},
		{
			name:        "codex",
			agentName:   "codex",
			protocol:    agent.ProtocolCodexSDK,
			model:       "gpt-5.4",
			mode:        "agent",
			effort:      "medium",
			fastService: "fast",
			forkPoint: agenttypes.ResolveForkPointOutput{
				Kind:             agenttypes.ForkPointCodexUserOrdinal,
				AgentSessionID:   "native-parent-codex",
				CodexUserOrdinal: 2,
			},
		},
		{
			name:      "antigravity",
			agentName: "antigravity",
			protocol:  agent.ProtocolAntigravityRPC,
			model:     "gemini-3-pro",
			mode:      "planning",
			effort:    "high",
			forkPoint: agenttypes.ResolveForkPointOutput{
				Kind:                 agenttypes.ForkPointAntigravityStep,
				AgentSessionID:       "native-parent-antigravity",
				AntigravityStepIndex: 17,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
			m := session.NewManager(root)
			parent := seedParentTurns(t, ctx, m, tc.agentName, tc.model, tc.mode, tc.effort, tc.fastService, tc.planMode, 2)

			var (
				openMu    sync.Mutex
				openCalls []agenttypes.OpenSessionInput
				childRT   *mockBTWAgentSession
			)
			pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{
				Name:     tc.agentName,
				Protocol: tc.protocol,
				Command:  "unused",
			}}})
			defer pool.CloseAll()
			pool.SetOpenSessionOverride(func(_ context.Context, proto agent.Protocol, _ agent.Definition, in agenttypes.OpenSessionInput) (agenttypes.Session, error) {
				if proto != tc.protocol {
					t.Errorf("protocol = %s, want %s", proto, tc.protocol)
				}
				openMu.Lock()
				openCalls = append(openCalls, in)
				childRT = &mockBTWAgentSession{
					sessionID: "native-btw-" + tc.agentName,
					model:     in.Model,
					ctxWin:    agenttypes.ContextWindow{TotalTokens: 900, ModelContextWindow: 200000},
				}
				rt := childRT
				openMu.Unlock()
				return rt, nil
			})

			imp := &mockBTWImporter{
				agentName: tc.agentName,
				resolveFn: func(_ context.Context, in agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error) {
					if in.AgentSessionID != "native-parent-"+tc.agentName {
						t.Errorf("resolver agent session id = %q", in.AgentSessionID)
					}
					if in.AgentTurnIndex != 2 {
						t.Errorf("resolver agent turn index = %d, want 2", in.AgentTurnIndex)
					}
					return tc.forkPoint, nil
				},
			}
			svc := Service{Registry: &btwTestRegistry{
				commandTestRegistry: &commandTestRegistry{root: root, manager: m},
				pool:                pool,
				importers:           map[string]agenttypes.ExternalSessionImporter{tc.agentName: imp},
			}}

			out, err := svc.CreateBTWSession(ctx, CreateBTWSessionInput{
				RootID:           root.ID,
				ParentSessionKey: parent.Key,
				Question:         "What does helper X do?",
				Quote:            "func helperX() {}",
			})
			if err != nil {
				t.Fatalf("CreateBTWSession failed: %v", err)
			}
			child := out.Session
			if child == nil || child.Key == "" || child.Key == parent.Key {
				t.Fatalf("invalid child session: %+v", child)
			}
			if child.ParentSessionKey != parent.Key {
				t.Fatalf("ParentSessionKey = %q, want %q", child.ParentSessionKey, parent.Key)
			}
			if len(child.Exchanges) != 0 {
				t.Fatalf("expected 0 copied exchanges in btw child, got %d", len(child.Exchanges))
			}
			src, ok := ParseBTWSource(child.Source)
			if !ok {
				t.Fatalf("ParseBTWSource failed for %q", child.Source)
			}
			if src.Type != SessionSourceTypeBTW || src.SessionKey != parent.Key || src.Anchor.Seq != 4 || src.Anchor.AgentTurnIndex != 2 || src.Anchor.Quote != "func helperX() {}" {
				t.Fatalf("unexpected btw source: %+v", src)
			}
			if ParseSessionSourceType(child.Source) != SessionSourceTypeBTW {
				t.Fatalf("ParseSessionSourceType = %q, want btw", ParseSessionSourceType(child.Source))
			}
			if out.Model != tc.model || out.Mode != tc.mode || out.Effort != tc.effort || out.FastService != tc.fastService || out.PlanMode != tc.planMode {
				t.Fatalf("inherited settings mismatch: got (%q,%q,%q,%q,%v)", out.Model, out.Mode, out.Effort, out.FastService, out.PlanMode)
			}
			if len(openCalls) != 1 {
				t.Fatalf("open calls = %d, want 1", len(openCalls))
			}
			if openCalls[0].ForkPoint != tc.forkPoint {
				t.Fatalf("ForkPoint = %+v, want %+v", openCalls[0].ForkPoint, tc.forkPoint)
			}
			if !openCalls[0].SideQuestion {
				t.Fatalf("expected OpenSessionInput.SideQuestion=true for /btw")
			}
			if openCalls[0].AgentCtxSeq != 0 || openCalls[0].Model != tc.model || openCalls[0].Mode != tc.mode || openCalls[0].Effort != tc.effort || openCalls[0].FastService != tc.fastService || openCalls[0].PlanMode != tc.planMode {
				t.Fatalf("unexpected OpenSessionInput: %+v", openCalls[0])
			}

			// First SendMessage must reuse the already-forked runtime (no reopen),
			// prepend the /btw preamble + quote, and persist only the raw Q&A.
			if err := svc.SendMessage(ctx, SendMessageInput{
				RootID:      root.ID,
				Key:         child.Key,
				Agent:       tc.agentName,
				Model:       out.Model,
				Mode:        out.Mode,
				Effort:      out.Effort,
				FastService: out.FastService,
				PlanMode:    &out.PlanMode,
				Content:     "What does helper X do?",
			}); err != nil {
				t.Fatalf("first SendMessage failed: %v", err)
			}
			if len(openCalls) != 1 {
				t.Fatalf("first SendMessage unnecessarily reopened runtime: openCalls=%d", len(openCalls))
			}
			if len(childRT.prompts) != 1 {
				t.Fatalf("prompts sent = %d, want 1", len(childRT.prompts))
			}
			firstPrompt := childRT.prompts[0]
			if !strings.Contains(firstPrompt, "[BTW_SIDE_QUESTION]") ||
				!strings.Contains(firstPrompt, "Do NOT modify") ||
				!strings.Contains(firstPrompt, "func helperX() {}") ||
				!strings.Contains(firstPrompt, "What does helper X do?") {
				t.Fatalf("first prompt missing btw preamble/quote/question:\n%s", firstPrompt)
			}
			if strings.Contains(firstPrompt, "MindFS context:") {
				t.Fatalf("btw initial prompt should not append MindFS orchestration boilerplate:\n%s", firstPrompt)
			}

			// Follow-up SendMessage must NOT re-prepend the btw preamble.
			if err := svc.SendMessage(ctx, SendMessageInput{
				RootID:  root.ID,
				Key:     child.Key,
				Agent:   tc.agentName,
				Content: "Follow-up detail?",
			}); err != nil {
				t.Fatalf("follow-up SendMessage failed: %v", err)
			}
			if len(childRT.prompts) != 2 {
				t.Fatalf("prompts sent = %d, want 2", len(childRT.prompts))
			}
			if strings.Contains(childRT.prompts[1], "[BTW_SIDE_QUESTION]") {
				t.Fatalf("follow-up prompt should not repeat btw preamble:\n%s", childRT.prompts[1])
			}

			reloadedChild, err := m.Get(ctx, child.Key, 0)
			if err != nil {
				t.Fatal(err)
			}
			if len(reloadedChild.Exchanges) != 4 {
				t.Fatalf("child exchanges = %d, want 4", len(reloadedChild.Exchanges))
			}
			if reloadedChild.Exchanges[0].Content != "What does helper X do?" {
				t.Fatalf("persisted user exchange polluted: %q", reloadedChild.Exchanges[0].Content)
			}
			childBinding, err := m.FindAgentBinding(ctx, child.Key, tc.agentName)
			if err != nil || childBinding == nil || childBinding.AgentSessionID != "native-btw-"+tc.agentName {
				t.Fatalf("unexpected child binding: %+v %v", childBinding, err)
			}

			// Parent must be completely untouched.
			reloadedParent, err := m.Get(ctx, parent.Key, 0)
			if err != nil {
				t.Fatal(err)
			}
			if len(reloadedParent.Exchanges) != 4 || reloadedParent.LastContextWindow.TotalTokens != 4200 {
				t.Fatalf("parent modified by btw: exchanges=%d ctx=%+v", len(reloadedParent.Exchanges), reloadedParent.LastContextWindow)
			}
			parentBinding, err := m.FindAgentBinding(ctx, parent.Key, tc.agentName)
			if err != nil || parentBinding == nil || parentBinding.AgentSessionID != "native-parent-"+tc.agentName {
				t.Fatalf("parent agent binding changed: %+v %v", parentBinding, err)
			}
		})
	}
}

func TestCreateBTWSessionExplicitAnchorSeq(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	m := session.NewManager(root)
	parent := seedParentTurns(t, ctx, m, "claude", "claude-sonnet-4-6", "", "high", "", false, 3)

	pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "claude", Protocol: agent.ProtocolClaudeSDK}}})
	defer pool.CloseAll()
	pool.SetOpenSessionOverride(func(_ context.Context, _ agent.Protocol, _ agent.Definition, in agenttypes.OpenSessionInput) (agenttypes.Session, error) {
		return &mockBTWAgentSession{sessionID: "btw-seq-2", model: in.Model}, nil
	})
	imp := &mockBTWImporter{
		agentName: "claude",
		resolveFn: func(_ context.Context, in agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error) {
			if in.AgentTurnIndex != 1 {
				t.Fatalf("expected turn index 1 for anchor seq 2, got %d", in.AgentTurnIndex)
			}
			return agenttypes.ResolveForkPointOutput{
				Kind:              agenttypes.ForkPointClaudeMessageUUID,
				AgentSessionID:    in.AgentSessionID,
				ClaudeMessageUUID: "uuid-turn-1",
			}, nil
		},
	}
	svc := Service{Registry: &btwTestRegistry{
		commandTestRegistry: &commandTestRegistry{root: root, manager: m},
		pool:                pool,
		importers:           map[string]agenttypes.ExternalSessionImporter{"claude": imp},
	}}

	out, err := svc.CreateBTWSession(ctx, CreateBTWSessionInput{
		RootID:           root.ID,
		ParentSessionKey: parent.Key,
		Question:         "About turn 1?",
		AnchorSeq:        2,
	})
	if err != nil {
		t.Fatalf("CreateBTWSession failed: %v", err)
	}
	if out.Source.Anchor.Seq != 2 || out.Source.Anchor.AgentTurnIndex != 1 {
		t.Fatalf("unexpected anchor: %+v", out.Source.Anchor)
	}
}

func TestBTWSessionWhileParentRunningDoesNotBlockAndAnchorsOnCompletedTurn(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	m := session.NewManager(root)
	parent := seedParentTurns(t, ctx, m, "codex", "gpt-5.4", "", "medium", "", false, 2)

	parentStarted := make(chan struct{})
	releaseParent := make(chan struct{})
	parentDone := make(chan error, 1)

	pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "codex", Protocol: agent.ProtocolCodexSDK}}})
	defer pool.CloseAll()

	parentPoolKey := agentPoolSessionKey(parent.Key, "codex")
	pool.SetOpenSessionOverride(func(_ context.Context, _ agent.Protocol, _ agent.Definition, in agenttypes.OpenSessionInput) (agenttypes.Session, error) {
		if in.SessionKey == parentPoolKey {
			return &mockBTWAgentSession{
				sessionID: "native-parent-codex",
				model:     in.Model,
				ctxWin:    agenttypes.ContextWindow{TotalTokens: 5000, ModelContextWindow: 200000},
				sendFn: func(ctx context.Context, _ string, emit func(agenttypes.Event)) error {
					close(parentStarted)
					select {
					case <-releaseParent:
					case <-ctx.Done():
						return ctx.Err()
					}
					emit(agenttypes.Event{Type: agenttypes.EventTypeMessageChunk, Data: agenttypes.MessageChunk{Content: "main turn 3 done"}})
					emit(agenttypes.Event{Type: agenttypes.EventTypeMessageDone, Data: agenttypes.MessageDone{ContextWindow: agenttypes.ContextWindow{TotalTokens: 5000, ModelContextWindow: 200000}}})
					return nil
				},
			}, nil
		}
		return &mockBTWAgentSession{
			sessionID: "native-btw-codex",
			model:     in.Model,
			ctxWin:    agenttypes.ContextWindow{TotalTokens: 777, ModelContextWindow: 200000},
			sendFn: func(_ context.Context, _ string, emit func(agenttypes.Event)) error {
				emit(agenttypes.Event{Type: agenttypes.EventTypeMessageChunk, Data: agenttypes.MessageChunk{Content: "fast btw answer"}})
				emit(agenttypes.Event{Type: agenttypes.EventTypeMessageDone, Data: agenttypes.MessageDone{ContextWindow: agenttypes.ContextWindow{TotalTokens: 777, ModelContextWindow: 200000}}})
				return nil
			},
		}, nil
	})

	imp := &mockBTWImporter{
		agentName: "codex",
		resolveFn: func(_ context.Context, in agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error) {
			if in.AgentTurnIndex != 2 {
				return agenttypes.ResolveForkPointOutput{}, fmt.Errorf("want completed turn 2, got %d", in.AgentTurnIndex)
			}
			return agenttypes.ResolveForkPointOutput{
				Kind:             agenttypes.ForkPointCodexUserOrdinal,
				AgentSessionID:   in.AgentSessionID,
				CodexUserOrdinal: 2,
			}, nil
		},
	}
	svc := Service{Registry: &btwTestRegistry{
		commandTestRegistry: &commandTestRegistry{root: root, manager: m},
		pool:                pool,
		importers:           map[string]agenttypes.ExternalSessionImporter{"codex": imp},
	}}

	// Start long-running parent turn 3.
	go func() {
		parentDone <- svc.SendMessage(ctx, SendMessageInput{
			RootID:  root.ID,
			Key:     parent.Key,
			Agent:   "codex",
			Model:   "gpt-5.4",
			Content: "long running main turn 3",
		})
	}()
	select {
	case <-parentStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("parent turn did not start")
	}
	if !SessionTurnActive(root.ID, parent.Key) {
		t.Fatal("expected parent turn to be active")
	}

	// Create and run /btw concurrently while parent is blocked mid-turn.
	btwResultCh := make(chan error, 1)
	var childKey string
	go func() {
		out, err := svc.CreateBTWSession(ctx, CreateBTWSessionInput{
			RootID:           root.ID,
			ParentSessionKey: parent.Key,
			Question:         "Quick question while main is busy?",
		})
		if err != nil {
			btwResultCh <- err
			return
		}
		if out.Source.Anchor.Seq != 4 || out.Source.Anchor.AgentTurnIndex != 2 {
			btwResultCh <- fmt.Errorf("anchor should be latest completed turn (seq 4, turn 2), got %+v", out.Source.Anchor)
			return
		}
		childKey = out.Session.Key
		btwResultCh <- svc.SendMessage(ctx, SendMessageInput{
			RootID:  root.ID,
			Key:     out.Session.Key,
			Agent:   out.Agent,
			Model:   out.Model,
			Effort:  out.Effort,
			Content: "Quick question while main is busy?",
		})
	}()

	select {
	case err := <-btwResultCh:
		if err != nil {
			close(releaseParent)
			t.Fatalf("concurrent btw failed while parent running: %v", err)
		}
	case <-time.After(2 * time.Second):
		close(releaseParent)
		t.Fatal("btw blocked on running parent session")
	}

	// Verify btw finished while parent is STILL running.
	if !SessionTurnActive(root.ID, parent.Key) {
		t.Fatal("parent should still be running while btw already completed")
	}
	qa, err := svc.GetBTWQA(ctx, GetBTWQAInput{RootID: root.ID, Key: childKey, RequireIdle: true})
	if err != nil {
		close(releaseParent)
		t.Fatalf("GetBTWQA failed: %v", err)
	}
	if len(qa.Pairs) != 1 || qa.Pairs[0].Answer != "fast btw answer" {
		close(releaseParent)
		t.Fatalf("unexpected btw QA: %+v", qa.Pairs)
	}

	// Now let parent finish and verify full isolation.
	close(releaseParent)
	if err := <-parentDone; err != nil {
		t.Fatalf("parent turn failed: %v", err)
	}
	reloadedParent, err := m.Get(ctx, parent.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloadedParent.Exchanges) != 6 {
		t.Fatalf("parent exchanges = %d, want 6 (3 turns)", len(reloadedParent.Exchanges))
	}
	if reloadedParent.LastContextWindow.TotalTokens != 5000 {
		t.Fatalf("parent context window polluted: %+v", reloadedParent.LastContextWindow)
	}
}

func TestBTWRejectsACPAgentAndNoCompletedTurn(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	m := session.NewManager(root)

	pool := agent.NewPool(agent.Config{Agents: []agent.Definition{
		{Name: "gemini", Protocol: agent.ProtocolACP},
		{Name: "claude", Protocol: agent.ProtocolClaudeSDK},
	}})
	defer pool.CloseAll()

	svc := Service{Registry: &btwTestRegistry{
		commandTestRegistry: &commandTestRegistry{root: root, manager: m},
		pool:                pool,
		importers:           map[string]agenttypes.ExternalSessionImporter{},
	}}

	// ACP agent must be rejected with ErrBTWUnsupported.
	acpParent := seedParentTurns(t, ctx, m, "gemini", "gemini-2.5-pro", "", "", "", false, 1)
	if _, err := svc.CreateBTWSession(ctx, CreateBTWSessionInput{
		RootID:           root.ID,
		ParentSessionKey: acpParent.Key,
		Question:         "side question on ACP?",
	}); !errors.Is(err, ErrBTWUnsupported) {
		t.Fatalf("expected ErrBTWUnsupported for ACP agent, got: %v", err)
	}
	children, err := m.List(ctx, session.ListOptions{ParentSessionKey: acpParent.Key})
	if err != nil || len(children) != 0 {
		t.Fatalf("ACP rejection should not leave child session behind: %v %d", err, len(children))
	}

	// Parent with no completed agent turn must be rejected with ErrBTWNoCompletedTurn.
	emptyParent, err := m.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "Empty"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateBTWSession(ctx, CreateBTWSessionInput{
		RootID:           root.ID,
		ParentSessionKey: emptyParent.Key,
		Question:         "too early?",
	}); !errors.Is(err, ErrBTWNoCompletedTurn) {
		t.Fatalf("expected ErrBTWNoCompletedTurn, got: %v", err)
	}
}

func TestBTWDetachAndMergeBlockedWhileGenerating(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	m := session.NewManager(root)
	parent := seedParentTurns(t, ctx, m, "claude", "claude-sonnet-4-6", "", "high", "", false, 1)

	btwStarted := make(chan struct{})
	releaseBTW := make(chan struct{})
	btwDone := make(chan error, 1)

	pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "claude", Protocol: agent.ProtocolClaudeSDK}}})
	defer pool.CloseAll()
	pool.SetOpenSessionOverride(func(_ context.Context, _ agent.Protocol, _ agent.Definition, in agenttypes.OpenSessionInput) (agenttypes.Session, error) {
		return &mockBTWAgentSession{
			sessionID: "native-btw-busy",
			model:     in.Model,
			sendFn: func(ctx context.Context, _ string, emit func(agenttypes.Event)) error {
				close(btwStarted)
				select {
				case <-releaseBTW:
				case <-ctx.Done():
					return ctx.Err()
				}
				emit(agenttypes.Event{Type: agenttypes.EventTypeMessageChunk, Data: agenttypes.MessageChunk{Content: "done answer"}})
				emit(agenttypes.Event{Type: agenttypes.EventTypeMessageDone, Data: agenttypes.MessageDone{}})
				return nil
			},
		}, nil
	})
	imp := &mockBTWImporter{
		agentName: "claude",
		resolveFn: func(_ context.Context, in agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error) {
			return agenttypes.ResolveForkPointOutput{
				Kind:              agenttypes.ForkPointClaudeMessageUUID,
				AgentSessionID:    in.AgentSessionID,
				ClaudeMessageUUID: "uuid-1",
			}, nil
		},
	}
	svc := Service{Registry: &btwTestRegistry{
		commandTestRegistry: &commandTestRegistry{root: root, manager: m},
		pool:                pool,
		importers:           map[string]agenttypes.ExternalSessionImporter{"claude": imp},
	}}

	out, err := svc.CreateBTWSession(ctx, CreateBTWSessionInput{
		RootID:           root.ID,
		ParentSessionKey: parent.Key,
		Question:         "Explain lock ordering?",
	})
	if err != nil {
		t.Fatal(err)
	}
	child := out.Session

	go func() {
		btwDone <- svc.SendMessage(ctx, SendMessageInput{
			RootID:  root.ID,
			Key:     child.Key,
			Agent:   "claude",
			Model:   out.Model,
			Effort:  out.Effort,
			Content: "Explain lock ordering?",
		})
	}()
	select {
	case <-btwStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("btw turn did not start")
	}

	// While generating: detach and merge-read must fail with ErrBTWBusy.
	if _, err := svc.DetachSession(ctx, DetachSessionInput{RootID: root.ID, Key: child.Key}); !errors.Is(err, ErrBTWBusy) {
		close(releaseBTW)
		t.Fatalf("expected ErrBTWBusy on DetachSession while generating, got: %v", err)
	}
	if _, err := svc.GetBTWQA(ctx, GetBTWQAInput{RootID: root.ID, Key: child.Key, RequireIdle: true}); !errors.Is(err, ErrBTWBusy) {
		close(releaseBTW)
		t.Fatalf("expected ErrBTWBusy on GetBTWQA(RequireIdle=true) while generating, got: %v", err)
	}
	// Read-only QA inspection (RequireIdle=false) is still allowed.
	if _, err := svc.GetBTWQA(ctx, GetBTWQAInput{RootID: root.ID, Key: child.Key, RequireIdle: false}); err != nil {
		close(releaseBTW)
		t.Fatalf("GetBTWQA(RequireIdle=false) failed: %v", err)
	}

	close(releaseBTW)
	if err := <-btwDone; err != nil {
		t.Fatalf("btw turn failed: %v", err)
	}

	// After completion: merge-read succeeds without modifying parent.
	qa, err := svc.GetBTWQA(ctx, GetBTWQAInput{RootID: root.ID, Key: child.Key, RequireIdle: true})
	if err != nil {
		t.Fatalf("GetBTWQA after completion failed: %v", err)
	}
	if !strings.Contains(qa.MergeText, "Explain lock ordering?") || !strings.Contains(qa.MergeText, "done answer") {
		t.Fatalf("unexpected MergeText:\n%s", qa.MergeText)
	}

	// Detach succeeds, promotes btw session to independent top-level session,
	// and rewrites Source so it is no longer classified as a /btw session.
	detached, err := svc.DetachSession(ctx, DetachSessionInput{RootID: root.ID, Key: child.Key})
	if err != nil {
		t.Fatalf("DetachSession after completion failed: %v", err)
	}
	if detached.ParentSessionKey != "" || IsBTWSession(detached) || ParseSessionSourceType(detached.Source) != SessionSourceTypeBTWDetached || !IsBTWOrDetachedSession(detached) || len(detached.Exchanges) != 2 {
		t.Fatalf("unexpected detached btw session: %+v", detached)
	}
	if _, err := svc.GetBTWQA(ctx, GetBTWQAInput{RootID: root.ID, Key: child.Key}); !errors.Is(err, ErrNotBTWSession) {
		t.Fatalf("expected ErrNotBTWSession after detach, got: %v", err)
	}
	// Deleting parent must NOT delete the detached btw session.
	if _, err := svc.DeleteSession(ctx, DeleteSessionInput{RootID: root.ID, Key: parent.Key}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Get(ctx, child.Key, 0); err != nil {
		t.Fatalf("detached btw session deleted with parent: %v", err)
	}
}

func TestListChildSessionsCoexistsWithForkSubagentAndBTW(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	m := session.NewManager(root)
	parent := seedParentTurns(t, ctx, m, "claude", "claude-sonnet-4-6", "", "", "", false, 1)

	forkChild, err := m.Create(ctx, session.CreateInput{
		Type:             session.TypeChat,
		ParentSessionKey: parent.Key,
		Source:           `{"type":"fork","session_key":"` + parent.Key + `","seq":2}`,
		Agent:            "claude",
		Name:             "Fork#2",
	})
	if err != nil {
		t.Fatal(err)
	}
	subChild, err := m.Create(ctx, session.CreateInput{
		Type:             session.TypeChat,
		ParentSessionKey: parent.Key,
		ParentToolCallID: "tool-sub-1",
		Agent:            "claude",
		Name:             "Subagent",
	})
	if err != nil {
		t.Fatal(err)
	}
	btwChild, err := m.Create(ctx, session.CreateInput{
		Type:             session.TypeChat,
		ParentSessionKey: parent.Key,
		Source:           `{"type":"btw","session_key":"` + parent.Key + `","agent":"claude","anchor":{"seq":2,"agent_turn_index":1}}`,
		Agent:            "claude",
		Name:             "/btw quick check",
	})
	if err != nil {
		t.Fatal(err)
	}

	svc := Service{Registry: &commandTestRegistry{root: root, manager: m}}
	allChildren, err := svc.ListChildSessions(ctx, ListChildSessionsInput{
		RootID:           root.ID,
		ParentSessionKey: parent.Key,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(allChildren.Sessions) != 3 {
		t.Fatalf("all children = %d, want 3", len(allChildren.Sessions))
	}

	btwOnly, err := svc.ListChildSessions(ctx, ListChildSessionsInput{
		RootID:           root.ID,
		ParentSessionKey: parent.Key,
		SourceType:       SessionSourceTypeBTW,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(btwOnly.Sessions) != 1 || btwOnly.Sessions[0].Key != btwChild.Key {
		t.Fatalf("btw filtered children = %+v, want only %s", btwOnly.Sessions, btwChild.Key)
	}

	listed, err := svc.ListBTWSessions(ctx, ListBTWSessionsInput{
		RootID:           root.ID,
		ParentSessionKey: parent.Key,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Items) != 1 || listed.Items[0].Session.Key != btwChild.Key {
		t.Fatalf("ListBTWSessions = %+v, want %s", listed.Items, btwChild.Key)
	}
	if ParseSessionSourceType(forkChild.Source) != "fork" || ParseSessionSourceType(subChild.Source) != "" || ParseSessionSourceType(btwChild.Source) != "btw" {
		t.Fatalf("unexpected source types: fork=%q sub=%q btw=%q",
			ParseSessionSourceType(forkChild.Source), ParseSessionSourceType(subChild.Source), ParseSessionSourceType(btwChild.Source))
	}
}

func TestSyncExternalSessionDeltaSkipsBTWAndDetachedSessions(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	m := session.NewManager(root)

	tParent := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	tBTW := time.Date(2026, 12, 25, 10, 5, 0, 0, time.UTC)

	btwChild, err := m.Create(ctx, session.CreateInput{
		Type:             session.TypeChat,
		ParentSessionKey: "parent-1",
		Source:           `{"type":"btw","session_key":"parent-1","agent":"claude","anchor":{"seq":2,"agent_turn_index":1}}`,
		Agent:            "claude",
		Name:             "/btw test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.AddExchangeForAgentAt(ctx, btwChild, "user", "btw q", "claude", "", "", "", tBTW); err != nil {
		t.Fatal(err)
	}
	if err := m.AddExchangeForAgentAt(ctx, btwChild, "agent", "btw a", "claude", "", "", "", tBTW.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := m.UpdateAgentState(ctx, btwChild, "claude", 2, "native-btw-1"); err != nil {
		t.Fatal(err)
	}

	importCalls := 0
	imp := &mockBTWImporter{
		agentName: "claude",
		importFn: func(_ context.Context, in agenttypes.ImportExternalSessionInput) (agenttypes.ImportedExternalSession, error) {
			importCalls++
			return agenttypes.ImportedExternalSession{
				Agent:          "claude",
				AgentSessionID: in.AgentSessionID,
				Exchanges: []agenttypes.ImportedExchange{
					{Role: "user", Content: "parent q1", Timestamp: tParent},
					{Role: "agent", Content: "parent a1", Timestamp: tParent.Add(time.Second)},
				},
				Subagents: []agenttypes.ImportedSubagentSession{
					{AgentSessionID: "parent-sub-1", ParentToolCallID: "tool-sub-1", Title: "Parent Subagent"},
				},
			}, nil
		},
	}
	svc := Service{Registry: &btwTestRegistry{
		commandTestRegistry: &commandTestRegistry{root: root, manager: m},
		importers:           map[string]agenttypes.ExternalSessionImporter{"claude": imp},
	}}

	// Both full and incremental sync must skip btw sessions completely (no importer call, no subagent creation).
	for _, full := range []bool{false, true} {
		res, err := svc.SyncExternalSessionDelta(ctx, SyncExternalSessionDeltaInput{
			RootID: root.ID,
			Key:    btwChild.Key,
			Full:   full,
		})
		if err != nil {
			t.Fatalf("SyncExternalSessionDelta(full=%v) failed: %v", full, err)
		}
		if res.ImportedCount != 0 {
			t.Fatalf("imported count (full=%v) = %d, want 0", full, res.ImportedCount)
		}
	}
	if importCalls != 0 {
		t.Fatalf("expected importer not to be called for btw session, got %d calls", importCalls)
	}

	// After detaching, external delta sync must STILL skip so parent history & subagents never backfill.
	detached, err := svc.DetachSession(ctx, DetachSessionInput{RootID: root.ID, Key: btwChild.Key})
	if err != nil {
		t.Fatalf("DetachSession failed: %v", err)
	}
	if IsBTWSession(detached) || ParseSessionSourceType(detached.Source) != SessionSourceTypeBTWDetached {
		t.Fatalf("unexpected detached source: %q", detached.Source)
	}
	if res, err := svc.SyncExternalSessionDelta(ctx, SyncExternalSessionDeltaInput{
		RootID: root.ID,
		Key:    btwChild.Key,
		Full:   true,
	}); err != nil || res.ImportedCount != 0 {
		t.Fatalf("SyncExternalSessionDelta after detach = %+v, err=%v", res, err)
	}
	if importCalls != 0 {
		t.Fatalf("expected importer not to be called for detached btw session, got %d calls", importCalls)
	}
	children, err := m.List(ctx, session.ListOptions{ParentSessionKey: btwChild.Key})
	if err != nil {
		t.Fatal(err)
	}
	if len(children) != 0 {
		t.Fatalf("expected 0 imported subagent children under btw session, got %d", len(children))
	}
	reloaded, err := m.Get(ctx, btwChild.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.Exchanges) != 2 {
		t.Fatalf("btw exchanges = %d, want 2", len(reloaded.Exchanges))
	}
}

func newBTWTestPool(t *testing.T, defs []agent.Definition) *agent.Pool {
	t.Helper()
	pool := agent.NewPool(agent.Config{Agents: defs})
	t.Cleanup(pool.CloseAll)
	return pool
}

func TestCreateBTWSessionAnchorAfterCanceledErroredAndOutOfTurn(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())

	t.Run("empty_canceled_turn_skipped_and_explicit_rejected", func(t *testing.T) {
		m := session.NewManager(root)
		parent := seedParentTurns(t, ctx, m, "claude", "claude-sonnet-4-6", "", "", "", false, 1)
		// Append a canceled/errored turn with empty agent response and no aux.
		if err := m.AddExchangeForAgent(ctx, parent, "user", "canceled question", "claude", "", "", ""); err != nil {
			t.Fatal(err)
		}
		if err := m.AddExchangeForAgent(ctx, parent, "agent", "", "claude", "", "", ""); err != nil {
			t.Fatal(err)
		}
		canceledSeq := parent.Exchanges[len(parent.Exchanges)-1].Seq

		pool := newBTWTestPool(t, []agent.Definition{{Name: "claude", Protocol: agent.ProtocolClaudeSDK}})
		pool.SetOpenSessionOverride(func(_ context.Context, _ agent.Protocol, _ agent.Definition, in agenttypes.OpenSessionInput) (agenttypes.Session, error) {
			return &mockBTWAgentSession{sessionID: "btw-after-cancel", model: in.Model}, nil
		})
		var resolvedTurns []int
		imp := &mockBTWImporter{
			agentName: "claude",
			resolveFn: func(_ context.Context, in agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error) {
				resolvedTurns = append(resolvedTurns, in.AgentTurnIndex)
				if in.AgentTurnIndex > 1 {
					return agenttypes.ResolveForkPointOutput{}, errors.New("agent turn index out of range")
				}
				return agenttypes.ResolveForkPointOutput{
					Kind:              agenttypes.ForkPointClaudeMessageUUID,
					AgentSessionID:    in.AgentSessionID,
					ClaudeMessageUUID: "uuid-turn-1",
				}, nil
			},
		}
		svc := Service{Registry: &btwTestRegistry{
			commandTestRegistry: &commandTestRegistry{root: root, manager: m},
			pool:                pool,
			importers:           map[string]agenttypes.ExternalSessionImporter{"claude": imp},
		}}

		// Default anchor skips the empty canceled exchange and forks at turn 1 (seq 2).
		out, err := svc.CreateBTWSession(ctx, CreateBTWSessionInput{
			RootID:           root.ID,
			ParentSessionKey: parent.Key,
			Question:         "side question after cancel?",
		})
		if err != nil {
			t.Fatalf("CreateBTWSession default anchor failed: %v", err)
		}
		if out.Source.Anchor.Seq != 2 || out.Source.Anchor.AgentTurnIndex != 1 {
			t.Fatalf("anchor = %+v, want seq=2 turn=1", out.Source.Anchor)
		}

		// Explicit anchor pointing at the canceled empty exchange returns ErrBTWNoCompletedTurn.
		_, err = svc.CreateBTWSession(ctx, CreateBTWSessionInput{
			RootID:           root.ID,
			ParentSessionKey: parent.Key,
			Question:         "explicit on canceled?",
			AnchorSeq:        canceledSeq,
		})
		if !errors.Is(err, ErrBTWNoCompletedTurn) {
			t.Fatalf("expected ErrBTWNoCompletedTurn for canceled anchor seq, got: %v", err)
		}
	})

	t.Run("only_empty_canceled_turn_returns_no_completed_turn", func(t *testing.T) {
		m := session.NewManager(root)
		parent, err := m.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "Only canceled"})
		if err != nil {
			t.Fatal(err)
		}
		_ = m.AddExchangeForAgent(ctx, parent, "user", "first try", "claude", "", "", "")
		_ = m.AddExchangeForAgent(ctx, parent, "agent", "", "claude", "", "", "")
		_ = m.UpdateAgentState(ctx, parent, "claude", 2, "native-only-canceled")

		pool := newBTWTestPool(t, []agent.Definition{{Name: "claude", Protocol: agent.ProtocolClaudeSDK}})
		imp := &mockBTWImporter{agentName: "claude"}
		svc := Service{Registry: &btwTestRegistry{
			commandTestRegistry: &commandTestRegistry{root: root, manager: m},
			pool:                pool,
			importers:           map[string]agenttypes.ExternalSessionImporter{"claude": imp},
		}}
		_, err = svc.CreateBTWSession(ctx, CreateBTWSessionInput{
			RootID:           root.ID,
			ParentSessionKey: parent.Key,
			Question:         "any turn?",
		})
		if !errors.Is(err, ErrBTWNoCompletedTurn) {
			t.Fatalf("expected ErrBTWNoCompletedTurn, got: %v", err)
		}
	})

	t.Run("native_alignment_handles_non_empty_canceled_and_out_of_turn_replies", func(t *testing.T) {
		m := session.NewManager(root)
		parent, err := m.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "Aligned"})
		if err != nil {
			t.Fatal(err)
		}
		// Turn 1 in MindFS was canceled with partial text and never committed natively.
		_ = m.AddExchangeForAgent(ctx, parent, "user", "aborted prompt", "claude", "", "", "")
		_ = m.AddExchangeForAgent(ctx, parent, "agent", "partial aborted text", "claude", "", "", "")
		abortedSeq := parent.Exchanges[len(parent.Exchanges)-1].Seq

		// Turn 2 in MindFS succeeded AND had an out-of-turn background agent reply (2 MindFS agent exchanges, 1 merged native turn).
		_ = m.AddExchangeForAgent(ctx, parent, "user", "real prompt 1", "claude", "", "", "")
		_ = m.AddExchangeForAgent(ctx, parent, "agent", "real answer 1", "claude", "", "", "")
		realFirstSeq := parent.Exchanges[len(parent.Exchanges)-1].Seq
		_ = m.AddExchangeForAgent(ctx, parent, "agent", "background completion note", "claude", "", "", "")
		outOfTurnSeq := parent.Exchanges[len(parent.Exchanges)-1].Seq
		_ = m.UpdateAgentState(ctx, parent, "claude", len(parent.Exchanges), "native-aligned-1")

		pool := newBTWTestPool(t, []agent.Definition{{Name: "claude", Protocol: agent.ProtocolClaudeSDK}})
		pool.SetOpenSessionOverride(func(_ context.Context, _ agent.Protocol, _ agent.Definition, in agenttypes.OpenSessionInput) (agenttypes.Session, error) {
			return &mockBTWAgentSession{sessionID: "btw-aligned-" + in.SessionKey, model: in.Model}, nil
		})
		imp := &mockBTWImporter{
			agentName: "claude",
			importFn: func(_ context.Context, in agenttypes.ImportExternalSessionInput) (agenttypes.ImportedExternalSession, error) {
				// Native transcript only has the single completed merged turn.
				return agenttypes.ImportedExternalSession{
					Agent:          "claude",
					AgentSessionID: in.AgentSessionID,
					Exchanges: []agenttypes.ImportedExchange{
						{Role: "user", Content: "real prompt 1"},
						{Role: "agent", Content: "real answer 1\n\nbackground completion note"},
					},
				}, nil
			},
			resolveFn: func(_ context.Context, in agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error) {
				if in.AgentTurnIndex != 1 {
					return agenttypes.ResolveForkPointOutput{}, fmt.Errorf("turn %d out of range", in.AgentTurnIndex)
				}
				return agenttypes.ResolveForkPointOutput{
					Kind:              agenttypes.ForkPointClaudeMessageUUID,
					AgentSessionID:    in.AgentSessionID,
					ClaudeMessageUUID: "uuid-real-1",
				}, nil
			},
		}
		svc := Service{Registry: &btwTestRegistry{
			commandTestRegistry: &commandTestRegistry{root: root, manager: m},
			pool:                pool,
			importers:           map[string]agenttypes.ExternalSessionImporter{"claude": imp},
		}}

		// Default anchor resolves to outOfTurnSeq with native turn index 1 (NOT 3).
		outDefault, err := svc.CreateBTWSession(ctx, CreateBTWSessionInput{
			RootID:           root.ID,
			ParentSessionKey: parent.Key,
			Question:         "default after out-of-turn?",
		})
		if err != nil {
			t.Fatalf("CreateBTWSession default failed: %v", err)
		}
		if outDefault.Source.Anchor.Seq != outOfTurnSeq || outDefault.Source.Anchor.AgentTurnIndex != 1 {
			t.Fatalf("default anchor = %+v, want seq=%d turn=1", outDefault.Source.Anchor, outOfTurnSeq)
		}

		// Explicit anchor on realFirstSeq maps to exact native turn 1.
		outExplicit, err := svc.CreateBTWSession(ctx, CreateBTWSessionInput{
			RootID:           root.ID,
			ParentSessionKey: parent.Key,
			Question:         "explicit on realFirstSeq?",
			AnchorSeq:        realFirstSeq,
		})
		if err != nil {
			t.Fatalf("CreateBTWSession explicit failed: %v", err)
		}
		if outExplicit.Source.Anchor.Seq != realFirstSeq || outExplicit.Source.Anchor.AgentTurnIndex != 1 {
			t.Fatalf("explicit anchor = %+v, want seq=%d turn=1", outExplicit.Source.Anchor, realFirstSeq)
		}

		// Explicit anchor on abortedSeq (no native turn) returns ErrBTWNoCompletedTurn.
		_, err = svc.CreateBTWSession(ctx, CreateBTWSessionInput{
			RootID:           root.ID,
			ParentSessionKey: parent.Key,
			Question:         "explicit on aborted?",
			AnchorSeq:        abortedSeq,
		})
		if !errors.Is(err, ErrBTWNoCompletedTurn) {
			t.Fatalf("expected ErrBTWNoCompletedTurn for aborted turn, got: %v", err)
		}
	})

	t.Run("resolver_out_of_range_falls_back_to_previous_turn", func(t *testing.T) {
		m := session.NewManager(root)
		parent := seedParentTurns(t, ctx, m, "codex", "gpt-5.4", "", "", "", false, 2)

		pool := newBTWTestPool(t, []agent.Definition{{Name: "codex", Protocol: agent.ProtocolCodexSDK}})
		pool.SetOpenSessionOverride(func(_ context.Context, _ agent.Protocol, _ agent.Definition, in agenttypes.OpenSessionInput) (agenttypes.Session, error) {
			return &mockBTWAgentSession{sessionID: "btw-fallback", model: in.Model}, nil
		})
		imp := &mockBTWImporter{
			agentName: "codex",
			resolveFn: func(_ context.Context, in agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error) {
				if in.AgentTurnIndex > 1 {
					return agenttypes.ResolveForkPointOutput{}, errors.New("agent turn index out of range")
				}
				return agenttypes.ResolveForkPointOutput{
					Kind:             agenttypes.ForkPointCodexUserOrdinal,
					AgentSessionID:   in.AgentSessionID,
					CodexUserOrdinal: 1,
				}, nil
			},
		}
		svc := Service{Registry: &btwTestRegistry{
			commandTestRegistry: &commandTestRegistry{root: root, manager: m},
			pool:                pool,
			importers:           map[string]agenttypes.ExternalSessionImporter{"codex": imp},
		}}

		out, err := svc.CreateBTWSession(ctx, CreateBTWSessionInput{
			RootID:           root.ID,
			ParentSessionKey: parent.Key,
			Question:         "fallback when turn 2 out of range?",
		})
		if err != nil {
			t.Fatalf("CreateBTWSession fallback failed: %v", err)
		}
		if out.Source.Anchor.Seq != 2 || out.Source.Anchor.AgentTurnIndex != 1 {
			t.Fatalf("fallback anchor = %+v, want seq=2 turn=1", out.Source.Anchor)
		}
	})
}

func TestCreateBTWSessionRejectsClosedParentPreservesNestedWorktreeAndEmptyRootIdleCheck(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	wtDir := t.TempDir()
	m := session.NewManager(root)

	// 1. Closed parent must be rejected.
	closedParent := seedParentTurns(t, ctx, m, "claude", "claude-sonnet-4-6", "", "", "", false, 1)
	if _, err := m.Close(ctx, closedParent.Key); err != nil {
		t.Fatal(err)
	}
	pool := newBTWTestPool(t, []agent.Definition{{Name: "claude", Protocol: agent.ProtocolClaudeSDK}})
	var openedRootPaths []string
	pool.SetOpenSessionOverride(func(_ context.Context, _ agent.Protocol, _ agent.Definition, in agenttypes.OpenSessionInput) (agenttypes.Session, error) {
		openedRootPaths = append(openedRootPaths, in.RootPath)
		return &mockBTWAgentSession{sessionID: "native-" + in.SessionKey, model: in.Model}, nil
	})
	imp := &mockBTWImporter{
		agentName: "claude",
		resolveFn: func(_ context.Context, in agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error) {
			return agenttypes.ResolveForkPointOutput{
				Kind:              agenttypes.ForkPointClaudeMessageUUID,
				AgentSessionID:    in.AgentSessionID,
				ClaudeMessageUUID: "uuid-wt",
			}, nil
		},
	}
	svc := Service{Registry: &btwTestRegistry{
		commandTestRegistry: &commandTestRegistry{root: root, manager: m},
		pool:                pool,
		importers:           map[string]agenttypes.ExternalSessionImporter{"claude": imp},
	}}

	if _, err := svc.CreateBTWSession(ctx, CreateBTWSessionInput{
		RootID:           root.ID,
		ParentSessionKey: closedParent.Key,
		Question:         "should fail on closed parent",
	}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "open chat session") {
		t.Fatalf("expected closed parent error, got: %v", err)
	}

	// 2. Worktree parent -> btw child -> nested btw grandchild must preserve wtDir.
	wtParent, err := m.Create(ctx, session.CreateInput{
		Type:   session.TypeChat,
		Source: "worktree",
		Agent:  "claude",
		Model:  "claude-sonnet-4-6",
		Name:   "WT Parent",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.RecordRelatedWorktree(ctx, wtParent.Key, root.ID, wtDir, "feat/wt", ""); err != nil {
		t.Fatal(err)
	}
	_ = m.AddExchangeForAgent(ctx, wtParent, "user", "wt q1", "claude", "", "", "")
	_ = m.AddExchangeForAgent(ctx, wtParent, "agent", "wt a1", "claude", "", "", "")
	_ = m.UpdateAgentState(ctx, wtParent, "claude", 2, "native-wt-parent")

	btwChildOut, err := svc.CreateBTWSession(ctx, CreateBTWSessionInput{
		RootID:           root.ID,
		ParentSessionKey: wtParent.Key,
		Question:         "first level btw",
	})
	if err != nil {
		t.Fatalf("level 1 btw failed: %v", err)
	}
	if btwChildOut.RuntimeRootPath != wtDir || btwChildOut.Source.RuntimeRootPath != wtDir {
		t.Fatalf("level 1 btw runtime root = %q / %q, want %q", btwChildOut.RuntimeRootPath, btwChildOut.Source.RuntimeRootPath, wtDir)
	}
	// Seed a completed exchange on btwChild so a nested /btw can fork from it.
	_ = m.AddExchangeForAgent(ctx, btwChildOut.Session, "user", "first level btw", "claude", "", "", "")
	_ = m.AddExchangeForAgent(ctx, btwChildOut.Session, "agent", "first level answer", "claude", "", "", "")

	nestedOut, err := svc.CreateBTWSession(ctx, CreateBTWSessionInput{
		RootID:           root.ID,
		ParentSessionKey: btwChildOut.Session.Key,
		Question:         "nested btw",
	})
	if err != nil {
		t.Fatalf("nested btw failed: %v", err)
	}
	if nestedOut.RuntimeRootPath != wtDir || nestedOut.Source.RuntimeRootPath != wtDir {
		t.Fatalf("nested btw runtime root = %q / %q, want %q", nestedOut.RuntimeRootPath, nestedOut.Source.RuntimeRootPath, wtDir)
	}
	if len(openedRootPaths) != 2 || openedRootPaths[0] != wtDir || openedRootPaths[1] != wtDir {
		t.Fatalf("opened root paths = %v, want [%q %q]", openedRootPaths, wtDir, wtDir)
	}

	// 3. Empty rootID in GetBTWQA(RequireIdle) & DetachSession must still detect active turns.
	_, cancel := context.WithCancel(ctx)
	registerActiveTurn(root.ID, btwChildOut.Session.Key, cancel)
	defer unregisterActiveTurn(root.ID, btwChildOut.Session.Key)

	if _, err := svc.GetBTWQA(ctx, GetBTWQAInput{RootID: "", Key: btwChildOut.Session.Key, RequireIdle: true}); !errors.Is(err, ErrBTWBusy) {
		t.Fatalf("expected ErrBTWBusy with empty RootID on GetBTWQA, got: %v", err)
	}
	if _, err := svc.DetachSession(ctx, DetachSessionInput{RootID: "", Key: btwChildOut.Session.Key}); !errors.Is(err, ErrBTWBusy) {
		t.Fatalf("expected ErrBTWBusy with empty RootID on DetachSession, got: %v", err)
	}
}

func TestCreateBTWSessionConcurrentParentWriteNoRace(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	m := session.NewManager(root)
	parent := seedParentTurns(t, ctx, m, "claude", "claude-sonnet-4-6", "", "", "", false, 1)

	pool := newBTWTestPool(t, []agent.Definition{{Name: "claude", Protocol: agent.ProtocolClaudeSDK}})
	pool.SetOpenSessionOverride(func(_ context.Context, _ agent.Protocol, _ agent.Definition, in agenttypes.OpenSessionInput) (agenttypes.Session, error) {
		return &mockBTWAgentSession{sessionID: "race-" + in.SessionKey, model: in.Model}, nil
	})
	imp := &mockBTWImporter{
		agentName: "claude",
		resolveFn: func(_ context.Context, in agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error) {
			return agenttypes.ResolveForkPointOutput{
				Kind:              agenttypes.ForkPointClaudeMessageUUID,
				AgentSessionID:    in.AgentSessionID,
				ClaudeMessageUUID: fmt.Sprintf("uuid-%d", in.AgentTurnIndex),
			}, nil
		},
	}
	svc := Service{Registry: &btwTestRegistry{
		commandTestRegistry: &commandTestRegistry{root: root, manager: m},
		pool:                pool,
		importers:           map[string]agenttypes.ExternalSessionImporter{"claude": imp},
	}}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 15; i++ {
			_ = m.AddExchangeForAgent(ctx, parent, "user", fmt.Sprintf("u-%d", i), "claude", "", "", "")
			_ = m.AddExchangeForAgent(ctx, parent, "agent", fmt.Sprintf("a-%d", i), "claude", "", "", "")
		}
	}()

	for i := 0; i < 6; i++ {
		out, err := svc.CreateBTWSession(ctx, CreateBTWSessionInput{
			RootID:           root.ID,
			ParentSessionKey: parent.Key,
			Question:         fmt.Sprintf("concurrent btw %d", i),
		})
		if err != nil {
			t.Fatalf("CreateBTWSession iter %d failed: %v", i, err)
		}
		if _, err := svc.GetBTWQA(ctx, GetBTWQAInput{RootID: root.ID, Key: out.Session.Key}); err != nil {
			t.Fatalf("GetBTWQA iter %d failed: %v", i, err)
		}
		if _, err := svc.ListBTWSessions(ctx, ListBTWSessionsInput{RootID: root.ID, ParentSessionKey: parent.Key}); err != nil {
			t.Fatalf("ListBTWSessions iter %d failed: %v", i, err)
		}
	}
	wg.Wait()
}

func TestCreateBTWSessionSteeredSplitNativeTurnBoundaries(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())

	t.Run("steered_turn_followed_by_next_turn_forks_after_steer", func(t *testing.T) {
		m := session.NewManager(root)
		parent, err := m.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Model: "claude-sonnet-4-6", Name: "Steered"})
		if err != nil {
			t.Fatal(err)
		}
		// Turn 1 in MindFS absorbed a mid-turn steer (single MindFS exchange pair, split across 2 native turns).
		_ = m.AddExchangeForAgent(ctx, parent, "user", "implement feature A", "claude", "", "", "")
		_ = m.AddExchangeForAgent(ctx, parent, "agent", "started A\n\nswitched to B per steer", "claude", "", "", "")
		turn1Seq := parent.Exchanges[len(parent.Exchanges)-1].Seq
		// Turn 2 in MindFS is a normal follow-up turn.
		_ = m.AddExchangeForAgent(ctx, parent, "user", "write tests for B", "claude", "", "", "")
		_ = m.AddExchangeForAgent(ctx, parent, "agent", "tests for B added", "claude", "", "", "")
		turn2Seq := parent.Exchanges[len(parent.Exchanges)-1].Seq
		_ = m.UpdateAgentState(ctx, parent, "claude", len(parent.Exchanges), "native-steered-1")

		pool := newBTWTestPool(t, []agent.Definition{{Name: "claude", Protocol: agent.ProtocolClaudeSDK}})
		pool.SetOpenSessionOverride(func(_ context.Context, _ agent.Protocol, _ agent.Definition, in agenttypes.OpenSessionInput) (agenttypes.Session, error) {
			return &mockBTWAgentSession{sessionID: "btw-" + in.SessionKey, model: in.Model}, nil
		})
		imp := &mockBTWImporter{
			agentName: "claude",
			importFn: func(_ context.Context, in agenttypes.ImportExternalSessionInput) (agenttypes.ImportedExternalSession, error) {
				return agenttypes.ImportedExternalSession{
					Agent:          "claude",
					AgentSessionID: in.AgentSessionID,
					Exchanges: []agenttypes.ImportedExchange{
						{Role: "user", Content: "implement feature A"},
						{Role: "agent", Content: "started A"},
						{Role: "user", Content: "actually switch to B"},
						{Role: "agent", Content: "switched to B per steer"},
						{Role: "user", Content: "write tests for B"},
						{Role: "agent", Content: "tests for B added"},
					},
				}, nil
			},
			resolveFn: func(_ context.Context, in agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error) {
				return agenttypes.ResolveForkPointOutput{
					Kind:              agenttypes.ForkPointClaudeMessageUUID,
					AgentSessionID:    in.AgentSessionID,
					ClaudeMessageUUID: fmt.Sprintf("uuid-native-%d", in.AgentTurnIndex),
				}, nil
			},
		}
		svc := Service{Registry: &btwTestRegistry{
			commandTestRegistry: &commandTestRegistry{root: root, manager: m},
			pool:                pool,
			importers:           map[string]agenttypes.ExternalSessionImporter{"claude": imp},
		}}

		// Explicit anchor on Turn 1 must map to native turn 2 (AFTER the steer), NOT native turn 1.
		out1, err := svc.CreateBTWSession(ctx, CreateBTWSessionInput{
			RootID:           root.ID,
			ParentSessionKey: parent.Key,
			Question:         "Why did we switch to B?",
			AnchorSeq:        turn1Seq,
		})
		if err != nil {
			t.Fatalf("CreateBTWSession explicit turn1 failed: %v", err)
		}
		if out1.Source.Anchor.Seq != turn1Seq || out1.Source.Anchor.AgentTurnIndex != 2 {
			t.Fatalf("explicit turn1 anchor = %+v, want seq=%d native_turn=2", out1.Source.Anchor, turn1Seq)
		}

		// Default anchor must map to native turn 3 (Turn 2).
		out2, err := svc.CreateBTWSession(ctx, CreateBTWSessionInput{
			RootID:           root.ID,
			ParentSessionKey: parent.Key,
			Question:         "What tests were added?",
		})
		if err != nil {
			t.Fatalf("CreateBTWSession default failed: %v", err)
		}
		if out2.Source.Anchor.Seq != turn2Seq || out2.Source.Anchor.AgentTurnIndex != 3 {
			t.Fatalf("default anchor = %+v, want seq=%d native_turn=3", out2.Source.Anchor, turn2Seq)
		}
	})

	t.Run("steered_latest_turn_idle_vs_parent_running_newer_turn", func(t *testing.T) {
		m := session.NewManager(root)
		parent, err := m.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "antigravity", Model: "gemini-3-pro", Name: "Steered Tail"})
		if err != nil {
			t.Fatal(err)
		}
		_ = m.AddExchangeForAgent(ctx, parent, "user", "build module", "antigravity", "", "", "")
		_ = m.AddExchangeForAgent(ctx, parent, "agent", "initial plan\n\nupdated after steer", "antigravity", "", "", "")
		turn1Seq := parent.Exchanges[len(parent.Exchanges)-1].Seq
		_ = m.UpdateAgentState(ctx, parent, "antigravity", len(parent.Exchanges), "native-ag-steered")

		pool := newBTWTestPool(t, []agent.Definition{{Name: "antigravity", Protocol: agent.ProtocolAntigravityRPC}})
		pool.SetOpenSessionOverride(func(_ context.Context, _ agent.Protocol, _ agent.Definition, in agenttypes.OpenSessionInput) (agenttypes.Session, error) {
			return &mockBTWAgentSession{sessionID: "btw-ag-" + in.SessionKey, model: in.Model}, nil
		})
		nativeExchanges := []agenttypes.ImportedExchange{
			{Role: "user", Content: "build module"},
			{Role: "agent", Content: "initial plan"},
			{Role: "user", Content: "steer: include logging"},
			{Role: "agent", Content: "updated after steer"},
		}
		imp := &mockBTWImporter{
			agentName: "antigravity",
			importFn: func(_ context.Context, in agenttypes.ImportExternalSessionInput) (agenttypes.ImportedExternalSession, error) {
				return agenttypes.ImportedExternalSession{
					Agent:          "antigravity",
					AgentSessionID: in.AgentSessionID,
					Exchanges:      append([]agenttypes.ImportedExchange(nil), nativeExchanges...),
				}, nil
			},
			resolveFn: func(_ context.Context, in agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error) {
				return agenttypes.ResolveForkPointOutput{
					Kind:                 agenttypes.ForkPointAntigravityStep,
					AgentSessionID:       in.AgentSessionID,
					AntigravityStepIndex: in.AgentTurnIndex*2 - 1,
				}, nil
			},
		}
		svc := Service{Registry: &btwTestRegistry{
			commandTestRegistry: &commandTestRegistry{root: root, manager: m},
			pool:                pool,
			importers:           map[string]agenttypes.ExternalSessionImporter{"antigravity": imp},
		}}

		// While parent is idle: default anchor folds the trailing steer sub-turn (native turn 2).
		outIdle, err := svc.CreateBTWSession(ctx, CreateBTWSessionInput{
			RootID:           root.ID,
			ParentSessionKey: parent.Key,
			Question:         "Idle check after steer?",
		})
		if err != nil {
			t.Fatalf("CreateBTWSession idle failed: %v", err)
		}
		if outIdle.Source.Anchor.Seq != turn1Seq || outIdle.Source.Anchor.AgentTurnIndex != 2 {
			t.Fatalf("idle steered anchor = %+v, want seq=%d turn=2", outIdle.Source.Anchor, turn1Seq)
		}

		// While parent is actively running Turn 2 (native already flushed partial Turn 2 at index 3):
		// default anchor must fold steer sub-turn 2 AND NOT absorb in-flight Turn 3.
		nativeExchanges = append(nativeExchanges,
			agenttypes.ImportedExchange{Role: "user", Content: "next live prompt"},
			agenttypes.ImportedExchange{Role: "agent", Content: "in-flight partial reply"},
		)
		_, cancel := context.WithCancel(ctx)
		registerActiveTurn(root.ID, parent.Key, cancel)
		defer unregisterActiveTurn(root.ID, parent.Key)

		outBusy, err := svc.CreateBTWSession(ctx, CreateBTWSessionInput{
			RootID:           root.ID,
			ParentSessionKey: parent.Key,
			Question:         "Busy check while turn 2 running?",
		})
		if err != nil {
			t.Fatalf("CreateBTWSession while parent busy failed: %v", err)
		}
		if outBusy.Source.Anchor.Seq != turn1Seq || outBusy.Source.Anchor.AgentTurnIndex != 2 {
			t.Fatalf("busy steered anchor = %+v, want seq=%d turn=2 (must not absorb in-flight turn 3)", outBusy.Source.Anchor, turn1Seq)
		}
	})

	t.Run("steer_user_aux_folds_aux_only_subturn_while_active_and_blocks_toctou_idle_swallow", func(t *testing.T) {
		m := session.NewManager(root)
		parent, err := m.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Model: "claude-sonnet-4-6", Name: "Steer Aux"})
		if err != nil {
			t.Fatal(err)
		}
		_ = m.AddExchangeForAgent(ctx, parent, "user", "refactor parser", "claude", "", "", "")
		_ = m.AddExchangeForAgent(ctx, parent, "agent", "updated parser", "claude", "", "", "")
		firstSeq := parent.Exchanges[len(parent.Exchanges)-1].Seq
		// Out-of-turn background reply merged into Turn 1 carries a second steer aux.
		_ = m.AddExchangeForAgent(ctx, parent, "agent", "background check done", "claude", "", "", "")
		mergedSeq := parent.Exchanges[len(parent.Exchanges)-1].Seq
		if err := m.AddExchangeAux(ctx, parent.Key, session.ExchangeAux{
			Seq: firstSeq,
			SteerUser: &session.SteerUserAux{
				ID:        "steer-1",
				Content:   "steer: run gofmt only",
				Timestamp: time.Now().UTC(),
			},
		}); err != nil {
			t.Fatal(err)
		}
		if err := m.AddExchangeAux(ctx, parent.Key, session.ExchangeAux{
			Seq: mergedSeq,
			SteerUser: &session.SteerUserAux{
				ID:        "steer-2",
				Content:   "steer: also run vet",
				Timestamp: time.Now().UTC(),
			},
		}); err != nil {
			t.Fatal(err)
		}
		_ = m.UpdateAgentState(ctx, parent, "claude", len(parent.Exchanges), "native-steer-aux")

		pool := newBTWTestPool(t, []agent.Definition{{Name: "claude", Protocol: agent.ProtocolClaudeSDK}})
		pool.SetOpenSessionOverride(func(_ context.Context, _ agent.Protocol, _ agent.Definition, in agenttypes.OpenSessionInput) (agenttypes.Session, error) {
			return &mockBTWAgentSession{sessionID: "btw-steer-aux-" + in.SessionKey, model: in.Model}, nil
		})
		imp := &mockBTWImporter{
			agentName: "claude",
			importFn: func(_ context.Context, in agenttypes.ImportExternalSessionInput) (agenttypes.ImportedExternalSession, error) {
				// Turn 1 -> Steer 1 (aux-only / empty agent text) -> Steer 2 (aux-only / empty agent text) ->
				// Turn 4 (brand-new turn started after snapshot, MUST NOT be absorbed even when parent appears idle).
				return agenttypes.ImportedExternalSession{
					Agent:          "claude",
					AgentSessionID: in.AgentSessionID,
					Exchanges: []agenttypes.ImportedExchange{
						{Role: "user", Content: "refactor parser"},
						{Role: "agent", Content: "updated parser"},
						{Role: "user", Content: "steer: run gofmt only"},
						{Role: "agent", Content: "", Aux: []agenttypes.ImportedExchangeAux{{ToolCall: &agenttypes.ToolCall{CallID: "tc-gofmt", Title: "gofmt"}}}},
						{Role: "user", Content: "steer: also run vet"},
						{Role: "agent", Content: "", Aux: []agenttypes.ImportedExchangeAux{{ToolCall: &agenttypes.ToolCall{CallID: "tc-vet", Title: "go vet"}}}},
						{Role: "user", Content: "new turn started after snapshot"},
						{Role: "agent", Content: "in-flight output from new turn"},
					},
				}, nil
			},
			resolveFn: func(_ context.Context, in agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error) {
				return agenttypes.ResolveForkPointOutput{
					Kind:              agenttypes.ForkPointClaudeMessageUUID,
					AgentSessionID:    in.AgentSessionID,
					ClaudeMessageUUID: fmt.Sprintf("uuid-turn-%d", in.AgentTurnIndex),
				}, nil
			},
		}
		svc := Service{Registry: &btwTestRegistry{
			commandTestRegistry: &commandTestRegistry{root: root, manager: m},
			pool:                pool,
			importers:           map[string]agenttypes.ExternalSessionImporter{"claude": imp},
		}}

		// 1) Parent appears IDLE at snapshot time (TOCTOU: new turn 4 started before ImportExternalSession):
		// must fold BOTH aux-only steer sub-turns (up to native turn 3) and NEVER swallow native turn 4.
		outIdleTOCTOU, err := svc.CreateBTWSession(ctx, CreateBTWSessionInput{
			RootID:           root.ID,
			ParentSessionKey: parent.Key,
			Question:         "TOCTOU idle check?",
		})
		if err != nil {
			t.Fatalf("CreateBTWSession idle TOCTOU failed: %v", err)
		}
		if outIdleTOCTOU.Source.Anchor.Seq != mergedSeq || outIdleTOCTOU.Source.Anchor.AgentTurnIndex != 3 {
			t.Fatalf("idle TOCTOU anchor = %+v, want seq=%d turn=3", outIdleTOCTOU.Source.Anchor, mergedSeq)
		}

		// 2) Parent is actively running Turn 4: same boundary (native turn 3).
		_, cancel := context.WithCancel(ctx)
		registerActiveTurn(root.ID, parent.Key, cancel)
		defer unregisterActiveTurn(root.ID, parent.Key)

		outActive, err := svc.CreateBTWSession(ctx, CreateBTWSessionInput{
			RootID:           root.ID,
			ParentSessionKey: parent.Key,
			Question:         "Active parent aux-only steer check?",
		})
		if err != nil {
			t.Fatalf("CreateBTWSession active aux-only steer failed: %v", err)
		}
		if outActive.Source.Anchor.Seq != mergedSeq || outActive.Source.Anchor.AgentTurnIndex != 3 {
			t.Fatalf("active aux-only steer anchor = %+v, want seq=%d turn=3", outActive.Source.Anchor, mergedSeq)
		}
	})

	t.Run("trailing_empty_agent_exchange_verified_by_native_alignment_handles_tool_only_persist_gap", func(t *testing.T) {
		m := session.NewManager(root)
		parent := seedParentTurns(t, ctx, m, "codex", "gpt-5.4", "", "", "", false, 1)
		// Simulate persist gap: Turn 2 is a completed tool-only turn whose empty agent exchange
		// is persisted, but AddExchangeAux has not yet flushed when GetSnapshotWithAux runs.
		_ = m.AddExchangeForAgent(ctx, parent, "user", "run database migration", "codex", "", "", "")
		_ = m.AddExchangeForAgent(ctx, parent, "agent", "", "codex", "", "", "")
		toolOnlySeq := parent.Exchanges[len(parent.Exchanges)-1].Seq

		pool := newBTWTestPool(t, []agent.Definition{{Name: "codex", Protocol: agent.ProtocolCodexSDK}})
		pool.SetOpenSessionOverride(func(_ context.Context, _ agent.Protocol, _ agent.Definition, in agenttypes.OpenSessionInput) (agenttypes.Session, error) {
			return &mockBTWAgentSession{sessionID: "btw-gap-" + in.SessionKey, model: in.Model}, nil
		})
		imp := &mockBTWImporter{
			agentName: "codex",
			importFn: func(_ context.Context, in agenttypes.ImportExternalSessionInput) (agenttypes.ImportedExternalSession, error) {
				return agenttypes.ImportedExternalSession{
					Agent:          "codex",
					AgentSessionID: in.AgentSessionID,
					Exchanges: []agenttypes.ImportedExchange{
						{Role: "user", Content: "main question 1"},
						{Role: "agent", Content: "main answer 1"},
						{Role: "user", Content: "run database migration"},
						{Role: "agent", Content: "", Aux: []agenttypes.ImportedExchangeAux{{ToolCall: &agenttypes.ToolCall{CallID: "tc-migrate", Title: "migrate"}}}},
					},
				}, nil
			},
			resolveFn: func(_ context.Context, in agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error) {
				return agenttypes.ResolveForkPointOutput{
					Kind:             agenttypes.ForkPointCodexUserOrdinal,
					AgentSessionID:   in.AgentSessionID,
					CodexUserOrdinal: in.AgentTurnIndex,
				}, nil
			},
		}
		svc := Service{Registry: &btwTestRegistry{
			commandTestRegistry: &commandTestRegistry{root: root, manager: m},
			pool:                pool,
			importers:           map[string]agenttypes.ExternalSessionImporter{"codex": imp},
		}}

		out, err := svc.CreateBTWSession(ctx, CreateBTWSessionInput{
			RootID:           root.ID,
			ParentSessionKey: parent.Key,
			Question:         "Did migration succeed?",
		})
		if err != nil {
			t.Fatalf("CreateBTWSession across persist gap failed: %v", err)
		}
		if out.Source.Anchor.Seq != toolOnlySeq || out.Source.Anchor.AgentTurnIndex != 2 {
			t.Fatalf("persist gap anchor = %+v, want seq=%d turn=2", out.Source.Anchor, toolOnlySeq)
		}
	})
}

func TestCreateBTWSessionAlignmentResilienceAndErrorPropagation(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())

	t.Run("exact_user_prompt_match_succeeds_when_agent_text_diverges", func(t *testing.T) {
		m := session.NewManager(root)
		parent, err := m.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "codex", Model: "gpt-5.4", Name: "Plan Stripped"})
		if err != nil {
			t.Fatal(err)
		}
		_ = m.AddExchangeForAgent(ctx, parent, "user", "design caching layer", "codex", "", "", "")
		_ = m.AddExchangeForAgent(ctx, parent, "agent", "Full plan block + summary in MindFS", "codex", "", "", "")
		_ = m.UpdateAgentState(ctx, parent, "codex", 2, "native-codex-plan")

		pool := newBTWTestPool(t, []agent.Definition{{Name: "codex", Protocol: agent.ProtocolCodexSDK}})
		pool.SetOpenSessionOverride(func(_ context.Context, _ agent.Protocol, _ agent.Definition, in agenttypes.OpenSessionInput) (agenttypes.Session, error) {
			return &mockBTWAgentSession{sessionID: "btw-plan", model: in.Model}, nil
		})
		imp := &mockBTWImporter{
			agentName: "codex",
			importFn: func(_ context.Context, in agenttypes.ImportExternalSessionInput) (agenttypes.ImportedExternalSession, error) {
				return agenttypes.ImportedExternalSession{
					Agent:          "codex",
					AgentSessionID: in.AgentSessionID,
					Exchanges: []agenttypes.ImportedExchange{
						{Role: "user", Content: "design caching layer"},
						{Role: "agent", Content: "Different stripped text in native transcript"},
					},
				}, nil
			},
			resolveFn: func(_ context.Context, in agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error) {
				return agenttypes.ResolveForkPointOutput{
					Kind:             agenttypes.ForkPointCodexUserOrdinal,
					AgentSessionID:   in.AgentSessionID,
					CodexUserOrdinal: in.AgentTurnIndex,
				}, nil
			},
		}
		svc := Service{Registry: &btwTestRegistry{
			commandTestRegistry: &commandTestRegistry{root: root, manager: m},
			pool:                pool,
			importers:           map[string]agenttypes.ExternalSessionImporter{"codex": imp},
		}}

		out, err := svc.CreateBTWSession(ctx, CreateBTWSessionInput{
			RootID:           root.ID,
			ParentSessionKey: parent.Key,
			Question:         "What eviction policy?",
		})
		if err != nil {
			t.Fatalf("expected exact user match to align despite diverged agent text, got: %v", err)
		}
		if out.Source.Anchor.Seq != 2 || out.Source.Anchor.AgentTurnIndex != 1 {
			t.Fatalf("unexpected anchor: %+v", out.Source.Anchor)
		}
	})

	t.Run("zero_alignment_fails_without_prefix_guess", func(t *testing.T) {
		m := session.NewManager(root)
		parent := seedParentTurns(t, ctx, m, "claude", "claude-sonnet-4-6", "", "", "", false, 2)

		pool := newBTWTestPool(t, []agent.Definition{{Name: "claude", Protocol: agent.ProtocolClaudeSDK}})
		imp := &mockBTWImporter{
			agentName: "claude",
			importFn: func(_ context.Context, in agenttypes.ImportExternalSessionInput) (agenttypes.ImportedExternalSession, error) {
				return agenttypes.ImportedExternalSession{
					Agent:          "claude",
					AgentSessionID: in.AgentSessionID,
					Exchanges: []agenttypes.ImportedExchange{
						{Role: "user", Content: "completely unrelated prompt"},
						{Role: "agent", Content: "completely unrelated reply"},
					},
				}, nil
			},
			resolveFn: func(_ context.Context, _ agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error) {
				t.Error("resolver should not be called when zero content alignment exists")
				return agenttypes.ResolveForkPointOutput{}, nil
			},
		}
		svc := Service{Registry: &btwTestRegistry{
			commandTestRegistry: &commandTestRegistry{root: root, manager: m},
			pool:                pool,
			importers:           map[string]agenttypes.ExternalSessionImporter{"claude": imp},
		}}

		if _, err := svc.CreateBTWSession(ctx, CreateBTWSessionInput{
			RootID:           root.ID,
			ParentSessionKey: parent.Key,
			Question:         "should fail rather than guess prefix?",
		}); !errors.Is(err, ErrBTWNoCompletedTurn) {
			t.Fatalf("expected ErrBTWNoCompletedTurn on zero alignment, got: %v", err)
		}
	})

	t.Run("import_external_session_error_propagates_without_fallback", func(t *testing.T) {
		m := session.NewManager(root)
		parent := seedParentTurns(t, ctx, m, "claude", "claude-sonnet-4-6", "", "", "", false, 2)
		sentinelErr := errors.New("corrupt transcript io error")

		pool := newBTWTestPool(t, []agent.Definition{{Name: "claude", Protocol: agent.ProtocolClaudeSDK}})
		imp := &mockBTWImporter{
			agentName: "claude",
			importFn: func(_ context.Context, _ agenttypes.ImportExternalSessionInput) (agenttypes.ImportedExternalSession, error) {
				return agenttypes.ImportedExternalSession{}, sentinelErr
			},
			resolveFn: func(_ context.Context, _ agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error) {
				t.Error("resolver must not be called when ImportExternalSession fails")
				return agenttypes.ResolveForkPointOutput{}, nil
			},
		}
		svc := Service{Registry: &btwTestRegistry{
			commandTestRegistry: &commandTestRegistry{root: root, manager: m},
			pool:                pool,
			importers:           map[string]agenttypes.ExternalSessionImporter{"claude": imp},
		}}

		_, err := svc.CreateBTWSession(ctx, CreateBTWSessionInput{
			RootID:           root.ID,
			ParentSessionKey: parent.Key,
			Question:         "should propagate import error",
		})
		if !errors.Is(err, sentinelErr) {
			t.Fatalf("expected wrapped sentinelErr, got: %v", err)
		}
		if errors.Is(err, ErrBTWNoCompletedTurn) {
			t.Fatalf("infra import error must not be wrapped as ErrBTWNoCompletedTurn: %v", err)
		}
	})

	t.Run("resolver_infra_error_propagates_without_wrapping_or_fallback", func(t *testing.T) {
		for _, infraErr := range []error{
			context.Canceled,
			errors.New("antigravity rpc transport unavailable"),
			errors.New("external session not found"),
		} {
			m := session.NewManager(root)
			parent := seedParentTurns(t, ctx, m, "antigravity", "gemini-3-pro", "", "", "", false, 2)

			pool := newBTWTestPool(t, []agent.Definition{{Name: "antigravity", Protocol: agent.ProtocolAntigravityRPC}})
			imp := &mockBTWImporter{
				agentName: "antigravity",
				resolveFn: func(_ context.Context, in agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error) {
					if in.AgentTurnIndex == 2 {
						return agenttypes.ResolveForkPointOutput{}, infraErr
					}
					return agenttypes.ResolveForkPointOutput{
						Kind:                 agenttypes.ForkPointAntigravityStep,
						AgentSessionID:       in.AgentSessionID,
						AntigravityStepIndex: 1,
					}, nil
				},
			}
			svc := Service{Registry: &btwTestRegistry{
				commandTestRegistry: &commandTestRegistry{root: root, manager: m},
				pool:                pool,
				importers:           map[string]agenttypes.ExternalSessionImporter{"antigravity": imp},
			}}

			_, err := svc.CreateBTWSession(ctx, CreateBTWSessionInput{
				RootID:           root.ID,
				ParentSessionKey: parent.Key,
				Question:         "infra error test",
			})
			if !errors.Is(err, infraErr) {
				t.Fatalf("expected infra error %v to propagate via %%w, got: %v", infraErr, err)
			}
			if errors.Is(err, ErrBTWNoCompletedTurn) {
				t.Fatalf("infra error %v must NOT be wrapped as ErrBTWNoCompletedTurn: %v", infraErr, err)
			}
			if len(imp.resolveCalls) != 1 || imp.resolveCalls[0].AgentTurnIndex != 2 {
				t.Fatalf("infra error must NOT trigger fallback to turn 1; resolveCalls=%+v", imp.resolveCalls)
			}
		}
	})
}

func TestSessionTurnActiveCrossRootIsolationAndBTWDetachedSettings(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	m := session.NewManager(root)

	// 1. SessionTurnActive must NOT cross-match a different non-empty rootID.
	_, cancel := context.WithCancel(ctx)
	registerActiveTurn("root-alpha", "shared-session-key", cancel)
	defer unregisterActiveTurn("root-alpha", "shared-session-key")

	if !SessionTurnActive("root-alpha", "shared-session-key") {
		t.Fatal("expected exact root match to report active")
	}
	if SessionTurnActive("root-beta", "shared-session-key") {
		t.Fatal("different non-empty rootID must NOT report busy for same session key")
	}
	if !SessionTurnActive("", "shared-session-key") {
		t.Fatal("empty rootID should fall back to session-key lookup")
	}

	// 2. DeleteSession(KeepChildren: true) promotes /btw child to btw_detached and
	// zero-exchange btw_detached still preserves inherited runtime settings.
	parent, err := m.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "Keep Children Parent"})
	if err != nil {
		t.Fatal(err)
	}
	btwChild, err := m.Create(ctx, session.CreateInput{
		Type:             session.TypeChat,
		ParentSessionKey: parent.Key,
		Source:           `{"type":"btw","session_key":"` + parent.Key + `","agent":"claude","model":"claude-sonnet-4-6","mode":"planning","effort":"high","fast_service":"fast"}`,
		Agent:            "claude",
		Model:            "claude-sonnet-4-6",
		Name:             "/btw zero exchange",
	})
	if err != nil {
		t.Fatal(err)
	}

	svc := Service{Registry: &commandTestRegistry{root: root, manager: m}}
	if _, err := svc.DeleteSession(ctx, DeleteSessionInput{
		RootID:       root.ID,
		Key:          parent.Key,
		KeepChildren: true,
	}); err != nil {
		t.Fatalf("DeleteSession(KeepChildren: true) failed: %v", err)
	}

	promoted, err := m.GetSnapshot(ctx, btwChild.Key, 0)
	if err != nil {
		t.Fatalf("promoted btw child missing: %v", err)
	}
	if promoted.ParentSessionKey != "" || IsBTWSession(promoted) || ParseSessionSourceType(promoted.Source) != SessionSourceTypeBTWDetached {
		t.Fatalf("promoted btw child should be top-level btw_detached, got parent=%q source=%q", promoted.ParentSessionKey, promoted.Source)
	}
	mode, effort, fastService := btwInitialRuntimeSettings(promoted)
	if mode != "planning" || effort != "high" || fastService != "fast" {
		t.Fatalf("btwInitialRuntimeSettings on zero-exchange btw_detached = (%q,%q,%q), want (planning,high,fast)", mode, effort, fastService)
	}
}

type mockPromotableBTWSession struct {
	*mockBTWAgentSession
	promoteFn func(ctx context.Context) (string, error)
}

func (m *mockPromotableBTWSession) PromoteSideQuestion(ctx context.Context) (string, error) {
	if m.promoteFn != nil {
		return m.promoteFn(ctx)
	}
	return "", nil
}

func TestDetachBTWSessionUpstreamPromoteSuccessAndFallback(t *testing.T) {
	t.Run("rebinds agent session id and closes old handle on promote success", func(t *testing.T) {
		ctx := context.Background()
		root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
		m := session.NewManager(root)
		parent := seedParentTurns(t, ctx, m, "antigravity", "gemini-4-neon-high", "", "high", "", false, 1)

		var childRT *mockPromotableBTWSession
		pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{
			Name:     "antigravity",
			Protocol: agent.ProtocolAntigravityRPC,
			Command:  "unused",
		}}})
		defer pool.CloseAll()
		pool.SetOpenSessionOverride(func(_ context.Context, _ agent.Protocol, _ agent.Definition, in agenttypes.OpenSessionInput) (agenttypes.Session, error) {
			childRT = &mockPromotableBTWSession{
				mockBTWAgentSession: &mockBTWAgentSession{
					sessionID: "ag-side-1",
					model:     in.Model,
				},
				promoteFn: func(context.Context) (string, error) {
					return "ag-standalone-promoted-1", nil
				},
			}
			return childRT, nil
		})

		imp := &mockBTWImporter{
			agentName: "antigravity",
			resolveFn: func(_ context.Context, in agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error) {
				return agenttypes.ResolveForkPointOutput{
					Kind:                 agenttypes.ForkPointAntigravityStep,
					AgentSessionID:       in.AgentSessionID,
					AntigravityStepIndex: 3,
				}, nil
			},
		}
		svc := Service{Registry: &btwTestRegistry{
			commandTestRegistry: &commandTestRegistry{root: root, manager: m},
			pool:                pool,
			importers:           map[string]agenttypes.ExternalSessionImporter{"antigravity": imp},
		}}

		out, err := svc.CreateBTWSession(ctx, CreateBTWSessionInput{
			RootID:           root.ID,
			ParentSessionKey: parent.Key,
			Question:         "Check detail?",
		})
		if err != nil {
			t.Fatalf("CreateBTWSession failed: %v", err)
		}
		detached, err := svc.DetachSession(ctx, DetachSessionInput{RootID: root.ID, Key: out.Session.Key})
		if err != nil {
			t.Fatalf("DetachSession failed: %v", err)
		}
		if detached.ParentSessionKey != "" || ParseSessionSourceType(detached.Source) != SessionSourceTypeBTWDetached {
			t.Fatalf("unexpected detached session: %+v", detached)
		}
		binding, err := m.FindAgentBinding(ctx, out.Session.Key, "antigravity")
		if err != nil || binding == nil || binding.AgentSessionID != "ag-standalone-promoted-1" {
			t.Fatalf("expected rebound promoted AgentSessionID, got binding=%+v err=%v", binding, err)
		}
		if _, stillCached := pool.Get(agentPoolSessionKey(out.Session.Key, "antigravity")); stillCached {
			t.Fatal("expected old side-question pool handle to be closed after upstream promotion")
		}
	})

	t.Run("falls back to local detach when upstream promote fails", func(t *testing.T) {
		ctx := context.Background()
		root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
		m := session.NewManager(root)
		parent := seedParentTurns(t, ctx, m, "antigravity", "gemini-4-neon-high", "", "high", "", false, 1)

		pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{
			Name:     "antigravity",
			Protocol: agent.ProtocolAntigravityRPC,
			Command:  "unused",
		}}})
		defer pool.CloseAll()
		pool.SetOpenSessionOverride(func(_ context.Context, _ agent.Protocol, _ agent.Definition, in agenttypes.OpenSessionInput) (agenttypes.Session, error) {
			return &mockPromotableBTWSession{
				mockBTWAgentSession: &mockBTWAgentSession{
					sessionID: "ag-side-subagent",
					model:     in.Model,
				},
				promoteFn: func(context.Context) (string, error) {
					return "", errors.New("forking is not supported for conversations that have invoked subagents")
				},
			}, nil
		})

		imp := &mockBTWImporter{
			agentName: "antigravity",
			resolveFn: func(_ context.Context, in agenttypes.ResolveForkPointInput) (agenttypes.ResolveForkPointOutput, error) {
				return agenttypes.ResolveForkPointOutput{
					Kind:                 agenttypes.ForkPointAntigravityStep,
					AgentSessionID:       in.AgentSessionID,
					AntigravityStepIndex: 3,
				}, nil
			},
		}
		svc := Service{Registry: &btwTestRegistry{
			commandTestRegistry: &commandTestRegistry{root: root, manager: m},
			pool:                pool,
			importers:           map[string]agenttypes.ExternalSessionImporter{"antigravity": imp},
		}}

		out, err := svc.CreateBTWSession(ctx, CreateBTWSessionInput{
			RootID:           root.ID,
			ParentSessionKey: parent.Key,
			Question:         "Check subagent detail?",
		})
		if err != nil {
			t.Fatalf("CreateBTWSession failed: %v", err)
		}
		detached, err := svc.DetachSession(ctx, DetachSessionInput{RootID: root.ID, Key: out.Session.Key})
		if err != nil {
			t.Fatalf("DetachSession should succeed despite promote failure, got: %v", err)
		}
		if detached.ParentSessionKey != "" || ParseSessionSourceType(detached.Source) != SessionSourceTypeBTWDetached {
			t.Fatalf("unexpected detached session: %+v", detached)
		}
		binding, err := m.FindAgentBinding(ctx, out.Session.Key, "antigravity")
		if err != nil || binding == nil || binding.AgentSessionID != "ag-side-subagent" {
			t.Fatalf("expected original AgentSessionID preserved on fallback, got binding=%+v err=%v", binding, err)
		}
	})
}
