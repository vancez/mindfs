package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"mindfs/server/internal/agent"
	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/apperr"
	"mindfs/server/internal/session"
)

const (
	SessionSourceTypeBTW = "btw"

	maxBTWQuoteRunes = 4000
	maxBTWNameRunes  = 80

	btwSideQuestionPrefix = "[BTW_SIDE_QUESTION]\n" +
		"This is a /btw side question forked from the main conversation. " +
		"The main session may still be running in parallel.\n" +
		"Please follow these rules:\n" +
		"- Answer the user's side question concisely and directly using the conversation context.\n" +
		"- Do NOT modify, create, or delete files, and do NOT run commands with side effects.\n" +
		"- Do NOT continue, advance, or interfere with the main task."
)

var (
	ErrBTWUnsupported     = &apperr.Error{Code: "btw_unsupported", Message: "btw side questions are not supported for this agent"}
	ErrBTWBusy            = &apperr.Error{Code: "btw_busy", Message: "btw session is still generating"}
	ErrBTWNoCompletedTurn = &apperr.Error{Code: "btw_no_completed_turn", Message: "parent session has no completed agent turn to fork from"}
	ErrNotBTWSession      = &apperr.Error{Code: "not_btw_session", Message: "session is not a btw side session"}
)

type BTWAnchor struct {
	Seq            int    `json:"seq"`
	AgentTurnIndex int    `json:"agent_turn_index"`
	Quote          string `json:"quote,omitempty"`
}

type BTWSource struct {
	Type            string    `json:"type"`
	SessionKey      string    `json:"session_key"`
	Agent           string    `json:"agent"`
	AgentSessionID  string    `json:"agent_session_id,omitempty"`
	Anchor          BTWAnchor `json:"anchor"`
	Mode            string    `json:"mode,omitempty"`
	Effort          string    `json:"effort,omitempty"`
	FastService     string    `json:"fast_service,omitempty"`
	RuntimeRootPath string    `json:"runtime_root_path,omitempty"`
}

func ParseBTWSource(source string) (BTWSource, bool) {
	trimmed := strings.TrimSpace(source)
	if trimmed == "" || !strings.HasPrefix(trimmed, "{") {
		return BTWSource{}, false
	}
	var parsed BTWSource
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return BTWSource{}, false
	}
	if strings.TrimSpace(parsed.Type) != SessionSourceTypeBTW {
		return BTWSource{}, false
	}
	return parsed, true
}

func IsBTWSession(s *session.Session) bool {
	if s == nil {
		return false
	}
	_, ok := ParseBTWSource(s.Source)
	return ok
}

func ParseSessionSourceType(source string) string {
	trimmed := strings.TrimSpace(source)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "{") {
		var parsed struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
			return strings.TrimSpace(parsed.Type)
		}
		return ""
	}
	return trimmed
}

type CreateBTWSessionInput struct {
	RootID           string
	ParentSessionKey string
	Question         string
	AnchorSeq        int
	Quote            string
}

type CreateBTWSessionOutput struct {
	Session         *session.Session
	Source          BTWSource
	Agent           string
	Model           string
	Mode            string
	Effort          string
	FastService     string
	PlanMode        bool
	RuntimeRootPath string
}

