package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"mindfs/server/internal/agent"
	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/apperr"
	"mindfs/server/internal/session"
)

const (
	SessionSourceTypeBTW         = "btw"
	SessionSourceTypeBTWDetached = "btw_detached"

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
	parsed, ok := ParseAnyBTWSource(source)
	if !ok || strings.TrimSpace(parsed.Type) != SessionSourceTypeBTW {
		return BTWSource{}, false
	}
	return parsed, true
}

// ParseAnyBTWSource parses a /btw Source JSON for both active ("btw") and
// promoted ("btw_detached") sessions.
func ParseAnyBTWSource(source string) (BTWSource, bool) {
	trimmed := strings.TrimSpace(source)
	if trimmed == "" || !strings.HasPrefix(trimmed, "{") {
		return BTWSource{}, false
	}
	var parsed BTWSource
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return BTWSource{}, false
	}
	switch strings.TrimSpace(parsed.Type) {
	case SessionSourceTypeBTW, SessionSourceTypeBTWDetached:
		return parsed, true
	default:
		return BTWSource{}, false
	}
}

func IsBTWSession(s *session.Session) bool {
	if s == nil {
		return false
	}
	_, ok := ParseBTWSource(s.Source)
	return ok
}

// IsBTWOrDetachedSession reports whether s originated as a /btw fork (whether
// still attached or already promoted via DetachSession). Both skip external
// delta sync so parent history and parent subagents never backfill into them.
func IsBTWOrDetachedSession(s *session.Session) bool {
	if s == nil {
		return false
	}
	_, ok := ParseAnyBTWSource(s.Source)
	return ok
}

// BTWRuntimeRootPath returns the inherited worktree runtime root path stored
// in a /btw (or detached /btw) session's Source JSON, if any.
func BTWRuntimeRootPath(source string) string {
	parsed, ok := ParseAnyBTWSource(source)
	if !ok {
		return ""
	}
	return strings.TrimSpace(parsed.RuntimeRootPath)
}

func detachBTWSource(source string) (string, bool) {
	return session.RewriteBTWSourceToDetached(source)
}

