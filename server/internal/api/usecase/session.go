package usecase

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"mindfs/server/internal/agent"
	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/commandexec"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

type ClientContext struct {
	CurrentRoot   string     `json:"current_root"`
	PluginCatalog string     `json:"plugin_catalog,omitempty"`
	Selection     *Selection `json:"selection,omitempty"`
}

type SelectionLineRange struct {
	StartLine int `json:"start_line"`
	EndLine   int `json:"end_line"`
}

type SelectionItem struct {
	FilePath   string               `json:"file_path"`
	StartLine  int                  `json:"start_line,omitempty"`
	EndLine    int                  `json:"end_line,omitempty"`
	LineRanges []SelectionLineRange `json:"line_ranges,omitempty"`
	Text       string               `json:"text,omitempty"`
}

type Selection struct {
	Items []SelectionItem `json:"items,omitempty"`
}

const maxExchangeSelectionTextRunes = 200

// ExchangeSelectionFrom converts the request selection into the shape that is
// persisted on the user exchange for transcript display. The selected text is
// capped because the transcript only shows a short preview and the full text
// is already included in the agent prompt.
func ExchangeSelectionFrom(sel *Selection) *session.ExchangeSelection {
	if sel == nil || len(sel.Items) == 0 {
		return nil
	}
	items := make([]session.ExchangeSelectionItem, 0, len(sel.Items))
	for _, raw := range sel.Items {
		item := session.ExchangeSelectionItem{
			FilePath:  strings.TrimSpace(raw.FilePath),
			StartLine: raw.StartLine,
			EndLine:   raw.EndLine,
		}
		for _, r := range raw.LineRanges {
			item.LineRanges = append(item.LineRanges, session.ExchangeSelectionRange{
				StartLine: r.StartLine,
				EndLine:   r.EndLine,
			})
		}
		if text := []rune(strings.TrimSpace(raw.Text)); len(text) > 0 {
			if len(text) > maxExchangeSelectionTextRunes {
				text = text[:maxExchangeSelectionTextRunes]
			}
			item.Text = string(text)
		}
		if item.FilePath == "" && item.StartLine <= 0 && item.EndLine <= 0 && len(item.LineRanges) == 0 && item.Text == "" {
			continue
		}
		items = append(items, item)
	}
	if len(items) == 0 {
		return nil
	}
	return &session.ExchangeSelection{Items: items}
}

type ListSessionsInput struct {
	RootID          string
	BeforeTime      time.Time
	AfterTime       time.Time
	Limit           int
	TopLevelOnly    bool
	IncludeChildren bool
}

type ListSessionsOutput struct {
	Sessions       []*session.Session
	PinnedSessions []*session.Session
	PinnedKeys     []string
	TotalCount     int
}

type ListMultiRootSessionsInput struct {
	LimitPerRoot int
}

type SessionRootGroup struct {
	RootID            string
	RootName          string
	LatestSessionTime time.Time
	Sessions          []*session.Session
	PinnedSessions    []*session.Session
	PinnedKeys        []string
	TotalCount        int
}

type ListMultiRootSessionsOutput struct {
	Groups []SessionRootGroup
}

type ListChildSessionsInput struct {
	RootID           string
	ParentSessionKey string
	BeforeTime       time.Time
	Limit            int
	SourceType       string
}

type SearchSessionsInput struct {
	RootID    string
	Query     string
	Limit     int
	MultiRoot bool
}

type SearchSessionsOutput struct {
	Items []SessionSearchHit
}

type SessionSearchHit struct {
	RootID           string                   `json:"root_id,omitempty"`
	Key              string                   `json:"key"`
	Type             string                   `json:"type"`
	ParentSessionKey string                   `json:"parent_session_key,omitempty"`
	ParentToolCallID string                   `json:"parent_tool_call_id,omitempty"`
	Source           string                   `json:"source,omitempty"`
	TaskID           string                   `json:"task_id,omitempty"`
	Agent            string                   `json:"agent,omitempty"`
	Model            string                   `json:"model,omitempty"`
	Shell            string                   `json:"shell,omitempty"`
	Name             string                   `json:"name"`
	RelatedWorktree  *session.RelatedWorktree `json:"related_worktree,omitempty"`
	CreatedAt        time.Time                `json:"created_at"`
	UpdatedAt        time.Time                `json:"updated_at"`
	ClosedAt         *time.Time               `json:"closed_at,omitempty"`
	MatchType        string                   `json:"match_type"`
	MatchScore       int                      `json:"match_score"`
	Seq              int                      `json:"seq"`
	Snippet          string                   `json:"snippet,omitempty"`
}

func (s *Service) ListSessions(ctx context.Context, in ListSessionsInput) (ListSessionsOutput, error) {
	if err := s.ensureRegistry(); err != nil {
		return ListSessionsOutput{}, err
	}
	manager, err := s.Registry.GetSessionManager(in.RootID)
	if err != nil {
		return ListSessionsOutput{}, err
	}
	items, err := manager.List(ctx, session.ListOptions{
		BeforeTime:   in.BeforeTime,
		AfterTime:    in.AfterTime,
		TopLevelOnly: in.TopLevelOnly,
		Limit:        in.Limit,
	})
	if err != nil {
		return ListSessionsOutput{}, err
	}
	totalCount, err := manager.Count(ctx, session.ListOptions{
		BeforeTime:   in.BeforeTime,
		AfterTime:    in.AfterTime,
		TopLevelOnly: in.TopLevelOnly,
	})
	if err != nil {
		return ListSessionsOutput{}, err
	}
	if in.IncludeChildren {
		items, err = appendChildSessions(ctx, manager, items)
		if err != nil {
			return ListSessionsOutput{}, err
		}
	}
	pinnedItems, err := manager.ListPinned(ctx, session.ListOptions{TopLevelOnly: in.TopLevelOnly})
	if err != nil {
		return ListSessionsOutput{}, err
	}
	pinnedKeys := pinnedSessionKeys(pinnedItems)
	allForShells := append(append([]*session.Session{}, items...), pinnedItems...)
	if err := fillCommandShells(ctx, manager, allForShells); err != nil {
		return ListSessionsOutput{}, err
	}
	return ListSessionsOutput{Sessions: items, PinnedSessions: pinnedItems, PinnedKeys: pinnedKeys, TotalCount: totalCount}, nil
}

func (s *Service) ListMultiRootSessions(ctx context.Context, in ListMultiRootSessionsInput) (ListMultiRootSessionsOutput, error) {
	if err := s.ensureRegistry(); err != nil {
		return ListMultiRootSessionsOutput{}, err
	}
	limit := in.LimitPerRoot
	if limit <= 0 {
		limit = 6
	}
	groups := make([]SessionRootGroup, 0)
	for _, root := range s.Registry.ListRoots() {
		manager, err := s.Registry.GetSessionManager(root.ID)
		if err != nil {
			return ListMultiRootSessionsOutput{}, err
		}
		totalCount, err := manager.Count(ctx, session.ListOptions{TopLevelOnly: true})
		if err != nil {
			return ListMultiRootSessionsOutput{}, err
		}
		if totalCount <= 0 {
			continue
		}
		items, err := manager.List(ctx, session.ListOptions{TopLevelOnly: true, Limit: limit})
		if err != nil {
			return ListMultiRootSessionsOutput{}, err
		}
		items, err = appendChildSessions(ctx, manager, items)
		if err != nil {
			return ListMultiRootSessionsOutput{}, err
		}
		pinnedItems, err := manager.ListPinned(ctx, session.ListOptions{TopLevelOnly: true})
		if err != nil {
			return ListMultiRootSessionsOutput{}, err
		}
		pinnedKeys := pinnedSessionKeys(pinnedItems)
		allForShells := append(append([]*session.Session{}, items...), pinnedItems...)
		if err := fillCommandShells(ctx, manager, allForShells); err != nil {
			return ListMultiRootSessionsOutput{}, err
		}
		latest := time.Time{}
		if len(items) > 0 && items[0] != nil {
			latest = items[0].UpdatedAt
		}
		groups = append(groups, SessionRootGroup{
			RootID:            root.ID,
			RootName:          root.Name,
			LatestSessionTime: latest,
			Sessions:          items,
			PinnedSessions:    pinnedItems,
			PinnedKeys:        pinnedKeys,
			TotalCount:        totalCount,
		})
	}
	sort.SliceStable(groups, func(i, j int) bool {
		return groups[i].LatestSessionTime.After(groups[j].LatestSessionTime)
	})
	return ListMultiRootSessionsOutput{Groups: groups}, nil
}

func pinnedSessionKeys(items []*session.Session) []string {
	keys := make([]string, 0, len(items))
	for _, item := range items {
		if item == nil || strings.TrimSpace(item.Key) == "" {
			continue
		}
		keys = append(keys, item.Key)
	}
	return keys
}

func (s *Service) ListChildSessions(ctx context.Context, in ListChildSessionsInput) (ListSessionsOutput, error) {
	if err := s.ensureRegistry(); err != nil {
		return ListSessionsOutput{}, err
	}
	parentKey := strings.TrimSpace(in.ParentSessionKey)
	if parentKey == "" {
		return ListSessionsOutput{}, errors.New("parent_session_key required")
	}
	manager, err := s.Registry.GetSessionManager(in.RootID)
	if err != nil {
		return ListSessionsOutput{}, err
	}
	items, err := manager.ListSnapshots(ctx, session.ListOptions{
		BeforeTime:       in.BeforeTime,
		ParentSessionKey: parentKey,
		SourceType:       strings.TrimSpace(in.SourceType),
		Limit:            in.Limit,
	})
	if err != nil {
		return ListSessionsOutput{}, err
	}
	if err := fillCommandShells(ctx, manager, items); err != nil {
		return ListSessionsOutput{}, err
	}
	return ListSessionsOutput{Sessions: items}, nil
}

func fillCommandShells(ctx context.Context, manager *session.Manager, items []*session.Session) error {
	for _, item := range items {
		if item == nil || item.Type != session.TypeCommand {
			continue
		}
		aux, err := manager.GetExchangeAux(ctx, item.Key, 0)
		if err != nil {
			return err
		}
		item.Shell = session.InferCommandShellFromAux(aux)
	}
	return nil
}

func appendChildSessions(ctx context.Context, manager *session.Manager, parents []*session.Session) ([]*session.Session, error) {
	if len(parents) == 0 {
		return parents, nil
	}
	out := make([]*session.Session, 0, len(parents))
	for _, parent := range parents {
		if parent == nil {
			continue
		}
		out = append(out, parent)
		children, err := manager.List(ctx, session.ListOptions{ParentSessionKey: parent.Key})
		if err != nil {
			return nil, err
		}
		out = append(out, children...)
	}
	return out, nil
}

func (s *Service) SearchSessions(ctx context.Context, in SearchSessionsInput) (SearchSessionsOutput, error) {
	if err := s.ensureRegistry(); err != nil {
		return SearchSessionsOutput{}, err
	}
	if in.MultiRoot {
		return s.searchMultiRootSessions(ctx, in)
	}
	manager, err := s.Registry.GetSessionManager(in.RootID)
	if err != nil {
		return SearchSessionsOutput{}, err
	}
	items, err := manager.Search(ctx, session.SearchOptions{
		Query: in.Query,
		Limit: in.Limit,
	})
	if err != nil {
		return SearchSessionsOutput{}, err
	}
	return SearchSessionsOutput{Items: mapSessionSearchHits(in.RootID, items)}, nil
}

func (s *Service) searchMultiRootSessions(ctx context.Context, in SearchSessionsInput) (SearchSessionsOutput, error) {
	limit := normalizeSessionSearchLimit(in.Limit)
	items := make([]SessionSearchHit, 0, limit)
	for _, root := range s.Registry.ListRoots() {
		manager, err := s.Registry.GetSessionManager(root.ID)
		if err != nil {
			return SearchSessionsOutput{}, err
		}
		hits, err := manager.Search(ctx, session.SearchOptions{
			Query: in.Query,
			Limit: limit,
		})
		if err != nil {
			return SearchSessionsOutput{}, err
		}
		items = append(items, mapSessionSearchHits(root.ID, hits)...)
	}
	sortSessionSearchHits(items)
	if len(items) > limit {
		items = items[:limit]
	}
	return SearchSessionsOutput{Items: items}, nil
}

func mapSessionSearchHits(rootID string, hits []session.SearchHit) []SessionSearchHit {
	out := make([]SessionSearchHit, 0, len(hits))
	for _, hit := range hits {
		out = append(out, SessionSearchHit{
			RootID:           strings.TrimSpace(rootID),
			Key:              hit.Key,
			Type:             hit.Type,
			ParentSessionKey: hit.ParentSessionKey,
			ParentToolCallID: hit.ParentToolCallID,
			Source:           hit.Source,
			TaskID:           hit.TaskID,
			Agent:            hit.Agent,
			Model:            hit.Model,
			Shell:            hit.Shell,
			Name:             hit.Name,
			RelatedWorktree:  hit.RelatedWorktree,
			CreatedAt:        hit.CreatedAt,
			UpdatedAt:        hit.UpdatedAt,
			ClosedAt:         hit.ClosedAt,
			MatchType:        hit.MatchType,
			MatchScore:       hit.MatchScore,
			Seq:              hit.Seq,
			Snippet:          hit.Snippet,
		})
	}
	return out
}

func normalizeSessionSearchLimit(limit int) int {
	switch {
	case limit <= 0:
		return 20
	case limit > 50:
		return 50
	default:
		return limit
	}
}

func sortSessionSearchHits(items []SessionSearchHit) {
	sort.SliceStable(items, func(i, j int) bool {
		left := items[i]
		right := items[j]
		if left.MatchType != right.MatchType {
			return sessionSearchMatchTypeRank(left.MatchType) < sessionSearchMatchTypeRank(right.MatchType)
		}
		if left.MatchScore != right.MatchScore {
			return left.MatchScore > right.MatchScore
		}
		if !left.UpdatedAt.Equal(right.UpdatedAt) {
			return left.UpdatedAt.After(right.UpdatedAt)
		}
		if left.RootID != right.RootID {
			return left.RootID < right.RootID
		}
		return left.Key < right.Key
	})
}

func sessionSearchMatchTypeRank(matchType string) int {
	switch strings.TrimSpace(matchType) {
	case "name":
		return 0
	case "user":
		return 1
	case "reply":
		return 2
	default:
		return 3
	}
}

type CreateSessionInput struct {
	RootID string
	Input  session.CreateInput
}

func (s *Service) CreateSession(ctx context.Context, in CreateSessionInput) (*session.Session, error) {
	if err := s.ensureRegistry(); err != nil {
		return nil, err
	}
	manager, err := s.Registry.GetSessionManager(in.RootID)
	if err != nil {
		return nil, err
	}
	return manager.Create(ctx, in.Input)
}

type ForkSessionInput struct {
	RootID      string
	Key         string
	Seq         int
	Independent bool
}

type ForkSessionOutput struct {
	Session *session.Session
}

func (s *Service) ForkSession(ctx context.Context, in ForkSessionInput) (ForkSessionOutput, error) {
	if err := s.ensureRegistry(); err != nil {
		return ForkSessionOutput{}, err
	}
	if strings.TrimSpace(in.Key) == "" {
		return ForkSessionOutput{}, errors.New("session key required")
	}
	if in.Seq <= 0 {
		return ForkSessionOutput{}, errors.New("seq required")
	}
	root, err := s.Registry.GetRoot(in.RootID)
	if err != nil {
		return ForkSessionOutput{}, err
	}
	manager, err := s.Registry.GetSessionManager(in.RootID)
	if err != nil {
		return ForkSessionOutput{}, err
	}
	current, auxBySeq, err := manager.GetSnapshotWithAux(ctx, in.Key, 0)
	if err != nil {
		return ForkSessionOutput{}, err
	}
	target, agentTurnIndex, err := resolveForkTarget(current, in.Seq)
	if err != nil {
		return ForkSessionOutput{}, err
	}
	agentName := strings.TrimSpace(target.Agent)
	if agentName == "" {
		agentName = strings.TrimSpace(session.InferAgentFromSession(current))
	}
	if agentName == "" {
		return ForkSessionOutput{}, errors.New("agent not found for fork target")
	}
	binding, err := manager.FindAgentBinding(ctx, current.Key, agentName)
	if err != nil {
		return ForkSessionOutput{}, err
	}
	if binding == nil || strings.TrimSpace(binding.AgentSessionID) == "" {
		return ForkSessionOutput{}, errors.New("agent session binding not found")
	}
	pool := s.Registry.GetAgentPool()
	if pool == nil {
		return ForkSessionOutput{}, errors.New("agent pool not configured")
	}
	isACP := isACPAgent(pool, agentName)
	var forkPoint agenttypes.ResolveForkPointOutput
	if !isACP {
		importer, err := s.resolveExternalSessionImporter(agentName)
		if err != nil {
			return ForkSessionOutput{}, err
		}
		resolver, ok := importer.(agenttypes.ForkPointResolver)
		if !ok {
			return ForkSessionOutput{}, errors.New("agent does not support fork point resolution")
		}
		runtimeRoot := resolveParentRuntimeRootPath(root.RootPath, current)
		_, resolvedTurnIndex, resolvedForkPoint, err := resolveAlignedForkPoint(
			ctx,
			current,
			auxBySeq,
			agentName,
			target.Seq,
			runtimeRoot,
			binding.AgentSessionID,
			importer,
			resolver,
		)
		if err != nil {
			return ForkSessionOutput{}, err
		}
		agentTurnIndex = resolvedTurnIndex
		forkPoint = resolvedForkPoint
	}
	sourceJSON, err := json.Marshal(map[string]any{
		"type":             "fork",
		"session_key":      current.Key,
		"seq":              target.Seq,
		"agent":            agentName,
		"agent_session_id": binding.AgentSessionID,
	})
	if err != nil {
		return ForkSessionOutput{}, err
	}
	parentKey := current.Key
	if in.Independent {
		parentKey = ""
	}
	created, err := manager.Create(ctx, session.CreateInput{
		Type:             session.TypeChat,
		ParentSessionKey: parentKey,
		Source:           string(sourceJSON),
		Agent:            agentName,
		Model:            resolveForkModel(current, target),
		Name:             buildForkSessionName(current, target.Seq),
		PlanMode:         current.PlanMode,
	})
	if err != nil {
		return ForkSessionOutput{}, err
	}
	copiedCount, err := copyForkHistory(ctx, manager, current, created, target.Seq, agentName)
	if err != nil {
		_ = manager.Delete(ctx, created.Key)
		return ForkSessionOutput{}, err
	}
	openCtx := pool.Context()
	if openCtx == nil {
		openCtx = ctx
	}
	agentCtxSeq := copiedCount
	if isACP {
		agentCtxSeq = 0
	}
	sess, err := pool.GetOrCreate(openCtx, agenttypes.OpenSessionInput{
		SessionKey:     agentPoolSessionKey(created.Key, agentName),
		AgentName:      agentName,
		Model:          resolveForkModel(current, target),
		Mode:           strings.TrimSpace(target.Mode),
		Effort:         strings.TrimSpace(target.Effort),
		FastService:    strings.TrimSpace(target.FastService),
		PlanMode:       current.PlanMode,
		RootPath:       root.RootPath,
		AgentSessionID: "",
		AgentCtxSeq:    agentCtxSeq,
		ForkPoint:      forkPoint,
	})
	if err != nil {
		_ = manager.Delete(ctx, created.Key)
		return ForkSessionOutput{}, err
	}
	agentSessionID := strings.TrimSpace(sess.SessionID())
	if agentSessionID == "" {
		_ = manager.Delete(ctx, created.Key)
		return ForkSessionOutput{}, errors.New("forked agent session id not found")
	}
	latest, err := manager.Get(ctx, created.Key, 0)
	if err != nil {
		_ = manager.Delete(ctx, created.Key)
		return ForkSessionOutput{}, err
	}
	if err := manager.UpdateAgentState(ctx, latest, agentName, agentCtxSeq, agentSessionID); err != nil {
		_ = manager.Delete(ctx, created.Key)
		return ForkSessionOutput{}, err
	}
	out, err := manager.Get(ctx, created.Key, 0)
	if err != nil {
		return ForkSessionOutput{}, err
	}
	log.Printf("[session/fork] done root=%s parent=%s child=%s agent=%s seq=%d turn=%d source_agent_session=%s fork_agent_session=%s", strings.TrimSpace(in.RootID), current.Key, out.Key, agentName, target.Seq, agentTurnIndex, binding.AgentSessionID, agentSessionID)
	return ForkSessionOutput{Session: out}, nil
}

func isACPAgent(pool *agent.Pool, agentName string) bool {
	if pool == nil {
		return false
	}
	def, ok := pool.Config().GetAgent(agentName)
	if !ok {
		return false
	}
	protocol := def.Protocol
	if protocol == "" {
		protocol = agent.DefaultProtocol(agentName)
	}
	return protocol == agent.ProtocolACP
}

func resolveForkTarget(current *session.Session, seq int) (session.Exchange, int, error) {
	if current == nil {
		return session.Exchange{}, 0, errors.New("session required")
	}
	var target session.Exchange
	found := false
	for _, exchange := range current.Exchanges {
		if exchange.Seq == seq {
			target = exchange
			found = true
			break
		}
	}
	if !found {
		return session.Exchange{}, 0, errors.New("message not found")
	}
	if !isAgentExchangeRole(target.Role) {
		return session.Exchange{}, 0, errors.New("fork target must be an agent message")
	}
	agentName := strings.TrimSpace(target.Agent)
	if agentName == "" {
		agentName = strings.TrimSpace(session.InferAgentFromSession(current))
	}
	turnIndex := 0
	for _, exchange := range current.Exchanges {
		if exchange.Seq > target.Seq {
			break
		}
		if !isAgentExchangeRole(exchange.Role) {
			continue
		}
		exchangeAgent := strings.TrimSpace(exchange.Agent)
		if agentName != "" && exchangeAgent != "" && exchangeAgent != agentName {
			continue
		}
		turnIndex++
	}
	if turnIndex <= 0 {
		return session.Exchange{}, 0, errors.New("agent turn not found")
	}
	return target, turnIndex, nil
}

func isAgentExchangeRole(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "agent", "assistant":
		return true
	default:
		return false
	}
}

func resolveForkModel(current *session.Session, target session.Exchange) string {
	if model := strings.TrimSpace(target.Model); model != "" {
		return model
	}
	if current == nil {
		return ""
	}
	return strings.TrimSpace(current.Model)
}

func buildForkSessionName(current *session.Session, seq int) string {
	base := "Fork"
	if current != nil && strings.TrimSpace(current.Name) != "" {
		base = strings.TrimSpace(current.Name)
	}
	if seq > 0 {
		name := fmt.Sprintf("%s#%d", base, seq)
		runes := []rune(name)
		if len(runes) > 80 {
			name = string(runes[:80])
		}
		return name
	}
	name := base
	runes := []rune(name)
	if len(runes) > 80 {
		name = string(runes[:80])
	}
	return name
}

func copyForkHistory(ctx context.Context, manager *session.Manager, from, to *session.Session, maxSeq int, fallbackAgent string) (int, error) {
	if manager == nil || from == nil || to == nil {
		return 0, errors.New("session required")
	}
	seqMap := make(map[int]int)
	copied := 0
	for _, exchange := range from.Exchanges {
		if exchange.Seq <= 0 || exchange.Seq > maxSeq {
			continue
		}
		agentName := strings.TrimSpace(exchange.Agent)
		if agentName == "" {
			agentName = strings.TrimSpace(fallbackAgent)
		}
		exchangeCtx := session.WithExchangeModelDisplayName(ctx, exchange.ModelDisplayName)
		exchangeCtx = session.WithExchangeTokenUsage(exchangeCtx, exchange.TokenUsage)
		exchangeCtx = session.WithExchangeSelection(exchangeCtx, exchange.Selection)
		if err := manager.AddExchangeForAgentAt(exchangeCtx, to, exchange.Role, exchange.Content, agentName, exchange.Mode, exchange.Effort, exchange.FastService, exchange.Timestamp); err != nil {
			return copied, err
		}
		copied++
		seqMap[exchange.Seq] = copied
	}
	auxBySeq, err := manager.GetExchangeAux(ctx, from.Key, 0)
	if err != nil {
		return copied, err
	}
	for oldSeq, items := range auxBySeq {
		newSeq := seqMap[oldSeq]
		if newSeq <= 0 {
			continue
		}
		for _, aux := range items {
			next := aux
			next.Seq = newSeq
			if err := manager.AddExchangeAux(ctx, to.Key, next); err != nil {
				return copied, err
			}
		}
	}
	return copied, nil
}

type GetSessionInput struct {
	RootID          string
	Key             string
	Seq             int
	HistoryRevision int
}

func (s *Service) GetSession(ctx context.Context, in GetSessionInput) (*session.Session, error) {
	if err := s.ensureRegistry(); err != nil {
		return nil, err
	}
	manager, err := s.Registry.GetSessionManager(in.RootID)
	if err != nil {
		return nil, err
	}
	current, err := manager.Get(ctx, in.Key, in.Seq)
	if err == nil && in.Seq > 0 && current.HistoryRevision != in.HistoryRevision {
		return manager.Get(ctx, in.Key, 0)
	}
	return current, err
}

type GetSessionExchangeAuxInput struct {
	RootID string
	Key    string
	Seq    int
}

type SessionLogPath struct {
	Path           string
	AgentSessionID string
}

func (s *Service) GetSessionLogPath(ctx context.Context, in GetSessionInput) (SessionLogPath, error) {
	if err := s.ensureRegistry(); err != nil {
		return SessionLogPath{}, err
	}
	manager, err := s.Registry.GetSessionManager(in.RootID)
	if err != nil {
		return SessionLogPath{}, err
	}
	current, err := manager.Get(ctx, in.Key, 0)
	if err != nil {
		return SessionLogPath{}, err
	}
	path := manager.ExchangeLogAbsolutePath(in.Key)
	if path == "" {
		return SessionLogPath{}, errors.New("session log path unavailable")
	}
	out := SessionLogPath{Path: path}
	agentName := strings.TrimSpace(session.InferAgentFromSession(current))
	if agentName != "" {
		binding, err := manager.FindAgentBinding(ctx, in.Key, agentName)
		if err != nil {
			// 静默降级为空 agent_session_id，但留日志便于排查接力包缺 ID 的反馈
			log.Printf("[session] FindAgentBinding failed for %s/%s: %v", in.RootID, in.Key, err)
		} else if binding != nil {
			out.AgentSessionID = strings.TrimSpace(binding.AgentSessionID)
		}
	}
	return out, nil
}

func (s *Service) GetSessionExchangeAux(ctx context.Context, in GetSessionExchangeAuxInput) (map[int][]session.ExchangeAux, error) {
	if err := s.ensureRegistry(); err != nil {
		return nil, err
	}
	manager, err := s.Registry.GetSessionManager(in.RootID)
	if err != nil {
		return nil, err
	}
	return manager.GetExchangeAux(ctx, in.Key, in.Seq)
}

type GetSessionToolCallInput struct {
	RootID string
	Key    string
	CallID string
}

func (s *Service) GetSessionToolCall(ctx context.Context, in GetSessionToolCallInput) (*agenttypes.ToolCall, error) {
	if err := s.ensureRegistry(); err != nil {
		return nil, err
	}
	manager, err := s.Registry.GetSessionManager(in.RootID)
	if err != nil {
		return nil, err
	}
	return manager.GetFullToolCall(ctx, in.Key, in.CallID)
}

type SearchSessionToolCallsInput struct {
	RootID        string
	Key           string
	Query         string
	CaseSensitive bool
	WholeWord     bool
	Regex         bool
}

func (s *Service) SearchSessionToolCalls(ctx context.Context, in SearchSessionToolCallsInput) ([]agenttypes.ToolCall, error) {
	if err := s.ensureRegistry(); err != nil {
		return nil, err
	}
	manager, err := s.Registry.GetSessionManager(in.RootID)
	if err != nil {
		return nil, err
	}
	return manager.SearchToolCallsWithOptions(ctx, in.Key, in.Query, session.ToolCallSearchOptions{
		CaseSensitive: in.CaseSensitive,
		WholeWord:     in.WholeWord,
		Regex:         in.Regex,
	})
}

type GetSessionContextWindowInput struct {
	RootID string
	Key    string
}

func (s *Service) GetSessionContextWindow(ctx context.Context, in GetSessionContextWindowInput) (agenttypes.ContextWindow, error) {
	if err := s.ensureRegistry(); err != nil {
		return agenttypes.ContextWindow{}, err
	}
	if strings.TrimSpace(in.Key) == "" {
		return agenttypes.ContextWindow{}, errors.New("session key required")
	}
	manager, err := s.Registry.GetSessionManager(in.RootID)
	if err != nil {
		return agenttypes.ContextWindow{}, err
	}
	current, err := manager.Get(ctx, in.Key, 0)
	if err != nil {
		return agenttypes.ContextWindow{}, err
	}
	pool := s.Registry.GetAgentPool()
	if pool == nil {
		return current.LastContextWindow, nil
	}
	agentName := strings.TrimSpace(session.InferAgentFromSession(current))
	if agentName == "" {
		agentName = ActiveTurnAgent(in.RootID, in.Key)
	}
	if agentName == "" {
		return current.LastContextWindow, nil
	}
	sess, ok := pool.Get(agentPoolSessionKey(in.Key, agentName))
	if !ok || sess == nil {
		return current.LastContextWindow, nil
	}
	contextWindow, err := sess.ContextWindow(ctx)
	if err != nil {
		return agenttypes.ContextWindow{}, err
	}
	if contextWindow.TotalTokens <= 0 || contextWindow.ModelContextWindow <= 0 {
		return current.LastContextWindow, nil
	}
	contextWindow = contextWindow.PreserveBreakdownFrom(current.LastContextWindow)
	if contextWindow.Breakdown != nil && current.LastContextWindow.Breakdown == nil {
		_ = manager.UpdateLastContextWindow(ctx, current, contextWindow)
	}
	return contextWindow, nil
}