func (s *Service) CreateBTWSession(ctx context.Context, in CreateBTWSessionInput) (CreateBTWSessionOutput, error) {
	if err := s.ensureRegistry(); err != nil {
		return CreateBTWSessionOutput{}, err
	}
	parentKey := strings.TrimSpace(in.ParentSessionKey)
	if parentKey == "" {
		return CreateBTWSessionOutput{}, errors.New("parent session key required")
	}
	question := strings.TrimSpace(in.Question)
	if question == "" {
		return CreateBTWSessionOutput{}, errors.New("question required")
	}
	root, err := s.Registry.GetRoot(in.RootID)
	if err != nil {
		return CreateBTWSessionOutput{}, err
	}
	manager, err := s.Registry.GetSessionManager(in.RootID)
	if err != nil {
		return CreateBTWSessionOutput{}, err
	}
	parent, err := manager.Get(ctx, parentKey, 0)
	if err != nil {
		return CreateBTWSessionOutput{}, err
	}
	if parent.Type != session.TypeChat {
		return CreateBTWSessionOutput{}, errors.New("btw requires a chat session")
	}
	target, agentTurnIndex, err := resolveBTWAnchor(parent, in.AnchorSeq)
	if err != nil {
		return CreateBTWSessionOutput{}, err
	}
	agentName := strings.TrimSpace(target.Agent)
	if agentName == "" {
		agentName = strings.TrimSpace(session.InferAgentFromSession(parent))
	}
	if agentName == "" {
		return CreateBTWSessionOutput{}, errors.New("agent not found for btw parent session")
	}
	pool := s.Registry.GetAgentPool()
	if pool == nil {
		return CreateBTWSessionOutput{}, errors.New("agent pool not configured")
	}
	if err := validateBTWAgentSupport(pool, agentName); err != nil {
		return CreateBTWSessionOutput{}, err
	}
	binding, err := manager.FindAgentBinding(ctx, parent.Key, agentName)
	if err != nil {
		return CreateBTWSessionOutput{}, err
	}
	if binding == nil || strings.TrimSpace(binding.AgentSessionID) == "" {
		return CreateBTWSessionOutput{}, fmt.Errorf("agent session binding not found: %w", ErrBTWNoCompletedTurn)
	}
	importer, err := s.resolveExternalSessionImporter(agentName)
	if err != nil {
		return CreateBTWSessionOutput{}, err
	}
	resolver, ok := importer.(agenttypes.ForkPointResolver)
	if !ok {
		return CreateBTWSessionOutput{}, fmt.Errorf("agent %q does not support fork point resolution: %w", agentName, ErrBTWUnsupported)
	}
	runtimeRoot := resolveParentRuntimeRootPath(root.RootPath, parent)
	forkPoint, err := resolver.ResolveForkPointByAgentTurnIndex(ctx, agenttypes.ResolveForkPointInput{
		RootPath:       runtimeRoot,
		AgentSessionID: binding.AgentSessionID,
		AgentTurnIndex: agentTurnIndex,
	})
	if err != nil {
		return CreateBTWSessionOutput{}, err
	}

	model := firstNonEmptyString(strings.TrimSpace(target.Model), resolveSessionExchangeModel(parent), strings.TrimSpace(parent.Model))
	mode := firstNonEmptyString(strings.TrimSpace(target.Mode), resolveSessionExchangeMode(parent))
	effort := firstNonEmptyString(strings.TrimSpace(target.Effort), session.InferEffortFromSession(parent))
	fastService := firstNonEmptyString(strings.TrimSpace(target.FastService), inferFastServiceFromSession(parent))
	planMode := parent.PlanMode

	var runtimeRootOverride string
	if runtimeRoot != root.RootPath {
		runtimeRootOverride = runtimeRoot
	}

	quote := truncateRunes(strings.TrimSpace(in.Quote), maxBTWQuoteRunes)
	source := BTWSource{
		Type:           SessionSourceTypeBTW,
		SessionKey:     parent.Key,
		Agent:          agentName,
		AgentSessionID: binding.AgentSessionID,
		Anchor: BTWAnchor{
			Seq:            target.Seq,
			AgentTurnIndex: agentTurnIndex,
			Quote:          quote,
		},
		Mode:            mode,
		Effort:          effort,
		FastService:     fastService,
		RuntimeRootPath: runtimeRootOverride,
	}
	sourceJSON, err := json.Marshal(source)
	if err != nil {
		return CreateBTWSessionOutput{}, err
	}

	// BTW sessions intentionally skip copyForkHistory: their own exchange log
	// records only the /btw Q&A while the agent runtime inherits parent context
	// via the native fork point.
	created, err := manager.Create(ctx, session.CreateInput{
		Type:             session.TypeChat,
		ParentSessionKey: parent.Key,
		Source:           string(sourceJSON),
		Agent:            agentName,
		Model:            model,
		Name:             buildBTWSessionName(question),
		PlanMode:         planMode,
	})
	if err != nil {
		return CreateBTWSessionOutput{}, err
	}

	openCtx := pool.Context()
	if openCtx == nil {
		openCtx = ctx
	}
	poolSessionKey := agentPoolSessionKey(created.Key, agentName)
	sess, err := pool.GetOrCreate(openCtx, agenttypes.OpenSessionInput{
		SessionKey:     poolSessionKey,
		AgentName:      agentName,
		Model:          model,
		Mode:           mode,
		Effort:         effort,
		FastService:    fastService,
		PlanMode:       planMode,
		RootPath:       runtimeRoot,
		AgentSessionID: "",
		AgentCtxSeq:    0,
		ForkPoint:      forkPoint,
	})
	if err != nil {
		_ = manager.Delete(ctx, created.Key)
		return CreateBTWSessionOutput{}, err
	}
	agentSessionID := strings.TrimSpace(sess.SessionID())
	if agentSessionID == "" {
		pool.Close(poolSessionKey)
		_ = manager.Delete(ctx, created.Key)
		return CreateBTWSessionOutput{}, errors.New("forked agent session id not found")
	}
	latest, err := manager.Get(ctx, created.Key, 0)
	if err != nil {
		pool.Close(poolSessionKey)
		_ = manager.Delete(ctx, created.Key)
		return CreateBTWSessionOutput{}, err
	}
	if err := manager.UpdateAgentState(ctx, latest, agentName, 0, agentSessionID); err != nil {
		pool.Close(poolSessionKey)
		_ = manager.Delete(ctx, created.Key)
		return CreateBTWSessionOutput{}, err
	}
	out, err := manager.Get(ctx, created.Key, 0)
	if err != nil {
		return CreateBTWSessionOutput{}, err
	}
	log.Printf("[session/btw] created root=%s parent=%s child=%s agent=%s anchor_seq=%d turn=%d source_agent_session=%s fork_agent_session=%s",
		strings.TrimSpace(in.RootID), parent.Key, out.Key, agentName, target.Seq, agentTurnIndex, binding.AgentSessionID, agentSessionID)

	return CreateBTWSessionOutput{
		Session:         out,
		Source:          source,
		Agent:           agentName,
		Model:           model,
		Mode:            mode,
		Effort:          effort,
		FastService:     fastService,
		PlanMode:        planMode,
		RuntimeRootPath: runtimeRootOverride,
	}, nil
}

