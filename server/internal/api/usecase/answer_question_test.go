package usecase

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mindfs/server/internal/agent"
	agenttypes "mindfs/server/internal/agent/types"
	rootfs "mindfs/server/internal/fs"
	sessionpkg "mindfs/server/internal/session"
)

func TestBuildAskUserAnswerMessage(t *testing.T) {
	questions := []agenttypes.AskUserQuestionItem{
		{Question: "Which rule set?"},
		{Question: "Which stack?"},
	}
	message := buildAskUserAnswerMessage(questions, map[string]string{
		"q_0": "Three cards",
		"q_1": "TypeScript",
	})
	for _, want := range []string{
		"回答你刚才的提问",
		"1. Which rule set?",
		"答：Three cards",
		"2. Which stack?",
		"答：TypeScript",
	} {
		if !strings.Contains(message, want) {
			t.Fatalf("message = %q, missing %q", message, want)
		}
	}
}

func TestBuildAskUserAnswerMessageFallbacks(t *testing.T) {
	// Question text is accepted as an answer key.
	message := buildAskUserAnswerMessage(
		[]agenttypes.AskUserQuestionItem{{Question: "Pick one"}},
		map[string]string{"Pick one": "A"},
	)
	if !strings.Contains(message, "答：A") {
		t.Fatalf("message = %q, want question-text key matched", message)
	}

	// Without recovered questions the raw keys still reach the agent.
	raw := buildAskUserAnswerMessage(nil, map[string]string{"q_0": "B"})
	if !strings.Contains(raw, "q_0：B") {
		t.Fatalf("raw message = %q, want raw answer key", raw)
	}
}

func newAskUserTestSession(t *testing.T) (rootfs.RootInfo, *sessionpkg.Manager, *sessionpkg.Session) {
	t.Helper()
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := sessionpkg.NewManager(root)
	created, err := manager.Create(ctx, sessionpkg.CreateInput{Type: sessionpkg.TypeChat, Name: "Ask"})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	return root, manager, created
}

func TestAnswerQuestionRejectsNonAskUserToolCall(t *testing.T) {
	ctx := context.Background()
	root, manager, created := newAskUserTestSession(t)
	call := agenttypes.ToolCall{
		CallID: "call-exec",
		Title:  "Run command",
		Status: "running",
		Kind:   agenttypes.ToolKindExecute,
	}
	if err := manager.AddExchangeAux(ctx, created.Key, sessionpkg.ExchangeAux{Seq: 2, Line: 0, ToolCall: &call}); err != nil {
		t.Fatalf("add aux: %v", err)
	}
	svc := &Service{Registry: &commandTestRegistry{root: root, manager: manager}}
	if _, err := svc.AnswerQuestion(ctx, AnswerQuestionInput{
		RootID:     root.ID,
		SessionKey: created.Key,
		Agent:      "acp",
		ToolUseID:  "call-exec",
		Answers:    map[string]string{"q_0": "A"},
	}); err == nil {
		t.Fatal("AnswerQuestion accepted a non-ask running tool call")
	}
	full, err := manager.GetFullToolCall(ctx, created.Key, "call-exec")
	if err != nil {
		t.Fatalf("get tool call: %v", err)
	}
	if full.Kind != agenttypes.ToolKindExecute || full.Status != "running" {
		t.Fatalf("tool call mutated: %#v", full)
	}
	if _, answered := full.Meta["answers"]; answered {
		t.Fatalf("non-ask tool call gained answers: %#v", full.Meta)
	}
}

func TestPrepareAskUserFollowUpRejectsMissingOrAnsweredToolCall(t *testing.T) {
	ctx := context.Background()
	root, manager, created := newAskUserTestSession(t)
	answered := agenttypes.ToolCall{
		CallID: "call-answered",
		Status: "complete",
		Kind:   agenttypes.ToolKindAskUser,
		Meta:   map[string]any{"questions": []agenttypes.AskUserQuestionItem{{Question: "Pick"}}, "answers": map[string]string{"q_0": "Old"}},
	}
	if err := manager.AddExchangeAux(ctx, created.Key, sessionpkg.ExchangeAux{Seq: 2, Line: 0, ToolCall: &answered}); err != nil {
		t.Fatalf("add aux: %v", err)
	}
	svc := &Service{}
	for _, tc := range []struct {
		name string
		id   string
	}{
		{name: "missing", id: "call-missing"},
		{name: "already answered", id: "call-answered"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			followUp, err := svc.prepareAskUserFollowUp(ctx, nil, manager, root.ID, created.Key, "acp", agenttypes.AskUserAnswer{
				ToolUseID: tc.id,
				Answers:   map[string]string{"q_0": "A"},
			})
			if err == nil || followUp != nil {
				t.Fatalf("prepareAskUserFollowUp = (%#v, %v), want rejection", followUp, err)
			}
		})
	}
	full, err := manager.GetFullToolCall(ctx, created.Key, "call-answered")
	if err != nil {
		t.Fatalf("get tool call: %v", err)
	}
	answers, ok := full.Meta["answers"].(map[string]any)
	if !ok || answers["q_0"] != "Old" {
		t.Fatalf("answered card overwritten: %#v", full.Meta)
	}
}