type GetSessionRelatedFilesInput struct {
	RootID string
	Key    string
}

func (s *Service) GetSessionRelatedFiles(ctx context.Context, in GetSessionRelatedFilesInput) ([]session.RelatedFile, error) {
	if err := s.ensureRegistry(); err != nil {
		return nil, err
	}
	manager, err := s.Registry.GetSessionManager(in.RootID)
	if err != nil {
		return nil, err
	}
	current, err := manager.Get(ctx, in.Key, 0)
	if err != nil {
		return nil, err
	}
	return normalizeSessionRelatedFiles(ctx, manager.Root(), current.RelatedFiles), nil
}

func normalizeSessionRelatedFiles(ctx context.Context, root fs.RootInfo, files []session.RelatedFile) []session.RelatedFile {
	next := append([]session.RelatedFile(nil), files...)
	rootPath := strings.TrimSpace(root.RootPath)
	if rootPath == "" {
		return next
	}
	for i := range next {
		file := &next[i]
		if !strings.HasPrefix(filepath.ToSlash(strings.TrimSpace(file.Path)), ".worktree/task-") {
			continue
		}
		repoPath := strings.TrimSpace(file.RepoPath)
		if repoPath != "" && !sameManagedDirPath(repoPath, rootPath) {
			continue
		}
		resolvedRepoPath, resolvedPath, resolvedHead, ok := resolveTaskWorktreeRelatedFile(ctx, rootPath, file.Path)
		if !ok {
			continue
		}
		file.RootID = strings.TrimSpace(file.RootID)
		file.RepoKind = "git"
		file.RepoPath = resolvedRepoPath
		file.RepoName = filepath.Base(resolvedRepoPath)
		file.Path = resolvedPath
		if file.Head == "" {
			file.Head = resolvedHead
		}
	}
	return next
}

type RemoveSessionRelatedFileInput struct {
	RootID   string
	Key      string
	Path     string
	Head     string
	RepoPath string
	RepoKind string
}

func (s *Service) RemoveSessionRelatedFile(ctx context.Context, in RemoveSessionRelatedFileInput) error {
	if err := s.ensureRegistry(); err != nil {
		return err
	}
	manager, err := s.Registry.GetSessionManager(in.RootID)
	if err != nil {
		return err
	}
	if err := manager.RemoveRelatedFileAtHead(ctx, in.Key, in.Path, in.Head, in.RepoPath, in.RepoKind); err != nil {
		return err
	}
	root := manager.Root()
	if legacyPath, ok := legacyTaskWorktreeRelatedPath(root.RootPath, in.RepoPath, in.Path); ok {
		return manager.RemoveRelatedFileAtHead(ctx, in.Key, legacyPath, in.Head, root.RootPath, in.RepoKind)
	}
	return nil
}

func legacyTaskWorktreeRelatedPath(rootPath, repoPath, path string) (string, bool) {
	rootPath = strings.TrimSpace(rootPath)
	repoPath = strings.TrimSpace(repoPath)
	path = strings.TrimSpace(path)
	if rootPath == "" || repoPath == "" || path == "" || sameManagedDirPath(rootPath, repoPath) {
		return "", false
	}
	absPath := filepath.Clean(filepath.Join(repoPath, filepath.FromSlash(filepath.ToSlash(path))))
	rel, err := filepath.Rel(filepath.Clean(rootPath), absPath)
	if err != nil || rel == "." || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	rel = filepath.ToSlash(rel)
	if !strings.HasPrefix(rel, ".worktree/task-") {
		return "", false
	}
	return rel, true
}

type CloseSessionInput struct {
	RootID string
	Key    string
}

func (s *Service) CloseSession(ctx context.Context, in CloseSessionInput) (*session.Session, error) {
	if err := s.ensureRegistry(); err != nil {
		return nil, err
	}
	manager, err := s.Registry.GetSessionManager(in.RootID)
	if err != nil {
		return nil, err
	}
	closed, err := manager.Close(ctx, in.Key)
	if err != nil {
		return nil, err
	}
	if pool := s.Registry.GetAgentPool(); pool != nil && closed != nil {
		closedAgents := make(map[string]struct{}, len(closed.AgentCtxSeq)+1)
		for agentName := range closed.AgentCtxSeq {
			closedAgents[agentName] = struct{}{}
			pool.Close(agentPoolSessionKey(closed.Key, agentName))
		}
		if activeAgent := ActiveTurnAgent(in.RootID, closed.Key); activeAgent != "" {
			if _, ok := closedAgents[activeAgent]; !ok {
				pool.Close(agentPoolSessionKey(closed.Key, activeAgent))
			}
		}
	}
	s.Registry.ReleaseFileWatcher(in.RootID, in.Key)
	return closed, nil
}

type DeleteSessionInput struct {
	RootID       string
	Key          string
	KeepChildren bool
}

// DeleteSession removes a session (and, unless KeepChildren is set, its
// descendant sessions). It returns every deleted session key so callers can
// notify other connected clients.
func (s *Service) DeleteSession(ctx context.Context, in DeleteSessionInput) ([]string, error) {
	if err := s.ensureRegistry(); err != nil {
		return nil, err
	}
	root, err := s.Registry.GetRoot(in.RootID)
	if err != nil {
		return nil, err
	}
	manager, err := s.Registry.GetSessionManager(in.RootID)
	if err != nil {
		return nil, err
	}
	keys, err := deleteSessionCascadeKeys(ctx, manager, in.Key)
	if err != nil {
		return nil, err
	}
	if in.KeepChildren {
		keys = []string{strings.TrimSpace(in.Key)}
	}
	for _, key := range keys {
		deactivateOutOfTurnObserver(ctx, key)
		cancelActiveSessionTurn(in.RootID, key)
	}
	if cleaner, ok := s.Registry.(interface {
		DeleteSessionTaskGroups(context.Context, string, []string) ([]string, error)
	}); ok {
		executionKeys, err := cleaner.DeleteSessionTaskGroups(ctx, in.RootID, keys)
		if err != nil {
			return nil, err
		}
		metas, err := manager.ListMetas(ctx)
		if err != nil {
			return nil, err
		}
		existing := map[string]bool{}
		for _, meta := range metas {
			if meta != nil {
				existing[meta.Key] = true
			}
		}
		seen := map[string]bool{}
		for _, key := range keys {
			seen[key] = true
		}
		for _, key := range executionKeys {
			if in.KeepChildren {
				continue
			}
			if !existing[key] || seen[key] {
				continue
			}
			children, err := deleteSessionCascadeKeys(ctx, manager, key)
			if err != nil {
				return nil, err
			}
			for _, child := range children {
				if !seen[child] {
					keys = append(keys, child)
					seen[child] = true
				}
			}
		}
	}
	if in.KeepChildren {
		if err := manager.DetachChildren(ctx, in.Key); err != nil {
			return nil, err
		}
	}
	for _, key := range keys {
		cancelActiveSessionTurn(in.RootID, key)

		if err := manager.Delete(ctx, key); err != nil {
			return nil, err
		}
		if err := root.RemoveSessionFileMeta(key); err != nil {
			return nil, err
		}
		commandexec.CloseSession(in.RootID, key)
		s.Registry.ReleaseFileWatcher(in.RootID, key)
	}
	return keys, nil
}

func deleteSessionCascadeKeys(ctx context.Context, manager *session.Manager, key string) ([]string, error) {
	rootKey := strings.TrimSpace(key)
	if rootKey == "" {
		return nil, errors.New("session key required")
	}
	items, err := manager.ListMetas(ctx)
	if err != nil {
		return nil, err
	}
	childrenByParent := make(map[string][]string)
	exists := false
	for _, item := range items {
		if item == nil {
			continue
		}
		itemKey := strings.TrimSpace(item.Key)
		if itemKey == "" {
			continue
		}
		if itemKey == rootKey {
			exists = true
		}
		parentKey := strings.TrimSpace(item.ParentSessionKey)
		if parentKey != "" {
			childrenByParent[parentKey] = append(childrenByParent[parentKey], itemKey)
		}
	}
	if !exists {
		return nil, errors.New("session not found")
	}
	keys := make([]string, 0, 1)
	seen := make(map[string]bool)
	var visit func(string)
	visit = func(current string) {
		if seen[current] {
			return
		}
		seen[current] = true
		for _, childKey := range childrenByParent[current] {
			visit(childKey)
		}
		keys = append(keys, current)
	}
	visit(rootKey)
	return keys, nil
}

func cancelActiveSessionTurn(rootID, sessionKey string) {
	active := getActiveTurn(rootID, sessionKey)
	if active == nil {
		return
	}
	active.cancel()
	if activeSess := active.getSession(); activeSess != nil {
		if err := activeSess.CancelCurrentTurn(); err != nil {
			log.Printf("[session] turn.cancel.error root=%s session=%s err=%v", rootID, sessionKey, err)
		}
	}
}

type DetachSessionInput struct {
	RootID string
	Key    string
}

func (s *Service) DetachSession(ctx context.Context, in DetachSessionInput) (*session.Session, error) {
	if err := s.ensureRegistry(); err != nil {
		return nil, err
	}
	manager, err := s.Registry.GetSessionManager(in.RootID)
	if err != nil {
		return nil, err
	}
	current, err := manager.GetSnapshot(ctx, in.Key, 0)
	if err != nil {
		return nil, err
	}
	if IsBTWSession(current) {
		if SessionTurnActive(in.RootID, current.Key) {
			return nil, ErrBTWBusy
		}
		if detachedSource, ok := detachBTWSource(current.Source); ok {
			s.tryPromoteBTWSessionUpstream(ctx, manager, current)
			return manager.DetachWithSource(ctx, in.Key, detachedSource)
		}
	}
	return manager.Detach(ctx, in.Key)
}

func (s *Service) tryPromoteBTWSessionUpstream(ctx context.Context, manager *session.Manager, current *session.Session) {
	if s == nil || s.Registry == nil || manager == nil || current == nil {
		return
	}
	pool := s.Registry.GetAgentPool()
	if pool == nil {
		return
	}
	src, ok := ParseBTWSource(current.Source)
	if !ok {
		return
	}
	agentName := firstNonEmptyString(strings.TrimSpace(src.Agent), strings.TrimSpace(session.InferAgentFromSession(current)))
	if agentName == "" {
		return
	}
	poolSessionKey := agentPoolSessionKey(current.Key, agentName)
	rtSess, ok := pool.Get(poolSessionKey)
	if !ok || rtSess == nil {
		return
	}
	promoter, ok := rtSess.(agenttypes.SideQuestionPromoter)
	if !ok {
		return
	}
	promoteCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	newAgentSessionID, err := promoter.PromoteSideQuestion(promoteCtx)
	if err != nil {
		log.Printf("[session/btw] upstream promote skipped session=%s agent=%s err=%v", current.Key, agentName, err)
		return
	}
	newAgentSessionID = strings.TrimSpace(newAgentSessionID)
	if newAgentSessionID == "" || newAgentSessionID == strings.TrimSpace(rtSess.SessionID()) {
		return
	}
	latest, err := manager.Get(ctx, current.Key, 0)
	if err != nil {
		log.Printf("[session/btw] upstream promote reload failed session=%s agent=%s err=%v", current.Key, agentName, err)
		return
	}
	ctxSeq := 0
	if latest.AgentCtxSeq != nil {
		ctxSeq = latest.AgentCtxSeq[agentName]
	}
	if err := manager.UpdateAgentState(ctx, latest, agentName, ctxSeq, newAgentSessionID); err != nil {
		log.Printf("[session/btw] upstream promote rebind failed session=%s agent=%s err=%v", current.Key, agentName, err)
		return
	}
	pool.Close(poolSessionKey)
	log.Printf("[session/btw] upstream promoted session=%s agent=%s new_agent_session=%s", current.Key, agentName, newAgentSessionID)
}

type RenameSessionInput struct {
	RootID string
	Key    string
	Name   string
}

func (s *Service) RenameSession(ctx context.Context, in RenameSessionInput) (*session.Session, error) {
	if err := s.ensureRegistry(); err != nil {
		return nil, err
	}
	manager, err := s.Registry.GetSessionManager(in.RootID)
	if err != nil {
		return nil, err
	}
	return manager.Rename(ctx, in.Key, in.Name)
}

type PinSessionInput struct {
	RootID string
	Key    string
	Pinned bool
}

func (s *Service) PinSession(ctx context.Context, in PinSessionInput) (*session.Session, error) {
	if err := s.ensureRegistry(); err != nil {
		return nil, err
	}
	manager, err := s.Registry.GetSessionManager(in.RootID)
	if err != nil {
		return nil, err
	}
	return manager.SetPinned(ctx, in.Key, in.Pinned)
}

type BuildPromptInput struct {
	Session                       *session.Session
	Manager                       *session.Manager
	Agent                         string
	Message                       string
	ClientContext                 ClientContext
	AgentCtxSeq                   *int
	RuntimeRootAbs                string
	IsInitial                     bool
	IncludeReplyTipsInUserMessage bool
}

func (s *Service) BuildPrompt(in BuildPromptInput) string {
	clientCtx := in.ClientContext
	prompt := buildUserPrompt(in.Message, clientCtx)
	if in.IsInitial && in.Session != nil {
		if btwSource, ok := ParseBTWSource(in.Session.Source); ok {
			return prependSwitchHint(in, buildBTWInitialPrompt(btwSource, prompt))
		}
	}
	if strings.TrimSpace(clientCtx.PluginCatalog) != "" {
		pluginDir := ".mindfs/plugins"
		if in.Manager != nil && in.Manager.Root().EffectiveMetaLocation() == fs.MetaLocationHome {
			pluginDir = filepath.Join(in.Manager.Root().MetaDir(), "plugins")
		}
		prompt = buildPluginPrompt(clientCtx.PluginCatalog, in.Message, in.IsInitial, pluginDir)
	} else if in.IsInitial && in.IncludeReplyTipsInUserMessage {
		prompt = appendReplyTips(prompt)
	}
	if in.IsInitial && in.Manager != nil && in.Session != nil {
		prompt += fmt.Sprintf("\n\nMindFS context: root_id=%s session_key=%s", in.Manager.Root().ID, in.Session.Key)
		if in.Session.TaskID != "" {
			prompt += " task_id=" + in.Session.TaskID
		}
		prompt += ". Use MindFS task orchestration only when the user explicitly requests it or clearly expresses intent to use it. General requests to plan, split, or execute work, task complexity, and the presence of this context do not imply that intent. Only when that intent is clear, read mindfs -orchestration; create a task group with this parent session_key, then create ordinary template tasks in that group. Once orchestration is in use, do not write code in this main session: dispatch concrete requests to the relevant existing task session with -to-task; if that session's context is too large or the request is unrelated, create a new task or task group instead.\n"
	}
	return prependSwitchHint(in, prompt)
}

func prependSwitchHint(in BuildPromptInput, prompt string) string {
	if in.Session == nil || in.Manager == nil {
		return prompt
	}
	currentAgent := strings.TrimSpace(in.Agent)
	if currentAgent == "" {
		return prompt
	}
	total := contextLineCount(in.Session.Exchanges)
	last := 0
	if in.AgentCtxSeq != nil {
		last = *in.AgentCtxSeq
	} else {
		last = in.Session.AgentCtxSeq[currentAgent]
	}
	linesToRead := calculateSwitchReadLines(total, last)
	if linesToRead <= 0 {
		return prompt
	}
	logPath := switchReadHintPath(in.Manager, in.Session.Key, in.RuntimeRootAbs)
	readHint := buildSwitchReadHint(logPath, linesToRead)
	return readHint + prompt
}

type SendMessageInput struct {
	RootID                      string
	RuntimeRootPath             string
	Key                         string
	Agent                       string
	Model                       string
	Mode                        string
	Effort                      string
	FastService                 string
	PlanMode                    *bool
	Shell                       string
	TerminalCols                int
	Content                     string
	UserTimestamp               time.Time
	ClientCtx                   ClientContext
	OnStart                     func(MessageStart)
	OnUpdate                    func(agenttypes.Event)
	OnBackgroundTasks           func([]agenttypes.BackgroundTask)
	OnOutOfTurnStart            func(OutOfTurnStart)
	OnOutOfTurnUpdate           func(agenttypes.Event)
	OnOutOfTurnDone             func(error)
	OnOutOfTurnSilentDone       func()
	OnOutOfTurnSubSessionCreate func(*session.Session)
	OnOutOfTurnSubSessionUpdate func(sessionKey string, update agenttypes.Event)
	DeferOutOfTurnStart         bool
	OnSubSessionCreated          func(*session.Session)
	OnSubSessionUpdate           func(sessionKey string, update agenttypes.Event)
	OnAgentDefaultsChanged       func(agentName string)
	OnRuntimeCapabilitiesChanged func()
}

type MessageStart struct {
	Model           string
	Mode            string
	Effort          string
	FastService     string
	BaseExchangeSeq int
}

func applyMessageRuntimeDefaultsFromStatus(
	in *SendMessageInput,
	status agent.Status,
	statusOK bool,
) {
	if in == nil || strings.TrimSpace(in.Model) != "" {
		return
	}
	in.Model = ""
	in.Effort = strings.TrimSpace(in.Effort)
	in.FastService = strings.TrimSpace(in.FastService)
	if !statusOK {
		return
	}
	in.Model = strings.TrimSpace(status.DefaultModelID)
	if in.Model == "" {
		in.Model = strings.TrimSpace(status.CurrentModelID)
	}
	if in.Effort == "" {
		in.Effort = strings.TrimSpace(status.DefaultEffort)
	}
	if in.FastService == "" {
		in.FastService = strings.TrimSpace(status.DefaultFastService)
	}
}

func (s *Service) applyMessageRuntimeDefaults(in *SendMessageInput) {
	if in == nil || strings.TrimSpace(in.Model) != "" {
		return
	}
	if s == nil || s.Registry == nil || s.Registry.GetProber() == nil {
		applyMessageRuntimeDefaultsFromStatus(in, agent.Status{}, false)
		return
	}
	status, ok := s.Registry.GetProber().GetStatus(strings.TrimSpace(in.Agent))
	if ok {
		if prefs := s.Registry.GetPreferences(); prefs != nil {
			status = prefs.ApplyAgentDefaults([]agent.Status{status})[0]
		}
	}
	applyMessageRuntimeDefaultsFromStatus(in, status, ok)
}

func sendMessageUserTimestamp(in SendMessageInput, fallback time.Time) time.Time {
	if !in.UserTimestamp.IsZero() {
		return in.UserTimestamp.UTC()
	}
	if fallback.IsZero() {
		return time.Now().UTC()
	}
	return fallback.UTC()
}

type RunTransientSlashCommandInput struct {
	RootID      string
	Key         string
	Agent       string
	Model       string
	Mode        string
	Effort      string
	FastService string
	Command     string
	OnUpdate    func(agenttypes.Event)
}

type codexDeviceCodeLoginSession interface {
	LoginChatGPTDeviceCode(context.Context) error
}

var activeSubagentSubscriptions sync.Map

type AnswerQuestionInput struct {
	RootID     string
	SessionKey string
	Agent      string
	ToolUseID  string
	Answers    map[string]string
	OnStart    func(content string, start MessageStart)
	OnUpdate   func(agenttypes.Event)
}

// AnswerQuestionOutput reports follow-up work the transport must perform after
// an answer. Runtimes that cannot resolve the ask tool call in place (ACP)
// return a prepared user turn that has to go through the normal message
// pipeline so every client sees it stream.
type AnswerQuestionOutput struct {
	FollowUp *AskUserFollowUp
}

// AskUserFollowUp carries ask-user answers as the next user turn.
type AskUserFollowUp struct {
	Agent       string
	Model       string
	Mode        string
	Effort      string
	FastService string
	Content     string
}

type CancelSessionTurnInput struct {
	RootID string
	Key    string
}

const (
	switchContextTailLines   = 20
	sessionNameTimeout       = 30 * time.Second
	sessionNameMinMessageLen = 12
	sessionRecoveryAttempts  = 3
	sessionRecoveryDelay     = 30 * time.Second
)

type SuggestSessionNameInput struct {
	RootID       string
	SessionKey   string
	Agent        string
	Model        string
	FirstMessage string
}

var (
	sessionSendLocksMu    sync.Mutex
	sessionSendLocks      = make(map[string]*sync.Mutex)
	questionAnswerLocksMu sync.Mutex
	questionAnswerLocks   = make(map[string]*sync.Mutex)
	activeTurnsMu         sync.Mutex
	activeTurns           = make(map[string]*activeTurnState)
	activeTurnSeq         atomic.Uint64
)

type activeTurnState struct {
	id      uint64
	mu      sync.Mutex
	cancel  context.CancelFunc
	session agenttypes.Session
	agent   string
	onSteer func(session.SteerUserAux) (seq int, line int, ok bool)
}

func (a *activeTurnState) getSession() agenttypes.Session {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.session
}

func (a *activeTurnState) getAgent() string {
	if a == nil {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.agent
}

func (a *activeTurnState) hasOnSteer() bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.onSteer != nil
}

func (a *activeTurnState) recordSteer(steer session.SteerUserAux) (int, int, bool) {
	if a == nil {
		return 0, 0, false
	}
	a.mu.Lock()
	fn := a.onSteer
	a.mu.Unlock()
	if fn == nil {
		return 0, 0, false
	}
	return fn(steer)
}

func getSessionSendLock(sessionKey string) *sync.Mutex {
	sessionSendLocksMu.Lock()
	defer sessionSendLocksMu.Unlock()
	lock := sessionSendLocks[sessionKey]
	if lock == nil {
		lock = &sync.Mutex{}
		sessionSendLocks[sessionKey] = lock
	}
	return lock
}

func getQuestionAnswerLock(sessionKey string) *sync.Mutex {
	questionAnswerLocksMu.Lock()
	defer questionAnswerLocksMu.Unlock()
	lock := questionAnswerLocks[sessionKey]
	if lock == nil {
		lock = &sync.Mutex{}
		questionAnswerLocks[sessionKey] = lock
	}
	return lock
}

func activeTurnKey(rootID, sessionKey string) string {
	return rootID + "::" + sessionKey
}

// liveSubagentChildren tracks child sessions created or reattached by the live
// Claude subagent router. External transcript sync must not inject imported
// exchanges into these sessions while the live stream owns their prompt
// seeding and turn persistence; doing both duplicates user prompts and inserts
// exchanges mid-turn, which mis-numbers persisted aux tool cards.
var liveSubagentChildren sync.Map

func markLiveSubagentChild(sessionKey string) {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey != "" {
		liveSubagentChildren.Store(sessionKey, struct{}{})
	}
}

func isLiveSubagentChild(sessionKey string) bool {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return false
	}
	_, ok := liveSubagentChildren.Load(sessionKey)
	return ok
}

func registerActiveTurn(rootID, sessionKey string, cancel context.CancelFunc) {
	if strings.TrimSpace(rootID) == "" || strings.TrimSpace(sessionKey) == "" || cancel == nil {
		return
	}
	activeTurnsMu.Lock()
	activeTurns[activeTurnKey(rootID, sessionKey)] = &activeTurnState{
		id:     activeTurnSeq.Add(1),
		cancel: cancel,
	}
	activeTurnsMu.Unlock()
}

func setActiveTurnSession(rootID, sessionKey string, sess agenttypes.Session) {
	if strings.TrimSpace(rootID) == "" || strings.TrimSpace(sessionKey) == "" || sess == nil {
		return
	}
	activeTurnsMu.Lock()
	state := activeTurns[activeTurnKey(rootID, sessionKey)]
	activeTurnsMu.Unlock()
	if state != nil {
		state.mu.Lock()
		state.session = sess
		state.mu.Unlock()
	}
}

func setActiveTurnMeta(rootID, sessionKey, agentName string, onSteer func(session.SteerUserAux) (seq int, line int, ok bool)) {
	if strings.TrimSpace(rootID) == "" || strings.TrimSpace(sessionKey) == "" {
		return
	}
	activeTurnsMu.Lock()
	state := activeTurns[activeTurnKey(rootID, sessionKey)]
	activeTurnsMu.Unlock()
	if state != nil {
		state.mu.Lock()
		if trimmed := strings.TrimSpace(agentName); trimmed != "" {
			state.agent = trimmed
		}
		state.onSteer = onSteer
		state.mu.Unlock()
	}
}

func unregisterActiveTurn(rootID, sessionKey string) {
	if strings.TrimSpace(rootID) == "" || strings.TrimSpace(sessionKey) == "" {
		return
	}
	activeTurnsMu.Lock()
	delete(activeTurns, activeTurnKey(rootID, sessionKey))
	activeTurnsMu.Unlock()
}

func ActiveTurnAgent(rootID, sessionKey string) string {
	rootID = strings.TrimSpace(rootID)
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return ""
	}
	var active *activeTurnState
	if rootID != "" {
		active = getActiveTurn(rootID, sessionKey)
	} else {
		active = getActiveTurnBySessionKey(sessionKey)
	}
	return strings.TrimSpace(active.getAgent())
}

func getActiveTurn(rootID, sessionKey string) *activeTurnState {
	activeTurnsMu.Lock()
	defer activeTurnsMu.Unlock()
	return activeTurns[activeTurnKey(rootID, sessionKey)]
}

func getActiveTurnBySessionKey(sessionKey string) *activeTurnState {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return nil
	}
	suffix := "::" + sessionKey
	activeTurnsMu.Lock()
	defer activeTurnsMu.Unlock()
	for key, state := range activeTurns {
		if strings.HasSuffix(key, suffix) {
			return state
		}
	}
	return nil
}

// AgentPoolSessionKey returns the pool key that stores a session's agent runtime.
func AgentPoolSessionKey(sessionKey, agentName string) string {
	return agentPoolSessionKey(sessionKey, agentName)
}

func agentPoolSessionKey(sessionKey, agentName string) string {
	trimmedSessionKey := strings.TrimSpace(sessionKey)
	if trimmedSessionKey == "" {
		return ""
	}
	trimmedAgent := strings.TrimSpace(agentName)
	if trimmedAgent == "" {
		return trimmedSessionKey
	}
	return strings.ToLower(trimmedAgent) + "-" + trimmedSessionKey
}

func calculateSwitchReadLines(total, lastCtxSeq int) int {
	delta := total - lastCtxSeq
	if delta < 0 {
		return 0
	}
	if delta > switchContextTailLines {
		return switchContextTailLines
	}
	return delta
}

func switchReadHintPath(manager *session.Manager, sessionKey, runtimeRootAbs string) string {
	if manager == nil {
		return ""
	}
	logPath := manager.ExchangeLogPath(sessionKey)
	runtimeRootAbs = strings.TrimSpace(runtimeRootAbs)
	if logPath == "" || runtimeRootAbs == "" {
		return logPath
	}
	absLogPath := manager.ExchangeLogAbsolutePath(sessionKey)
	if strings.TrimSpace(absLogPath) == "" {
		return logPath
	}
	if manager.Root().EffectiveMetaLocation() == fs.MetaLocationHome {
		return filepath.ToSlash(absLogPath)
	}
	rel, err := filepath.Rel(runtimeRootAbs, absLogPath)
	if err != nil || strings.TrimSpace(rel) == "" {
		return logPath
	}
	return filepath.ToSlash(rel)
}

func buildSwitchReadHint(exchangeLogPath string, lines int) string {
	return "This session was migrated from elsewhere. Your context may lag behind this session;\n" +
		"Before replying, read the last " + strconv.Itoa(lines) + " lines from " + exchangeLogPath + " to recover context.\n" +
		"If you still need more context, decide and read older history yourself.\n" +
		"When continuing to read, keep each backward batch to about " + strconv.Itoa(switchContextTailLines) + " lines.\n\n" +
		"Execution order: read history first, then compose the final answer.\n" +
		"Note: do not send any natural-language response before finishing the required history reads. Start reading immediately via tools/commands.\n" +
		"Only if reading fails, output a brief error and stop.\n\n"
}