func validateBTWAgentSupport(pool *agent.Pool, agentName string) error {
	if pool == nil {
		return errors.New("agent pool not configured")
	}
	def, ok := pool.Config().GetAgent(agentName)
	if !ok {
		return fmt.Errorf("agent %q not configured: %w", agentName, ErrBTWUnsupported)
	}
	protocol := def.Protocol
	if protocol == "" {
		protocol = agent.DefaultProtocol(agentName)
	}
	switch protocol {
	case agent.ProtocolClaudeSDK, agent.ProtocolCodexSDK, agent.ProtocolAntigravityRPC:
		return nil
	case agent.ProtocolACP:
		return fmt.Errorf("ACP agent %q is not supported for /btw: %w", agentName, ErrBTWUnsupported)
	default:
		return fmt.Errorf("agent %q protocol %q is not supported for /btw: %w", agentName, protocol, ErrBTWUnsupported)
	}
}

func resolveBTWAnchor(parent *session.Session, anchorSeq int) (session.Exchange, int, error) {
	if parent == nil {
		return session.Exchange{}, 0, errors.New("session required")
	}
	if anchorSeq > 0 {
		return resolveForkTarget(parent, anchorSeq)
	}
	latestAgentSeq := 0
	for i := len(parent.Exchanges) - 1; i >= 0; i-- {
		ex := parent.Exchanges[i]
		if ex.Seq > 0 && isAgentExchangeRole(ex.Role) {
			latestAgentSeq = ex.Seq
			break
		}
	}
	if latestAgentSeq <= 0 {
		return session.Exchange{}, 0, ErrBTWNoCompletedTurn
	}
	return resolveForkTarget(parent, latestAgentSeq)
}