func TestPrepareAskUserFollowUpMarksPersistedAskAnswered(t *testing.T) {
	ctx := context.Background()
	root, manager, created := newAskUserTestSession(t)
	call := agenttypes.ToolCall{
		CallID: "call-ask",
		Title:  "Ask user",
		Status: "pending",
		Kind:   agenttypes.ToolKindAskUser,
		Meta:   map[string]any{"questions": []agenttypes.AskUserQuestionItem{{Question: "Which rule set?"}}},
	}
	if err := manager.AddExchangeAux(ctx, created.Key, sessionpkg.ExchangeAux{Seq: 2, Line: 0, ToolCall: &call}); err != nil {
		t.Fatalf("add aux: %v", err)
	}
	svc := &Service{}
	followUp, err := svc.prepareAskUserFollowUp(ctx, nil, manager, root.ID, created.Key, "acp", agenttypes.AskUserAnswer{
		ToolUseID: "call-ask",
		Answers:   map[string]string{"q_0": "Three cards"},
	})
	if err != nil {
		t.Fatalf("prepareAskUserFollowUp: %v", err)
	}
	if followUp == nil || followUp.Agent != "acp" || !strings.Contains(followUp.Content, "Which rule set?") || !strings.Contains(followUp.Content, "Three cards") {
		t.Fatalf("followUp = %#v", followUp)
	}

	reloaded := sessionpkg.NewManager(root)
	full, err := reloaded.GetFullToolCall(ctx, created.Key, "call-ask")
	if err != nil {
		t.Fatalf("get persisted tool call: %v", err)
	}
	if full.Status != "complete" {
		t.Fatalf("status = %q, want complete", full.Status)
	}
	answers, ok := full.Meta["answers"].(map[string]any)
	if !ok || answers["q_0"] != "Three cards" {
		t.Fatalf("answers = %#v, want persisted answer", full.Meta["answers"])
	}
}

func TestAnsweredAskUserToolCallIDsReadsPersistedAux(t *testing.T) {
	ctx := context.Background()
	_, manager, created := newAskUserTestSession(t)
	calls := []agenttypes.ToolCall{
		{CallID: "call-pending-ask", Status: "pending", Kind: agenttypes.ToolKindAskUser},
		{CallID: "call-answered-ask", Status: "complete", Kind: agenttypes.ToolKindAskUser, Meta: map[string]any{"answers": map[string]string{"q_0": "A"}}},
		{CallID: "call-answered-ask", Status: "completed", Kind: agenttypes.ToolKindAskUser},
		{CallID: "call-exec", Status: "complete", Kind: agenttypes.ToolKindExecute},
		{CallID: "call-failed-ask", Status: "failed", Kind: agenttypes.ToolKindAskUser},
	}
	for _, call := range calls {
		toolCall := call
		if err := manager.AddExchangeAux(ctx, created.Key, sessionpkg.ExchangeAux{Seq: 2, Line: 0, ToolCall: &toolCall}); err != nil {
			t.Fatalf("add aux %s: %v", call.CallID, err)
		}
	}
	ids := answeredAskUserToolCallIDs(ctx, manager, created.Key)
	if len(ids) != 1 || ids[0] != "call-answered-ask" {
		t.Fatalf("answered ask ids = %#v, want [call-answered-ask]", ids)
	}
}