func sessionNameRunner(ctx context.Context, pool *agent.Pool, rootAbs string, in SuggestSessionNameInput) (string, error) {
	agentName := strings.TrimSpace(in.Agent)
	if agentName == "" || pool == nil {
		return "", nil
	}

	tmpRoot, err := agent.EnsureStableWorkDir("title-rename", agentName)
	if err != nil {
		return "", err
	}

	sessionKey := agentPoolSessionKey("name-"+in.SessionKey, agentName)
	sess, err := pool.GetOrCreate(ctx, agenttypes.OpenSessionInput{
		SessionKey: sessionKey,
		AgentName:  agentName,
		Model:      strings.TrimSpace(in.Model),
		RootPath:   tmpRoot,
	})
	if err != nil {
		return "", err
	}
	defer pool.Close(sessionKey)

	var response strings.Builder
	sess.OnUpdate(func(update agenttypes.Event) {
		if update.Type != agenttypes.EventTypeMessageChunk {
			return
		}
		chunk, ok := update.Data.(agenttypes.MessageChunk)
		if !ok {
			return
		}
		response.WriteString(chunk.Content)
	})

	if err := sess.SendMessage(ctx, buildSessionNamePrompt(normalizeSessionNameCandidate(in.FirstMessage))); err != nil {
		return "", err
	}
	return response.String(), nil
}

func (s *Service) SuggestSessionName(ctx context.Context, in SuggestSessionNameInput) (*session.Session, error) {
	if err := s.ensureRegistry(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.RootID) == "" || strings.TrimSpace(in.SessionKey) == "" {
		return nil, nil
	}
	agentName := strings.TrimSpace(in.Agent)
	model := strings.TrimSpace(in.Model)
	if prefs := s.Registry.GetPreferences(); prefs != nil {
		namingDefaults := prefs.SessionNamingDefaults()
		if namingDefaults.Disabled {
			return nil, nil
		}
		if strings.TrimSpace(namingDefaults.Agent) != "" {
			agentName = strings.TrimSpace(namingDefaults.Agent)
			model = strings.TrimSpace(namingDefaults.Model)
		}
	}
	if agentName == "" {
		return nil, nil
	}
	in.Agent = agentName
	in.Model = model
	message := normalizeSessionNameCandidate(in.FirstMessage)
	if sessionNameScore(message) < sessionNameMinMessageLen {
		return nil, nil
	}

	manager, err := s.Registry.GetSessionManager(in.RootID)
	if err != nil {
		return nil, err
	}
	current, err := manager.Get(ctx, in.SessionKey, 0)
	if err != nil {
		return nil, err
	}
	fallback := BuildFallbackSessionName(in.FirstMessage)
	if strings.TrimSpace(current.Name) != fallback {
		return nil, nil
	}

	pool := s.Registry.GetAgentPool()
	if pool == nil {
		return nil, nil
	}

	rootAbs, err := manager.Root().RootDir()
	if err != nil {
		return nil, err
	}
	nameCtx, cancel := context.WithTimeout(ctx, sessionNameTimeout)
	defer cancel()

	rawName, err := sessionNameRunner(nameCtx, pool, rootAbs, in)
	if err != nil {
		log.Printf("[session-name] suggest.error root=%s session=%s agent=%s model=%q err=%v", in.RootID, in.SessionKey, agentName, model, err)
		return nil, nil
	}

	name := normalizeSessionNameCandidate(rawName)
	if name == "" || name == fallback {
		return nil, nil
	}
	renamed, err := manager.Rename(ctx, in.SessionKey, name)
	if err != nil {
		log.Printf("[session-name] rename.error root=%s session=%s err=%v", in.RootID, in.SessionKey, err)
		return nil, err
	}
	log.Printf("[session-name] rename.done root=%s session=%s name=%q", in.RootID, in.SessionKey, renamed.Name)
	return renamed, nil
}

func BuildFallbackSessionName(message string) string {
	oneLine := strings.Join(strings.Fields(strings.TrimSpace(message)), " ")
	if oneLine == "" {
		return ""
	}
	const max = 60
	runes := []rune(oneLine)
	if len(runes) <= max {
		return oneLine
	}
	return string(runes[:max]) + "..."
}

func buildSessionNamePrompt(message string) string {
	return strings.TrimSpace(strings.Join([]string{
		"Generate a concise session title for the user's first message.",
		"Rules:",
		"- Reply with the title only.",
		"- Single line only.",
		"- No quotes.",
		"- No trailing punctuation.",
		"- Keep it under 18 Chinese characters or 8 English words.",
		"",
		"User message:",
		message,
	}, "\n"))
}

func normalizeSessionNameCandidate(raw string) string {
	cleaned := strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
	cleaned = strings.Trim(cleaned, "\"'`“”‘’")
	cleaned = strings.TrimSpace(cleaned)
	cleaned = strings.TrimRight(cleaned, ".,;:!?，。；：！？")
	return cleaned
}

func sessionNameScore(message string) int {
	score := 0
	tokenRun := 0

	flushTokenRun := func() {
		if tokenRun == 0 {
			return
		}
		score++
		tokenRun = 0
	}

	for _, r := range message {
		switch {
		case isSessionNameTokenRune(r):
			tokenRun++
		default:
			flushTokenRun()
			if unicode.IsSpace(r) || unicode.IsPunct(r) {
				continue
			}
			score++
		}
	}
	flushTokenRun()
	return score
}

func isSessionNameTokenRune(r rune) bool {
	if r > unicode.MaxASCII {
		return false
	}
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

func isCanceledTurnError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return true
	}
	value := strings.ToLower(strings.TrimSpace(err.Error()))
	return strings.Contains(value, "context canceled") ||
		strings.Contains(value, "context cancelled") ||
		strings.Contains(value, "turn canceled") ||
		strings.Contains(value, "turn cancelled") ||
		strings.Contains(value, "cancelled")
}

func isNonRecoverableAgentError(err error) bool {
	if err == nil {
		return false
	}
	value := strings.ToLower(strings.TrimSpace(err.Error()))
	if value == "" {
		return false
	}
	needles := []string{
		"429",
		"too many requests",
		"exceeded retry limit",
		"rate limit",
		"ratelimit",
		"usage limit",
		"usagelimitexceeded",
		"remote compaction failed",
		"compact_remote",
		"responsetoomanyfailedattempts",
	}
	for _, needle := range needles {
		if strings.Contains(value, needle) {
			return true
		}
	}
	return false
}

func cancelRuntimeAfterNonRecoverableError(sess agenttypes.Session, pool *agent.Pool, agentName string, cause error) {
	agentName = strings.TrimSpace(agentName)
	if sess != nil {
		if err := sess.CancelCurrentTurn(); err != nil {
			log.Printf("[session] turn.cancel_after_non_recoverable.error agent=%s cause=%v err=%v", agentName, cause, err)
		}
	}
	if pool != nil && agentName != "" {
		if _, ok := pool.KillAgentProcess(agentName, 0); ok {
			log.Printf("[session] runtime.kill_after_non_recoverable.done agent=%s cause=%v", agentName, cause)
			return
		}
	}
	if sess != nil {
		if err := sess.Close(); err != nil {
			log.Printf("[session] runtime.close_after_non_recoverable.error agent=%s cause=%v err=%v", agentName, cause, err)
		}
	}
}

func contextLineCount(exchanges []session.Exchange) int {
	return len(exchanges)
}

const replyTips = "[REPLY_TIPS]\n\n" +
	"- Prefer GitHub-flavored Markdown. Fenced `mermaid` diagrams, mathematical formulas, and Markdown images are supported.\n" +
	"- When a useful workspace image exists, embed it with `![alt](path)` and prefer a workspace-root-relative path.\n" +
	"- Never invent file paths or URLs. Use images or diagrams only when they materially improve the reply."

func appendReplyTips(prompt string) string {
	return strings.TrimSpace(prompt) + "\n\n" + replyTips
}

func formatSelectionLines(sel *SelectionItem) []string {
	if sel == nil {
		return nil
	}
	var lines []string
	if sel.FilePath != "" {
		lines = append(lines, "file: "+sel.FilePath)
	}
	if len(sel.LineRanges) > 0 {
		formatted := make([]string, 0, len(sel.LineRanges))
		for _, r := range sel.LineRanges {
			if r.StartLine <= 0 && r.EndLine <= 0 {
				continue
			}
			if r.StartLine == r.EndLine || r.EndLine <= 0 {
				formatted = append(formatted, strconv.Itoa(r.StartLine))
			} else {
				formatted = append(formatted, strconv.Itoa(r.StartLine)+"-"+strconv.Itoa(r.EndLine))
			}
		}
		if len(formatted) > 0 {
			lines = append(lines, "line ranges: "+strings.Join(formatted, ", "))
		}
	} else if sel.StartLine > 0 || sel.EndLine > 0 {
		lines = append(lines, "line range: "+strconv.Itoa(sel.StartLine)+"-"+strconv.Itoa(sel.EndLine))
	}
	if strings.TrimSpace(sel.Text) != "" {
		lines = append(lines, "selected text: "+sel.Text)
	}
	return lines
}

func buildUserPrompt(message string, clientCtx ClientContext) string {
	lines := []string{strings.TrimSpace(message)}
	if clientCtx.Selection != nil && len(clientCtx.Selection.Items) > 0 {
		blocks := make([][]string, 0, len(clientCtx.Selection.Items))
		for i := range clientCtx.Selection.Items {
			if block := formatSelectionLines(&clientCtx.Selection.Items[i]); len(block) > 0 {
				blocks = append(blocks, block)
			}
		}
		if len(blocks) > 0 {
			lines = append(lines, "[USER_SELECTION]")
			for i, block := range blocks {
				if i > 0 {
					lines = append(lines, "")
				}
				lines = append(lines, block...)
			}
		}
	}
	return strings.Join(lines, "\n")
}

func buildPluginPrompt(catalogPrompt, userMessage string, isInitial bool, pluginDir string) string {
	if isInitial {
		return buildPluginPromptInitial(catalogPrompt, userMessage, pluginDir)
	}
	return buildPluginPromptFollowup(userMessage, pluginDir)
}

func buildPluginPromptFollowup(userMessage, pluginDir string) string {
	systemPrompt := strings.TrimSpace(strings.Join([]string{
		"You are still in view-plugin development mode.",
		"Continue editing/refining the plugin under " + filepath.ToSlash(pluginDir) + "/.",
		"",
		"Follow these strict constraints:",
		"- If the user explicitly asks to generate/update plugin code, output JS code only (no markdown fences, no explanation text).",
		"- If the user asks analysis/design/review questions, answer normally and do not output plugin code unless requested.",
		"- Use CommonJS: module.exports = { name, match, fileLoadMode, theme, process(file) { return { data?, tree } }, viewContext?(file) { return string | object } }.",
		"- fileLoadMode must be \"incremental\" or \"full\".",
		"- theme is required with all keys: overlayBg, surfaceBg, surfaceBgElevated, text, textMuted, border, primary, primaryText, radius, shadow, focusRing, danger, warning, success.",
		"- Optional viewContext(file) returns concise current-view context for agent conversations when this plugin view is active.",
		"- viewContext should describe current view state, not duplicate large visible content; selected text is attached separately by the app.",
		"- Do not modify framework CSS/TS code.",
		"- Do not output global CSS overrides.",
		"- For dynamic interactions, use action \"navigate\" with params { path?, cursor?, query? }.",
	}, "\n"))

	return strings.Join([]string{
		"[SYSTEM_PROMPT]",
		systemPrompt,
		"",
		"[USER_PROMPT]",
		userMessage,
	}, "\n")
}

func buildPluginPromptInitial(catalogPrompt, userMessage, pluginDir string) string {
	systemPrompt := strings.TrimSpace(strings.Join([]string{
		"You are in view-plugin development mode.",
		"The user will describe requirements. Generate a view plugin and write it under " + filepath.ToSlash(pluginDir) + "/.",
		"",
		"## Plugin Spec",
		"- Use CommonJS: module.exports = { name, match, fileLoadMode, theme, process(file) { return { data?, tree } }, viewContext?(file) { return string | object } }",
		"- fileLoadMode: \"incremental\" | \"full\".",
		"- fileLoadMode controls how file content is loaded before process(file).",
		"- Use \"full\" for views that need global understanding of the file (chapter TOC, CSV table pagination/sort/filter, whole-document search).",
		"- Use \"incremental\" only for very large plain-text streaming/append-like views where byte-window loading is acceptable.",
		"- In \"full\" mode, plugin should treat input as whole-file content and should not rely on cursor.",
		"- If interaction is query-based pagination (page/pageSize), prefer \"full\" and update only query.",
		"- theme is required and must include all keys:",
		"  overlayBg, surfaceBg, surfaceBgElevated, text, textMuted, border,",
		"  primary, primaryText, radius, shadow, focusRing, danger, warning, success.",
		"- Do not modify framework CSS/TS code.",
		"- Do not output global CSS overrides.",
		"- Style customization must be done via theme tokens only.",
		"- file input: { name, path, content, ext, mime, size, truncated, next_cursor, query }",
		"- query comes from URL plugin params. Plugin reads file.query.<key> directly.",
		"- query is for business state only; do NOT store cursor in query.",
		"- Plugin must treat query as plain keys and must NOT depend on URL encoding details.",
		"- process must be a pure function (no external IO/state).",
		"- Optional viewContext(file) should also be pure. It may return a string or object with concise current-view context for agent conversations.",
		"- Use viewContext for state such as current page/chapter/filter/sort. Do not include large visible content; selected text is attached separately by the app.",
		"- event bindings must use top-level `on` field, not inside `props`.",
		"- filename should be lowercase kebab-case, e.g. txt-novel.js",
		"",
		"## Match Rule",
		"- ext: \".txt\" or \".csv,.tsv\"",
		"- path: \"novels/**/*.txt\"",
		"- mime: \"text/*\"",
		"- name: \"README*\"",
		"- any/all for OR/AND composition",
		"",
		"## Output Requirement",
		"- Use available file-write tool(s) to write plugin file to " + filepath.ToSlash(pluginDir) + "/<name>.js",
		"- tree must be valid UITree: root points to an existing element id",
		"- For dynamic interactions (pagination/sort/filter), use action: \"navigate\"",
		"- navigate params: { path?, cursor?, query? }",
		"- path: target file path (relative path under current root).",
		"- cursor: byte cursor used when re-reading the file.",
		"- query: plugin state map; after navigate, plugin reads it from file.query.",
		"- navigate usage examples:",
		"  - Change query only: { action: \"navigate\", params: { query: { page: 2 } } }",
		"  - Change cursor only: { action: \"navigate\", params: { cursor: 131072 } }",
		"  - Change both: { action: \"navigate\", params: { path: \"a.txt\", cursor: 0, query: { chapter: 1 } } }",
		"  - Incremental next chunk: read next cursor from file.next_cursor, then set navigate.params.cursor to that value.",
		"  - Example: { action: \"navigate\", params: { cursor: file.next_cursor } }",
		"- Plugin should always read current plugin state from file.query.",
		"- Return only JS plugin code. No markdown fences. No explanation text.",
		"",
		"## Responsive Breakpoints (required)",
		"- mobile: width < 768",
		"- tablet: 768 <= width < 1024",
		"- desktop: width >= 1024",
		"- Prefer single-column, tighter spacing, and larger touch targets on mobile",
		"- For wide tables/code blocks on mobile, provide horizontal scrolling or condensed fallback",
		"- Avoid fixed-width layouts that overflow small screens",
		"",
		"## Example Plugin (TXT Novel Reader)",
		"module.exports = {",
		"  name: \"TXT Novel Reader\",",
		"  match: { ext: \".txt\" },",
		"  fileLoadMode: \"full\",",
		"  theme: {",
		"    overlayBg: \"rgba(2,6,23,0.62)\",",
		"    surfaceBg: \"#f8fafc\",",
		"    surfaceBgElevated: \"#ffffff\",",
		"    text: \"#0f172a\",",
		"    textMuted: \"#475569\",",
		"    border: \"rgba(15,23,42,0.12)\",",
		"    primary: \"#2563eb\",",
		"    primaryText: \"#ffffff\",",
		"    radius: \"10px\",",
		"    shadow: \"0 16px 40px rgba(2,6,23,.22)\",",
		"    focusRing: \"rgba(37,99,235,.4)\",",
		"    danger: \"#dc2626\",",
		"    warning: \"#d97706\",",
		"    success: \"#16a34a\"",
		"  },",
		"  process(file) {",
		"    const content = typeof file.content === \"string\" ? file.content.replace(/\\r\\n?/g, \"\\n\") : \"\";",
		"    const query = file.query || {};",
		"    const lines = content.split(\"\\n\");",
		"    const chapterTitles = lines.filter((line) => /^\\s*第.+[章节回卷篇部]/.test(line.trim()));",
		"    const chapters = chapterTitles.length ? chapterTitles.map((title) => ({ title: title.trim(), text: content })) : [{ title: file.name ? String(file.name).replace(/\\.txt$/i, \"\") : \"正文\", text: content }];",
		"    const total = Math.max(1, chapters.length);",
		"    const chapterIdx = Math.min(Math.max(1, parseInt(query.chapter || \"1\", 10) || 1), total) - 1;",
		"    const current = chapters[chapterIdx] || { title: \"正文\", text: content };",
		"    const paragraphs = (current.text || \"\").split(\"\\n\").map(s => s.trim()).filter(Boolean).slice(0, 500);",
		"    const tocValue = String(query.toc || \"0\");",
		"    const showToc = tocValue !== \"0\";",
		"    const nextTocValue = String((parseInt(tocValue, 10) || 0) + 1);",
		"    return {",
		"      data: { ui: { tocOpen: showToc } },",
		"      tree: {",
		"        root: \"root\",",
		"        elements: {",
		"          root: { type: \"Stack\", props: { direction: \"vertical\", gap: \"sm\" }, children: [\"header\", \"nav-top\", \"content-card\", \"nav-bottom\", \"toc-dialog\"] },",
		"          header: { type: \"Stack\", props: { direction: \"horizontal\", gap: \"sm\", justify: \"between\", align: \"center\" }, children: [\"title\"] },",
		"          title: { type: \"Heading\", props: { text: current.title, level: \"h4\" }, children: [] },",
		"          \"nav-top\": { type: \"Stack\", props: { direction: \"horizontal\", gap: \"sm\", justify: \"between\" }, children: [\"prev-t\", \"toc-t\", \"next-t\"] },",
		"          \"nav-bottom\": { type: \"Stack\", props: { direction: \"horizontal\", gap: \"sm\", justify: \"between\" }, children: [\"prev-b\", \"toc-b\", \"next-b\"] },",
		"          \"prev-t\": { type: \"Button\", props: { label: \"上一章\", disabled: chapterIdx <= 0 }, on: { press: { action: \"navigate\", params: { query: { chapter: chapterIdx, toc: \"0\" } } } } },",
		"          \"toc-t\": { type: \"Button\", props: { label: \"目录\" }, on: { press: { action: \"navigate\", params: { query: { toc: nextTocValue } } } } },",
		"          \"next-t\": { type: \"Button\", props: { label: \"下一章\", disabled: chapterIdx >= total - 1 }, on: { press: { action: \"navigate\", params: { query: { chapter: chapterIdx + 2, toc: \"0\" } } } } },",
		"          \"prev-b\": { type: \"Button\", props: { label: \"上一章\", disabled: chapterIdx <= 0 }, on: { press: { action: \"navigate\", params: { query: { chapter: chapterIdx, toc: \"0\" } } } } },",
		"          \"toc-b\": { type: \"Button\", props: { label: \"目录\" }, on: { press: { action: \"navigate\", params: { query: { toc: nextTocValue } } } } },",
		"          \"next-b\": { type: \"Button\", props: { label: \"下一章\", disabled: chapterIdx >= total - 1 }, on: { press: { action: \"navigate\", params: { query: { chapter: chapterIdx + 2, toc: \"0\" } } } } },",
		"          \"content-card\": { type: \"Card\", props: { title: null, description: null, maxWidth: \"full\" }, children: [\"para-stack\"] },",
		"          \"para-stack\": { type: \"Stack\", props: { direction: \"vertical\", gap: \"sm\" }, children: paragraphs.map((_, i) => `p-${i}`) },",
		"          ...Object.fromEntries(paragraphs.map((line, i) => [`p-${i}`, { type: \"Text\", props: { text: line, variant: \"body\" }, children: [] }])),",
		"          \"toc-dialog\": { type: \"Dialog\", props: { title: \"章节目录\", openPath: \"/ui/tocOpen\" }, children: [\"toc-list\", \"toc-close\"] },",
		"          \"toc-list\": { type: \"Stack\", props: { direction: \"vertical\", gap: \"sm\" }, children: chapters.slice(0, 16).map((_, i) => `c-${i}`) },",
		"          ...Object.fromEntries(chapters.slice(0, 16).map((ch, i) => [`c-${i}`, { type: \"Button\", props: { label: `${i + 1}. ${ch.title}`, variant: i === chapterIdx ? \"primary\" : \"secondary\" }, on: { press: { action: \"navigate\", params: { query: { chapter: i + 1, toc: \"0\" } } } }, children: [] }])),",
		"          \"toc-close\": { type: \"Button\", props: { label: \"关闭\", variant: \"secondary\" }, on: { press: { action: \"navigate\", params: { query: { toc: \"0\" } } } }, children: [] }",
		"        }",
		"      }",
		"    };",
		"  },",
		"  viewContext(file) {",
		"    const query = file.query || {};",
		"    return `文件：${file.path || file.name}\\n当前章节：${query.chapter || \"1\"}`;",
		"  }",
		"};",
		"",
		"## Available Components Catalog",
		catalogPrompt,
	}, "\n"))

	return strings.Join([]string{
		"[SYSTEM_PROMPT]",
		systemPrompt,
		"",
		"[USER_PROMPT]",
		userMessage,
	}, "\n")
}

// latestTaskListSnapshot returns the most recent persisted task-list snapshot,
// used to seed a resumed agent session so its next snapshot is complete.
func latestTaskListSnapshot(ctx context.Context, manager *session.Manager, key string) *agenttypes.TaskListUpdate {
	if manager == nil || strings.TrimSpace(key) == "" {
		return nil
	}
	auxBySeq, err := manager.GetExchangeAux(ctx, key, 0)
	if err != nil {
		return nil
	}
	seqs := make([]int, 0, len(auxBySeq))
	for seq := range auxBySeq {
		seqs = append(seqs, seq)
	}
	sort.Ints(seqs)
	var latest *agenttypes.TaskListUpdate
	for _, seq := range seqs {
		for _, aux := range auxBySeq[seq] {
			if aux.Tasks == nil {
				continue
			}
			snapshot := agenttypes.TaskListUpdate{Items: append([]agenttypes.TaskItem(nil), aux.Tasks.Items...)}
			latest = &snapshot
		}
	}
	return latest
}

// answeredAskUserToolCallIDs returns call ids of ask_user tool calls already
// answered in persisted exchange aux. Resumed runtimes are seeded with them so
// agents that re-emit an old ask cannot resurrect its pending card over the
// completed state.
func answeredAskUserToolCallIDs(ctx context.Context, manager *session.Manager, key string) []string {
	if manager == nil || strings.TrimSpace(key) == "" {
		return nil
	}
	auxBySeq, err := manager.GetExchangeAux(ctx, key, 0)
	if err != nil {
		return nil
	}
	seen := make(map[string]struct{})
	ids := make([]string, 0)
	for _, items := range auxBySeq {
		for _, aux := range items {
			toolCall := aux.ToolCall
			if toolCall == nil || !isAnsweredAskUserToolCall(*toolCall) {
				continue
			}
			callID := strings.TrimSpace(toolCall.CallID)
			if callID == "" {
				continue
			}
			if _, ok := seen[callID]; ok {
				continue
			}
			seen[callID] = struct{}{}
			ids = append(ids, callID)
		}
	}
	sort.Strings(ids)
	return ids
}

func isAnsweredAskUserToolCall(toolCall agenttypes.ToolCall) bool {
	if toolCall.Kind != agenttypes.ToolKindAskUser {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(toolCall.Status)) {
	case "complete", "completed":
		return true
	default:
		return false
	}
}

func (s *Service) ensureAgentSession(
	ctx context.Context,
	pool *agent.Pool,
	manager *session.Manager,
	current *session.Session,
	agentName string,
	model string,
	mode string,
	effort string,
	fastService string,
	rootAbs string,
	developerInstructions string,
) (agenttypes.Session, *int, error) {
	poolSessionKey := agentPoolSessionKey(current.Key, agentName)
	nextModel := resolveRuntimeModel(current, nil, model)
	nextMode := resolveRuntimeMode(current, mode)
	nextEffort := resolveRuntimeEffort(agentName, current, effort)
	nextFastService := resolveRuntimeFastService(agentName, current, fastService)
	nextPlanMode := current != nil && current.PlanMode
	var binding *session.AgentBinding
	if manager != nil {
		var err error
		binding, err = manager.FindAgentBinding(ctx, current.Key, agentName)
		if err != nil {
			return nil, nil, err
		}
	}
	currentModel := ""
	currentMode := ""
	currentEffort := ""
	currentFastService := ""
	currentPlanMode := false
	if current != nil {
		currentModel = resolveSessionExchangeModel(current)
		if currentModel == "" {
			currentModel = strings.TrimSpace(current.Model)
		}
		currentMode = resolveSessionExchangeMode(current)
		currentEffort = session.InferEffortFromSession(current)
		currentFastService = inferFastServiceFromSession(current)
		if btwMode, btwEffort, btwFast := btwInitialRuntimeSettings(current); btwMode != "" || btwEffort != "" || btwFast != "" {
			if currentMode == "" {
				currentMode = btwMode
			}
			if currentEffort == "" {
				currentEffort = btwEffort
			}
			if currentFastService == "" {
				currentFastService = btwFast
			}
		}
		currentPlanMode = current.PlanMode
	}
	if existing, ok := pool.Get(poolSessionKey); ok {
		if !shouldReopenSessionForSetting(pool, agentName, currentEffort, nextEffort) &&
			currentFastService == nextFastService {
			if current != nil && currentModel != nextModel {
				log.Printf("[session/model] switch.detected session=%s agent=%s from=%q to=%q action=set_runtime_model", current.Key, agentName, currentModel, nextModel)
				if err := existing.SetModel(ctx, nextModel); err != nil {
					if prober := s.Registry.GetProber(); prober != nil {
						prober.ReportRuntimeFailure(agentName, err)
					}
					log.Printf("[session/model] switch.error session=%s agent=%s model=%q pool_session=%s err=%v", current.Key, agentName, nextModel, poolSessionKey, err)
					return nil, nil, err
				}
				log.Printf("[session/model] switch.done session=%s agent=%s model=%q pool_session=%s", current.Key, agentName, nextModel, poolSessionKey)
			}
			if current != nil && currentMode != nextMode {
				log.Printf("[session/mode] switch.detected session=%s agent=%s from=%q to=%q action=set_runtime_mode", current.Key, agentName, currentMode, nextMode)
				if err := existing.SetMode(ctx, nextMode); err != nil {
					if prober := s.Registry.GetProber(); prober != nil {
						prober.ReportRuntimeFailure(agentName, err)
					}
					log.Printf("[session/mode] switch.error session=%s agent=%s mode=%q pool_session=%s err=%v", current.Key, agentName, nextMode, poolSessionKey, err)
					return nil, nil, err
				}
				log.Printf("[session/mode] switch.done session=%s agent=%s mode=%q pool_session=%s", current.Key, agentName, nextMode, poolSessionKey)
			}
			if current != nil && currentEffort != nextEffort && nextEffort != "" {
				if effortSetter, ok := existing.(agenttypes.EffortSetter); ok {
					log.Printf("[session/effort] switch.detected session=%s agent=%s from=%q to=%q action=set_runtime_effort", current.Key, agentName, currentEffort, nextEffort)
					if err := effortSetter.SetEffort(ctx, nextEffort); err != nil {
						if prober := s.Registry.GetProber(); prober != nil {
							prober.ReportRuntimeFailure(agentName, err)
						}
						log.Printf("[session/effort] switch.error session=%s agent=%s effort=%q pool_session=%s err=%v", current.Key, agentName, nextEffort, poolSessionKey, err)
						return nil, nil, err
					}
					log.Printf("[session/effort] switch.done session=%s agent=%s effort=%q pool_session=%s", current.Key, agentName, nextEffort, poolSessionKey)
				}
			}
			if current != nil && currentPlanMode != nextPlanMode {
				log.Printf("[session/plan] switch.detected session=%s agent=%s from=%t to=%t action=set_plan_mode", current.Key, agentName, currentPlanMode, nextPlanMode)
				if err := existing.SetPlanMode(ctx, nextPlanMode); err != nil {
					if prober := s.Registry.GetProber(); prober != nil {
						prober.ReportRuntimeFailure(agentName, err)
					}
					log.Printf("[session/plan] switch.error session=%s agent=%s plan_mode=%t pool_session=%s err=%v", current.Key, agentName, nextPlanMode, poolSessionKey, err)
					return nil, nil, err
				}
				log.Printf("[session/plan] switch.done session=%s agent=%s plan_mode=%t pool_session=%s", current.Key, agentName, nextPlanMode, poolSessionKey)
			}
			var currentSeq *int
			if current != nil {
				last := current.AgentCtxSeq[agentName]
				currentSeq = &last
			}
			return existing, currentSeq, nil
		}
		log.Printf("[session/settings] reopen.detected session=%s agent=%s effort_from=%q effort_to=%q fast_service_from=%q fast_service_to=%q action=resume_runtime_session", current.Key, agentName, currentEffort, nextEffort, currentFastService, nextFastService)
		pool.Close(poolSessionKey)
	}

	openCtx := pool.Context()
	if openCtx == nil {
		openCtx = ctx
	}

	var initialTaskList *agenttypes.TaskListUpdate
	if manager != nil && current != nil && len(current.Exchanges) > 0 {
		initialTaskList = latestTaskListSnapshot(ctx, manager, current.Key)
	}
	var initialAnsweredAskIDs []string
	if manager != nil && current != nil {
		initialAnsweredAskIDs = answeredAskUserToolCallIDs(ctx, manager, current.Key)
	}

	openInput := agenttypes.OpenSessionInput{
		SessionKey:            poolSessionKey,
		AgentName:             agentName,
		Model:                 nextModel,
		Mode:                  nextMode,
		Effort:                nextEffort,
		FastService:           nextFastService,
		PlanMode:              nextPlanMode,
		RootPath:              rootAbs,
		DeveloperInstructions: developerInstructions,
		InitialTaskList:       initialTaskList,
		InitialAnsweredAskIDs: initialAnsweredAskIDs,
		AgentSessionID: strings.TrimSpace(func() string {
			if binding == nil {
				return ""
			}
			return binding.AgentSessionID
		}()),
		AgentCtxSeq: func() int {
			if binding == nil {
				return 0
			}
			return binding.AgentCtxSeq
		}(),
	}
	if openInput.AgentSessionID != "" {
		log.Printf("[session/model] open session=%s agent=%s model=%q mode=%q effort=%q fast_service=%q pool_session=%s action=resume_runtime_session agent_session_id=%s agent_ctx_seq=%d", current.Key, agentName, nextModel, nextMode, nextEffort, nextFastService, poolSessionKey, openInput.AgentSessionID, openInput.AgentCtxSeq)
	} else {
		log.Printf("[session/model] open session=%s agent=%s model=%q mode=%q effort=%q fast_service=%q pool_session=%s action=open_new_runtime_session", current.Key, agentName, nextModel, nextMode, nextEffort, nextFastService, poolSessionKey)
	}
	sess, err := pool.GetOrCreate(openCtx, openInput)
	var ctxSeqOverride *int
	if err != nil {
		if openInput.AgentSessionID != "" {
			log.Printf("[session/model] resume.error session=%s agent=%s model=%q mode=%q effort=%q fast_service=%q pool_session=%s agent_session_id=%s err=%v fallback=open_new_runtime_session", current.Key, agentName, nextModel, nextMode, nextEffort, nextFastService, poolSessionKey, openInput.AgentSessionID, err)
			openInput.AgentSessionID = ""
			openInput.AgentCtxSeq = 0
			sess, err = pool.GetOrCreate(openCtx, openInput)
			if err == nil {
				zero := 0
				ctxSeqOverride = &zero
			}
		}
	}
	if err != nil {
		if prober := s.Registry.GetProber(); prober != nil {
			prober.ReportRuntimeFailure(agentName, err)
		}
		log.Printf("[session/model] open.error session=%s agent=%s model=%q mode=%q effort=%q fast_service=%q pool_session=%s err=%v", current.Key, agentName, nextModel, nextMode, nextEffort, nextFastService, poolSessionKey, err)
		return nil, nil, err
	}
	if ctxSeqOverride == nil && binding != nil && openInput.AgentSessionID != "" {
		last := binding.AgentCtxSeq
		ctxSeqOverride = &last
	}
	log.Printf("[session/model] open.done session=%s agent=%s model=%q mode=%q effort=%q fast_service=%q pool_session=%s", current.Key, agentName, nextModel, nextMode, nextEffort, nextFastService, poolSessionKey)
	return sess, ctxSeqOverride, nil
}

