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

	// Detach succeeds and promotes btw session to independent top-level session.
	detached, err := svc.DetachSession(ctx, DetachSessionInput{RootID: root.ID, Key: child.Key})
	if err != nil {
		t.Fatalf("DetachSession after completion failed: %v", err)
	}
	if detached.ParentSessionKey != "" || !IsBTWSession(detached) || len(detached.Exchanges) != 2 {
		t.Fatalf("unexpected detached btw session: %+v", detached)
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

func TestSyncExternalSessionDeltaFullDoesNotImportParentHistoryIntoBTW(t *testing.T) {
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

	var gotAfter time.Time
	imp := &mockBTWImporter{
		agentName: "claude",
		importFn: func(_ context.Context, in agenttypes.ImportExternalSessionInput) (agenttypes.ImportedExternalSession, error) {
			gotAfter = in.AfterTimestamp
			// Simulate importer honoring AfterTimestamp: no exchanges newer than tBTW+1s.
			all := []agenttypes.ImportedExchange{
				{Role: "user", Content: "parent q1", Timestamp: tParent},
				{Role: "agent", Content: "parent a1", Timestamp: tParent.Add(time.Second)},
				{Role: "user", Content: "btw q", Timestamp: tBTW},
				{Role: "agent", Content: "btw a", Timestamp: tBTW.Add(time.Second)},
			}
			var filtered []agenttypes.ImportedExchange
			for _, ex := range all {
				if in.AfterTimestamp.IsZero() || ex.Timestamp.After(in.AfterTimestamp) {
					filtered = append(filtered, ex)
				}
			}
			return agenttypes.ImportedExternalSession{
				Agent:          "claude",
				AgentSessionID: in.AgentSessionID,
				Exchanges:      filtered,
			}, nil
		},
	}
	svc := Service{Registry: &btwTestRegistry{
		commandTestRegistry: &commandTestRegistry{root: root, manager: m},
		importers:           map[string]agenttypes.ExternalSessionImporter{"claude": imp},
	}}

	res, err := svc.SyncExternalSessionDelta(ctx, SyncExternalSessionDeltaInput{
		RootID: root.ID,
		Key:    btwChild.Key,
		Full:   true,
	})
	if err != nil {
		t.Fatalf("SyncExternalSessionDelta failed: %v", err)
	}
	if gotAfter.IsZero() {
		t.Fatal("expected Full sync on btw session to pass AfterTimestamp to avoid importing parent history")
	}
	if res.ImportedCount != 0 {
		t.Fatalf("imported count = %d, want 0", res.ImportedCount)
	}
	reloaded, err := m.Get(ctx, btwChild.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.Exchanges) != 2 {
		t.Fatalf("btw exchanges = %d, want 2", len(reloaded.Exchanges))
	}
}