func resolveParentRuntimeRootPath(defaultRootPath string, parent *session.Session) string {
	if parent != nil && parent.RelatedWorktree != nil {
		if strings.TrimSpace(parent.TaskID) != "" || strings.TrimSpace(parent.Source) == "worktree" {
			if wtPath := strings.TrimSpace(parent.RelatedWorktree.Path); wtPath != "" {
				return wtPath
			}
		}
	}
	return defaultRootPath
}

func buildBTWSessionName(question string) string {
	trimmed := strings.TrimSpace(question)
	if idx := strings.IndexAny(trimmed, "\r\n"); idx >= 0 {
		trimmed = strings.TrimSpace(trimmed[:idx])
	}
	if trimmed == "" {
		return "/btw"
	}
	return truncateRunes("/btw "+trimmed, maxBTWNameRunes)
}

func buildBTWInitialPrompt(source BTWSource, userPrompt string) string {
	var parts []string
	parts = append(parts, btwSideQuestionPrefix)
	if quote := strings.TrimSpace(source.Anchor.Quote); quote != "" {
		parts = append(parts, "[QUOTED_CONTEXT]\n"+quote)
	}
	parts = append(parts, "[QUESTION]\n"+strings.TrimSpace(userPrompt))
	return strings.Join(parts, "\n\n")
}

type ListBTWSessionsInput struct {
	RootID           string
	ParentSessionKey string
	BeforeTime       time.Time
	Limit            int
}

type BTWSessionSummary struct {
	Session       *session.Session
	Source        BTWSource
	ExchangeCount int
	LastQuestion  string
	LastAnswer    string
}

type ListBTWSessionsOutput struct {
	Items []BTWSessionSummary
}

func (s *Service) ListBTWSessions(ctx context.Context, in ListBTWSessionsInput) (ListBTWSessionsOutput, error) {
	out, err := s.ListChildSessions(ctx, ListChildSessionsInput{
		RootID:           in.RootID,
		ParentSessionKey: in.ParentSessionKey,
		BeforeTime:       in.BeforeTime,
		Limit:            in.Limit,
		SourceType:       SessionSourceTypeBTW,
	})
	if err != nil {
		return ListBTWSessionsOutput{}, err
	}
	items := make([]BTWSessionSummary, 0, len(out.Sessions))
	for _, sess := range out.Sessions {
		if sess == nil {
			continue
		}
		src, ok := ParseBTWSource(sess.Source)
		if !ok {
			continue
		}
		pairs := extractBTWPairs(sess.Exchanges)
		summary := BTWSessionSummary{
			Session:       sess,
			Source:        src,
			ExchangeCount: len(sess.Exchanges),
		}
		if len(pairs) > 0 {
			last := pairs[len(pairs)-1]
			summary.LastQuestion = last.Question
			summary.LastAnswer = last.Answer
		}
		items = append(items, summary)
	}
	return ListBTWSessionsOutput{Items: items}, nil
}

type BTWExchangePair struct {
	UserSeq   int       `json:"user_seq"`
	Question  string    `json:"question"`
	AgentSeq  int       `json:"agent_seq,omitempty"`
	Answer    string    `json:"answer,omitempty"`
	Timestamp time.Time `json:"timestamp,omitempty"`
}

type GetBTWQAInput struct {
	RootID      string
	Key         string
	RequireIdle bool
}