func shouldReopenSessionForSetting(pool *agent.Pool, agentName, currentValue, nextValue string) bool {
	currentValue = strings.TrimSpace(currentValue)
	nextValue = strings.TrimSpace(nextValue)
	if currentValue == nextValue {
		return false
	}
	if pool == nil {
		return false
	}
	def, ok := pool.Config().GetAgent(agentName)
	if !ok {
		return false
	}
	protocol := def.Protocol
	if protocol == "" {
		protocol = agent.DefaultProtocol(agentName)
	}
	return protocol == agent.ProtocolCodexSDK || protocol == agent.ProtocolClaudeSDK
}

func resolveRuntimeModel(current *session.Session, runtime agenttypes.Session, requested string) string {
	if model := strings.TrimSpace(requested); model != "" {
		return model
	}
	if runtime != nil {
		if model := strings.TrimSpace(runtime.CurrentModel()); model != "" {
			return model
		}
	}
	if model := resolveSessionExchangeModel(current); model != "" {
		return model
	}
	if current == nil {
		return ""
	}
	return strings.TrimSpace(current.Model)
}

func (s *Service) resolveExchangeModelDisplayName(agentName, model string) string {
	agentName = strings.TrimSpace(agentName)
	model = strings.TrimSpace(model)
	if agentName != "claude" || model == "" || s == nil || s.Registry == nil {
		return ""
	}
	prober := s.Registry.GetProber()
	if prober == nil {
		return ""
	}
	status, ok := prober.GetStatus(agentName)
	if !ok {
		return ""
	}
	for _, item := range status.Models {
		if strings.TrimSpace(item.ID) == model {
			return strings.TrimSpace(item.Name)
		}
	}
	return ""
}

func resolveRuntimeEffort(_ string, current *session.Session, requested string) string {
	if effort := strings.TrimSpace(requested); effort != "" {
		return effort
	}
	if effort := session.InferEffortFromSession(current); effort != "" {
		return effort
	}
	if _, btwEffort, _ := btwInitialRuntimeSettings(current); btwEffort != "" {
		return btwEffort
	}
	return ""
}

func resolveRuntimeFastService(agentName string, current *session.Session, requested string) string {
	if strings.TrimSpace(agentName) != "codex" {
		return ""
	}
	if value := strings.TrimSpace(requested); value != "" {
		return value
	}
	if value := inferFastServiceFromSession(current); value != "" {
		return value
	}
	if _, _, btwFast := btwInitialRuntimeSettings(current); btwFast != "" {
		return btwFast
	}
	return ""
}

func inferFastServiceFromSession(current *session.Session) string {
	return session.InferFastServiceFromSession(current)
}

func resolveRuntimeMode(current *session.Session, requested string) string {
	if mode := strings.TrimSpace(requested); mode != "" {
		return mode
	}
	if mode := resolveSessionExchangeMode(current); mode != "" {
		return mode
	}
	if btwMode, _, _ := btwInitialRuntimeSettings(current); btwMode != "" {
		return btwMode
	}
	return ""
}

func resolveSessionExchangeModel(current *session.Session) string {
	if current == nil || len(current.Exchanges) == 0 {
		return ""
	}
	for i := len(current.Exchanges) - 1; i >= 0; i-- {
		model := strings.TrimSpace(current.Exchanges[i].Model)
		if model != "" {
			return model
		}
	}
	return ""
}

func resolveSessionExchangeMode(current *session.Session) string {
	if current == nil || len(current.Exchanges) == 0 {
		return ""
	}
	for i := len(current.Exchanges) - 1; i >= 0; i-- {
		mode := strings.TrimSpace(current.Exchanges[i].Mode)
		if mode != "" {
			return mode
		}
	}
	return ""
}

func (s *Service) SendMessage(ctx context.Context, in SendMessageInput) error {
	if err := s.ensureRegistry(); err != nil {
		return err
	}
	userTimestamp := sendMessageUserTimestamp(in, time.Now().UTC())
	sendLock := getSessionSendLock(in.Key)
	sendLock.Lock()
	defer sendLock.Unlock()
	deactivateOutOfTurnObserver(ctx, in.Key)
	turnCtx, turnCancel := context.WithCancel(ctx)
	registerActiveTurn(in.RootID, in.Key, turnCancel)
	defer unregisterActiveTurn(in.RootID, in.Key)
	s.applyMessageRuntimeDefaults(&in)
	manager, err := s.Registry.GetSessionManager(in.RootID)
	if err != nil {
		return err
	}
	current, err := manager.Get(ctx, in.Key, 0)
	if err != nil {
		return err
	}
	if in.PlanMode != nil && current.PlanMode != *in.PlanMode {
		if err := manager.UpdatePlanMode(ctx, current, *in.PlanMode); err != nil {
			return err
		}
	}
	resolvedMode := resolveRuntimeMode(current, in.Mode)
	resolvedFastService := resolveRuntimeFastService(in.Agent, current, in.FastService)
	if in.OnStart != nil {
		in.OnStart(MessageStart{
			Model:           in.Model,
			Mode:            resolvedMode,
			Effort:          in.Effort,
			FastService:     resolvedFastService,
			BaseExchangeSeq: session.MaxExchangeSeq(current.Exchanges),
		})
	}
	if current.Type == session.TypeCommand {
		return s.sendCommandMessage(turnCtx, in, manager, current)
	}
	if err := s.validateAgentModel(in.Agent, in.Model); err != nil {
		log.Printf("[session/model] validate.error root=%s session=%s agent=%s model=%q err=%v", in.RootID, in.Key, strings.TrimSpace(in.Agent), strings.TrimSpace(in.Model), err)
		return err
	}
	isInitial := len(current.Exchanges) == 0
	agentPool := s.Registry.GetAgentPool()
	if agentPool == nil {
		return nil
	}
	watcher, _ := s.Registry.GetFileWatcher(in.RootID, manager)
	if watcher != nil {
		watcher.RegisterSession(current.Key)
		watcher.MarkSessionActive(current.Key)
	}
	root := manager.Root()
	managedRootAbs, _ := root.RootDir()
	rootAbs := managedRootAbs
	if runtimeRootPath := strings.TrimSpace(in.RuntimeRootPath); runtimeRootPath != "" {
		rootAbs = filepath.Clean(runtimeRootPath)
	}
	planMode := current != nil && current.PlanMode

	developerInstructions := ""
	includeReplyTipsInUserMessage := isInitial
	if isInitial && agentPool.SupportsDeveloperInstructions(in.Agent) {
		developerInstructions = replyTips
		includeReplyTipsInUserMessage = false
	}
	sess, agentCtxSeq, err := s.ensureAgentSession(turnCtx, agentPool, manager, current, in.Agent, in.Model, in.Mode, in.Effort, in.FastService, rootAbs, developerInstructions)
	if err != nil {
		return err
	}

	prompt := s.BuildPrompt(BuildPromptInput{
		Session:                       current,
		Manager:                       manager,
		Agent:                         in.Agent,
		Message:                       in.Content,
		ClientContext:                 in.ClientCtx,
		AgentCtxSeq:                   agentCtxSeq,
		RuntimeRootAbs:                rootAbs,
		IsInitial:                     isInitial,
		IncludeReplyTipsInUserMessage: includeReplyTipsInUserMessage,
	})
	var turnAuxMu sync.Mutex
	var turnAuxPersistMu sync.Mutex
	var responseText string
	sawAssistantChunk := false
	var lastContextWindow agenttypes.ContextWindow
	var turnTokenUsage *agenttypes.TokenUsage
	plannedAssistantSeq := session.MaxExchangeSeq(current.Exchanges) + 2
	auxBuffer := make([]session.ExchangeAux, 0, 8)
	persisted := false
	turnWillNotPersist := false
	persistedAssistantSeq := 0
	defer func() {
		turnAuxMu.Lock()
		if !persisted {
			turnWillNotPersist = true
		}
		turnAuxMu.Unlock()
	}()
	defer manager.ClearPendingExchangeAux(context.Background(), current.Key)
	var thoughtBuffer strings.Builder
	currentThoughtID := ""
	seenToolCalls := make(map[string]bool)
	seenCompactIDs := make(map[string]bool)
	var blockTiming blockTimingTracker
	flushThoughtLocked := func() {
		thought := thoughtBuffer.String()
		if strings.TrimSpace(thought) == "" {
			thoughtBuffer.Reset()
			currentThoughtID = ""
			blockTiming.ResetThought()
			return
		}
		thoughtID := currentThoughtID
		thoughtDurationMs := blockTiming.FinishThought(time.Now())
		thoughtBuffer.Reset()
		currentThoughtID = ""
		auxBuffer = append(auxBuffer, session.ExchangeAux{
			Seq:               plannedAssistantSeq,
			Line:              currentAssistantLine(responseText),
			Thought:           thought,
			ThoughtID:         thoughtID,
			ThoughtDurationMs: thoughtDurationMs,
		})
	}
	flushThought := func() {
		turnAuxMu.Lock()
		flushThoughtLocked()
		turnAuxMu.Unlock()
	}
	lastResponseUpdateType := ""
	// Install turn metadata/onSteer before exposing the runtime session on the
	// active turn so a concurrent SteerMessage never observes session!=nil while
	// onSteer is still unset.
	setActiveTurnMeta(in.RootID, current.Key, in.Agent, func(steer session.SteerUserAux) (int, int, bool) {
		turnAuxMu.Lock()
		if turnWillNotPersist {
			turnAuxMu.Unlock()
			return 0, 0, false
		}
		flushThoughtLocked()
		line := currentAssistantLine(responseText)
		isPersisted := persisted
		finalSeq := persistedAssistantSeq
		steerCopy := steer
		if !isPersisted {
			auxBuffer = append(auxBuffer, session.ExchangeAux{
				Seq:       plannedAssistantSeq,
				Line:      line,
				SteerUser: &steerCopy,
			})
			lastResponseUpdateType = string(agenttypes.EventTypeSteerUser)
			turnAuxMu.Unlock()
			return plannedAssistantSeq, line, true
		}
		turnAuxMu.Unlock()
		if finalSeq <= 0 {
			return 0, line, false
		}
		// Wait for the primary auxToPersist flush loop to finish so aux.jsonl
		// preserves strict chronological/line ordering.
		turnAuxPersistMu.Lock()
		defer turnAuxPersistMu.Unlock()
		if err := manager.AddExchangeAux(context.Background(), current.Key, session.ExchangeAux{
			Seq:       finalSeq,
			Line:      line,
			SteerUser: &steerCopy,
		}); err != nil {
			log.Printf("[session] steer.persist_late.error root=%s session=%s err=%v", in.RootID, current.Key, err)
			return finalSeq, line, false
		}
		return finalSeq, line, true
	})
	setActiveTurnSession(in.RootID, current.Key, sess)
	var steerCapKnownTrue atomic.Bool
	steerCapKnownTrue.Store(agent.SessionSupportsSteer(sess))
	claudeSubagents := newClaudeSubagentRouter(subagentSessionInput{
		RootID:      in.RootID,
		Parent:      current,
		Agent:       in.Agent,
		Model:       in.Model,
		Mode:        in.Mode,
		Effort:      in.Effort,
		FastService: in.FastService,
		RootAbs:     rootAbs,
		Manager:     manager,
		OnCreated:   in.OnSubSessionCreated,
		OnUpdate:    in.OnSubSessionUpdate,
	})
	attachSessionUpdates := func(runtime agenttypes.Session) {
		runtime.OnUpdate(func(update agenttypes.Event) {
			if in.OnRuntimeCapabilitiesChanged != nil && !steerCapKnownTrue.Load() {
				if agent.SessionSupportsSteer(runtime) && steerCapKnownTrue.CompareAndSwap(false, true) {
					in.OnRuntimeCapabilitiesChanged()
				}
			}
			if update.Type == agenttypes.EventTypeBackgroundTasks {
				if bg, ok := update.Data.(agenttypes.BackgroundTasksUpdate); ok && in.OnBackgroundTasks != nil {
					in.OnBackgroundTasks(bg.Tasks)
				}
				return
			}
			update = normalizeAgentUpdatePaths(root, update)
			if claudeSubagents.Handle(context.Background(), update) {
				return
			}
			// A tool event for a card persisted by an earlier turn (for
			// example an Antigravity background command cancelled or finished
			// while the user sends another message, whether emitted as
			// tool_update or re-emitted as tool_call) must update that card
			// instead of appending a duplicate block to the current turn.
			foldedToolUpdate := false
			toolCallSeenBefore := false
			if update.Type == agenttypes.EventTypeToolUpdate || update.Type == agenttypes.EventTypeToolCall {
				if toolCall, ok := update.Data.(agenttypes.ToolCall); ok {
					callID := strings.TrimSpace(toolCall.CallID)
					turnAuxMu.Lock()
					seen := seenToolCalls[callID]
					turnAuxMu.Unlock()
					toolCallSeenBefore = seen
					if callID != "" && !seen {
						if merged, ok := foldPersistedToolUpdate(context.Background(), manager, current.Key, toolCall); ok {
							foldedToolUpdate = true
							update.Data = merged
						}
					}
				}
			}
			turnAuxMu.Lock()
			now := time.Now()
			switch update.Type {
			case agenttypes.EventTypeThoughtChunk:
				if chunk, ok := update.Data.(agenttypes.ThoughtChunk); ok && chunk.Content != "" {
					if currentThoughtID == "" {
						currentThoughtID = "thought-" + randomHex(8)
					}
					chunk.ID = currentThoughtID
					blockTiming.OnThoughtChunk(&chunk, now)
					update.Data = chunk
					thoughtBuffer.WriteString(chunk.Content)
				}
			default:
				if !foldedToolUpdate && isThoughtBoundary(update, seenToolCalls) {
					flushThoughtLocked()
				}
			}
			if (update.Type == agenttypes.EventTypeToolCall || update.Type == agenttypes.EventTypeToolUpdate) && !foldedToolUpdate {
				if toolCall, ok := update.Data.(agenttypes.ToolCall); ok {
					blockTiming.OnToolEvent(&toolCall, now)
					update.Data = toolCall
				}
			}
			turnAuxMu.Unlock()
			clientUpdate := compactAgentUpdate(update)
			if update.Type == agenttypes.EventTypeToolCall || update.Type == agenttypes.EventTypeToolUpdate {
				if toolCall, ok := update.Data.(agenttypes.ToolCall); ok && toolCall.IsWriteOperation() {
					for _, path := range toolCall.GetAffectedPaths() {
						if watcher == nil {
							continue
						}
						recordPath := relatedFileRecordPath(managedRootAbs, rootAbs, path)
						if update.Type == agenttypes.EventTypeToolCall && toolCall.Status == "running" {
							watcher.RecordPendingWrite(current.Key, recordPath)
						}
						if update.Type == agenttypes.EventTypeToolUpdate || toolCall.Status == "complete" {
							watcher.RecordSessionFile(current.Key, recordPath)
							watcher.NotifyFileChanged(recordPath)
						}
					}
				}
				if toolCall, ok := update.Data.(agenttypes.ToolCall); ok {
					s.ensureSubagentSessions(context.Background(), subagentSessionInput{
						RootID:      in.RootID,
						Parent:      current,
						Agent:       in.Agent,
						Model:       in.Model,
						Mode:        in.Mode,
						Effort:      in.Effort,
						FastService: in.FastService,
						RootAbs:     rootAbs,
						Pool:        agentPool,
						Manager:     manager,
						ToolCall:    toolCall,
						OnCreated:   in.OnSubSessionCreated,
						OnUpdate:    in.OnSubSessionUpdate,
					})
					if shouldPersistToolCallAux(toolCall) && !foldedToolUpdate {
						toolCallCopy := toolCall
						turnAuxMu.Lock()
						auxBuffer = append(auxBuffer, session.ExchangeAux{
							Seq:      plannedAssistantSeq,
							Line:     currentAssistantLine(responseText),
							ToolCall: &toolCallCopy,
						})
						turnAuxMu.Unlock()
						_ = manager.UpsertPendingExchangeAux(context.Background(), current.Key, session.ExchangeAux{ToolCall: &toolCallCopy})
					}
				}
			}
			turnAuxMu.Lock()
			if update.Type == agenttypes.EventTypePlanUpdate {
				if plan, ok := update.Data.(agenttypes.PlanUpdate); ok && strings.TrimSpace(plan.Content) != "" {
					planCopy := plan
					auxBuffer = append(auxBuffer, session.ExchangeAux{
						Seq:  plannedAssistantSeq,
						Line: currentAssistantLine(responseText),
						Plan: &planCopy,
					})
				}
			}
			if update.Type == agenttypes.EventTypeTodoUpdate {
				if todo, ok := update.Data.(agenttypes.TodoUpdate); ok && len(todo.Items) > 0 {
					todoCopy := todo
					auxBuffer = append(auxBuffer, session.ExchangeAux{
						Seq:  plannedAssistantSeq,
						Line: currentAssistantLine(responseText),
						Todo: &todoCopy,
					})
				}
			}
			if update.Type == agenttypes.EventTypeTaskUpdate {
				if tasks, ok := update.Data.(agenttypes.TaskListUpdate); ok {
					tasksCopy := agenttypes.TaskListUpdate{Items: append([]agenttypes.TaskItem(nil), tasks.Items...)}
					auxBuffer = append(auxBuffer, session.ExchangeAux{
						Seq:   plannedAssistantSeq,
						Line:  currentAssistantLine(responseText),
						Tasks: &tasksCopy,
					})
				}
			}
			compactSeenBefore := false
			if update.Type == agenttypes.EventTypeCompact {
				if compact, ok := update.Data.(agenttypes.CompactNotice); ok {
					cid := strings.TrimSpace(compact.ID)
					if cid != "" {
						compactSeenBefore = seenCompactIDs[cid]
						seenCompactIDs[cid] = true
					}
					compactCopy := compact
					auxBuffer = append(auxBuffer, session.ExchangeAux{
						Seq:     plannedAssistantSeq,
						Line:    currentAssistantLine(responseText),
						Compact: &compactCopy,
					})
				}
			}
			if update.Type == agenttypes.EventTypeMessageChunk {
				if chunk, ok := update.Data.(agenttypes.MessageChunk); ok {
					sawAssistantChunk = true
					needSep := chunk.Content != "" && needsResponseParagraphSeparator(responseText, lastResponseUpdateType)
					responseText = appendResponseChunk(responseText, lastResponseUpdateType, chunk.Content)
					lastResponseUpdateType = string(update.Type)
					if needSep {
						chunk.Content = "\n\n" + chunk.Content
						clientUpdate.Data = chunk
					}
				}
			} else if update.Type == agenttypes.EventTypeContextUpdate {
				// Compaction refreshes arrive as context_update before the turn's
				// message_done; keep the latest value so an aborted turn still
				// persists the post-compact size instead of the stale one.
				if contextUpdate, ok := update.Data.(agenttypes.ContextUpdate); ok && contextUpdate.ContextWindow.TotalTokens > 0 {
					lastContextWindow = contextUpdate.ContextWindow.PreserveBreakdownFrom(lastContextWindow)
				}
			} else if update.Type == agenttypes.EventTypeMessageDone {
				if done, ok := update.Data.(agenttypes.MessageDone); ok {
					if done.ContextWindow.TotalTokens > 0 {
						lastContextWindow = done.ContextWindow.PreserveBreakdownFrom(lastContextWindow)
					}
					turnTokenUsage = done.TokenUsage
				}
			} else if isResponseParagraphBoundary(update, foldedToolUpdate, toolCallSeenBefore || compactSeenBefore) {
				lastResponseUpdateType = string(update.Type)
			}
			turnAuxMu.Unlock()
			if foldedToolUpdate {
				clientUpdate.Type = agenttypes.EventTypeToolUpdate
				clientUpdate.Silent = true
			}
			if watcher != nil {
				watcher.MarkSessionActive(current.Key)
			}
			if in.OnUpdate != nil {
				in.OnUpdate(clientUpdate)
			}
		})
	}
	sendWithAttachedUpdates := func(runtime agenttypes.Session, content string) error {
		setActiveTurnSession(in.RootID, current.Key, runtime)
		attachSessionUpdates(runtime)
		finishUse := agentPool.BeginSessionUse(agentPoolSessionKey(current.Key, in.Agent))
		defer finishUse()
		return runtime.SendMessage(turnCtx, content)
	}
	sendErr := sendWithAttachedUpdates(sess, prompt)
	if sendErr != nil && !isCanceledTurnError(sendErr) {
		if isNonRecoverableAgentError(sendErr) {
			log.Printf("[session] turn.send.non_recoverable root=%s session=%s agent=%s action=fail_without_recovery err=%v", in.RootID, current.Key, in.Agent, sendErr)
			cancelRuntimeAfterNonRecoverableError(sess, agentPool, in.Agent, sendErr)
		} else if !sawAssistantChunk {
			log.Printf("[session] turn.send.no_response root=%s session=%s agent=%s action=fail_without_recovery", in.RootID, current.Key, in.Agent)
		} else {
			if in.OnUpdate != nil {
				in.OnUpdate(agenttypes.Event{
					Type: agenttypes.EventTypeRecovery,
					Data: agenttypes.RecoveryStatus{Message: "遇到错误，重试中..."},
				})
			}
			recoveredSess, recoveredErr := s.recoverAgentTurn(turnCtx, SendRecoveryInput{
				RootID:             in.RootID,
				SessionKey:         current.Key,
				Manager:            manager,
				Current:            current,
				AgentName:          in.Agent,
				Model:              in.Model,
				Mode:               in.Mode,
				Effort:             in.Effort,
				FastService:        in.FastService,
				PlanMode:           planMode,
				RootAbs:            rootAbs,
				CurrentSession:     sess,
				Prompt:             prompt,
				SawAssistantChunk:  sawAssistantChunk,
				SendWithAttachment: sendWithAttachedUpdates,
			})
			if recoveredErr != nil {
				sendErr = recoveredErr
			} else {
				sess = recoveredSess
				sendErr = nil
			}
		}
	}
	flushThought()
	willAttachOutOfTurn := supportsOutOfTurnObserver(sess) && (in.OnOutOfTurnUpdate != nil || in.OnBackgroundTasks != nil)
	if willAttachOutOfTurn {
		claudeSubagents.FinishExcept(activeBackgroundSubagentIDs(sess))
	} else {
		claudeSubagents.FinishAll()
	}
	if sendErr != nil && !isCanceledTurnError(sendErr) {
		log.Printf("[session] turn.send.error root=%s session=%s agent=%s err=%v", in.RootID, current.Key, in.Agent, sendErr)
	}
	resolvedModel := resolveRuntimeModel(current, sess, in.Model)
	resolvedEffort := resolveRuntimeEffort(in.Agent, current, in.Effort)
	resolvedFastService = resolveRuntimeFastService(in.Agent, current, in.FastService)

	var outOfTurnObs *outOfTurnObserver
	// Only attach an out-of-turn observer to runtimes that track background
	// tasks and emit explicit out-of-turn MessageDone boundaries (such as
	// Claude SDK). ACP sessions only emit MessageDone when a Prompt RPC
	// returns, so a late session/update notification would otherwise open an
	// out-of-turn run that never completes.
	if willAttachOutOfTurn {
		subCreate := in.OnOutOfTurnSubSessionCreate
		if subCreate == nil {
			subCreate = in.OnSubSessionCreated
		}
		subUpdate := in.OnOutOfTurnSubSessionUpdate
		if subUpdate == nil {
			subUpdate = in.OnSubSessionUpdate
		}
		outOfTurnObs = s.attachOutOfTurnObserver(outOfTurnConfig{
			RootID:              in.RootID,
			SessionKey:          current.Key,
			Agent:               in.Agent,
			Model:               resolvedModel,
			Mode:                resolvedMode,
			Effort:              resolvedEffort,
			FastService:         resolvedFastService,
			RootAbs:             rootAbs,
			ManagedRootAbs:      managedRootAbs,
			Root:                root,
			Manager:             manager,
			Pool:                agentPool,
			Watcher:             watcher,
			Runtime:             sess,
			InitialSubagents:    claudeSubagents,
			OnBackgroundTasks:   in.OnBackgroundTasks,
			OnStart:             in.OnOutOfTurnStart,
			OnUpdate:            in.OnOutOfTurnUpdate,
			OnDone:              in.OnOutOfTurnDone,
			OnSilentDone:        in.OnOutOfTurnSilentDone,
			OnSubSessionCreated: subCreate,
			OnSubSessionUpdate:  subUpdate,
		})
	}
	if prefs := s.Registry.GetPreferences(); prefs != nil {
		if changed, err := prefs.UpdateAgentDefaultsIfChanged(in.Agent, resolvedModel, resolvedEffort, resolvedFastService); err != nil {
			log.Printf("[preferences] agent_defaults.update.error agent=%s err=%v", strings.TrimSpace(in.Agent), err)
		} else if changed {
			log.Printf("[preferences] agent_defaults.update.done agent=%s model=%q effort=%q fast_service=%q", strings.TrimSpace(in.Agent), resolvedModel, resolvedEffort, resolvedFastService)
			if in.OnAgentDefaultsChanged != nil {
				in.OnAgentDefaultsChanged(strings.TrimSpace(in.Agent))
			}
		}
	}
	modelDisplayName := s.resolveExchangeModelDisplayName(in.Agent, resolvedModel)
	exchangeCtx := session.WithExchangeModelDisplayName(ctx, modelDisplayName)
	agentExchangeCtx := session.WithExchangeTokenUsage(exchangeCtx, turnTokenUsage)
	if err := manager.UpdateModel(ctx, current, resolvedModel); err != nil {
		return err
	}
	userExchangeCtx := session.WithExchangeSelection(exchangeCtx, ExchangeSelectionFrom(in.ClientCtx.Selection))
	if err := manager.AddExchangeForAgentAt(userExchangeCtx, current, "user", in.Content, in.Agent, resolvedMode, resolvedEffort, resolvedFastService, userTimestamp); err != nil {
		log.Printf("[session] persist.user.error root=%s session=%s agent=%s err=%v", in.RootID, current.Key, in.Agent, err)
		return err
	}
	turnAuxMu.Lock()
	finalResponseText := responseText
	finalContextWindow := lastContextWindow
	turnAuxMu.Unlock()
	if err := manager.AddExchangeForAgent(agentExchangeCtx, current, "agent", finalResponseText, in.Agent, resolvedMode, resolvedEffort, resolvedFastService); err != nil {
		log.Printf("[session] persist.agent.error root=%s session=%s agent=%s err=%v", in.RootID, current.Key, in.Agent, err)
		return err
	}
	actualAssistantSeq := session.MaxExchangeSeq(current.Exchanges)
	turnAuxPersistMu.Lock()
	turnAuxMu.Lock()
	flushThoughtLocked()
	persisted = true
	persistedAssistantSeq = actualAssistantSeq
	auxToPersist := append([]session.ExchangeAux(nil), auxBuffer...)
	turnAuxMu.Unlock()
	if err := manager.UpdateLastContextWindow(ctx, current, finalContextWindow); err != nil {
		turnAuxPersistMu.Unlock()
		return err
	}
	for _, aux := range dedupeExchangeAuxBuffer(auxToPersist) {
		if actualAssistantSeq > 0 {
			aux.Seq = actualAssistantSeq
		}
		aux = hydratePendingToolCallAux(ctx, manager, current.Key, aux)
		if err := manager.AddExchangeAux(ctx, current.Key, aux); err != nil {
			turnAuxPersistMu.Unlock()
			return err
		}
	}
	turnAuxPersistMu.Unlock()
	if err := manager.UpdateAgentState(ctx, current, in.Agent, contextLineCount(current.Exchanges), sess.SessionID()); err != nil {
		return err
	}
	if outOfTurnObs != nil && !in.DeferOutOfTurnStart {
		outOfTurnObs.Start()
	}

	prober := s.Registry.GetProber()
	if sendErr != nil && !isCanceledTurnError(sendErr) {
		if prober != nil {
			prober.ReportRuntimeFailure(in.Agent, sendErr)
		}
		return sendErr
	} else if prober != nil {
		prober.ReportSuccess(in.Agent)
	}
	return nil
}