func TestPrepareAskUserFollowUpRejectsWhenMarkFails(t *testing.T) {
	ctx := context.Background()
	root, manager, created := newAskUserTestSession(t)
	call := agenttypes.ToolCall{
		CallID: "call-pending",
		Status: "pending",
		Kind:   agenttypes.ToolKindAskUser,
		Meta:   map[string]any{"questions": []agenttypes.AskUserQuestionItem{{Question: "Pick"}}},
	}
	if err := manager.UpsertPendingExchangeAux(ctx, created.Key, sessionpkg.ExchangeAux{Seq: 2, Line: 0, ToolCall: &call}); err != nil {
		t.Fatalf("upsert pending aux: %v", err)
	}
	// Make the persisted aux read fail so MarkPendingAskUserAnswered returns an
	// error after validation succeeds.
	auxPath := filepath.Join(manager.MetaDir(), "sessions", created.Key+".aux.jsonl")
	if err := os.MkdirAll(auxPath, 0o755); err != nil {
		t.Fatalf("block aux path: %v", err)
	}
	svc := &Service{}
	followUp, err := svc.prepareAskUserFollowUp(ctx, nil, manager, root.ID, created.Key, "acp", agenttypes.AskUserAnswer{
		ToolUseID: "call-pending",
		Answers:   map[string]string{"q_0": "A"},
	})
	if err == nil || followUp != nil {
		t.Fatalf("prepareAskUserFollowUp = (%#v, %v), want mark failure", followUp, err)
	}
	full, err := manager.GetFullToolCall(ctx, created.Key, "call-pending")
	if err != nil {
		t.Fatalf("get tool call: %v", err)
	}
	if full.Kind != agenttypes.ToolKindAskUser || full.Status != "pending" {
		t.Fatalf("card mutated after mark failure: %#v", full)
	}
	if _, answered := full.Meta["answers"]; answered {
		t.Fatalf("card gained answers after mark failure: %#v", full.Meta)
	}
}

type recordingAskSession struct {
	*mockBTWAgentSession
	answered []agenttypes.AskUserAnswer
}

func (s *recordingAskSession) AnswerQuestion(_ context.Context, answer agenttypes.AskUserAnswer) error {
	s.answered = append(s.answered, answer)
	return nil
}

func TestAnswerQuestionResolvesAgentFromActiveTurnOnFirstTurn(t *testing.T) {
	ctx := context.Background()
	root, manager, created := newAskUserTestSession(t)
	call := agenttypes.ToolCall{
		CallID: "call-first-turn-ask",
		Title:  "Ask User Question",
		Status: "in_progress",
		Kind:   agenttypes.ToolKindAskUser,
		Meta:   map[string]any{"questions": []agenttypes.AskUserQuestionItem{{Question: "Which precision?"}}},
	}
	if err := manager.UpsertPendingExchangeAux(ctx, created.Key, sessionpkg.ExchangeAux{ToolCall: &call}); err != nil {
		t.Fatalf("upsert pending aux: %v", err)
	}

	recSess := &recordingAskSession{mockBTWAgentSession: &mockBTWAgentSession{sessionID: "cascade-1"}}
	pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "antigravity", Protocol: agent.ProtocolAntigravityRPC}}})
	defer pool.CloseAll()
	pool.SetOpenSessionOverride(func(_ context.Context, _ agent.Protocol, _ agent.Definition, _ agenttypes.OpenSessionInput) (agenttypes.Session, error) {
		return recSess, nil
	})
	rootDir, _ := root.RootDir()
	if _, err := pool.GetOrCreate(ctx, agenttypes.OpenSessionInput{
		AgentName:  "antigravity",
		SessionKey: agentPoolSessionKey(created.Key, "antigravity"),
		RootPath:   rootDir,
	}); err != nil {
		t.Fatalf("open pooled session: %v", err)
	}

	registerActiveTurn(root.ID, created.Key, func() {})
	defer unregisterActiveTurn(root.ID, created.Key)
	setActiveTurnMeta(root.ID, created.Key, "antigravity", nil)
	setActiveTurnSession(root.ID, created.Key, recSess)

	svc := &Service{Registry: &btwTestRegistry{
		commandTestRegistry: &commandTestRegistry{root: root, manager: manager},
		pool:                pool,
	}}
	// First turn has no persisted exchanges or bindings yet, and the client
	// omits Agent: AnswerQuestion must fall back to the active turn's agent.
	if _, err := svc.AnswerQuestion(ctx, AnswerQuestionInput{
		RootID:     root.ID,
		SessionKey: created.Key,
		Agent:      "",
		ToolUseID:  "call-first-turn-ask",
		Answers:    map[string]string{"q_0": "Milliseconds"},
	}); err != nil {
		t.Fatalf("AnswerQuestion err = %v, want nil", err)
	}
	if len(recSess.answered) != 1 || recSess.answered[0].ToolUseID != "call-first-turn-ask" {
		t.Fatalf("recorded answers = %#v, want call-first-turn-ask", recSess.answered)
	}
}