type GetBTWQAOutput struct {
	Session          *session.Session
	ParentSessionKey string
	Source           BTWSource
	Pairs            []BTWExchangePair
	MergeText        string
}

func (s *Service) GetBTWQA(ctx context.Context, in GetBTWQAInput) (GetBTWQAOutput, error) {
	if err := s.ensureRegistry(); err != nil {
		return GetBTWQAOutput{}, err
	}
	key := strings.TrimSpace(in.Key)
	if key == "" {
		return GetBTWQAOutput{}, errors.New("session key required")
	}
	manager, err := s.Registry.GetSessionManager(in.RootID)
	if err != nil {
		return GetBTWQAOutput{}, err
	}
	current, err := manager.Get(ctx, key, 0)
	if err != nil {
		return GetBTWQAOutput{}, err
	}
	src, ok := ParseBTWSource(current.Source)
	if !ok {
		return GetBTWQAOutput{}, ErrNotBTWSession
	}
	if in.RequireIdle && SessionTurnActive(in.RootID, current.Key) {
		return GetBTWQAOutput{}, ErrBTWBusy
	}
	pairs := extractBTWPairs(current.Exchanges)
	parentKey := strings.TrimSpace(current.ParentSessionKey)
	if parentKey == "" {
		parentKey = strings.TrimSpace(src.SessionKey)
	}
	return GetBTWQAOutput{
		Session:          current,
		ParentSessionKey: parentKey,
		Source:           src,
		Pairs:            pairs,
		MergeText:        formatBTWMergeText(src, pairs),
	}, nil
}

func extractBTWPairs(exchanges []session.Exchange) []BTWExchangePair {
	pairs := make([]BTWExchangePair, 0, len(exchanges)/2)
	for _, ex := range exchanges {
		role := strings.ToLower(strings.TrimSpace(ex.Role))
		switch {
		case role == "user":
			pairs = append(pairs, BTWExchangePair{
				UserSeq:   ex.Seq,
				Question:  strings.TrimSpace(ex.Content),
				Timestamp: ex.Timestamp,
			})
		case isAgentExchangeRole(role):
			if len(pairs) > 0 && pairs[len(pairs)-1].AgentSeq == 0 {
				pairs[len(pairs)-1].AgentSeq = ex.Seq
				pairs[len(pairs)-1].Answer = strings.TrimSpace(ex.Content)
			} else {
				pairs = append(pairs, BTWExchangePair{
					AgentSeq:  ex.Seq,
					Answer:    strings.TrimSpace(ex.Content),
					Timestamp: ex.Timestamp,
				})
			}
		}
	}
	return pairs
}

func formatBTWMergeText(src BTWSource, pairs []BTWExchangePair) string {
	if len(pairs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("以下是旁路提问（/btw）的问答记录，供主对话参考：\n")
	if quote := strings.TrimSpace(src.Anchor.Quote); quote != "" {
		b.WriteString("\n引用：\n> ")
		b.WriteString(strings.ReplaceAll(quote, "\n", "\n> "))
		b.WriteString("\n")
	}
	for i, pair := range pairs {
		if i > 0 {
			b.WriteString("\n")
		}
		if pair.Question != "" {
			b.WriteString("\nQ: ")
			b.WriteString(pair.Question)
		}
		if pair.Answer != "" {
			b.WriteString("\nA: ")
			b.WriteString(pair.Answer)
		}
	}
	return strings.TrimSpace(b.String())
}

func btwInitialRuntimeSettings(current *session.Session) (mode, effort, fastService string) {
	if current == nil || len(current.Exchanges) > 0 {
		return "", "", ""
	}
	src, ok := ParseBTWSource(current.Source)
	if !ok {
		return "", "", ""
	}
	return strings.TrimSpace(src.Mode), strings.TrimSpace(src.Effort), strings.TrimSpace(src.FastService)
}