func (s *Service) RunTransientSlashCommand(ctx context.Context, in RunTransientSlashCommandInput) error {
	if err := s.ensureRegistry(); err != nil {
		return err
	}
	command := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(in.Command)), "/")
	agentName := strings.TrimSpace(in.Agent)
	if agentName != "codex" || (command != "status" && command != "login") {
		return errors.New("unsupported transient slash command")
	}
	key := strings.TrimSpace(in.Key)
	if key == "" {
		key = fmt.Sprintf("transient-%s-%d", command, time.Now().UnixNano())
	}
	sendLock := getSessionSendLock(key)
	sendLock.Lock()
	defer sendLock.Unlock()

	turnCtx, turnCancel := context.WithCancel(ctx)
	registerActiveTurn(in.RootID, key, turnCancel)
	defer unregisterActiveTurn(in.RootID, key)

	manager, err := s.Registry.GetSessionManager(in.RootID)
	if err != nil {
		return err
	}
	current, err := manager.Get(ctx, key, 0)
	if err != nil {
		current = &session.Session{
			Key:         key,
			Type:        session.TypeChat,
			Model:       strings.TrimSpace(in.Model),
			AgentCtxSeq: map[string]int{},
			Name:        "Transient slash command",
			CreatedAt:   time.Now(),
			UpdatedAt:   time.Now(),
		}
	} else {
		if current.Type == session.TypeCommand {
			return errors.New("slash commands are not supported for command sessions")
		}
		if currentAgent := strings.TrimSpace(session.InferAgentFromSession(current)); currentAgent != "" && currentAgent != agentName {
			return errors.New("slash command agent does not match session agent")
		}
	}
	if err := s.validateAgentModel(agentName, in.Model); err != nil {
		return err
	}
	agentPool := s.Registry.GetAgentPool()
	if agentPool == nil {
		return errors.New("agent pool not configured")
	}
	root := manager.Root()
	rootAbs, _ := root.RootDir()
	sess, _, err := s.ensureAgentSession(turnCtx, agentPool, manager, current, agentName, in.Model, in.Mode, in.Effort, in.FastService, rootAbs, "")
	if err != nil {
		return err
	}
	setActiveTurnSession(in.RootID, current.Key, sess)

	defer manager.ClearPendingExchangeAux(context.Background(), current.Key)
	sess.OnUpdate(func(update agenttypes.Event) {
		update = normalizeAgentUpdatePaths(root, update)
		if update.Type == agenttypes.EventTypeToolCall || update.Type == agenttypes.EventTypeToolUpdate {
			if toolCall, ok := update.Data.(agenttypes.ToolCall); ok && shouldPersistToolCallAux(toolCall) {
				toolCallCopy := toolCall
				_ = manager.UpsertPendingExchangeAux(context.Background(), current.Key, session.ExchangeAux{ToolCall: &toolCallCopy})
			}
		}
		clientUpdate := compactAgentUpdate(update)
		if in.OnUpdate != nil {
			in.OnUpdate(clientUpdate)
		}
	})

	if command == "login" {
		loginSess, ok := sess.(codexDeviceCodeLoginSession)
		if !ok {
			return errors.New("codex login is not supported by this runtime")
		}
		err = loginSess.LoginChatGPTDeviceCode(turnCtx)
	} else {
		finishUse := agentPool.BeginSessionUse(agentPoolSessionKey(current.Key, agentName))
		defer finishUse()
		err = sess.SendMessage(turnCtx, "/"+command)
	}
	if err != nil && !isCanceledTurnError(err) {
		if prober := s.Registry.GetProber(); prober != nil {
			prober.ReportRuntimeFailure(agentName, err)
		}
		return err
	}
	return err
}

type subagentSessionInput struct {
	RootID      string
	Parent      *session.Session
	Agent       string
	Model       string
	Mode        string
	Effort      string
	FastService string
	RootAbs     string
	Pool        *agent.Pool
	Manager     *session.Manager
	ToolCall    agenttypes.ToolCall
	OnCreated   func(*session.Session)
	OnUpdate    func(sessionKey string, update agenttypes.Event)
}

type claudeSubagentRouter struct {
	// Events arrive from the agent's stream consumer goroutine while FinishAll
	// runs on the caller's goroutine, so the routing tables are guarded.
	mu       sync.Mutex
	in       subagentSessionInput
	byRef    map[string]*claudeSyntheticSubagent
	children []*claudeSyntheticSubagent
	// pendingContext holds subagent usage that arrived before the child was
	// materialized by a text/tool stream. It is keyed by parent tool use id or
	// durable task id and flushed when ensure() creates or loads the child.
	pendingContext map[string]agenttypes.Event
	// taskPrompts keeps the parent Agent/Task/SendMessage prompt per call id so
	// the live child session can be seeded with the same user message the
	// on-disk subagent log uses.
	taskPrompts map[string]string
	// taskByToolUse maps a parent invocation tool_use_id to the subagent's
	// durable taskId/agentId so resumed invocations route to the same child.
	taskByToolUse map[string]string
	// seededPrompts records parent tool_use_ids whose user prompt has already
	// been appended to the child session, preventing duplicate user bubbles.
	seededPrompts map[string]bool
	// activatedCalls records parent tool_use_ids for which an existing child
	// has already been proactively reopened/marked pending on dispatch.
	activatedCalls map[string]bool
}

type claudeSyntheticSubagent struct {
	key             string
	child           *session.Session
	runtime         *syntheticAgentSession
	done            func()
	closed          bool
	activeToolUseID string
	durableID       string
	// streamedText accumulates text chunks forwarded to the child so the
	// terminal task_notification summary is not appended when the subagent
	// already streamed that final text itself.
	streamedText string
}

func newClaudeSubagentRouter(in subagentSessionInput) *claudeSubagentRouter {
	return &claudeSubagentRouter{
		in:    in,
		byRef: make(map[string]*claudeSyntheticSubagent),
	}
}

func (r *claudeSubagentRouter) SetCallbacks(onCreated func(*session.Session), onUpdate func(string, agenttypes.Event)) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.in.OnCreated = onCreated
	r.in.OnUpdate = onUpdate
	r.mu.Unlock()
}

func (r *claudeSubagentRouter) callbackInput() subagentSessionInput {
	r.mu.Lock()
	in := r.in
	r.mu.Unlock()
	in.OnCreated = func(child *session.Session) {
		r.notifyCreated(child)
	}
	in.OnUpdate = func(sessionKey string, update agenttypes.Event) {
		r.mu.Lock()
		cb := r.in.OnUpdate
		r.mu.Unlock()
		if cb != nil {
			cb(sessionKey, update)
		}
	}
	return in
}

func (r *claudeSubagentRouter) notifyCreated(child *session.Session) {
	if r == nil {
		return
	}
	r.mu.Lock()
	cb := r.in.OnCreated
	r.mu.Unlock()
	if cb != nil {
		cb(child)
	}
}

func activeBackgroundSubagentIDs(sess agenttypes.Session) map[string]bool {
	tracker, ok := sess.(agenttypes.BackgroundTaskTracker)
	if !ok || tracker == nil {
		return nil
	}
	tasks := tracker.BackgroundTasks()
	if len(tasks) == 0 {
		return nil
	}
	var ids map[string]bool
	for _, task := range tasks {
		if task.TaskType != "subagent" && !strings.HasPrefix(task.TaskID, "subagent:") {
			continue
		}
		id := strings.TrimSpace(strings.TrimPrefix(task.TaskID, "subagent:"))
		if id == "" {
			continue
		}
		if ids == nil {
			ids = make(map[string]bool)
		}
		ids[id] = true
		if callID := strings.TrimSpace(task.ToolUseID); callID != "" {
			ids[callID] = true
		}
	}
	return ids
}

func isTerminalToolCallStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "complete", "failed", "error", "canceled", "cancelled":
		return true
	default:
		return false
	}
}

func (r *claudeSubagentRouter) Handle(ctx context.Context, update agenttypes.Event) bool {
	if r == nil || r.in.Parent == nil || r.in.Manager == nil {
		return false
	}
	r.rememberParentTaskPrompt(ctx, update)
	if r.handleSubagentTerminalSummary(ctx, update) {
		return false
	}
	ref := r.enrichRef(claudeSubagentRefFromUpdate(update))
	if !ref.hasRef() {
		return false
	}
	if isClaudeParentTaskLifecycle(update) {
		return false
	}
	if isParentSendMessageCall(update) {
		return false
	}
	if update.Type == agenttypes.EventTypeMessageDone && r.find(ref) == nil {
		// A bare child completion without any child chunk/tool events in this
		// router must not materialize a ghost child session or reopen/seed an
		// existing one for an empty turn.
		return true
	}
	if update.Type == agenttypes.EventTypeMessageChunk {
		if chunk, ok := update.Data.(agenttypes.MessageChunk); ok && chunk.Content == "" && r.find(ref) == nil {
			return true
		}
	}
	if update.Type == agenttypes.EventTypeThoughtChunk {
		if chunk, ok := update.Data.(agenttypes.ThoughtChunk); ok && strings.TrimSpace(chunk.Content) == "" && r.find(ref) == nil {
			return true
		}
	}
	if strings.TrimSpace(ref.ParentToolUseID) == "" && r.find(ref) == nil {
		if !r.hasExistingBinding(ctx, ref) {
			return false
		}
	}
	// Usage updates can arrive before the first text/tool chunk materializes
	// the child. Consume them regardless so they never leak into the parent;
	// buffer until ensure() has a child to attach them to.
	if update.Type == agenttypes.EventTypeContextUpdate {
		r.routeContextUpdate(ref, update)
		return true
	}
	// A progress/result update alone never identifies a subagent: children are
	// materialized from message or tool-call streams. Without this guard, a
	// long-running tool's heartbeat (which keeps parent_tool_use_id) would
	// create a phantom child session named after the tool. However a fresh
	// router (new parent turn or out-of-turn observer) has an empty in-memory
	// map for a child that is still streaming; reattach its durable binding so
	// completion updates reach the child instead of leaking into the parent
	// exchange as duplicate tool cards.
	if update.Type == agenttypes.EventTypeToolUpdate && r.find(ref) == nil {
		if !r.hasExistingBinding(ctx, ref) {
			return false
		}
	}
	child, err := r.ensure(ctx, ref, toolCallFromUpdate(update))
	if err != nil {
		log.Printf("[subagent/claude] session.ensure.error root=%s parent=%s ref=%s err=%v", r.in.RootID, r.in.Parent.Key, ref.key(), err)
		return false
	}
	if child == nil {
		return false
	}
	if r.isClosed(child) {
		// If the same subagent is reused by a NEW parent tool invocation (e.g.
		// SendMessage or Agent(resume)) within the same parent turn, reopen it
		// on the same child session instead of dropping its second turn.
		newToolUseID := strings.TrimSpace(ref.ParentToolUseID)
		if update.Type != agenttypes.EventTypeMessageDone && newToolUseID != "" && newToolUseID != r.activeToolUseID(child) {
			if err := r.reopen(ctx, child, ref); err != nil {
				log.Printf("[subagent/claude] session.reopen.error root=%s parent=%s child=%s err=%v", r.in.RootID, r.in.Parent.Key, child.key, err)
				return true
			}
		} else {
			// A closed child still owns its ref; consume stray trailing events
			// instead of letting them leak into the parent session.
			return true
		}
	}
	if update.Type == agenttypes.EventTypeMessageDone {
		if !r.markClosed(child) {
			return true
		}
	}
	if update.Type == agenttypes.EventTypeMessageChunk {
		if chunk, ok := update.Data.(agenttypes.MessageChunk); ok && chunk.Content != "" {
			r.noteChildStreamedText(child, chunk.Content)
		}
	}
	child.runtime.emit(update)
	return true
}

func (r *claudeSubagentRouter) noteChildStreamedText(child *claudeSyntheticSubagent, content string) {
	if r == nil || child == nil || content == "" {
		return
	}
	r.mu.Lock()
	child.streamedText += content
	r.mu.Unlock()
}

func (r *claudeSubagentRouter) childStreamedContains(child *claudeSyntheticSubagent, text string) bool {
	text = strings.TrimSpace(text)
	if r == nil || child == nil || text == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Contains(strings.TrimSpace(child.streamedText), text)
}

func (r *claudeSubagentRouter) enrichRef(ref claudeSubagentRef) claudeSubagentRef {
	if strings.TrimSpace(ref.TaskID) != "" || strings.TrimSpace(ref.ParentToolUseID) == "" {
		return ref
	}
	r.mu.Lock()
	taskID := r.taskByToolUse[strings.TrimSpace(ref.ParentToolUseID)]
	r.mu.Unlock()
	if taskID != "" {
		ref.TaskID = taskID
	}
	return ref
}

func (r *claudeSubagentRouter) activeToolUseID(child *claudeSyntheticSubagent) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if child == nil {
		return ""
	}
	return child.activeToolUseID
}

func (r *claudeSubagentRouter) routeContextUpdate(ref claudeSubagentRef, update agenttypes.Event) {
	if child := r.find(ref); child != nil && !r.isClosed(child) {
		child.runtime.emit(update)
		return
	}
	key := ref.key()
	if key == "" {
		return
	}
	r.mu.Lock()
	if r.pendingContext == nil {
		r.pendingContext = make(map[string]agenttypes.Event)
	}
	r.pendingContext[key] = update
	if tid := strings.TrimSpace(ref.TaskID); tid != "" {
		r.pendingContext[tid] = update
	}
	r.mu.Unlock()
}

func (r *claudeSubagentRouter) flushPendingContext(child *claudeSyntheticSubagent, keys ...string) {
	if child == nil || len(keys) == 0 {
		return
	}
	var flushed []agenttypes.Event
	r.mu.Lock()
	seen := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		if update, ok := r.pendingContext[key]; ok {
			delete(r.pendingContext, key)
			flushed = append(flushed, update)
		}
	}
	r.mu.Unlock()
	if len(flushed) > 0 {
		// Emit only the latest buffered context snapshot.
		child.runtime.emit(flushed[len(flushed)-1])
	}
}

func (r *claudeSubagentRouter) isClosed(child *claudeSyntheticSubagent) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return child == nil || child.closed
}

func (r *claudeSubagentRouter) markClosed(child *claudeSyntheticSubagent) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if child == nil || child.closed {
		return false
	}
	child.closed = true
	return true
}

// rememberParentTaskPrompt records the prompt and durable taskId of an
// Agent/Task/SendMessage tool call so both initial and resumed child turns
// route to the same child session and seed their user prompt.
func (r *claudeSubagentRouter) rememberParentTaskPrompt(ctx context.Context, update agenttypes.Event) {
	if update.Type != agenttypes.EventTypeToolCall && update.Type != agenttypes.EventTypeToolUpdate {
		return
	}
	toolCall, ok := update.Data.(agenttypes.ToolCall)
	if !ok {
		return
	}
	isParentTask := toolCall.Kind == agenttypes.ToolKindTask
	isSendMsg := isParentSendMessageCall(update)
	if !isParentTask && !isSendMsg {
		return
	}
	// Ignore child-owned tool calls (where parentToolUseId != callId).
	parentToolUseID := stringMeta(toolCall.Meta, "parentToolUseId")
	if !isParentTask && parentToolUseID != "" && parentToolUseID != strings.TrimSpace(toolCall.CallID) {
		return
	}
	callID := firstNonEmptyString(toolCall.CallID, parentToolUseID)
	if callID == "" {
		return
	}
	taskID := stringMeta(toolCall.Meta, "taskId")
	if taskID != "" {
		var upgradeChild *claudeSyntheticSubagent
		r.mu.Lock()
		if r.taskByToolUse == nil {
			r.taskByToolUse = make(map[string]string)
		}
		r.taskByToolUse[callID] = taskID
		if child := r.byRef["tool:"+callID]; child != nil {
			r.byRef["task:"+taskID] = child
			if child.durableID != taskID {
				upgradeChild = child
			}
		}
		r.mu.Unlock()
		if upgradeChild != nil {
			r.upgradeChildBinding(ctx, upgradeChild, taskID)
		}
	}
	r.mu.Lock()
	_, promptExists := r.taskPrompts[callID]
	r.mu.Unlock()
	if !promptExists {
		prompt := stringMeta(toolCall.Meta, "prompt")
		if prompt == "" && stringMeta(toolCall.Meta, "subtype") == "task_started" {
			// Older CLI versions only carry the prompt as the card body.
			for _, item := range toolCall.Content {
				if value := strings.TrimSpace(item.Text); value != "" {
					prompt = value
					break
				}
			}
		}
		if prompt != "" {
			r.mu.Lock()
			if r.taskPrompts == nil {
				r.taskPrompts = make(map[string]string)
			}
			r.taskPrompts[callID] = prompt
			r.mu.Unlock()
		}
	}
	shouldActivate := isSendMsg || (isParentTask && !(update.Type == agenttypes.EventTypeToolUpdate && isTerminalToolCallStatus(toolCall.Status)))
	if taskID != "" && shouldActivate {
		r.mu.Lock()
		alreadyActivated := r.activatedCalls[callID]
		if !alreadyActivated {
			if r.activatedCalls == nil {
				r.activatedCalls = make(map[string]bool)
			}
			r.activatedCalls[callID] = true
		}
		r.mu.Unlock()
		if !alreadyActivated {
			r.activateExistingChild(ctx, claudeSubagentRef{
				ParentToolUseID: callID,
				TaskID:          taskID,
			})
		}
	}
}

func (r *claudeSubagentRouter) activateExistingChild(ctx context.Context, ref claudeSubagentRef) {
	if child := r.find(ref); child != nil {
		r.bindKeys(child, ref.keys())
		if r.isClosed(child) {
			// Never reopen a closed child for the same parent tool call that just finished it.
			if strings.TrimSpace(ref.ParentToolUseID) != "" && strings.TrimSpace(ref.ParentToolUseID) == r.activeToolUseID(child) {
				return
			}
			if err := r.reopen(ctx, child, ref); err != nil {
				log.Printf("[subagent/claude] session.activate_reopen.error root=%s parent=%s child=%s err=%v", r.in.RootID, r.in.Parent.Key, child.key, err)
			}
			return
		}
		// A live child reused by a new SendMessage/Agent(resume) invocation keeps
		// its original subagent stream open, so ensure() does not run for the new
		// parent tool call. Seed the new prompt here so the child transcript shows
		// the reused conversation turn instead of only the streamed tool calls.
		callID := strings.TrimSpace(ref.ParentToolUseID)
		if callID != "" && callID != r.activeToolUseID(child) {
			r.mu.Lock()
			current := child.child
			r.mu.Unlock()
			if current != nil {
				if latest, err := r.in.Manager.Get(ctx, child.key, 0); err == nil && latest != nil {
					current = latest
				}
				current = r.seedPromptOnce(ctx, current, callID)
				r.mu.Lock()
				child.child = current
				child.activeToolUseID = callID
				r.mu.Unlock()
			}
		}
		r.mu.Lock()
		rt := child.runtime
		r.mu.Unlock()
		if rt != nil {
			rt.emit(agenttypes.Event{Type: agenttypes.EventTypeTurnStart})
		}
		return
	}
	// Only adopt an existing persisted child session; never create a new one
	// prematurely before child events confirm the session.
	existing, err := r.lookupExistingBinding(ctx, ref)
	if err != nil || existing == nil {
		return
	}
	if _, err := r.ensure(ctx, ref, nil); err != nil {
		log.Printf("[subagent/claude] session.activate_existing.error root=%s parent=%s ref=%s err=%v", r.in.RootID, r.in.Parent.Key, ref.key(), err)
	}
}

func (r *claudeSubagentRouter) subagentBindingID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	if strings.EqualFold(strings.TrimSpace(r.in.Agent), "antigravity") {
		return strings.TrimPrefix(id, "claude-subagent:")
	}
	if strings.HasPrefix(id, "claude-subagent:") {
		return id
	}
	return "claude-subagent:" + id
}

func (r *claudeSubagentRouter) upgradeChildBinding(ctx context.Context, child *claudeSyntheticSubagent, taskID string) {
	taskID = strings.TrimSpace(taskID)
	if child == nil || taskID == "" {
		return
	}
	bindingID := r.subagentBindingID(taskID)
	r.mu.Lock()
	if child.durableID == taskID {
		r.mu.Unlock()
		return
	}
	child.durableID = taskID
	if child.runtime != nil {
		child.runtime.id = bindingID
	}
	childKey := child.key
	r.mu.Unlock()
	if err := r.in.Manager.UpsertAgentBinding(ctx, session.AgentBinding{
		SessionKey:     childKey,
		Agent:          r.in.Agent,
		AgentSessionID: bindingID,
	}); err != nil {
		log.Printf("[subagent/claude] binding.upgrade.error root=%s parent=%s child=%s task=%s err=%v", r.in.RootID, r.in.Parent.Key, childKey, taskID, err)
	}
}

func (r *claudeSubagentRouter) seedPromptOnce(ctx context.Context, child *session.Session, callID string) *session.Session {
	callID = strings.TrimSpace(callID)
	if child == nil || callID == "" {
		return child
	}
	r.mu.Lock()
	prompt := r.taskPrompts[callID]
	alreadySeeded := r.seededPrompts[callID]
	if prompt != "" && !alreadySeeded {
		if r.seededPrompts == nil {
			r.seededPrompts = make(map[string]bool)
		}
		r.seededPrompts[callID] = true
	}
	r.mu.Unlock()
	if prompt == "" || alreadySeeded {
		return child
	}
	if err := r.in.Manager.AddExchangeForAgent(ctx, child, "user", prompt, r.in.Agent, r.in.Mode, r.in.Effort, r.in.FastService); err != nil {
		log.Printf("[subagent/claude] prompt.seed.error root=%s parent=%s child=%s err=%v", r.in.RootID, r.in.Parent.Key, child.Key, err)
		return child
	}
	if reloaded, err := r.in.Manager.Get(ctx, child.Key, 0); err == nil && reloaded != nil {
		return reloaded
	}
	return child
}

func (r *claudeSubagentRouter) reopen(ctx context.Context, child *claudeSyntheticSubagent, ref claudeSubagentRef) error {
	loaded, err := r.in.Manager.Get(ctx, child.key, 0)
	if err != nil {
		return err
	}
	loaded = r.seedPromptOnce(ctx, loaded, ref.ParentToolUseID)
	durable := firstNonEmptyString(ref.TaskID, child.durableID, ref.ParentToolUseID, loaded.Key)
	runtime := &syntheticAgentSession{id: r.subagentBindingID(durable)}
	done := attachBackgroundSessionUpdates(context.Background(), r.callbackInput(), loaded, runtime)
	r.mu.Lock()
	child.child = loaded
	child.runtime = runtime
	child.done = done
	child.closed = false
	child.activeToolUseID = strings.TrimSpace(ref.ParentToolUseID)
	child.durableID = durable
	child.streamedText = ""
	for _, key := range ref.keys() {
		if key != "" {
			r.byRef[key] = child
		}
	}
	r.mu.Unlock()
	runtime.emit(agenttypes.Event{Type: agenttypes.EventTypeTurnStart})
	r.flushPendingContext(child, ref.ParentToolUseID, ref.TaskID)
	return nil
}

func (r *claudeSubagentRouter) FinishAll() {
	r.FinishExcept(nil)
}

func (r *claudeSubagentRouter) FinishExcept(keepIDs map[string]bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	children := append([]*claudeSyntheticSubagent(nil), r.children...)
	r.mu.Unlock()
	for _, child := range children {
		if child == nil {
			continue
		}
		if len(keepIDs) > 0 {
			r.mu.Lock()
			keep := keepIDs[strings.TrimSpace(child.durableID)] || keepIDs[strings.TrimSpace(child.activeToolUseID)]
			r.mu.Unlock()
			if keep {
				continue
			}
		}
		if !r.markClosed(child) {
			continue
		}
		child.done()
	}
}

func (r *claudeSubagentRouter) handleSubagentTerminalSummary(ctx context.Context, update agenttypes.Event) bool {
	if update.Type != agenttypes.EventTypeToolUpdate {
		return false
	}
	toolCall, ok := update.Data.(agenttypes.ToolCall)
	if !ok {
		return false
	}
	summary := ""
	if toolCall.RawType == "subagent_result" {
		for _, item := range toolCall.Content {
			if strings.TrimSpace(item.Text) != "" {
				summary = item.Text
				break
			}
		}
	} else if toolCall.RawType == "claude_task" && strings.TrimSpace(stringMeta(toolCall.Meta, "subtype")) == "task_notification" {
		summary = stringMeta(toolCall.Meta, "summary")
	} else {
		return false
	}
	child := r.find(r.enrichRef(claudeSubagentRefFromUpdate(update)))
	if child == nil && toolCall.RawType == "subagent_result" {
		child = r.onlyOpenChild()
	}
	if child == nil || !r.markClosed(child) {
		return false
	}
	if strings.TrimSpace(summary) != "" && !r.childStreamedContains(child, summary) {
		child.runtime.emit(agenttypes.Event{
			Type:      agenttypes.EventTypeMessageChunk,
			SessionID: update.SessionID,
			Data:      agenttypes.MessageChunk{Content: summary},
		})
	}
	child.runtime.emit(agenttypes.Event{Type: agenttypes.EventTypeMessageDone, SessionID: update.SessionID, Data: agenttypes.MessageDone{}})
	_ = ctx
	return true
}

func (r *claudeSubagentRouter) onlyOpenChild() *claudeSyntheticSubagent {
	r.mu.Lock()
	defer r.mu.Unlock()
	var found *claudeSyntheticSubagent
	for _, child := range r.children {
		if child == nil || child.closed {
			continue
		}
		if found != nil {
			return nil
		}
		found = child
	}
	return found
}

func (r *claudeSubagentRouter) hasExistingBinding(ctx context.Context, ref claudeSubagentRef) bool {
	if r == nil || r.in.Manager == nil {
		return false
	}
	existing, err := r.lookupExistingBinding(ctx, ref)
	return err == nil && existing != nil
}

func (r *claudeSubagentRouter) lookupExistingBinding(ctx context.Context, ref claudeSubagentRef) (*session.AgentBinding, error) {
	candidates := make([]string, 0, 4)
	addCandidate := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		for _, existing := range candidates {
			if existing == id {
				return
			}
		}
		candidates = append(candidates, id)
	}
	if tid := strings.TrimSpace(ref.TaskID); tid != "" {
		addCandidate(r.subagentBindingID(tid))
		addCandidate("claude-subagent:" + tid)
		addCandidate(tid)
	}
	if ptid := strings.TrimSpace(ref.ParentToolUseID); ptid != "" && ptid != strings.TrimSpace(ref.TaskID) {
		addCandidate(r.subagentBindingID(ptid))
		addCandidate("claude-subagent:" + ptid)
	}
	for _, agentSessionID := range candidates {
		existing, err := r.in.Manager.FindAgentBindingByAgentSession(ctx, r.in.Agent, agentSessionID)
		if err != nil {
			return nil, err
		}
		if existing != nil {
			return existing, nil
		}
	}
	return nil, nil
}