func ParseSessionSourceType(source string) string {
	return session.ParseSourceType(source)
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
	parent, auxBySeq, err := manager.GetSnapshotWithAux(ctx, parentKey, 0)
	if err != nil {
		return CreateBTWSessionOutput{}, err
	}
	if parent.Type != session.TypeChat {
		return CreateBTWSessionOutput{}, errors.New("btw requires a chat session")
	}
	if parent.ClosedAt != nil {
		return CreateBTWSessionOutput{}, errors.New("btw requires an open chat session")
	}
	agentName, err := resolveBTWParentAgent(parent, auxBySeq, in.AnchorSeq)
	if err != nil {
		return CreateBTWSessionOutput{}, err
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
	target, agentTurnIndex, forkPoint, err := resolveBTWAnchorAndForkPoint(
		ctx,
		parent,
		auxBySeq,
		agentName,
		in.AnchorSeq,
		runtimeRoot,
		binding.AgentSessionID,
		importer,
		resolver,
	)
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
		SideQuestion:   true,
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
	out, err := manager.GetSnapshot(ctx, created.Key, 0)
	if err != nil {
		pool.Close(poolSessionKey)
		_ = manager.Delete(ctx, created.Key)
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

type btwAnchorCandidate struct {
	SubstantiveTurnIndex int
	NativeTurnIndex      int
	LatestExchange       session.Exchange
	Exchanges            []session.Exchange
	UserContent          string
	AgentContent         string
	SteerUserContents    []string
	NextUserContents     []string
}

type nativeCompletedTurn struct {
	TurnIndex    int
	UserContent  string
	UserContents []string
	AgentContent string
}

func resolveBTWParentAgent(parent *session.Session, auxBySeq map[int][]session.ExchangeAux, anchorSeq int) (string, error) {
	if parent == nil {
		return "", errors.New("session required")
	}
	if anchorSeq > 0 {
		found := false
		var target session.Exchange
		for _, ex := range parent.Exchanges {
			if ex.Seq == anchorSeq {
				target = ex
				found = true
				break
			}
		}
		if !found {
			return "", errors.New("message not found")
		}
		if !isAgentExchangeRole(target.Role) {
			return "", errors.New("fork target must be an agent message")
		}
		if agentName := strings.TrimSpace(target.Agent); agentName != "" {
			return agentName, nil
		}
	}
	for i := len(parent.Exchanges) - 1; i >= 0; i-- {
		ex := parent.Exchanges[i]
		if !isAgentExchangeRole(ex.Role) || !isSubstantiveAgentExchange(ex, auxBySeq) {
			continue
		}
		if agentName := strings.TrimSpace(ex.Agent); agentName != "" {
			return agentName, nil
		}
	}
	if agentName := strings.TrimSpace(session.InferAgentFromSession(parent)); agentName != "" {
		return agentName, nil
	}
	return "", ErrBTWNoCompletedTurn
}

func isSubstantiveAgentExchange(ex session.Exchange, auxBySeq map[int][]session.ExchangeAux) bool {
	if !isAgentExchangeRole(ex.Role) {
		return false
	}
	if strings.TrimSpace(ex.Content) != "" {
		return true
	}
	return len(auxBySeq[ex.Seq]) > 0
}

func collectSteerUserContents(auxBySeq map[int][]session.ExchangeAux, seq int) []string {
	items := auxBySeq[seq]
	if len(items) == 0 {
		return nil
	}
	var steers []string
	for _, aux := range items {
		if aux.SteerUser == nil {
			continue
		}
		if content := strings.TrimSpace(aux.SteerUser.Content); content != "" {
			steers = append(steers, content)
		}
	}
	return steers
}

// buildBTWAnchorCandidates extracts substantive agent turns for agentName from
// parent's exchanges, skipping empty/failed agent exchanges (no text and no
// persisted aux) and grouping consecutive agent exchanges with no intervening
// user message (such as out-of-turn background replies) into a single turn to
// mirror native importer turn boundaries.
func buildBTWAnchorCandidates(parent *session.Session, auxBySeq map[int][]session.ExchangeAux, agentName string) []btwAnchorCandidate {
	if parent == nil {
		return nil
	}
	agentName = strings.TrimSpace(agentName)
	candidates := make([]btwAnchorCandidate, 0)
	sawUserSinceLastAgent := true
	lastUserContent := ""
	for _, ex := range parent.Exchanges {
		role := strings.ToLower(strings.TrimSpace(ex.Role))
		if role == "user" {
			userText := strings.TrimSpace(ex.Content)
			if len(candidates) > 0 && userText != "" {
				last := &candidates[len(candidates)-1]
				last.NextUserContents = append(last.NextUserContents, userText)
			}
			sawUserSinceLastAgent = true
			lastUserContent = userText
			continue
		}
		if !isAgentExchangeRole(role) {
			continue
		}
		exAgent := strings.TrimSpace(ex.Agent)
		if agentName != "" && exAgent != "" && exAgent != agentName {
			continue
		}
		if !isSubstantiveAgentExchange(ex, auxBySeq) {
			continue
		}
		content := strings.TrimSpace(ex.Content)
		steerContents := collectSteerUserContents(auxBySeq, ex.Seq)
		if len(candidates) > 0 && !sawUserSinceLastAgent {
			last := &candidates[len(candidates)-1]
			last.LatestExchange = ex
			last.Exchanges = append(last.Exchanges, ex)
			if len(steerContents) > 0 {
				last.SteerUserContents = append(last.SteerUserContents, steerContents...)
			}
			if content != "" {
				if last.AgentContent == "" {
					last.AgentContent = content
				} else {
					last.AgentContent = strings.TrimSpace(last.AgentContent + "\n\n" + content)
				}
			}
			continue
		}
		candidates = append(candidates, btwAnchorCandidate{
			SubstantiveTurnIndex: len(candidates) + 1,
			LatestExchange:       ex,
			Exchanges:            []session.Exchange{ex},
			UserContent:          lastUserContent,
			AgentContent:         content,
			SteerUserContents:    steerContents,
		})
		sawUserSinceLastAgent = false
	}
	return candidates
}

type trailingEmptyAgentTurn struct {
	Exchange    session.Exchange
	UserContent string
}

// findTrailingEmptyAgentTurn locates a trailing empty agent exchange (no text
// and no persisted aux yet) after the last substantive candidate. During the
// narrow persistence window between AddExchangeForAgent and AddExchangeAux for
// a tool-only turn, native alignment can verify that this trailing exchange
// corresponds to a real completed native turn rather than a canceled turn.
func findTrailingEmptyAgentTurn(parent *session.Session, auxBySeq map[int][]session.ExchangeAux, agentName string, lastSubstantiveSeq int) *trailingEmptyAgentTurn {
	if parent == nil {
		return nil
	}
	agentName = strings.TrimSpace(agentName)
	var (
		lastUser string
		found    *trailingEmptyAgentTurn
	)
	for _, ex := range parent.Exchanges {
		role := strings.ToLower(strings.TrimSpace(ex.Role))
		if role == "user" {
			lastUser = strings.TrimSpace(ex.Content)
			found = nil
			continue
		}
		if ex.Seq <= lastSubstantiveSeq || !isAgentExchangeRole(role) {
			continue
		}
		exAgent := strings.TrimSpace(ex.Agent)
		if agentName != "" && exAgent != "" && exAgent != agentName {
			continue
		}
		if isSubstantiveAgentExchange(ex, auxBySeq) {
			found = nil
			continue
		}
		if lastUser != "" {
			exCopy := ex
			found = &trailingEmptyAgentTurn{
				Exchange:    exCopy,
				UserContent: lastUser,
			}
		}
	}
	return found
}

func nativeTurnMatchesExactUserText(native nativeCompletedTurn, userText string) bool {
	norm := normalizeBTWMatchText(userText)
	if norm == "" {
		return false
	}
	userCandidates := native.UserContents
	if len(userCandidates) == 0 && native.UserContent != "" {
		userCandidates = []string{native.UserContent}
	}
	for _, rawNatUser := range userCandidates {
		if normalizeBTWMatchText(rawNatUser) == norm {
			return true
		}
	}
	return false
}

func extractNativeCompletedTurns(exchanges []agenttypes.ImportedExchange) []nativeCompletedTurn {
	turns := make([]nativeCompletedTurn, 0)
	sawUserSinceLastAgent := true
	lastUserContent := ""
	var pendingUsers []string
	for _, ex := range exchanges {
		role := strings.ToLower(strings.TrimSpace(ex.Role))
		if role == "user" {
			sawUserSinceLastAgent = true
			text := strings.TrimSpace(ex.Content)
			lastUserContent = text
			if text != "" {
				pendingUsers = append(pendingUsers, text)
			}
			continue
		}
		if !isAgentExchangeRole(role) {
			continue
		}
		content := strings.TrimSpace(ex.Content)
		if content == "" && len(ex.Aux) == 0 {
			continue
		}
		if len(turns) > 0 && !sawUserSinceLastAgent {
			last := &turns[len(turns)-1]
			if content != "" {
				if last.AgentContent == "" {
					last.AgentContent = content
				} else {
					last.AgentContent = strings.TrimSpace(last.AgentContent + "\n\n" + content)
				}
			}
			continue
		}
		turns = append(turns, nativeCompletedTurn{
			TurnIndex:    len(turns) + 1,
			UserContent:  lastUserContent,
			UserContents: append([]string(nil), pendingUsers...),
			AgentContent: content,
		})
		pendingUsers = nil
		sawUserSinceLastAgent = false
	}
	return turns
}

func normalizeBTWMatchText(text string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
}

func btwCandidateMatchScore(cand btwAnchorCandidate, native nativeCompletedTurn) int {
	candAgent := normalizeBTWMatchText(cand.AgentContent)
	natAgent := normalizeBTWMatchText(native.AgentContent)
	candUser := normalizeBTWMatchText(cand.UserContent)

	agentScore := 0
	if candAgent != "" && natAgent != "" {
		if candAgent == natAgent {
			agentScore = 4
		} else if strings.Contains(natAgent, candAgent) || strings.Contains(candAgent, natAgent) {
			agentScore = 2
		}
	}
	userScore := 0
	if candUser != "" {
		userCandidates := native.UserContents
		if len(userCandidates) == 0 && native.UserContent != "" {
			userCandidates = []string{native.UserContent}
		}
		for _, rawNatUser := range userCandidates {
			natUser := normalizeBTWMatchText(rawNatUser)
			if natUser == "" {
				continue
			}
			if candUser == natUser {
				userScore = 3
				break
			}
			if strings.Contains(natUser, candUser) || strings.Contains(candUser, natUser) {
				if userScore < 1 {
					userScore = 1
				}
			}
		}
	}
	if agentScore > 0 {
		return agentScore + userScore
	}
	// Exact user prompt match remains valid even when agent text diverges (for
	// example Codex plan stripping, formatting changes, or edited history).
	if userScore >= 3 {
		return userScore
	}
	// Aux-only turns have empty text on one or both sides; allow partial user-text alignment.
	if (candAgent == "" || natAgent == "") && userScore > 0 {
		return userScore
	}
	return 0
}

func nativeTurnBelongsToCandidate(cand btwAnchorCandidate, native nativeCompletedTurn) bool {
	userCandidates := native.UserContents
	if len(userCandidates) == 0 && native.UserContent != "" {
		userCandidates = []string{native.UserContent}
	}
	for _, rawNatUser := range userCandidates {
		natUser := normalizeBTWMatchText(rawNatUser)
		if natUser == "" {
			continue
		}
		for _, steer := range cand.SteerUserContents {
			normSteer := normalizeBTWMatchText(steer)
			if normSteer != "" && (natUser == normSteer || strings.Contains(natUser, normSteer) || strings.Contains(normSteer, natUser)) {
				return true
			}
		}
	}
	candAgent := normalizeBTWMatchText(cand.AgentContent)
	natAgent := normalizeBTWMatchText(native.AgentContent)
	if candAgent != "" && natAgent != "" && (candAgent == natAgent || strings.Contains(candAgent, natAgent) || strings.Contains(natAgent, candAgent)) {
		return true
	}
	return false
}

func nativeTurnMatchesAnyUserText(native nativeCompletedTurn, userTexts []string) bool {
	userCandidates := native.UserContents
	if len(userCandidates) == 0 && native.UserContent != "" {
		userCandidates = []string{native.UserContent}
	}
	for _, rawNatUser := range userCandidates {
		natUser := normalizeBTWMatchText(rawNatUser)
		if natUser == "" {
			continue
		}
		for _, raw := range userTexts {
			norm := normalizeBTWMatchText(raw)
			if norm != "" && (natUser == norm || strings.Contains(natUser, norm) || strings.Contains(norm, natUser)) {
				return true
			}
		}
	}
	return false
}

// alignBTWCandidatesWithNativeTurns maps MindFS substantive turn candidates to
// 1-based native completed turn indices using suffix-preferred monotonic LCS
// alignment, then expands each candidate to the LAST native sub-turn in its
// span (so mid-turn steered turns that split into multiple native user turns
// fork AFTER the steer rather than before it). When zero content alignment
// exists (dp[0][0] == 0), candidates remain unmatched (NativeTurnIndex == 0)
// instead of guessing a prefix offset.
func alignBTWCandidatesWithNativeTurns(candidates []btwAnchorCandidate, nativeTurns []nativeCompletedTurn) {
	m := len(candidates)
	n := len(nativeTurns)
	if m == 0 || n == 0 {
		return
	}
	// dp[i][j] holds best score matching candidates[i:] against nativeTurns[j:].
	dp := make([][]int, m+1)
	for i := range dp {
		dp[i] = make([]int, n+1)
	}
	for i := m - 1; i >= 0; i-- {
		for j := n - 1; j >= 0; j-- {
			best := dp[i+1][j]
			if dp[i][j+1] > best {
				best = dp[i][j+1]
			}
			if score := btwCandidateMatchScore(candidates[i], nativeTurns[j]); score > 0 {
				if withMatch := score + dp[i+1][j+1]; withMatch > best {
					best = withMatch
				}
			}
			dp[i][j] = best
		}
	}
	if dp[0][0] == 0 {
		// Refuse to guess an arbitrary prefix offset when nothing aligns.
		return
	}

	matchedIdx := make([]int, m)
	for i := range matchedIdx {
		matchedIdx[i] = -1
	}
	// Suffix-preferred traceback: on equal optimal score, skip earlier native
	// turns (or earlier candidates) so matches prefer the latest turns.
	i, j := 0, 0
	for i < m && j < n {
		if dp[i][j] == dp[i][j+1] {
			j++
			continue
		}
		if dp[i][j] == dp[i+1][j] {
			i++
			continue
		}
		score := btwCandidateMatchScore(candidates[i], nativeTurns[j])
		if score > 0 && dp[i][j] == score+dp[i+1][j+1] {
			matchedIdx[i] = j
			i++
			j++
			continue
		}
		if dp[i+1][j] >= dp[i][j+1] {
			i++
		} else {
			j++
		}
	}

	// Expand each aligned candidate to the last native sub-turn in its span
	// before the next MindFS user turn (folding steered native sub-turns).
	for idx := 0; idx < m; idx++ {
		startJ := matchedIdx[idx]
		if startJ < 0 {
			continue
		}
		upperBound := n
		hasNextAligned := false
		for next := idx + 1; next < m; next++ {
			if matchedIdx[next] >= 0 {
				upperBound = matchedIdx[next]
				hasNextAligned = true
				break
			}
		}
		// Never swallow a subsequent MindFS user turn (e.g. a canceled/empty
		// turn recorded after this candidate).
		if len(candidates[idx].NextUserContents) > 0 {
			for k := startJ + 1; k < upperBound; k++ {
				if nativeTurnMatchesAnyUserText(nativeTurns[k], candidates[idx].NextUserContents) {
					upperBound = k
					break
				}
			}
		}

		endJ := startJ
		if hasNextAligned || upperBound < n {
			if upperBound-1 > endJ {
				endJ = upperBound - 1
			}
		} else {
			// Tail of the trajectory (no subsequent MindFS user turn bounds
			// this span): only fold trailing native sub-turns that demonstrably
			// belong to this candidate (matching persisted SteerUser aux or
			// candidate agent text). Never unconditionally swallow remaining
			// native turns, because a new turn could have started after the
			// MindFS snapshot was taken.
			for k := startJ + 1; k < upperBound; k++ {
				if nativeTurnBelongsToCandidate(candidates[idx], nativeTurns[k]) {
					endJ = k
				} else {
					break
				}
			}
		}
		candidates[idx].NativeTurnIndex = nativeTurns[endJ].TurnIndex
	}
}

func isForkPointTurnUnavailableError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, agenttypes.ErrForkPointTurnUnavailable) {
		return true
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrPermission) || apperr.IsPermission(err) {
		return false
	}
	lower := strings.ToLower(err.Error())
	for _, needle := range []string{
		"out of range",
		"still in progress",
		"no completed response",
		"no completed steps",
		"no user turns",
		"has no steps",
		"message uuid not found",
		"invalid turn index",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

func resolveBTWAnchorAndForkPoint(
	ctx context.Context,
	parent *session.Session,
	auxBySeq map[int][]session.ExchangeAux,
	agentName string,
	anchorSeq int,
	runtimeRoot string,
	agentSessionID string,
	importer agenttypes.ExternalSessionImporter,
	resolver agenttypes.ForkPointResolver,
) (session.Exchange, int, agenttypes.ResolveForkPointOutput, error) {
	return resolveAlignedForkPointWithSentinel(
		ctx,
		parent,
		auxBySeq,
		agentName,
		anchorSeq,
		runtimeRoot,
		agentSessionID,
		importer,
		resolver,
		ErrBTWNoCompletedTurn,
		"btw",
	)
}

func resolveAlignedForkPoint(
	ctx context.Context,
	parent *session.Session,
	auxBySeq map[int][]session.ExchangeAux,
	agentName string,
	anchorSeq int,
	runtimeRoot string,
	agentSessionID string,
	importer agenttypes.ExternalSessionImporter,
	resolver agenttypes.ForkPointResolver,
) (session.Exchange, int, agenttypes.ResolveForkPointOutput, error) {
	return resolveAlignedForkPointWithSentinel(
		ctx,
		parent,
		auxBySeq,
		agentName,
		anchorSeq,
		runtimeRoot,
		agentSessionID,
		importer,
		resolver,
		agenttypes.ErrForkPointTurnUnavailable,
		"fork",
	)
}

func resolveAlignedForkPointWithSentinel(
	ctx context.Context,
	parent *session.Session,
	auxBySeq map[int][]session.ExchangeAux,
	agentName string,
	anchorSeq int,
	runtimeRoot string,
	agentSessionID string,
	importer agenttypes.ExternalSessionImporter,
	resolver agenttypes.ForkPointResolver,
	unavailableSentinel error,
	logScope string,
) (session.Exchange, int, agenttypes.ResolveForkPointOutput, error) {
	if unavailableSentinel == nil {
		unavailableSentinel = agenttypes.ErrForkPointTurnUnavailable
	}
	candidates := buildBTWAnchorCandidates(parent, auxBySeq, agentName)
	lastSubstantiveSeq := 0
	if len(candidates) > 0 {
		lastSubstantiveSeq = candidates[len(candidates)-1].LatestExchange.Seq
	}
	tailEmpty := findTrailingEmptyAgentTurn(parent, auxBySeq, agentName, lastSubstantiveSeq)
	if len(candidates) == 0 && tailEmpty == nil {
		return session.Exchange{}, 0, agenttypes.ResolveForkPointOutput{}, unavailableSentinel
	}

	hasNativeAlignment := false
	if importer != nil {
		imported, err := importer.ImportExternalSession(ctx, agenttypes.ImportExternalSessionInput{
			RootPath:       runtimeRoot,
			Agent:          agentName,
			AgentSessionID: agentSessionID,
		})
		if err != nil {
			log.Printf("[session/%s] import_external.failed session=%s agent=%s agent_session=%s err=%v", logScope, parent.Key, agentName, agentSessionID, err)
			return session.Exchange{}, 0, agenttypes.ResolveForkPointOutput{}, fmt.Errorf("import external session for %s anchor: %w", logScope, err)
		}
		if len(imported.Exchanges) > 0 {
			nativeTurns := extractNativeCompletedTurns(imported.Exchanges)
			if len(nativeTurns) == 0 {
				return session.Exchange{}, 0, agenttypes.ResolveForkPointOutput{}, unavailableSentinel
			}
			alignBTWCandidatesWithNativeTurns(candidates, nativeTurns)
			hasNativeAlignment = true
			if tailEmpty != nil {
				minNativeTurn := 0
				for _, cand := range candidates {
					if cand.NativeTurnIndex > minNativeTurn {
						minNativeTurn = cand.NativeTurnIndex
					}
				}
				for _, nt := range nativeTurns {
					if nt.TurnIndex <= minNativeTurn {
						continue
					}
					if nativeTurnMatchesExactUserText(nt, tailEmpty.UserContent) {
						candidates = append(candidates, btwAnchorCandidate{
							SubstantiveTurnIndex: len(candidates) + 1,
							NativeTurnIndex:      nt.TurnIndex,
							LatestExchange:       tailEmpty.Exchange,
							Exchanges:            []session.Exchange{tailEmpty.Exchange},
							UserContent:          tailEmpty.UserContent,
						})
						break
					}
				}
			}
		}
	}
	if len(candidates) == 0 {
		return session.Exchange{}, 0, agenttypes.ResolveForkPointOutput{}, unavailableSentinel
	}

	if anchorSeq > 0 {
		for _, cand := range candidates {
			for _, ex := range cand.Exchanges {
				if ex.Seq != anchorSeq {
					continue
				}
				turnIdx := cand.SubstantiveTurnIndex
				if hasNativeAlignment {
					turnIdx = cand.NativeTurnIndex
				}
				if turnIdx <= 0 {
					return session.Exchange{}, 0, agenttypes.ResolveForkPointOutput{}, fmt.Errorf("anchor seq %d has no completed native turn: %w", anchorSeq, unavailableSentinel)
				}
				fp, err := resolver.ResolveForkPointByAgentTurnIndex(ctx, agenttypes.ResolveForkPointInput{
					RootPath:       runtimeRoot,
					AgentSessionID: agentSessionID,
					AgentTurnIndex: turnIdx,
				})
				if err != nil {
					if isForkPointTurnUnavailableError(err) {
						return session.Exchange{}, 0, agenttypes.ResolveForkPointOutput{}, fmt.Errorf("resolve fork point for anchor seq %d (turn %d): %v: %w", anchorSeq, turnIdx, err, unavailableSentinel)
					}
					return session.Exchange{}, 0, agenttypes.ResolveForkPointOutput{}, fmt.Errorf("resolve fork point for anchor seq %d (turn %d): %w", anchorSeq, turnIdx, err)
				}
				return ex, turnIdx, fp, nil
			}
		}
		return session.Exchange{}, 0, agenttypes.ResolveForkPointOutput{}, fmt.Errorf("anchor seq %d is not a completed agent turn: %w", anchorSeq, unavailableSentinel)
	}

	var lastUnavailableErr error
	for i := len(candidates) - 1; i >= 0; i-- {
		cand := candidates[i]
		turnIdx := cand.SubstantiveTurnIndex
		if hasNativeAlignment {
			turnIdx = cand.NativeTurnIndex
		}
		if turnIdx <= 0 {
			continue
		}
		fp, err := resolver.ResolveForkPointByAgentTurnIndex(ctx, agenttypes.ResolveForkPointInput{
			RootPath:       runtimeRoot,
			AgentSessionID: agentSessionID,
			AgentTurnIndex: turnIdx,
		})
		if err == nil {
			return cand.LatestExchange, turnIdx, fp, nil
		}
		if !isForkPointTurnUnavailableError(err) {
			return session.Exchange{}, 0, agenttypes.ResolveForkPointOutput{}, fmt.Errorf("resolve fork point (turn %d): %w", turnIdx, err)
		}
		lastUnavailableErr = err
	}
	if lastUnavailableErr != nil {
		return session.Exchange{}, 0, agenttypes.ResolveForkPointOutput{}, fmt.Errorf("no valid completed turn for fork: %v: %w", lastUnavailableErr, unavailableSentinel)
	}
	return session.Exchange{}, 0, agenttypes.ResolveForkPointOutput{}, unavailableSentinel
}

func resolveParentRuntimeRootPath(defaultRootPath string, parent *session.Session) string {
	if parent != nil {
		if btwRoot := BTWRuntimeRootPath(parent.Source); btwRoot != "" {
			return btwRoot
		}
		if parent.RelatedWorktree != nil {
			if strings.TrimSpace(parent.TaskID) != "" || strings.TrimSpace(parent.Source) == "worktree" {
				if wtPath := strings.TrimSpace(parent.RelatedWorktree.Path); wtPath != "" {
					return wtPath
				}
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
	current, err := manager.GetSnapshot(ctx, key, 0)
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
	src, ok := ParseAnyBTWSource(current.Source)
	if !ok {
		return "", "", ""
	}
	return strings.TrimSpace(src.Mode), strings.TrimSpace(src.Effort), strings.TrimSpace(src.FastService)
}