func (r *claudeSubagentRouter) ensure(ctx context.Context, ref claudeSubagentRef, source *agenttypes.ToolCall) (*claudeSyntheticSubagent, error) {
	keys := ref.keys()
	if child := r.find(ref); child != nil {
		r.bindKeys(child, keys)
		if tid := strings.TrimSpace(ref.TaskID); tid != "" && child.durableID != tid {
			r.upgradeChildBinding(ctx, child, tid)
		}
		return child, nil
	}
	durable := ref.durableKey()
	if durable == "" {
		return nil, nil
	}
	if existing, err := r.lookupExistingBinding(ctx, ref); err != nil {
		return nil, err
	} else if existing != nil {
		loaded, err := r.in.Manager.Get(ctx, existing.SessionKey, 0)
		if err != nil {
			return nil, err
		}
		// When reusing an existing child session for a new SendMessage /
		// Agent(resume) turn, append the new prompt as a user exchange before
		// streaming the child's next reply.
		if len(loaded.Exchanges) > 0 && strings.TrimSpace(ref.ParentToolUseID) != "" {
			loaded = r.seedPromptOnce(ctx, loaded, ref.ParentToolUseID)
		}
		if tid := strings.TrimSpace(ref.TaskID); tid != "" {
			wantBinding := r.subagentBindingID(tid)
			if existing.AgentSessionID != wantBinding {
				_ = r.in.Manager.UpsertAgentBinding(ctx, session.AgentBinding{
					SessionKey:     loaded.Key,
					Agent:          r.in.Agent,
					AgentSessionID: wantBinding,
				})
			}
		}
		child := r.attach(loaded, ref)
		r.bindKeys(child, keys)
		child.runtime.emit(agenttypes.Event{Type: agenttypes.EventTypeTurnStart})
		r.flushPendingContext(child, ref.ParentToolUseID, ref.TaskID)
		return child, nil
	}
	parentToolCallID := firstNonEmptyString(ref.ParentToolUseID, sourceCallID(source), ref.TaskID)
	child, err := r.in.Manager.Create(ctx, session.CreateInput{
		Type:             session.TypeChat,
		ParentSessionKey: r.in.Parent.Key,
		ParentToolCallID: parentToolCallID,
		Agent:            r.in.Agent,
		Model:            firstNonEmptyString(sourceModel(source), r.in.Model),
		PlanMode:         false,
		Name:             claudeSubagentSessionName(ref, source),
	})
	if err != nil {
		return nil, err
	}
	if err := r.in.Manager.UpsertAgentBinding(ctx, session.AgentBinding{
		SessionKey:     child.Key,
		Agent:          r.in.Agent,
		AgentSessionID: r.subagentBindingID(durable),
	}); err != nil {
		return nil, err
	}
	// Mirror the imported subagent log: the child starts with the task prompt
	// as its user message instead of an agent-only transcript.
	child = r.seedPromptOnce(ctx, child, parentToolCallID)
	attached := r.attach(child, ref)
	r.bindKeys(attached, keys)
	r.notifyCreated(child)
	r.flushPendingContext(attached, ref.ParentToolUseID, ref.TaskID)
	return attached, nil
}

func (r *claudeSubagentRouter) find(ref claudeSubagentRef) *claudeSyntheticSubagent {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, key := range ref.keys() {
		if child := r.byRef[key]; child != nil {
			return child
		}
	}
	return nil
}

func (r *claudeSubagentRouter) attach(child *session.Session, ref claudeSubagentRef) *claudeSyntheticSubagent {
	if child != nil {
		markLiveSubagentChild(child.Key)
	}
	// Prefer the durable TaskID (agentId) over ephemeral ParentToolUseID so
	// finish() preserves the durable "claude-subagent:<agentId>" identity
	// across resumed invocations and matches external session imports.
	durable := firstNonEmptyString(ref.TaskID, ref.ParentToolUseID, child.Key)
	runtime := &syntheticAgentSession{id: r.subagentBindingID(durable)}
	done := attachBackgroundSessionUpdates(context.Background(), r.callbackInput(), child, runtime)
	attached := &claudeSyntheticSubagent{
		key:             child.Key,
		child:           child,
		runtime:         runtime,
		done:            done,
		activeToolUseID: strings.TrimSpace(ref.ParentToolUseID),
		durableID:       durable,
	}
	r.mu.Lock()
	r.children = append(r.children, attached)
	r.mu.Unlock()
	return attached
}

func (r *claudeSubagentRouter) bindKeys(child *claudeSyntheticSubagent, keys []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, key := range keys {
		if key != "" {
			r.byRef[key] = child
		}
	}
}

type claudeSubagentRef struct {
	ParentToolUseID string
	TaskID          string
	SubagentType    string
	TaskDescription string
}

func (r claudeSubagentRef) hasRef() bool {
	return strings.TrimSpace(r.ParentToolUseID) != "" || strings.TrimSpace(r.TaskID) != ""
}

func (r claudeSubagentRef) key() string {
	return firstNonEmptyString(r.ParentToolUseID, r.TaskID)
}

func (r claudeSubagentRef) durableKey() string {
	return firstNonEmptyString(r.TaskID, r.ParentToolUseID)
}

func (r claudeSubagentRef) keys() []string {
	keys := make([]string, 0, 2)
	if value := strings.TrimSpace(r.TaskID); value != "" {
		keys = append(keys, "task:"+value)
	}
	if value := strings.TrimSpace(r.ParentToolUseID); value != "" {
		keys = append(keys, "tool:"+value)
	}
	return keys
}

func claudeSubagentRefFromUpdate(update agenttypes.Event) claudeSubagentRef {
	switch data := update.Data.(type) {
	case agenttypes.MessageChunk:
		return claudeSubagentRef{
			ParentToolUseID: data.ParentToolUseID,
			TaskID:          data.TaskID,
			SubagentType:    data.SubagentType,
			TaskDescription: data.TaskDescription,
		}
	case agenttypes.ThoughtChunk:
		return claudeSubagentRef{
			ParentToolUseID: data.ParentToolUseID,
			TaskID:          data.TaskID,
			SubagentType:    data.SubagentType,
			TaskDescription: data.TaskDescription,
		}
	case agenttypes.MessageDone:
		return claudeSubagentRef{
			ParentToolUseID: data.ParentToolUseID,
			TaskID:          data.TaskID,
			SubagentType:    data.SubagentType,
			TaskDescription: data.TaskDescription,
		}
	case agenttypes.ContextUpdate:
		return claudeSubagentRef{
			ParentToolUseID: data.ParentToolUseID,
			TaskID:          data.TaskID,
			SubagentType:    data.SubagentType,
			TaskDescription: data.TaskDescription,
		}
	case agenttypes.ToolCall:
		return claudeSubagentRef{
			ParentToolUseID: stringMeta(data.Meta, "parentToolUseId"),
			TaskID:          stringMeta(data.Meta, "taskId"),
			SubagentType:    stringMeta(data.Meta, "subagentType"),
			TaskDescription: stringMeta(data.Meta, "taskDescription"),
		}
	default:
		return claudeSubagentRef{}
	}
}

func isClaudeParentTaskLifecycle(update agenttypes.Event) bool {
	if update.Type != agenttypes.EventTypeToolCall && update.Type != agenttypes.EventTypeToolUpdate {
		return false
	}
	toolCall, ok := update.Data.(agenttypes.ToolCall)
	return ok && toolCall.Kind == agenttypes.ToolKindTask && toolCall.RawType == "claude_task"
}

func isParentSendMessageCall(update agenttypes.Event) bool {
	if update.Type != agenttypes.EventTypeToolCall && update.Type != agenttypes.EventTypeToolUpdate {
		return false
	}
	toolCall, ok := update.Data.(agenttypes.ToolCall)
	if !ok {
		return false
	}
	// A parent SendMessage / send_message call carries taskId (target agent)
	// without belonging to another parentToolUseId.
	if parentID := stringMeta(toolCall.Meta, "parentToolUseId"); parentID != "" && parentID != strings.TrimSpace(toolCall.CallID) {
		return false
	}
	title := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(toolCall.Title), "_", ""))
	rawType := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(toolCall.RawType), "_", ""))
	return title == "sendmessage" || rawType == "sendmessage"
}

func toolCallFromUpdate(update agenttypes.Event) *agenttypes.ToolCall {
	toolCall, ok := update.Data.(agenttypes.ToolCall)
	if !ok {
		return nil
	}
	return &toolCall
}

func sourceCallID(toolCall *agenttypes.ToolCall) string {
	if toolCall == nil {
		return ""
	}
	return strings.TrimSpace(toolCall.CallID)
}

func sourceModel(toolCall *agenttypes.ToolCall) string {
	if toolCall == nil {
		return ""
	}
	return stringMeta(toolCall.Meta, "model")
}

func claudeSubagentSessionName(ref claudeSubagentRef, source *agenttypes.ToolCall) string {
	if value := strings.TrimSpace(ref.TaskDescription); value != "" {
		return truncateRunes(value, 48)
	}
	if source != nil {
		if value := strings.TrimSpace(source.Title); value != "" {
			return truncateRunes(value, 48)
		}
		if value := stringMeta(source.Meta, "prompt"); value != "" {
			return truncateRunes(value, 48)
		}
	}
	if value := strings.TrimSpace(ref.SubagentType); value != "" {
		return truncateRunes(value, 48)
	}
	return truncateRunes(ref.key(), 16)
}

type syntheticAgentSession struct {
	id       string
	onUpdate func(agenttypes.Event)
}

func (s *syntheticAgentSession) SendMessage(context.Context, string) error { return nil }
func (s *syntheticAgentSession) AnswerQuestion(context.Context, agenttypes.AskUserAnswer) error {
	return nil
}
func (s *syntheticAgentSession) CurrentModel() string                   { return "" }
func (s *syntheticAgentSession) SetModel(context.Context, string) error { return nil }
func (s *syntheticAgentSession) ListModels(context.Context) (agenttypes.ModelList, error) {
	return agenttypes.ModelList{}, nil
}
func (s *syntheticAgentSession) SetMode(context.Context, string) error   { return nil }
func (s *syntheticAgentSession) SetPlanMode(context.Context, bool) error { return nil }
func (s *syntheticAgentSession) ListModes(context.Context) (agenttypes.ModeList, error) {
	return agenttypes.ModeList{}, nil
}
func (s *syntheticAgentSession) ListCommands(context.Context) (agenttypes.CommandList, error) {
	return agenttypes.CommandList{}, nil
}
func (s *syntheticAgentSession) CancelCurrentTurn() error { return nil }
func (s *syntheticAgentSession) OnUpdate(onUpdate func(agenttypes.Event)) {
	s.onUpdate = onUpdate
}
func (s *syntheticAgentSession) SessionID() string { return s.id }
func (s *syntheticAgentSession) ContextWindow(context.Context) (agenttypes.ContextWindow, error) {
	return agenttypes.ContextWindow{}, nil
}
func (s *syntheticAgentSession) Close() error { return nil }
func (s *syntheticAgentSession) emit(event agenttypes.Event) {
	if s.onUpdate != nil {
		s.onUpdate(event)
	}
}

func (s *Service) ensureSubagentSessions(ctx context.Context, in subagentSessionInput) {
	if in.Parent == nil || in.Pool == nil || in.Manager == nil || in.ToolCall.RawType != "collabToolCall" {
		return
	}
	for _, receiverThreadID := range stringSliceMeta(in.ToolCall.Meta, "receiverThreadIds") {
		receiverThreadID = strings.TrimSpace(receiverThreadID)
		if receiverThreadID == "" {
			continue
		}
		child, err := s.ensureSubagentSession(ctx, in, receiverThreadID)
		if err != nil {
			log.Printf("[subagent] session.ensure.error root=%s parent=%s receiver=%s err=%v", in.RootID, in.Parent.Key, receiverThreadID, err)
			continue
		}
		if child != nil {
			s.startSubagentSubscription(in, child, receiverThreadID)
		}
	}
}

func (s *Service) ensureSubagentSession(ctx context.Context, in subagentSessionInput, receiverThreadID string) (*session.Session, error) {
	if existing, err := in.Manager.FindAgentBindingByAgentSession(ctx, in.Agent, receiverThreadID); err != nil {
		return nil, err
	} else if existing != nil {
		return in.Manager.Get(ctx, existing.SessionKey, 0)
	}
	child, err := in.Manager.Create(ctx, session.CreateInput{
		Type:             session.TypeChat,
		ParentSessionKey: in.Parent.Key,
		ParentToolCallID: in.ToolCall.CallID,
		Agent:            in.Agent,
		Model:            firstNonEmptyString(stringMeta(in.ToolCall.Meta, "model"), in.Model),
		PlanMode:         false,
		Name:             subagentSessionName(in.ToolCall, receiverThreadID),
	})
	if err != nil {
		return nil, err
	}
	if err := in.Manager.UpsertAgentBinding(ctx, session.AgentBinding{
		SessionKey:     child.Key,
		Agent:          in.Agent,
		AgentSessionID: receiverThreadID,
	}); err != nil {
		return nil, err
	}
	if in.OnCreated != nil {
		in.OnCreated(child)
	}
	return child, nil
}

func (s *Service) startSubagentSubscription(in subagentSessionInput, child *session.Session, receiverThreadID string) {
	key := in.RootID + ":" + child.Key + ":" + receiverThreadID
	if _, loaded := activeSubagentSubscriptions.LoadOrStore(key, struct{}{}); loaded {
		return
	}
	go func() {
		defer activeSubagentSubscriptions.Delete(key)
		ctx, cancel := context.WithCancel(in.Pool.Context())
		registerActiveTurn(in.RootID, child.Key, cancel)
		defer unregisterActiveTurn(in.RootID, child.Key)
		runtime, err := in.Pool.GetOrCreate(ctx, agenttypes.OpenSessionInput{
			SessionKey:     agentPoolSessionKey(child.Key, in.Agent),
			AgentName:      in.Agent,
			Model:          firstNonEmptyString(stringMeta(in.ToolCall.Meta, "model"), in.Model),
			Mode:           in.Mode,
			Effort:         firstNonEmptyString(stringMeta(in.ToolCall.Meta, "reasoningEffort"), in.Effort),
			FastService:    in.FastService,
			PlanMode:       false,
			RootPath:       in.RootAbs,
			AgentSessionID: receiverThreadID,
			AgentCtxSeq:    child.AgentCtxSeq[in.Agent],
		})
		if err != nil {
			log.Printf("[subagent] subscription.open.error root=%s session=%s receiver=%s err=%v", in.RootID, child.Key, receiverThreadID, err)
			return
		}
		finishUse := in.Pool.BeginSessionUse(agentPoolSessionKey(child.Key, in.Agent))
		defer finishUse()
		setActiveTurnSession(in.RootID, child.Key, runtime)
		subscriber, ok := runtime.(agenttypes.ThreadEventSubscriber)
		if !ok {
			log.Printf("[subagent] subscription.unsupported root=%s session=%s receiver=%s", in.RootID, child.Key, receiverThreadID)
			return
		}
		markDone := attachBackgroundSessionUpdates(ctx, in, child, runtime)
		if err := subscriber.SubscribeThreadEvents(ctx); err != nil && ctx.Err() == nil {
			log.Printf("[subagent] subscription.error root=%s session=%s receiver=%s err=%v", in.RootID, child.Key, receiverThreadID, err)
		}
		markDone()
	}()
}

func attachBackgroundSessionUpdates(ctx context.Context, in subagentSessionInput, child *session.Session, runtime agenttypes.Session) func() {
	childKey := child.Key
	// All turn state below is guarded by mu. The child runtime's stream
	// callback (router.Handle -> emit) and the FinishAll/FinishExcept done
	// callback run on different goroutines, so every handler mutation happens
	// in the same critical section that finish() uses to snapshot and reset the
	// buffers. Client emits and manager IO happen after unlocking so a blocking
	// emit never blocks other handlers or finish().
	var mu sync.Mutex
	var finishMu sync.Mutex
	responseText := ""
	plannedAssistantSeq := session.MaxExchangeSeq(child.Exchanges) + 1
	auxBuffer := make([]session.ExchangeAux, 0, 8)
	var thoughtBuffer strings.Builder
	lastResponseUpdateType := ""
	closed := false
	var lastContextWindow agenttypes.ContextWindow
	var lastTokenUsage *agenttypes.TokenUsage
	usageSeq := uint64(0)
	appliedUsageSeq := uint64(0)
	recordUsageLocked := func(contextWindow agenttypes.ContextWindow, usage *agenttypes.TokenUsage) {
		changed := false
		if contextWindow.TotalTokens > 0 {
			lastContextWindow = contextWindow
			changed = true
		}
		if usage != nil {
			copy := *usage
			lastTokenUsage = &copy
			changed = true
		}
		if changed {
			usageSeq++
		}
	}
	takeUsageLocked := func() (agenttypes.ContextWindow, *agenttypes.TokenUsage) {
		var usageCopy *agenttypes.TokenUsage
		if lastTokenUsage != nil {
			copy := *lastTokenUsage
			usageCopy = &copy
		}
		return lastContextWindow, usageCopy
	}
	consumeUsageLocked := func() (agenttypes.ContextWindow, *agenttypes.TokenUsage) {
		if usageSeq == appliedUsageSeq {
			return agenttypes.ContextWindow{}, nil
		}
		appliedUsageSeq = usageSeq
		contextWindow := lastContextWindow
		var usageCopy *agenttypes.TokenUsage
		if lastTokenUsage != nil {
			copy := *lastTokenUsage
			usageCopy = &copy
		}
		return contextWindow, usageCopy
	}
	currentThoughtID := ""
	seenToolCalls := make(map[string]bool)
	seenCompactIDs := make(map[string]bool)
	var blockTiming blockTimingTracker
	flushThoughtLocked := func() {
		thought := thoughtBuffer.String()
		if strings.TrimSpace(thought) == "" {
			thoughtBuffer.Reset()
			currentThoughtID = ""
			blockTiming.ResetThought()
			return
		}
		thoughtID := currentThoughtID
		thoughtDurationMs := blockTiming.FinishThought(time.Now())
		thoughtBuffer.Reset()
		currentThoughtID = ""
		auxBuffer = append(auxBuffer, session.ExchangeAux{
			Seq:               plannedAssistantSeq,
			Line:              currentAssistantLine(responseText),
			Thought:           thought,
			ThoughtID:         thoughtID,
			ThoughtDurationMs: thoughtDurationMs,
		})
	}
	finish := func(emit bool) {
		finishMu.Lock()
		defer finishMu.Unlock()
		mu.Lock()
		if closed && !emit {
			// A terminal done() already owns the final snapshot and persistence.
			mu.Unlock()
			return
		}
		flushThoughtLocked()
		textToPersist := responseText
		auxToPersist := append([]session.ExchangeAux(nil), auxBuffer...)
		hasExchange := textToPersist != "" || len(auxToPersist) > 0
		responseText = ""
		auxBuffer = auxBuffer[:0]
		lastResponseUpdateType = ""
		currentThoughtID = ""
		seenToolCalls = make(map[string]bool)
		seenCompactIDs = make(map[string]bool)
		blockTiming.ResetAll()
		contextWindow, tokenUsage := consumeUsageLocked()
		mu.Unlock()

		current := child
		defer in.Manager.ClearPendingExchangeAux(context.Background(), childKey)
		if latest, err := in.Manager.Get(ctx, childKey, 0); err == nil && latest != nil {
			current = latest
		}
		if !hasExchange {
			// No persistable assistant content: never write an empty exchange,
			// but still record usage/context metadata and advance turn state.
			if contextWindow.TotalTokens == 0 && tokenUsage == nil {
				return
			}
			if contextWindow.TotalTokens > 0 {
				if err := in.Manager.UpdateLastContextWindow(ctx, current, contextWindow); err != nil {
					log.Printf("[subagent] persist.context_window.error root=%s session=%s err=%v", in.RootID, childKey, err)
				}
			}
			if err := in.Manager.UpdateAgentState(ctx, current, in.Agent, contextLineCount(current.Exchanges), runtime.SessionID()); err != nil {
				log.Printf("[subagent] persist.agent_state.error root=%s session=%s err=%v", in.RootID, childKey, err)
			}
			mu.Lock()
			plannedAssistantSeq = session.MaxExchangeSeq(current.Exchanges) + 1
			mu.Unlock()
			if emit && in.OnUpdate != nil {
				in.OnUpdate(childKey, agenttypes.Event{
					Type: agenttypes.EventTypeMessageDone,
					Data: agenttypes.MessageDone{ContextWindow: contextWindow, TokenUsage: tokenUsage},
				})
			}
			return
		}
		exchangeCtx := session.WithExchangeTokenUsage(ctx, tokenUsage)
		// A reused subagent prompt can be seeded into the child while its turn is
		// still streaming, advancing MaxExchangeSeq after plannedAssistantSeq was
		// captured. Anchor this turn's aux to the agent exchange's real seq so
		// tool cards never attach to the freshly seeded user message.
		agentSeq := session.MaxExchangeSeq(current.Exchanges) + 1
		if err := in.Manager.AddExchangeForAgent(exchangeCtx, current, "agent", textToPersist, in.Agent, in.Mode, in.Effort, in.FastService); err != nil {
			log.Printf("[subagent] persist.agent.error root=%s session=%s err=%v", in.RootID, childKey, err)
			return
		}
		for _, aux := range dedupeExchangeAuxBuffer(auxToPersist) {
			aux = hydratePendingToolCallAux(ctx, in.Manager, childKey, aux)
			aux.Seq = agentSeq
			if err := in.Manager.AddExchangeAux(ctx, childKey, aux); err != nil {
				log.Printf("[subagent] persist.aux.error root=%s session=%s err=%v", in.RootID, childKey, err)
				return
			}
		}
		if refreshed, err := in.Manager.Get(ctx, childKey, 0); err == nil && refreshed != nil {
			current = refreshed
		}
		if contextWindow.TotalTokens > 0 {
			if err := in.Manager.UpdateLastContextWindow(ctx, current, contextWindow); err != nil {
				log.Printf("[subagent] persist.context_window.error root=%s session=%s err=%v", in.RootID, childKey, err)
			}
		}
		if err := in.Manager.UpdateAgentState(ctx, current, in.Agent, contextLineCount(current.Exchanges), runtime.SessionID()); err != nil {
			log.Printf("[subagent] persist.agent_state.error root=%s session=%s err=%v", in.RootID, childKey, err)
		}
		mu.Lock()
		plannedAssistantSeq = session.MaxExchangeSeq(current.Exchanges) + 1
		mu.Unlock()
		if emit && in.OnUpdate != nil {
			in.OnUpdate(childKey, agenttypes.Event{
				Type: agenttypes.EventTypeMessageDone,
				Data: agenttypes.MessageDone{ContextWindow: contextWindow, TokenUsage: tokenUsage},
			})
		}
	}
	runtime.OnUpdate(func(update agenttypes.Event) {
		mu.Lock()
		if closed {
			// Events racing with a terminal done() are dropped atomically so
			// they can never land in a half-reset turn that is never persisted.
			mu.Unlock()
			return
		}
		now := time.Now()
		toolCallSeenBefore := false
		if update.Type == agenttypes.EventTypeToolUpdate {
			if toolCall, ok := update.Data.(agenttypes.ToolCall); ok {
				toolCallSeenBefore = seenToolCalls[strings.TrimSpace(toolCall.CallID)]
			}
		}
		switch update.Type {
		case agenttypes.EventTypeThoughtChunk:
			if chunk, ok := update.Data.(agenttypes.ThoughtChunk); ok && chunk.Content != "" {
				if currentThoughtID == "" {
					currentThoughtID = "thought-" + randomHex(8)
				}
				chunk.ID = currentThoughtID
				blockTiming.OnThoughtChunk(&chunk, now)
				update.Data = chunk
				thoughtBuffer.WriteString(chunk.Content)
			}
		default:
			if isThoughtBoundary(update, seenToolCalls) {
				flushThoughtLocked()
			}
		}
		if update.Type == agenttypes.EventTypeToolCall || update.Type == agenttypes.EventTypeToolUpdate {
			if toolCall, ok := update.Data.(agenttypes.ToolCall); ok {
				blockTiming.OnToolEvent(&toolCall, now)
				update.Data = toolCall
			}
		}
		if update.Type == agenttypes.EventTypeContextUpdate {
			if contextUpdate, ok := update.Data.(agenttypes.ContextUpdate); ok {
				recordUsageLocked(contextUpdate.ContextWindow, contextUpdate.TokenUsage)
			}
		}
		if update.Type == agenttypes.EventTypeMessageDone {
			done, _ := update.Data.(agenttypes.MessageDone)
			recordUsageLocked(done.ContextWindow, done.TokenUsage)
			contextWindow, tokenUsage := takeUsageLocked()
			if done.ContextWindow.TotalTokens <= 0 {
				done.ContextWindow = contextWindow
			}
			if done.TokenUsage == nil {
				done.TokenUsage = tokenUsage
			}
			update.Data = done
		}
		clientUpdate := compactAgentUpdate(update)
		var pendingToolCalls []agenttypes.ToolCall
		if update.Type == agenttypes.EventTypeToolCall || update.Type == agenttypes.EventTypeToolUpdate {
			if toolCall, ok := update.Data.(agenttypes.ToolCall); ok {
				if shouldPersistToolCallAux(toolCall) {
					toolCallCopy := toolCall
					auxBuffer = append(auxBuffer, session.ExchangeAux{
						Seq:      plannedAssistantSeq,
						Line:     currentAssistantLine(responseText),
						ToolCall: &toolCallCopy,
					})
					pendingToolCalls = append(pendingToolCalls, toolCallCopy)
				}
			}
		}
		if update.Type == agenttypes.EventTypePlanUpdate {
			if plan, ok := update.Data.(agenttypes.PlanUpdate); ok && strings.TrimSpace(plan.Content) != "" {
				planCopy := plan
				auxBuffer = append(auxBuffer, session.ExchangeAux{
					Seq:  plannedAssistantSeq,
					Line: currentAssistantLine(responseText),
					Plan: &planCopy,
				})
			}
		}
		if update.Type == agenttypes.EventTypeTodoUpdate {
			if todo, ok := update.Data.(agenttypes.TodoUpdate); ok && len(todo.Items) > 0 {
				todoCopy := todo
				auxBuffer = append(auxBuffer, session.ExchangeAux{
					Seq:  plannedAssistantSeq,
					Line: currentAssistantLine(responseText),
					Todo: &todoCopy,
				})
			}
		}
		if update.Type == agenttypes.EventTypeTaskUpdate {
			if tasks, ok := update.Data.(agenttypes.TaskListUpdate); ok {
				tasksCopy := agenttypes.TaskListUpdate{Items: append([]agenttypes.TaskItem(nil), tasks.Items...)}
				auxBuffer = append(auxBuffer, session.ExchangeAux{
					Seq:   plannedAssistantSeq,
					Line:  currentAssistantLine(responseText),
					Tasks: &tasksCopy,
				})
			}
		}
		compactSeenBefore := false
		if update.Type == agenttypes.EventTypeCompact {
			if compact, ok := update.Data.(agenttypes.CompactNotice); ok {
				cid := strings.TrimSpace(compact.ID)
				if cid != "" {
					compactSeenBefore = seenCompactIDs[cid]
					seenCompactIDs[cid] = true
				}
				compactCopy := compact
				auxBuffer = append(auxBuffer, session.ExchangeAux{
					Seq:     plannedAssistantSeq,
					Line:    currentAssistantLine(responseText),
					Compact: &compactCopy,
				})
			}
		}
		if update.Type == agenttypes.EventTypeMessageChunk {
			if chunk, ok := update.Data.(agenttypes.MessageChunk); ok && chunk.Content != "" {
				responseText = appendResponseChunk(responseText, lastResponseUpdateType, chunk.Content)
				lastResponseUpdateType = string(update.Type)
			}
		} else if isResponseParagraphBoundary(update, false, toolCallSeenBefore || compactSeenBefore) {
			lastResponseUpdateType = string(update.Type)
		}
		mu.Unlock()

		for _, toolCall := range pendingToolCalls {
			toolCallCopy := toolCall
			_ = in.Manager.UpsertPendingExchangeAux(context.Background(), childKey, session.ExchangeAux{ToolCall: &toolCallCopy})
		}
		if update.Type != agenttypes.EventTypeMessageDone {
			if in.OnUpdate != nil {
				in.OnUpdate(childKey, clientUpdate)
			}
			return
		}
		finish(false)
		if in.OnUpdate != nil {
			in.OnUpdate(childKey, clientUpdate)
		}
	})
	var doneOnce sync.Once
	doneCh := make(chan struct{})
	return func() {
		doneOnce.Do(func() {
			mu.Lock()
			closed = true
			mu.Unlock()
			finish(true)
			close(doneCh)
		})
		<-doneCh
	}
}

func (s *Service) sendCommandMessage(ctx context.Context, in SendMessageInput, manager *session.Manager, current *session.Session) error {
	if strings.TrimSpace(in.Content) == "" {
		return errors.New("command required")
	}
	userTimestamp := sendMessageUserTimestamp(in, time.Now().UTC())
	root := manager.Root()
	rootAbs, err := root.RootDir()
	if err != nil {
		return err
	}
	callID := "cmd-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	plannedAssistantSeq := session.MaxExchangeSeq(current.Exchanges) + 2
	defer manager.ClearPendingExchangeAux(context.Background(), current.Key)
	startTool := agenttypes.ToolCall{
		CallID:    callID,
		Title:     in.Content,
		Status:    "running",
		Kind:      agenttypes.ToolKindExecute,
		RawType:   "commandExecution",
		StartedAt: time.Now().UnixMilli(),
		Meta: map[string]any{
			"source":       "userShell",
			"phase":        "start",
			"command":      in.Content,
			"cwd":          ".",
			"terminalCols": in.TerminalCols,
		},
	}
	upsertPendingCommandToolCall(manager, current.Key, startTool)
	if in.OnUpdate != nil {
		in.OnUpdate(agenttypes.Event{Type: agenttypes.EventTypeToolCall, Data: startTool})
	}

	proc, err := commandexec.StartInSession(ctx, commandexec.Options{
		Command:      in.Content,
		Cwd:          rootAbs,
		Shells:       configuredShells(s.Registry),
		Shell:        in.Shell,
		RootID:       in.RootID,
		Session:      current.Key,
		TerminalCols: in.TerminalCols,
	})
	if err != nil {
		log.Printf("[command] start.error root=%s session=%s command=%q err=%v", in.RootID, current.Key, in.Content, err)
		final := startTool
		final.Status = "failed"
		final.Meta = cloneMeta(final.Meta)
		final.Meta["phase"] = "final"
		final.Meta["exitCode"] = -1
		final.Meta["error"] = err.Error()
		final.Content = []agenttypes.ToolCallContentItem{{Type: "text", Text: err.Error()}}
		upsertPendingCommandToolCall(manager, current.Key, final)
		persistErr := persistCommandTurn(ctx, manager, current, in.Content, final, plannedAssistantSeq, userTimestamp)
		if in.OnUpdate != nil {
			in.OnUpdate(agenttypes.Event{Type: agenttypes.EventTypeToolUpdate, Data: final})
			in.OnUpdate(agenttypes.Event{Type: agenttypes.EventTypeMessageDone, Data: agenttypes.MessageDone{}})
		}
		if persistErr != nil {
			return persistErr
		}
		return err
	}

	limiter := commandexec.NewOutputLimiter()
	ticker := time.NewTicker(limiter.FlushEvery())
	defer ticker.Stop()
	done := make(chan commandexec.Result, 1)
	go func() {
		done <- proc.Wait()
	}()

	var result commandexec.Result
	var haveResult bool
	cancelStarted := false
	outputCh := proc.Output()
	for !haveResult {
		select {
		case chunk, ok := <-outputCh:
			if !ok {
				outputCh = nil
				continue
			}
			limiter.Write(chunk)
		case <-ticker.C:
			flushCommandOutput(in.OnUpdate, manager, current.Key, startTool, limiter)
			ticker.Reset(limiter.FlushEvery())
		case result = <-done:
			haveResult = true
		case <-ctx.Done():
			if !cancelStarted {
				cancelStarted = true
				go stopCommandProcess(proc)
			}
		}
	}
	drainCommandOutput(proc.Output(), limiter, 250*time.Millisecond)
	flushCommandOutput(in.OnUpdate, manager, current.Key, startTool, limiter)

	final := startTool
	final.Status = "success"
	if cancelStarted || ctx.Err() != nil {
		final.Status = "cancelled"
	} else if result.ExitCode != 0 {
		final.Status = "failed"
	}
	tail := limiter.Tail()
	persistedBytes := limiter.TailBytes()
	outputBytes := limiter.TotalBytes()
	text := string(tail)
	if strings.TrimSpace(result.Shell) != "" {
		if err := manager.UpdateShell(context.Background(), current, result.Shell); err != nil {
			log.Printf("[command] shell.update.error root=%s session=%s shell=%q err=%v", in.RootID, current.Key, result.Shell, err)
		}
	}
	if outputBytes > persistedBytes {
		text = fmt.Sprintf("[output truncated: showing last %d bytes of %d bytes]\n%s", persistedBytes, outputBytes, text)
	}
	final.DurationMs = result.Duration.Milliseconds()
	final.Meta = map[string]any{
		"source":         "userShell",
		"phase":          "final",
		"command":        in.Content,
		"cwd":            ".",
		"shell":          result.Shell,
		"exitCode":       result.ExitCode,
		"durationMs":     result.Duration.Milliseconds(),
		"outputBytes":    outputBytes,
		"persistedBytes": persistedBytes,
		"truncated":      outputBytes > persistedBytes,
		"truncation":     "tail",
		"terminalCols":   in.TerminalCols,
	}
	if cancelStarted || ctx.Err() != nil {
		final.Meta["cancelled"] = true
	}
	final.Content = []agenttypes.ToolCallContentItem{{Type: "text", Text: text}}
	upsertPendingCommandToolCall(manager, current.Key, final)
	persistErr := persistCommandTurn(context.Background(), manager, current, in.Content, final, plannedAssistantSeq, userTimestamp)
	if in.OnUpdate != nil {
		in.OnUpdate(agenttypes.Event{Type: agenttypes.EventTypeToolUpdate, Data: final})
		in.OnUpdate(agenttypes.Event{Type: agenttypes.EventTypeMessageDone, Data: agenttypes.MessageDone{}})
	}
	if persistErr != nil {
		log.Printf("[command] persist.error root=%s session=%s call=%s err=%v", in.RootID, current.Key, callID, persistErr)
		return persistErr
	}
	if final.Status == "success" || final.Status == "cancelled" {
		if err := UpsertCommandSuggestion(manager, CommandSuggestion{
			Command:        in.Content,
			Cwd:            ".",
			Shell:          result.Shell,
			RootID:         in.RootID,
			LastExitCode:   result.ExitCode,
			LastDurationMs: result.Duration.Milliseconds(),
			LastUsedAt:     result.FinishedAt,
		}); err != nil {
			log.Printf("[command/history] upsert.error root=%s session=%s err=%v", in.RootID, current.Key, err)
		}
	}
	return nil
}

func upsertPendingCommandToolCall(manager *session.Manager, sessionKey string, toolCall agenttypes.ToolCall) {
	if manager == nil || strings.TrimSpace(sessionKey) == "" || strings.TrimSpace(toolCall.CallID) == "" {
		return
	}
	toolCallCopy := toolCall
	_ = manager.UpsertPendingExchangeAux(context.Background(), sessionKey, session.ExchangeAux{ToolCall: &toolCallCopy})
}

func flushCommandOutput(onUpdate func(agenttypes.Event), manager *session.Manager, sessionKey string, base agenttypes.ToolCall, limiter *commandexec.OutputLimiter) {
	if limiter == nil {
		return
	}
	chunk, ok := limiter.Flush()
	if !ok {
		return
	}
	if manager != nil && strings.TrimSpace(sessionKey) != "" {
		pending := base
		pending.Status = "running"
		pending.Meta = cloneMeta(base.Meta)
		pending.Meta["phase"] = "stream"
		pending.Content = []agenttypes.ToolCallContentItem{{Type: "text", Text: string(limiter.Tail())}}
		upsertPendingCommandToolCall(manager, sessionKey, pending)
	}
	if onUpdate == nil {
		return
	}
	update := base
	update.Status = "running"
	update.Meta = map[string]any{
		"source":       "userShell",
		"phase":        "stream",
		"outputMode":   "ring",
		"skippedBytes": chunk.SkippedBytes,
	}
	update.Content = []agenttypes.ToolCallContentItem{{Type: "text", Text: chunk.Text}}
	onUpdate(agenttypes.Event{Type: agenttypes.EventTypeToolUpdate, Data: update})
}

func drainCommandOutput(output <-chan []byte, limiter *commandexec.OutputLimiter, maxWait time.Duration) {
	if output == nil || limiter == nil {
		return
	}
	timer := time.NewTimer(maxWait)
	defer timer.Stop()
	for {
		select {
		case chunk, ok := <-output:
			if !ok {
				return
			}
			if len(chunk) > 0 {
				limiter.Write(chunk)
			}
		case <-timer.C:
			return
		}
	}
}

func stopCommandProcess(proc commandexec.Process) {
	if proc == nil {
		return
	}
	_ = proc.Interrupt()
	time.Sleep(2 * time.Second)
	_ = proc.Terminate()
	time.Sleep(3 * time.Second)
	_ = proc.KillTree()
}

func configuredShells(registry Registry) []commandexec.ShellSpec {
	if registry == nil {
		return nil
	}
	pool := registry.GetAgentPool()
	if pool == nil {
		return nil
	}
	cfg := pool.Config()
	shells := make([]commandexec.ShellSpec, 0, len(cfg.Shells))
	for _, shell := range cfg.Shells {
		shells = append(shells, commandexec.ShellSpec{
			Command:       shell.Command,
			Args:          append([]string(nil), shell.Args...),
			LongShellArgs: append([]string(nil), shell.LongShellArgs...),
			CommandPrefix: shell.CommandPrefix,
		})
	}
	return shells
}

func persistCommandTurn(ctx context.Context, manager *session.Manager, current *session.Session, command string, final agenttypes.ToolCall, plannedAssistantSeq int, userTimestamp time.Time) error {
	if err := manager.AddExchangeForAgentAt(ctx, current, "user", command, "", "", "", "", userTimestamp); err != nil {
		return err
	}
	if err := manager.AddExchangeForAgent(ctx, current, "agent", "", "", "", "", ""); err != nil {
		return err
	}
	return manager.AddExchangeAux(ctx, current.Key, session.ExchangeAux{
		Seq:      plannedAssistantSeq,
		Line:     0,
		ToolCall: &final,
	})
}

func cloneMeta(meta map[string]any) map[string]any {
	out := make(map[string]any, len(meta))
	for k, v := range meta {
		out[k] = v
	}
	return out
}

type SendRecoveryInput struct {
	RootID             string
	SessionKey         string
	Manager            *session.Manager
	Current            *session.Session
	AgentName          string
	Model              string
	Mode               string
	Effort             string
	FastService        string
	PlanMode           bool
	RootAbs            string
	CurrentSession     agenttypes.Session
	Prompt             string
	SawAssistantChunk  bool
	SendWithAttachment func(agenttypes.Session, string) error
}

func (s *Service) recoverAgentTurn(ctx context.Context, in SendRecoveryInput) (agenttypes.Session, error) {
	if s == nil {
		return nil, errors.New("services not configured")
	}
	if in.Current == nil {
		return nil, errors.New("session required")
	}
	if in.Manager == nil {
		return nil, errors.New("session manager required")
	}
	if in.SendWithAttachment == nil {
		return nil, errors.New("send function required")
	}
	if in.CurrentSession == nil {
		return nil, errors.New("current session required")
	}

	var lastErr error
	for attempt := 1; attempt <= sessionRecoveryAttempts; attempt++ {
		if attempt > 1 {
			log.Printf("[session/recovery] wait root=%s session=%s agent=%s attempt=%d/%d delay=%s", in.RootID, in.SessionKey, in.AgentName, attempt, sessionRecoveryAttempts, sessionRecoveryDelay)
			if err := waitForRecoveryDelay(ctx, sessionRecoveryDelay); err != nil {
				return nil, err
			}
		}

		sess := in.CurrentSession
		recoveryMessage := in.Prompt
		recoveryAction := "resend_prompt"
		if in.SawAssistantChunk {
			recoveryMessage = "continue"
			recoveryAction = "continue"
		}
		log.Printf("[session/recovery] send.start root=%s session=%s agent=%s attempt=%d/%d action=%s", in.RootID, in.SessionKey, in.AgentName, attempt, sessionRecoveryAttempts, recoveryAction)
		if err := in.SendWithAttachment(sess, recoveryMessage); err != nil {
			if isCanceledTurnError(err) || ctx.Err() != nil {
				return nil, err
			}
			if isNonRecoverableAgentError(err) {
				log.Printf("[session/recovery] send.non_recoverable root=%s session=%s agent=%s attempt=%d/%d action=%s err=%v", in.RootID, in.SessionKey, in.AgentName, attempt, sessionRecoveryAttempts, recoveryAction, err)
				return nil, err
			}
			lastErr = err
			log.Printf("[session/recovery] send.failed root=%s session=%s agent=%s attempt=%d/%d action=%s err=%v", in.RootID, in.SessionKey, in.AgentName, attempt, sessionRecoveryAttempts, recoveryAction, err)
			continue
		}
		log.Printf("[session/recovery] send.done root=%s session=%s agent=%s attempt=%d/%d action=%s", in.RootID, in.SessionKey, in.AgentName, attempt, sessionRecoveryAttempts, recoveryAction)
		return sess, nil
	}
	if lastErr == nil {
		lastErr = errors.New("agent recovery failed")
	}
	return nil, lastErr
}

func waitForRecoveryDelay(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (s *Service) AnswerQuestion(ctx context.Context, in AnswerQuestionInput) (AnswerQuestionOutput, error) {
	if err := s.ensureRegistry(); err != nil {
		return AnswerQuestionOutput{}, err
	}
	sessionKey := strings.TrimSpace(in.SessionKey)
	if sessionKey == "" {
		return AnswerQuestionOutput{}, errors.New("session key required")
	}
	answerLock := getQuestionAnswerLock(activeTurnKey(in.RootID, sessionKey))
	answerLock.Lock()
	defer answerLock.Unlock()
	manager, err := s.Registry.GetSessionManager(in.RootID)
	if err != nil {
		return AnswerQuestionOutput{}, err
	}
	agentName := strings.TrimSpace(in.Agent)
	if agentName == "" {
		agentName = ActiveTurnAgent(in.RootID, sessionKey)
	}
	if agentName == "" {
		current, err := manager.Get(ctx, sessionKey, 0)
		if err != nil {
			return AnswerQuestionOutput{}, err
		}
		if current == nil {
			return AnswerQuestionOutput{}, errors.New("session not found")
		}
		agentName = strings.TrimSpace(session.InferAgentFromSession(current))
		if agentName == "" && strings.TrimSpace(current.ParentSessionKey) != "" {
			agentName = ActiveTurnAgent(in.RootID, current.ParentSessionKey)
		}
	}
	if agentName == "" {
		return AnswerQuestionOutput{}, errors.New("agent required")
	}
	answer := agenttypes.AskUserAnswer{
		ToolUseID: strings.TrimSpace(in.ToolUseID),
		Answers:   in.Answers,
	}
	toolCall, err := pendingAskUserToolCall(ctx, manager, sessionKey, answer.ToolUseID)
	if err != nil {
		return AnswerQuestionOutput{}, err
	}
	if isAsyncAskUserToolCall(*toolCall) {
		content, err := asyncAskUserAnswerMessage(*toolCall, answer.Answers)
		if err != nil {
			return AnswerQuestionOutput{}, err
		}
		if in.OnStart != nil || in.OnUpdate != nil {
			current, err := manager.Get(ctx, sessionKey, 0)
			if err != nil {
				return AnswerQuestionOutput{}, err
			}
			if current == nil {
				return AnswerQuestionOutput{}, errors.New("session not found")
			}
			mode, effort, fastService := lastSessionRuntimeSettings(current)
			planMode := current.PlanMode
			if err := s.SendMessage(ctx, SendMessageInput{
				RootID:      in.RootID,
				Key:         sessionKey,
				Agent:       agentName,
				Model:       current.Model,
				Mode:        mode,
				Effort:      effort,
				FastService: fastService,
				PlanMode:    &planMode,
				Content:     content,
				OnStart: func(start MessageStart) {
					if in.OnStart != nil {
						in.OnStart(content, start)
					}
				},
				OnUpdate: in.OnUpdate,
			}); err != nil {
				return AnswerQuestionOutput{}, err
			}
			if err := manager.MarkPendingAskUserAnswered(ctx, sessionKey, answer.ToolUseID, answer.Answers, time.Now()); err != nil {
				return AnswerQuestionOutput{}, err
			}
			return AnswerQuestionOutput{}, nil
		}
		followUp, err := s.prepareAsyncAskUserFollowUp(ctx, manager, in.RootID, sessionKey, agentName, answer, content)
		if err != nil {
			return AnswerQuestionOutput{}, err
		}
		return AnswerQuestionOutput{FollowUp: followUp}, nil
	}
	pool := s.Registry.GetAgentPool()
	if pool == nil {
		return AnswerQuestionOutput{}, errors.New("agent pool unavailable")
	}
	sess, err := resolveAnswerRuntimeSession(ctx, manager, sessionKey, agentName, pool)
	if err != nil {
		return AnswerQuestionOutput{}, err
	}
	// Deliver first: a failed delivery must not leave the pending tool call
	// marked as answered, otherwise the question can never be retried.
	if err := sess.AnswerQuestion(ctx, answer); err != nil {
		if !errors.Is(err, agenttypes.ErrAskUserUnsupported) {
			return AnswerQuestionOutput{}, err
		}
		followUp, err := s.prepareAskUserFollowUp(ctx, sess, manager, in.RootID, sessionKey, agentName, answer)
		if err != nil {
			return AnswerQuestionOutput{}, err
		}
		return AnswerQuestionOutput{FollowUp: followUp}, nil
	}
	if err := manager.MarkPendingAskUserAnswered(ctx, sessionKey, answer.ToolUseID, answer.Answers, time.Now()); err != nil {
		log.Printf("[session.answer_question] mark.error root=%s session=%s tool=%s err=%v", strings.TrimSpace(in.RootID), sessionKey, answer.ToolUseID, err)
	}
	return AnswerQuestionOutput{}, nil
}

func (s *Service) prepareAsyncAskUserFollowUp(ctx context.Context, manager *session.Manager, rootID, sessionKey, agentName string, answer agenttypes.AskUserAnswer, content string) (*AskUserFollowUp, error) {
	answers := cleanAskUserAnswers(answer.Answers)
	answeredAt := time.Now().UTC()
	if err := manager.MarkPendingAskUserAnswered(ctx, sessionKey, answer.ToolUseID, answers, answeredAt); err != nil {
		log.Printf("[session.answer_question] pending.mark.skipped root=%s session=%s tool=%s err=%v", strings.TrimSpace(rootID), sessionKey, answer.ToolUseID, err)
	}
	if err := manager.UpdateExchangeAuxToolCall(ctx, sessionKey, answer.ToolUseID, func(call *agenttypes.ToolCall) {
		call.Kind = agenttypes.ToolKindAskUser
		call.Status = "complete"
		if call.Meta == nil {
			call.Meta = make(map[string]any)
		}
		call.Meta["answers"] = answers
		call.Meta["answeredAt"] = answeredAt.Format(time.RFC3339Nano)
	}); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("[session.answer_question] persist.error root=%s session=%s tool=%s err=%v", strings.TrimSpace(rootID), sessionKey, answer.ToolUseID, err)
	}
	current, err := manager.Get(ctx, sessionKey, 0)
	if err != nil {
		return nil, err
	}
	if current == nil {
		return nil, errors.New("session not found")
	}
	mode, effort, fastService := lastSessionRuntimeSettings(current)
	model := resolveSessionExchangeModel(current)
	if model == "" {
		model = strings.TrimSpace(current.Model)
	}
	return &AskUserFollowUp{
		Agent:       agentName,
		Model:       model,
		Mode:        mode,
		Effort:      effort,
		FastService: fastService,
		Content:     content,
	}, nil
}

// prepareAskUserFollowUp handles runtimes (currently ACP) that cannot resolve
// a pending ask-user tool call in place: the answer goes out as the next user
// turn, the only client-to-agent channel those protocols expose. The transport
// delivers the returned message through its normal pipeline so it streams,
// queues behind a running turn and broadcasts done like any other send.
func (s *Service) prepareAskUserFollowUp(ctx context.Context, runtime agenttypes.Session, manager *session.Manager, rootID, sessionKey, agentName string, answer agenttypes.AskUserAnswer) (*AskUserFollowUp, error) {
	answers := cleanAskUserAnswers(answer.Answers)
	if len(answers) == 0 {
		return nil, errors.New("answers required")
	}
	toolCall, err := pendingAskUserToolCall(ctx, manager, sessionKey, answer.ToolUseID)
	if err != nil {
		return nil, err
	}
	answeredAt := time.Now().UTC()
	content := buildAskUserAnswerMessage(agenttypes.AskUserQuestionsFromMeta(toolCall.Meta), answers)
	if err := manager.MarkPendingAskUserAnswered(ctx, sessionKey, answer.ToolUseID, answers, answeredAt); err != nil {
		return nil, err
	}
	if err := manager.UpdateExchangeAuxToolCall(ctx, sessionKey, answer.ToolUseID, func(call *agenttypes.ToolCall) {
		call.Kind = agenttypes.ToolKindAskUser
		call.Status = "complete"
		if call.Meta == nil {
			call.Meta = make(map[string]any)
		}
		call.Meta["answers"] = answers
		call.Meta["answeredAt"] = answeredAt.Format(time.RFC3339Nano)
	}); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("[session.answer_question] persist.error root=%s session=%s tool=%s err=%v", strings.TrimSpace(rootID), sessionKey, answer.ToolUseID, err)
	}
	followUp := &AskUserFollowUp{
		Agent:   agentName,
		Content: content,
	}
	// Keep the current runtime settings: leaving Model empty would let the
	// agent's default model replace the one the conversation was using.
	if runtime != nil {
		followUp.Model = strings.TrimSpace(runtime.CurrentModel())
		if modes, err := runtime.ListModes(ctx); err == nil {
			followUp.Mode = strings.TrimSpace(modes.CurrentModeID)
		}
	}
	if current, err := manager.Get(ctx, sessionKey, 0); err == nil && current != nil {
		if followUp.Model == "" {
			followUp.Model = resolveSessionExchangeModel(current)
			if followUp.Model == "" {
				followUp.Model = strings.TrimSpace(current.Model)
			}
		}
		if followUp.Mode == "" {
			followUp.Mode = resolveSessionExchangeMode(current)
		}
		followUp.Effort = session.InferEffortFromSession(current)
		followUp.FastService = inferFastServiceFromSession(current)
	}
	return followUp, nil
}

// pendingAskUserToolCall verifies that toolUseID names a pending ask_user card
// before an answer can mutate the card or go out as a follow-up message.
func pendingAskUserToolCall(ctx context.Context, manager *session.Manager, sessionKey, toolUseID string) (*agenttypes.ToolCall, error) {
	if manager == nil {
		return nil, errors.New("session manager unavailable")
	}
	toolUseID = strings.TrimSpace(toolUseID)
	if toolUseID == "" {
		return nil, errors.New("tool call id required")
	}
	toolCall, err := manager.GetFullToolCall(ctx, sessionKey, toolUseID)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("question is not pending")
		}
		return nil, err
	}
	if toolCall == nil {
		return nil, errors.New("question is not pending")
	}
	if toolCall.Kind != agenttypes.ToolKindAskUser {
		return nil, errors.New("tool call is not ask_user")
	}
	switch strings.ToLower(strings.TrimSpace(toolCall.Status)) {
	case "complete", "completed":
		return nil, errors.New("question has already been answered")
	}
	if isTerminalToolCallStatus(toolCall.Status) {
		return nil, errors.New("question is not pending")
	}
	return toolCall, nil
}

func isAsyncAskUserToolCall(toolCall agenttypes.ToolCall) bool {
	if strings.EqualFold(strings.TrimSpace(toolCall.RawType), "request_user_input_async") {
		return true
	}
	async, _ := toolCall.Meta["async"].(bool)
	return async
}

func asyncAskUserAnswerMessage(toolCall agenttypes.ToolCall, answers map[string]string) (string, error) {
	rawQuestions, ok := toolCall.Meta["questions"]
	if !ok {
		return "", errors.New("async ask user question metadata missing")
	}
	encoded, err := json.Marshal(rawQuestions)
	if err != nil {
		return "", fmt.Errorf("encode async ask user questions: %w", err)
	}
	var questions []agenttypes.AskUserQuestionItem
	if err := json.Unmarshal(encoded, &questions); err != nil {
		return "", fmt.Errorf("decode async ask user questions: %w", err)
	}
	if len(questions) == 0 {
		return "", errors.New("async ask user questions are empty")
	}
	lines := make([]string, 0, len(questions))
	for index, question := range questions {
		answer := strings.TrimSpace(answers[fmt.Sprintf("q_%d", index)])
		if answer == "" {
			return "", fmt.Errorf("answer required for question %d", index+1)
		}
		title := strings.TrimSpace(question.Question)
		if title == "" {
			title = strings.TrimSpace(question.Header)
		}
		if title == "" {
			title = fmt.Sprintf("Question %d", index+1)
		}
		lines = append(lines, fmt.Sprintf("- %s: %s", title, answer))
	}
	return "Answers to your questions:\n" + strings.Join(lines, "\n"), nil
}

func lastSessionRuntimeSettings(current *session.Session) (mode, effort, fastService string) {
	if current == nil {
		return "", "", ""
	}
	for index := len(current.Exchanges) - 1; index >= 0; index-- {
		exchange := current.Exchanges[index]
		if mode == "" {
			mode = strings.TrimSpace(exchange.Mode)
		}
		if effort == "" {
			effort = strings.TrimSpace(exchange.Effort)
		}
		if fastService == "" {
			fastService = strings.TrimSpace(exchange.FastService)
		}
		if mode != "" && effort != "" && fastService != "" {
			break
		}
	}
	return mode, effort, fastService
}

// buildAskUserAnswerMessage renders recorded answers as a user message. Keys
// follow the q_<index> convention used by the question card; question text is
// accepted as a fallback key.
func buildAskUserAnswerMessage(questions []agenttypes.AskUserQuestionItem, answers map[string]string) string {
	lines := []string{"回答你刚才的提问："}
	used := make(map[string]struct{}, len(answers))
	for index, question := range questions {
		key := fmt.Sprintf("q_%d", index)
		value, ok := answers[key]
		if !ok || strings.TrimSpace(value) == "" {
			questionText := strings.TrimSpace(question.Question)
			if questionText != "" {
				value, ok = answers[questionText]
			}
		}
		if !ok || strings.TrimSpace(value) == "" {
			continue
		}
		used[key] = struct{}{}
		used[strings.TrimSpace(question.Question)] = struct{}{}
		title := strings.TrimSpace(question.Question)
		if title == "" {
			title = strings.TrimSpace(question.Header)
		}
		if title == "" {
			title = key
		}
		lines = append(lines, fmt.Sprintf("%d. %s", index+1, title), "答："+value)
	}
	extraKeys := make([]string, 0, len(answers))
	for key, value := range answers {
		if _, ok := used[key]; ok {
			continue
		}
		if strings.TrimSpace(value) == "" {
			continue
		}
		extraKeys = append(extraKeys, key)
	}
	sort.Strings(extraKeys)
	for _, key := range extraKeys {
		lines = append(lines, key+"："+answers[key])
	}
	return strings.Join(lines, "\n")
}

func cleanAskUserAnswers(answers map[string]string) map[string]string {
	out := make(map[string]string, len(answers))
	for key, value := range answers {
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if key != "" && value != "" {
			out[key] = value
		}
	}
	return out
}

// resolveAnswerRuntimeSession returns the live agent runtime that owns a
// question. Synthetic Claude subagent sessions only exist as child records in
// the session manager; their question waiters live on the parent runtime, so
// walk up the parent chain until a pooled runtime is found.
func resolveAnswerRuntimeSession(ctx context.Context, manager *session.Manager, sessionKey, agentName string, pool *agent.Pool) (agenttypes.Session, error) {
	key := strings.TrimSpace(sessionKey)
	for depth := 0; key != "" && depth < 16; depth++ {
		if sess, ok := pool.Get(agentPoolSessionKey(key, agentName)); ok {
			return sess, nil
		}
		current, err := manager.Get(ctx, key, 0)
		if err != nil {
			return nil, err
		}
		key = strings.TrimSpace(current.ParentSessionKey)
	}
	return nil, errors.New("agent session not found")
}

func currentAssistantLine(responseText string) int {
	// Anchor auxiliary events after the last text line, before trailing empty
	// lines that may be filled by subsequent chunks. Leave the response intact.
	responseText = strings.TrimRight(responseText, "\n")
	if responseText == "" {
		return 0
	}
	return strings.Count(responseText, "\n") + 1
}

func hydratePendingToolCallAux(ctx context.Context, manager *session.Manager, sessionKey string, aux session.ExchangeAux) session.ExchangeAux {
	if manager == nil || aux.ToolCall == nil || strings.TrimSpace(aux.ToolCall.CallID) == "" {
		return aux
	}
	if aux.ToolCall.Kind != agenttypes.ToolKindAskUser {
		return aux
	}
	latest, err := manager.GetFullToolCall(ctx, sessionKey, aux.ToolCall.CallID)
	if err != nil || latest == nil {
		return aux
	}
	if latest.Kind != agenttypes.ToolKindAskUser {
		return aux
	}
	toolCall := *latest
	aux.ToolCall = &toolCall
	return aux
}

// Tool calls are streamed as a start event plus one or more completion
// updates, so the buffer holds several entries for the same call. Collapse
// them into the latest state, but keep the slot of the *first* event: thoughts
// are flushed when a tool event arrives, so anchoring a card at its completion
// moved it below the thinking it had produced (and parallel calls came back in
// completion order after a reload even though the live transcript shows each
// card where it was invoked). Todo, plan and compact entries are pure state
// updates; they keep their last slot so the newest state stays at the end.
func dedupeExchangeAuxBuffer(items []session.ExchangeAux) []session.ExchangeAux {
	if len(items) == 0 {
		return nil
	}
	latestToolCalls := make(map[string]agenttypes.ToolCall, len(items))
	firstToolCallIndex := make(map[string]int, len(items))
	lastTodoIndex := -1
	lastTasksIndex := -1
	lastPlanIndex := make(map[string]int, len(items))
	firstCompactIndex := make(map[string]int, len(items))
	latestCompact := make(map[string]agenttypes.CompactNotice, len(items))
	firstSteerIndex := make(map[string]int, len(items))
	latestSteer := make(map[string]session.SteerUserAux, len(items))
	for index, item := range items {
		if item.SteerUser != nil {
			steerID := strings.TrimSpace(item.SteerUser.ID)
			if steerID != "" {
				latestSteer[steerID] = *item.SteerUser
				if _, ok := firstSteerIndex[steerID]; !ok {
					firstSteerIndex[steerID] = index
				}
			}
		}
		if item.ToolCall != nil {
			callID := strings.TrimSpace(item.ToolCall.CallID)
			if callID != "" {
				latest := *item.ToolCall
				if existing, ok := latestToolCalls[callID]; ok {
					latest = mergeBufferedToolCall(existing, latest)
				}
				latestToolCalls[callID] = latest
				if _, ok := firstToolCallIndex[callID]; !ok {
					firstToolCallIndex[callID] = index
				}
			}
		}
		if item.Todo != nil || (item.ToolCall != nil && item.ToolCall.Kind == agenttypes.ToolKindTodo) {
			lastTodoIndex = index
		}
		if item.Tasks != nil {
			lastTasksIndex = index
		}
		if item.Plan != nil {
			if planID := strings.TrimSpace(item.Plan.ID); planID != "" {
				lastPlanIndex[planID] = index
			}
		}
		if item.Compact != nil {
			if compactID := strings.TrimSpace(item.Compact.ID); compactID != "" {
				latest := *item.Compact
				if existing, ok := latestCompact[compactID]; ok {
					latest = agenttypes.MergeCompactNotice(existing, latest)
				}
				latestCompact[compactID] = latest
				if _, ok := firstCompactIndex[compactID]; !ok {
					firstCompactIndex[compactID] = index
				}
			}
		}
	}
	out := make([]session.ExchangeAux, 0, len(items))
	for index, item := range items {
		if item.ToolCall != nil {
			callID := strings.TrimSpace(item.ToolCall.CallID)
			isTodo := item.ToolCall.Kind == agenttypes.ToolKindTodo
			if callID != "" && !isTodo {
				if firstToolCallIndex[callID] != index {
					continue
				}
				latest := latestToolCalls[callID]
				item.ToolCall = &latest
			}
			if callID != "" && isTodo && index == lastTodoIndex {
				latest := latestToolCalls[callID]
				item.ToolCall = &latest
			}
		}
		if (item.Todo != nil || (item.ToolCall != nil && item.ToolCall.Kind == agenttypes.ToolKindTodo)) && index != lastTodoIndex {
			continue
		}
		if item.Tasks != nil && index != lastTasksIndex {
			continue
		}
		if item.Plan != nil {
			if planID := strings.TrimSpace(item.Plan.ID); planID != "" && lastPlanIndex[planID] != index {
				continue
			}
		}
		if item.Compact != nil {
			if compactID := strings.TrimSpace(item.Compact.ID); compactID != "" {
				if firstCompactIndex[compactID] != index {
					continue
				}
				latest := latestCompact[compactID]
				item.Compact = &latest
			}
		}
		if item.SteerUser != nil {
			if steerID := strings.TrimSpace(item.SteerUser.ID); steerID != "" {
				if firstSteerIndex[steerID] != index {
					continue
				}
				latest := latestSteer[steerID]
				item.SteerUser = &latest
			}
		}
		out = append(out, item)
	}
	return out
}

// isThoughtBoundary reports whether an update starts or ends a visible
// transcript item, which is where a thought group must be split. Progress
// heartbeats and repeated state snapshots are not visible boundaries; flushing
// on them splits a single thinking stream into many blocks.
func isThoughtBoundary(update agenttypes.Event, seenToolCalls map[string]bool) bool {
	switch update.Type {
	case agenttypes.EventTypeMessageChunk, agenttypes.EventTypeMessageDone:
		return true
	case agenttypes.EventTypeToolCall:
		if toolCall, ok := update.Data.(agenttypes.ToolCall); ok {
			if callID := strings.TrimSpace(toolCall.CallID); callID != "" {
				seenToolCalls[callID] = true
			}
		}
		return true
	case agenttypes.EventTypeToolUpdate:
		toolCall, ok := update.Data.(agenttypes.ToolCall)
		if !ok {
			return true
		}
		if !shouldPersistToolCallAux(toolCall) {
			// Heartbeats such as claude_task/task_progress never render a
			// card, so they must not split the thinking stream.
			return false
		}
		callID := strings.TrimSpace(toolCall.CallID)
		firstUpdate := callID != "" && !seenToolCalls[callID]
		if callID != "" {
			seenToolCalls[callID] = true
		}
		return firstUpdate || isTerminalToolStatus(toolCall.Status)
	default:
		return false
	}
}

func isTerminalToolStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "", "running", "pending", "in_progress":
		return false
	default:
		return true
	}
}

func shouldPersistToolCallAux(toolCall agenttypes.ToolCall) bool {
	if toolCall.RawType != "claude_task" {
		return true
	}
	return strings.TrimSpace(stringMeta(toolCall.Meta, "subtype")) != "task_progress"
}

func mergeBufferedToolCall(base, next agenttypes.ToolCall) agenttypes.ToolCall {
	merged := base
	if strings.TrimSpace(next.CallID) != "" {
		merged.CallID = next.CallID
	}
	if strings.TrimSpace(next.Title) != "" {
		merged.Title = next.Title
	}
	if strings.TrimSpace(next.Status) != "" {
		merged.Status = next.Status
	}
	if next.Kind != "" && !(base.Kind == agenttypes.ToolKindAskUser && next.Kind == agenttypes.ToolKindOther) {
		merged.Kind = next.Kind
	}
	if len(next.Content) > 0 {
		merged.Content = append([]agenttypes.ToolCallContentItem(nil), next.Content...)
	}
	if len(next.Locations) > 0 {
		merged.Locations = append([]agenttypes.ToolCallLocation(nil), next.Locations...)
	}
	if strings.TrimSpace(next.RawType) != "" {
		merged.RawType = next.RawType
	}
	if base.StartedAt > 0 && next.StartedAt > 0 {
		if next.StartedAt < base.StartedAt {
			merged.StartedAt = next.StartedAt
		} else {
			merged.StartedAt = base.StartedAt
		}
	} else if base.StartedAt > 0 {
		merged.StartedAt = base.StartedAt
	} else if next.StartedAt > 0 {
		merged.StartedAt = next.StartedAt
	}
	if next.DurationMs > 0 {
		merged.DurationMs = next.DurationMs
	} else if base.DurationMs > 0 {
		merged.DurationMs = base.DurationMs
	}
	if len(base.Meta) > 0 || len(next.Meta) > 0 {
		merged.Meta = make(map[string]any, len(base.Meta)+len(next.Meta))
		for key, value := range base.Meta {
			merged.Meta[key] = value
		}
		for key, value := range next.Meta {
			merged.Meta[key] = value
		}
		if stringMeta(base.Meta, "taskTool") == "TaskCreate" && stringMeta(next.Meta, "taskTool") == "TaskUpdate" {
			merged.Meta["taskTool"] = "TaskCreate"
		}
	}
	return merged
}

// isResponseParagraphBoundary reports whether an auxiliary event represents a
// visible block boundary between assistant text chunks so appendResponseChunk
// should insert a blank line before subsequent text. Folded updates for a prior
// turn's tool card, non-persisted heartbeats (e.g. task_progress), empty
// thought/todo/task/plan payloads, updates for an already-emitted tool card,
// and post-token backfills for an already-emitted compact notice must not split
// a streaming sentence or Markdown link.
func isResponseParagraphBoundary(update agenttypes.Event, foldedToolUpdate bool, seenBefore bool) bool {
	if foldedToolUpdate {
		return false
	}
	switch update.Type {
	case agenttypes.EventTypeThoughtChunk:
		chunk, ok := update.Data.(agenttypes.ThoughtChunk)
		return ok && chunk.Content != ""
	case agenttypes.EventTypeToolCall:
		return true
	case agenttypes.EventTypeTodoUpdate:
		todo, ok := update.Data.(agenttypes.TodoUpdate)
		return ok && len(todo.Items) > 0
	case agenttypes.EventTypeTaskUpdate:
		tasks, ok := update.Data.(agenttypes.TaskListUpdate)
		return ok && len(tasks.Items) > 0
	case agenttypes.EventTypePlanUpdate:
		plan, ok := update.Data.(agenttypes.PlanUpdate)
		return ok && strings.TrimSpace(plan.Content) != ""
	case agenttypes.EventTypeCompact:
		compact, ok := update.Data.(agenttypes.CompactNotice)
		if !ok {
			return true
		}
		// A second EventTypeCompact with the same ID (e.g. async PostTokens
		// backfill from stream contextWindowUsage) updates the existing compact
		// card in place and must not split streaming text.
		return !seenBefore || strings.EqualFold(compact.Status, "running")
	case agenttypes.EventTypeToolUpdate:
		toolCall, ok := update.Data.(agenttypes.ToolCall)
		if !ok {
			return true
		}
		if !shouldPersistToolCallAux(toolCall) {
			return false
		}
		// An already-seen tool already established a paragraph boundary on its
		// initial ToolCall/ToolUpdate; subsequent async or background updates
		// arriving mid-sentence must not break streaming text.
		return !seenBefore
	default:
		return false
	}
}

func needsResponseParagraphSeparator(responseText, lastResponseUpdateType string) bool {
	return responseText != "" &&
		(lastResponseUpdateType == string(agenttypes.EventTypeThoughtChunk) ||
			lastResponseUpdateType == string(agenttypes.EventTypeToolCall) ||
			lastResponseUpdateType == string(agenttypes.EventTypeToolUpdate) ||
			lastResponseUpdateType == string(agenttypes.EventTypeTodoUpdate) ||
			lastResponseUpdateType == string(agenttypes.EventTypeTaskUpdate) ||
			lastResponseUpdateType == string(agenttypes.EventTypePlanUpdate) ||
			lastResponseUpdateType == string(agenttypes.EventTypeCompact) ||
			lastResponseUpdateType == string(agenttypes.EventTypeSteerUser)) &&
		!strings.HasSuffix(responseText, "\n\n") &&
		!strings.HasSuffix(responseText, "\n")
}

func appendResponseChunk(responseText, lastResponseUpdateType, chunk string) string {
	if needsResponseParagraphSeparator(responseText, lastResponseUpdateType) {
		responseText += "\n\n"
	}
	return responseText + chunk
}

func randomHex(bytes int) string {
	if bytes <= 0 {
		return ""
	}
	buf := make([]byte, bytes)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

func subagentSessionName(toolCall agenttypes.ToolCall, receiverThreadID string) string {
	if prompt := stringMeta(toolCall.Meta, "prompt"); prompt != "" {
		return truncateRunes(prompt, 48)
	}
	return truncateRunes(receiverThreadID, 16)
}

func stringMeta(meta map[string]any, key string) string {
	if meta == nil {
		return ""
	}
	value, _ := meta[key].(string)
	return strings.TrimSpace(value)
}

func stringSliceMeta(meta map[string]any, key string) []string {
	if meta == nil {
		return nil
	}
	switch value := meta[key].(type) {
	case []string:
		return append([]string(nil), value...)
	case []any:
		out := make([]string, 0, len(value))
		for _, item := range value {
			if text, ok := item.(string); ok && strings.TrimSpace(text) != "" {
				out = append(out, strings.TrimSpace(text))
			}
		}
		return out
	default:
		return nil
	}
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func truncateRunes(value string, limit int) string {
	runes := []rune(strings.TrimSpace(value))
	if limit <= 0 || len(runes) <= limit {
		return string(runes)
	}
	return string(runes[:limit]) + "..."
}

type pathNormalizer interface {
	NormalizePath(string) (string, error)
}

func normalizeAgentUpdatePaths(root pathNormalizer, update agenttypes.Event) agenttypes.Event {
	if root == nil {
		return update
	}
	toolCall, ok := update.Data.(agenttypes.ToolCall)
	if !ok {
		return update
	}

	for i := range toolCall.Locations {
		toolCall.Locations[i].Path = normalizeToolPath(root, toolCall.Locations[i].Path)
	}
	for i := range toolCall.Content {
		toolCall.Content[i].Path = normalizeToolPath(root, toolCall.Content[i].Path)
		if toolCall.Content[i].Type == "text" {
			toolCall.Content[i].Text = normalizeDiffTextPaths(root, toolCall.Content[i].Text)
		}
	}
	if toolCall.Meta != nil {
		if filePath, ok := toolCall.Meta["filePath"].(string); ok {
			toolCall.Meta["filePath"] = normalizeToolPath(root, filePath)
		}
		if path, ok := toolCall.Meta["path"].(string); ok {
			toolCall.Meta["path"] = normalizeToolPath(root, path)
		}
	}
	update.Data = toolCall
	return update
}

func compactAgentUpdate(update agenttypes.Event) agenttypes.Event {
	switch update.Type {
	case agenttypes.EventTypeToolCall, agenttypes.EventTypeToolUpdate:
		if toolCall, ok := update.Data.(agenttypes.ToolCall); ok {
			update.Data = session.CompactToolCall(toolCall)
		}
	}
	return update
}

func normalizeToolPath(root pathNormalizer, path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if isDirectResourceURL(path) {
		return path
	}
	normalized, err := root.NormalizePath(path)
	if err != nil {
		return path
	}
	return normalized
}

func isDirectResourceURL(path string) bool {
	lower := strings.ToLower(path)
	return strings.HasPrefix(lower, "data:") ||
		strings.HasPrefix(lower, "http://") ||
		strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(lower, "blob:")
}

func relatedFileRecordPath(managedRootAbs, runtimeRootAbs, path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	slashPath := filepath.ToSlash(path)
	if strings.HasPrefix(slashPath, ".worktree/task-") {
		return filepath.Clean(filepath.Join(managedRootAbs, filepath.FromSlash(slashPath)))
	}
	runtimeRootAbs = strings.TrimSpace(runtimeRootAbs)
	managedRootAbs = strings.TrimSpace(managedRootAbs)
	if runtimeRootAbs != "" && managedRootAbs != "" && !sameManagedDirPath(runtimeRootAbs, managedRootAbs) {
		return filepath.Clean(filepath.Join(runtimeRootAbs, filepath.FromSlash(slashPath)))
	}
	return path
}

func normalizeDiffTextPaths(root pathNormalizer, text string) string {
	if strings.TrimSpace(text) == "" {
		return text
	}
	lines := strings.Split(text, "\n")
	changed := false
	for i, line := range lines {
		next, ok := normalizeDiffLine(root, line)
		if !ok || next == line {
			continue
		}
		lines[i] = next
		changed = true
	}
	if !changed {
		return text
	}
	return strings.Join(lines, "\n")
}

func normalizeDiffLine(root pathNormalizer, line string) (string, bool) {
	switch {
	case strings.HasPrefix(line, "diff --git "):
		rest := strings.TrimPrefix(line, "diff --git ")
		parts := strings.SplitN(rest, " ", 2)
		if len(parts) != 2 {
			return line, false
		}
		left, leftOK := normalizeDiffRef(root, parts[0])
		right, rightOK := normalizeDiffRef(root, parts[1])
		if !leftOK && !rightOK {
			return line, false
		}
		return "diff --git " + left + " " + right, true
	case strings.HasPrefix(line, "--- "):
		next, ok := normalizeDiffRef(root, strings.TrimPrefix(line, "--- "))
		if !ok {
			return line, false
		}
		return "--- " + next, true
	case strings.HasPrefix(line, "+++ "):
		next, ok := normalizeDiffRef(root, strings.TrimPrefix(line, "+++ "))
		if !ok {
			return line, false
		}
		return "+++ " + next, true
	default:
		return line, false
	}
}

func normalizeDiffRef(root pathNormalizer, ref string) (string, bool) {
	trimmed := strings.TrimSpace(ref)
	if trimmed == "" || trimmed == "/dev/null" {
		return ref, false
	}

	prefix := ""
	path := trimmed
	switch {
	case strings.HasPrefix(trimmed, "a/"), strings.HasPrefix(trimmed, "b/"):
		prefix = trimmed[:2]
		path = trimmed[2:]
	}

	normalized := normalizeToolPath(root, path)
	if normalized == path || normalized == "" {
		return ref, false
	}
	return prefix + normalized, true
}

func (s *Service) validateAgentModel(agentName, model string) error {
	agentName = strings.TrimSpace(agentName)
	model = strings.TrimSpace(model)
	if agentName == "" || model == "" || s.Registry == nil {
		return nil
	}
	prober := s.Registry.GetProber()
	if prober == nil {
		return nil
	}
	status, ok := prober.GetStatus(agentName)
	if !ok || len(status.Models) == 0 {
		return nil
	}
	for _, item := range status.Models {
		if strings.TrimSpace(item.ID) == model {
			return nil
		}
	}
	return fmt.Errorf("model %q is not supported by agent %q", model, agentName)
}

func (s *Service) CancelSessionTurn(ctx context.Context, in CancelSessionTurnInput) error {
	if err := s.ensureRegistry(); err != nil {
		return err
	}
	manager, err := s.Registry.GetSessionManager(in.RootID)
	if err != nil {
		return err
	}
	key := strings.TrimSpace(in.Key)
	if key == "" {
		return errors.New("session key required")
	}
	if strings.HasPrefix(key, "transient-") {
		active := getActiveTurn(in.RootID, key)
		if active == nil {
			return nil
		}
		active.cancel()
		if activeSess := active.getSession(); activeSess != nil {
			if err := activeSess.CancelCurrentTurn(); err != nil {
				log.Printf("[session] turn.cancel.error root=%s session=%s err=%v", in.RootID, key, err)
			}
		}
		return nil
	}
	current, err := manager.Get(ctx, key, 0)
	if err != nil {
		return err
	}
	active := getActiveTurn(in.RootID, current.Key)
	if active == nil {
		return nil
	}
	if activeSess := active.getSession(); activeSess != nil {
		// Let the runtime emit its own turn boundary after interrupt. Canceling
		// turnCtx first can dequeue the current waiter, so a late ResultMessage
		// may be delivered to the next queued turn.
		if err := activeSess.CancelCurrentTurn(); err != nil {
			log.Printf("[session] turn.cancel.error root=%s session=%s err=%v", in.RootID, current.Key, err)
			active.cancel()
			return err
		}
		return nil
	}
	active.cancel()
	return nil
}

// SteerFallbackReason explains why a SteerMessage attempt did not inject into
// an active turn so the caller can fall back to normal queueing without losing
// the user message.
type SteerFallbackReason string

const (
	SteerFallbackNone         SteerFallbackReason = ""
	SteerFallbackNoActiveTurn SteerFallbackReason = "no_active_turn"
	SteerFallbackUnsupported  SteerFallbackReason = "unsupported"
)

// ErrSteerAuxPersist indicates the runtime already accepted the mid-turn steer
// message, but persisting the SteerUser aux record failed. Callers must NOT
// re-queue or restore the message, as doing so would deliver it twice.
var ErrSteerAuxPersist = errors.New("persist steer aux failed")

type SteerMessageInput struct {
	RootID        string
	Key           string
	Content       string
	Agent         string
	ClientCtx     ClientContext
	SteerID       string
	UserTimestamp time.Time
}

type SteerMessageOutput struct {
	Steered  bool
	Fallback SteerFallbackReason
	Steer    agenttypes.SteerUser
	Agent    string
}

// SupportsSteer reports whether the target session/agent currently supports
// mid-turn steer without canceling the active turn. ACP and command sessions
// always return false.
func (s *Service) SupportsSteer(rootID, sessionKey, agentName string) bool {
	if s == nil || s.Registry == nil {
		return false
	}
	rootID = strings.TrimSpace(rootID)
	sessionKey = strings.TrimSpace(sessionKey)
	agentName = strings.TrimSpace(agentName)

	if sessionKey != "" {
		var active *activeTurnState
		if rootID != "" {
			active = getActiveTurn(rootID, sessionKey)
		} else {
			active = getActiveTurnBySessionKey(sessionKey)
		}
		if active != nil {
			if activeSess := active.getSession(); activeSess != nil {
				return agent.SessionSupportsSteer(activeSess)
			}
			if activeAgent := active.getAgent(); activeAgent != "" && agentName == "" {
				agentName = activeAgent
			}
		}
	}

	if agentName == "" && rootID != "" && sessionKey != "" {
		if manager, err := s.Registry.GetSessionManager(rootID); err == nil && manager != nil {
			if current, getErr := manager.Get(context.Background(), sessionKey, 0); getErr == nil && current != nil {
				if current.Type == session.TypeCommand {
					return false
				}
				agentName = strings.TrimSpace(session.InferAgentFromSession(current))
			}
		}
	}
	if agentName == "" {
		return false
	}

	if pool := s.Registry.GetAgentPool(); pool != nil && sessionKey != "" {
		if runtimeSess, ok := pool.Get(agentPoolSessionKey(sessionKey, agentName)); ok && runtimeSess != nil {
			return agent.SessionSupportsSteer(runtimeSess)
		}
	}
	if prober := s.Registry.GetProber(); prober != nil {
		if status, ok := prober.GetStatus(agentName); ok {
			return status.SupportsSteer
		}
	}
	return false
}

// SteerMessage injects a user message into an in-flight turn via the runtime's
// optional Steerer interface, bypassing the per-session sendLock held by
// SendMessage. When no turn is active or the runtime does not support steer,
// it returns Steered=false with a non-empty Fallback reason and nil error so
// callers can fall back to normal queueing without dropping the message.
func (s *Service) SteerMessage(ctx context.Context, in SteerMessageInput) (SteerMessageOutput, error) {
	if err := s.ensureRegistry(); err != nil {
		return SteerMessageOutput{}, err
	}
	rootID := strings.TrimSpace(in.RootID)
	key := strings.TrimSpace(in.Key)
	content := strings.TrimSpace(in.Content)
	if rootID == "" || key == "" || content == "" {
		return SteerMessageOutput{}, errors.New("root_id, session_key and content required")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	active := getActiveTurn(rootID, key)
	if active == nil {
		return SteerMessageOutput{
			Steered:  false,
			Fallback: SteerFallbackNoActiveTurn,
		}, nil
	}
	turnID := active.id
	activeAgent := active.getAgent()
	activeSess := active.getSession()
	if activeSess == nil {
		return SteerMessageOutput{
			Steered:  false,
			Fallback: SteerFallbackNoActiveTurn,
			Agent:    activeAgent,
		}, nil
	}
	if !active.hasOnSteer() {
		return SteerMessageOutput{
			Steered:  false,
			Fallback: SteerFallbackUnsupported,
			Agent:    activeAgent,
		}, nil
	}
	requestedAgent := strings.TrimSpace(in.Agent)
	if requestedAgent != "" && activeAgent != "" && !strings.EqualFold(requestedAgent, activeAgent) {
		return SteerMessageOutput{
			Steered:  false,
			Fallback: SteerFallbackUnsupported,
			Agent:    activeAgent,
		}, nil
	}
	steerer, ok := activeSess.(agenttypes.Steerer)
	if !ok || !agent.SessionSupportsSteer(activeSess) {
		return SteerMessageOutput{
			Steered:  false,
			Fallback: SteerFallbackUnsupported,
			Agent:    activeAgent,
		}, nil
	}

	prompt := buildUserPrompt(in.Content, in.ClientCtx)
	if err := steerer.SteerMessage(ctx, prompt); err != nil {
		if errors.Is(err, agenttypes.ErrSteerUnsupported) {
			return SteerMessageOutput{
				Steered:  false,
				Fallback: SteerFallbackUnsupported,
				Agent:    activeAgent,
			}, nil
		}
		if errors.Is(err, agenttypes.ErrSteerNoActiveTurn) {
			return SteerMessageOutput{
				Steered:  false,
				Fallback: SteerFallbackNoActiveTurn,
				Agent:    activeAgent,
			}, nil
		}
		return SteerMessageOutput{Agent: activeAgent}, err
	}

	steerID := strings.TrimSpace(in.SteerID)
	if steerID == "" {
		steerID = "steer-" + randomHex(8)
	}
	ts := in.UserTimestamp.UTC()
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	steerAux := session.SteerUserAux{
		ID:        steerID,
		Content:   in.Content,
		Status:    "sent",
		Timestamp: ts,
		Selection: ExchangeSelectionFrom(in.ClientCtx.Selection),
	}

	// Re-validate the active turn/session after the potentially slow runtime
	// call so we never attach aux onto a stale turn or silently drop persistence.
	var (
		seq      int
		line     int
		recorded bool
	)
	currentActive := getActiveTurn(rootID, key)
	switch {
	case currentActive != nil && currentActive.id == turnID && currentActive.getSession() == activeSess:
		seq, line, recorded = active.recordSteer(steerAux)
	case currentActive != nil && currentActive.getSession() == activeSess && currentActive.hasOnSteer():
		// The turn rotated to the next turn on the same runtime session while
		// the steer was in flight; record it on the turn that actually owns it.
		seq, line, recorded = currentActive.recordSteer(steerAux)
	case currentActive != nil && currentActive.getSession() != activeSess:
		// Runtime session was replaced mid-flight (e.g. recovery); treat as
		// no_active_turn so caller queues cleanly on the replacement runtime.
		return SteerMessageOutput{
			Steered:  false,
			Fallback: SteerFallbackNoActiveTurn,
			Agent:    currentActive.getAgent(),
		}, nil
	default:
		// Active turn unregistered right after runtime accepted; try the
		// original turn hook first (succeeds if already persisted), otherwise
		// fall back to persisting onto the latest persisted agent exchange.
		seq, line, recorded = active.recordSteer(steerAux)
	}
	var auxPersistErr error
	if !recorded {
		fallbackSeq, fallbackLine, persistErr := s.persistFallbackSteerAux(ctx, rootID, key, steerAux)
		if persistErr != nil {
			log.Printf("[session] steer.persist_fallback.error root=%s session=%s err=%v", rootID, key, persistErr)
			auxPersistErr = fmt.Errorf("%w: %w", ErrSteerAuxPersist, persistErr)
		} else {
			seq, line = fallbackSeq, fallbackLine
		}
	}
	return SteerMessageOutput{
		Steered:  true,
		Fallback: SteerFallbackNone,
		Agent:    activeAgent,
		Steer: agenttypes.SteerUser{
			ID:        steerID,
			Content:   in.Content,
			Status:    "sent",
			Timestamp: ts.Format(time.RFC3339Nano),
			Seq:       seq,
			Line:      line,
		},
	}, auxPersistErr
}

func (s *Service) persistFallbackSteerAux(ctx context.Context, rootID, key string, steer session.SteerUserAux) (int, int, error) {
	manager, err := s.Registry.GetSessionManager(rootID)
	if err != nil {
		return 0, 0, err
	}
	current, err := manager.Get(ctx, key, 0)
	if err != nil {
		return 0, 0, err
	}
	for i := len(current.Exchanges) - 1; i >= 0; i-- {
		ex := current.Exchanges[i]
		if ex.Role != "agent" || ex.Seq <= 0 {
			continue
		}
		line := currentAssistantLine(ex.Content)
		steerCopy := steer
		if err := manager.AddExchangeAux(ctx, key, session.ExchangeAux{
			Seq:       ex.Seq,
			Line:      line,
			SteerUser: &steerCopy,
		}); err != nil {
			return ex.Seq, line, err
		}
		return ex.Seq, line, nil
	}
	return 0, 0, errors.New("no persisted agent exchange for steer aux")
}

// SessionTurnActive lets background orchestration defer while the user is chatting.
// SendMessage's existing per-session lock remains the final serialization guard.
func SessionTurnActive(rootID, sessionKey string) bool {
	if strings.TrimSpace(rootID) != "" {
		return getActiveTurn(rootID, sessionKey) != nil
	}
	return getActiveTurnBySessionKey(sessionKey) != nil
}

// RegisterTestActiveTurn registers a synthetic active turn for cross-package tests
// and returns an idempotent cleanup function.
func RegisterTestActiveTurn(
	rootID, sessionKey, agentName string,
	sess agenttypes.Session,
	onSteer func(session.SteerUserAux) (seq int, line int, ok bool),
) func() {
	_, cancel := context.WithCancel(context.Background())
	registerActiveTurn(rootID, sessionKey, cancel)
	if sess != nil {
		setActiveTurnSession(rootID, sessionKey, sess)
	}
	setActiveTurnMeta(rootID, sessionKey, agentName, onSteer)
	var once sync.Once
	return func() {
		once.Do(func() {
			unregisterActiveTurn(rootID, sessionKey)
			cancel()
		})
	}
}
