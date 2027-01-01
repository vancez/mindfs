package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"mindfs/server/internal/agent/logs"
	"mindfs/server/internal/agent/providermodels"
	types "mindfs/server/internal/agent/types"

	codexsdk "github.com/fanwenlin/codex-go-sdk/codex"
	codextypes "github.com/fanwenlin/codex-go-sdk/types"
)

type OpenOptions struct {
	AgentName             string
	SessionKey            string
	Model                 string
	Effort                string
	FastService           string
	PlanMode              bool
	Probe                 bool
	RootPath              string
	Command               string
	Args                  []string
	Env                   map[string]string
	DeveloperInstructions string
	ResumeSessionID       string
	ForkSessionID         string
	CodexUserOrdinal      *int
}

type Runtime struct {
	mu      sync.Mutex
	clients map[string]*codexsdk.Codex
}

func NewRuntime() *Runtime {
	return &Runtime{clients: make(map[string]*codexsdk.Codex)}
}

func (r *Runtime) OpenSession(ctx context.Context, opts OpenOptions) (types.Session, error) {
	if opts.SessionKey == "" {
		return nil, errors.New("session key required")
	}
	client := r.getOrCreateClient(opts)
	var sess *session
	threadOptions := codexsdk.ThreadOptions{
		Model:                 strings.TrimSpace(opts.Model),
		ModelReasoningEffort:  codexsdk.ModelReasoningEffort(strings.TrimSpace(opts.Effort)),
		FastService:           strings.TrimSpace(opts.FastService),
		SandboxMode:           codexsdk.SandboxModeFullAccess,
		WorkingDirectory:      opts.RootPath,
		DeveloperInstructions: strings.TrimSpace(opts.DeveloperInstructions),
		ApprovalPolicy:        codexsdk.ApprovalModeNever,
		ApprovalHandler: func(_ codexsdk.ApprovalRequest) (codexsdk.ApprovalDecision, error) {
			return codexsdk.ApprovalDecisionApproved, nil
		},
		AskUserHandler: func(req codexsdk.AskUserRequest) (codexsdk.AskUserResponse, error) {
			if sess == nil {
				return codexsdk.AskUserResponse{}, errors.New("codex session not initialized")
			}
			return sess.handleAskUserRequest(req)
		},
	}
	if opts.PlanMode {
		threadOptions.CollaborationMode = codexCollaborationMode(true)
	}

	var thread *codexsdk.Thread
	if strings.TrimSpace(opts.ForkSessionID) != "" {
		threadID, err := forkCodexThread(ctx, client, threadOptions, strings.TrimSpace(opts.ForkSessionID), opts.CodexUserOrdinal)
		if err != nil {
			return nil, err
		}
		opts.ResumeSessionID = threadID
		thread = client.ResumeThread(threadID, threadOptions)
	} else if strings.TrimSpace(opts.ResumeSessionID) != "" {
		thread = client.ResumeThread(strings.TrimSpace(opts.ResumeSessionID), threadOptions)
	} else {
		thread = client.StartThread(threadOptions)
	}

	threadID := ""
	if strings.TrimSpace(opts.ResumeSessionID) != "" {
		threadID = strings.TrimSpace(opts.ResumeSessionID)
	} else if id := thread.ID(); id != nil && strings.TrimSpace(*id) != "" {
		threadID = strings.TrimSpace(*id)
	}
	sess = &session{
		agentName:     strings.TrimSpace(opts.AgentName),
		client:        client,
		thread:        thread,
		threadOpts:    threadOptions,
		threadID:      threadID,
		sessionKey:    opts.SessionKey,
		planMode:      opts.PlanMode,
		questionWaits: make(map[string]chan codexAskUserAnswerResult),
		agentDebugLog: logs.NewAgentLogger(opts.RootPath, opts.SessionKey, opts.AgentName),
	}
	return sess, nil
}

func forkCodexThread(ctx context.Context, client *codexsdk.Codex, opts codexsdk.ThreadOptions, sourceThreadID string, userOrdinal *int) (string, error) {
	sourceThreadID = strings.TrimSpace(sourceThreadID)
	if sourceThreadID == "" {
		return "", errors.New("codex source thread id required")
	}

	thread, err := client.ForkThread(ctx, sourceThreadID, codexsdk.ThreadForkOptions{
		ThreadOptions:                opts,
		TruncateBeforeNthUserMessage: userOrdinal,
	})
	if err != nil {
		return "", err
	}
	if thread == nil || thread.ID() == nil || strings.TrimSpace(*thread.ID()) == "" {
		return "", errors.New("codex thread/fork did not return thread id")
	}
	return strings.TrimSpace(*thread.ID()), nil
}

func codexCollaborationMode(enabled bool) *codexsdk.CollaborationMode {
	if enabled {
		return codexsdk.NewCollaborationMode(codexsdk.CollaborationModePlan)
	}
	return codexsdk.NewCollaborationMode(codexsdk.CollaborationModeDefault)
}

func (r *Runtime) CloseAll() {
	r.mu.Lock()
	clients := r.clients
	r.clients = make(map[string]*codexsdk.Codex)
	r.mu.Unlock()

	for _, client := range clients {
		if client != nil {
			_ = client.Close()
		}
	}
}

func (r *Runtime) Close(agentName string) error {
	r.mu.Lock()
	client, ok := r.clients[agentName]
	if ok {
		delete(r.clients, agentName)
	}
	r.mu.Unlock()

	if !ok || client == nil {
		return nil
	}
	return client.Close()
}

func (r *Runtime) getOrCreateClient(opts OpenOptions) *codexsdk.Codex {
	r.mu.Lock()
	defer r.mu.Unlock()
	if client, ok := r.clients[opts.AgentName]; ok {
		return client
	}
	client := newClient(opts)
	r.clients[opts.AgentName] = client
	return client
}

// HasClient reports whether agentName currently has an initialized Codex client.
func (r *Runtime) HasClient(agentName string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	client := r.clients[strings.TrimSpace(agentName)]
	r.mu.Unlock()
	return client != nil
}

// ProcessIDs returns the app-server PID keyed by configured agent.
func (r *Runtime) ProcessIDs() map[string]int {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]int, len(r.clients))
	for agentName, client := range r.clients {
		if pid := client.ProcessID(); pid > 0 {
			out[agentName] = pid
		}
	}
	return out
}

func newClient(opts OpenOptions) *codexsdk.Codex {
	codexOptions := codexsdk.CodexOptions{
		Transport:             codexsdk.TransportAppServer,
		AppServerPathOverride: opts.Command,
		Env:                   opts.Env,
		Verbose:               true,
	}
	// MindFS already owns the idle-release policy. Codex's additional retention
	// period would keep unsubscribed threads loaded (and locked by this process).
	codexOptions.AppServerArgs = append(append([]string{}, opts.Args...), "-c", "thread_unload_delay_secs=0")
	return codexsdk.NewCodex(codexOptions)
}

type session struct {
	agentName  string
	client     *codexsdk.Codex
	thread     *codexsdk.Thread
	threadOpts codexsdk.ThreadOptions
	threadID   string
	sessionKey string
	planMode   bool

	mu            sync.RWMutex
	emitMu        sync.Mutex
	onUpdate      func(types.Event)
	turn          types.TurnCanceler
	contextWindow types.ContextWindow
	planTextByID  map[string]string

	agentDebugLog *logs.AgentLogger

	questionMu    sync.Mutex
	questionWaits map[string]chan codexAskUserAnswerResult

	bgMu           sync.Mutex
	bgTasks        []types.BackgroundTask
	bgPollCancel   context.CancelFunc
	bgPollGen      uint64
	bgPollInterval time.Duration
	bgRPCTimeout   time.Duration

	steerFn func(ctx context.Context, content string) error
}

var (
	_ types.Steerer                 = (*session)(nil)
	_ types.SteerCapabilityReporter = (*session)(nil)
	_ types.BackgroundTaskTracker   = (*session)(nil)
)

type codexAskUserAnswerResult struct {
	answers map[string]string
	err     error
}

func (s *session) SendMessage(ctx context.Context, content string) error {
	if s == nil || s.thread == nil {
		return errors.New("codex session not initialized")
	}
	s.stopBackgroundTerminalPolling()
	turnCtx, turnID := s.turn.Begin(ctx)
	defer s.turn.End(turnID)
	log.Printf("[agent/codex] input session=%s content=%q", s.sessionKey, preview(content))
	streamed, err := s.thread.RunStreamed(content, codexsdk.TurnOptions{Context: turnCtx})
	if err != nil {
		log.Printf("[agent/codex] send.error session=%s err=%v", s.sessionKey, err)
		return err
	}

	if err := s.handleStreamedEvents(streamed.Events); err != nil {
		return err
	}
	s.updateThreadIDFromThread()
	return nil
}

func (s *session) SupportsSteer() bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	ok := s.thread != nil || s.steerFn != nil
	s.mu.RUnlock()
	return ok
}

// SteerMessage injects a user message into the currently active Codex turn via
// app-server turn/steer without starting a new turn waiter.
func (s *session) SteerMessage(ctx context.Context, content string) error {
	if s == nil {
		return types.ErrSteerUnsupported
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.RLock()
	steerFn := s.steerFn
	thread := s.thread
	s.mu.RUnlock()
	if steerFn == nil && thread == nil {
		return types.ErrSteerUnsupported
	}
	log.Printf("[agent/codex] steer.input session=%s content=%q", s.sessionKey, preview(content))
	var err error
	if steerFn != nil {
		err = steerFn(ctx, content)
	} else {
		_, err = thread.Steer(ctx, content)
	}
	if err != nil {
		if codexsdk.IsNoActiveTurnError(err) {
			return fmt.Errorf("%w: %w", types.ErrSteerNoActiveTurn, err)
		}
		var rpcErr *codexsdk.RPCError
		if errors.As(err, &rpcErr) {
			if rpcErr.Code == -32601 {
				return fmt.Errorf("%w: %w", types.ErrSteerUnsupported, err)
			}
			if strings.Contains(strings.ToLower(rpcErr.Message), "closed") {
				return fmt.Errorf("%w: %w", types.ErrSteerNoActiveTurn, err)
			}
		}
		return err
	}
	return nil
}

func (s *session) LoginChatGPTDeviceCode(ctx context.Context) error {
	if s == nil || s.client == nil {
		return errors.New("codex session not initialized")
	}
	turnCtx, turnID := s.turn.Begin(ctx)
	defer s.turn.End(turnID)
	events, err := s.client.LoginChatGPTDeviceCode(turnCtx)
	if err != nil {
		return err
	}
	for event := range events {
		notice := types.LoginNotice{
			Status:          strings.TrimSpace(event.Status),
			LoginID:         strings.TrimSpace(event.LoginID),
			VerificationURL: strings.TrimSpace(event.VerificationURL),
			UserCode:        strings.TrimSpace(event.UserCode),
			Error:           strings.TrimSpace(event.Error),
		}
		if event.AccountUpdated != nil {
			if event.AccountUpdated.AuthMode != nil {
				notice.AuthMode = strings.TrimSpace(*event.AccountUpdated.AuthMode)
			}
			if event.AccountUpdated.PlanType != nil {
				notice.PlanType = strings.TrimSpace(string(*event.AccountUpdated.PlanType))
			}
		}
		if notice.Status == "" {
			notice.Status = "running"
		}
		if notice.Status == "error" && notice.Error == "" {
			notice.Error = "login failed"
		}
		s.emit(types.Event{Type: types.EventTypeLogin, SessionID: s.SessionID(), Data: notice})
		if notice.Status == "error" {
			return errors.New(notice.Error)
		}
	}
	return nil
}

func (s *session) SubscribeThreadEvents(ctx context.Context) error {
	if s == nil || s.client == nil {
		return errors.New("codex session not initialized")
	}
	s.stopBackgroundTerminalPolling()
	turnCtx, turnID := s.turn.Begin(ctx)
	defer s.turn.End(turnID)
	threadID := strings.TrimSpace(s.SessionID())
	if threadID == "" {
		s.updateThreadIDFromThread()
		threadID = strings.TrimSpace(s.SessionID())
	}
	if threadID == "" {
		return errors.New("codex thread id required")
	}
	streamed, err := s.client.SubscribeThreadEvents(turnCtx, threadID, s.threadOpts)
	if err != nil {
		return err
	}
	return s.handleStreamedEvents(streamed.Events)
}

func (s *session) handleStreamedEvents(events <-chan codexsdk.ThreadEvent) error {
	s.stopBackgroundTerminalPolling()
	textByID := map[string]string{}
	emittedAsyncQuestions := make(map[string]struct{})
	inProgressUnifiedExec := make(map[string]*codexsdk.CommandExecutionItem)
	for event := range events {
		raw, _ := json.Marshal(event)
		switch e := event.(type) {
		case *codexsdk.ThreadStartedEvent:
			s.setThreadID(e.ThreadId)
		case *codexsdk.TurnStartedEvent:
			s.stopBackgroundTerminalPolling()
			clear(inProgressUnifiedExec)
			continue
		case *codexsdk.ThreadGoalUpdatedEvent:
			s.setThreadID(e.ThreadID)
			continue
		case *codexsdk.ThreadGoalClearedEvent:
			s.setThreadID(e.ThreadID)
			continue
		case *codexsdk.TurnDiffUpdatedEvent:
			continue
		case *codexsdk.ItemStartedEvent:
			s.logRawToolItem(e.Item)
			if cmd, ok := e.Item.(*codexsdk.CommandExecutionItem); ok {
				trackUnifiedExecCommand(inProgressUnifiedExec, cmd, true)
			}
			if message, ok := e.Item.(*codexsdk.AgentMessageItem); ok {
				if toolCall, ok := s.codexAsyncAskUserToolCall(message); ok {
					emittedAsyncQuestions[message.ID] = struct{}{}
					s.emit(types.Event{Type: types.EventTypeToolCall, SessionID: s.SessionID(), Data: toolCall})
				}
				continue
			}
			if s.handleNonToolItem(e.Item, true) {
				continue
			}
			if toolCall, ok := mapToolItem(e.Item, true); ok {
				s.emit(types.Event{Type: types.EventTypeToolCall, SessionID: s.SessionID(), Data: toolCall})
				continue
			}
			logUnhandledEvent(s.sessionKey, "item.started", raw)
		case *codexsdk.ItemUpdatedEvent:
			s.logRawToolItem(e.Item)
			if cmd, ok := e.Item.(*codexsdk.CommandExecutionItem); ok {
				trackUnifiedExecCommand(inProgressUnifiedExec, cmd, false)
			}
			if message, ok := e.Item.(*codexsdk.AgentMessageItem); ok && isCodexAsyncQuestionMessage(message) {
				continue
			}
			if toolCall, ok := mapToolItem(e.Item, false); ok {
				s.emit(types.Event{Type: types.EventTypeToolUpdate, SessionID: s.SessionID(), Data: toolCall})
				continue
			}
			if s.handleNonToolItem(e.Item, false) {
				continue
			}
			msg, ok := e.Item.(*codexsdk.AgentMessageItem)
			if !ok {
				logUnhandledEvent(s.sessionKey, "item.updated", raw)
				continue
			}
			s.emitMessageDelta(msg, textByID)
		case *codexsdk.ItemCompletedEvent:
			s.logRawToolItem(e.Item)
			if cmd, ok := e.Item.(*codexsdk.CommandExecutionItem); ok {
				trackUnifiedExecCommand(inProgressUnifiedExec, cmd, false)
			}
			if message, ok := e.Item.(*codexsdk.AgentMessageItem); ok && isCodexAsyncQuestionMessage(message) {
				if _, emitted := emittedAsyncQuestions[message.ID]; !emitted {
					if toolCall, ok := s.codexAsyncAskUserToolCall(message); ok {
						s.emit(types.Event{Type: types.EventTypeToolCall, SessionID: s.SessionID(), Data: toolCall})
					}
				}
				continue
			}
			if toolCall, ok := mapToolItem(e.Item, false); ok {
				s.emit(types.Event{Type: types.EventTypeToolUpdate, SessionID: s.SessionID(), Data: toolCall})
				continue
			}
			if s.handleNonToolItem(e.Item, false) {
				continue
			}
			msg, ok := e.Item.(*codexsdk.AgentMessageItem)
			if ok {
				s.emitMessageDelta(msg, textByID)
				continue
			}
			if thought, ok := e.Item.(*codexsdk.ReasoningItem); ok {
				summary := strings.TrimSpace(strings.Join(thought.Summary, "\n"))
				if summary != "" {
					s.emit(types.Event{Type: types.EventTypeThoughtChunk, SessionID: s.SessionID(), Data: types.ThoughtChunk{Content: summary}})
				}
				continue
			}
			logUnhandledEvent(s.sessionKey, "item.completed", raw)
		case *codexsdk.TurnCompletedEvent:
			s.updateThreadIDFromThread()
			s.syncBackgroundTerminalsOnTurnComplete(inProgressUnifiedExec)
			clear(inProgressUnifiedExec)
			log.Printf("[agent/codex] output.done session=%s", s.sessionKey)
			contextWindow, _ := s.ContextWindow(context.Background())
			tokenUsage := codexTokenUsage(e.Usage)
			s.emit(types.Event{
				Type:      types.EventTypeMessageDone,
				SessionID: s.SessionID(),
				Data:      types.MessageDone{ContextWindow: contextWindow, TokenUsage: tokenUsage},
			})
		case *codexsdk.TurnFailedEvent:
			log.Printf("[agent/codex] send.error session=%s err=%s", s.sessionKey, e.Error.Message)
			return errors.New("codex turn failed: " + e.Error.Message)
		case *codexsdk.ThreadErrorEvent:
			log.Printf("[agent/codex] send.error session=%s err=%s", s.sessionKey, e.Message)
			return errors.New("codex thread error: " + e.Message)
		case *codexsdk.RawEvent:
			if s.handleRawEvent(e) {
				continue
			}
			logUnhandledEvent(s.sessionKey, "raw_event", raw)
		default:
			logUnhandledEvent(s.sessionKey, "event", raw)
		}
	}
	return nil
}

func isCodexAsyncQuestionMessage(message *codexsdk.AgentMessageItem) bool {
	return message != nil && strings.EqualFold(strings.TrimSpace(message.Delivery), "async") && len(message.Questions) > 0
}

func (s *session) codexAsyncAskUserToolCall(message *codexsdk.AgentMessageItem) (types.ToolCall, bool) {
	if !isCodexAsyncQuestionMessage(message) {
		return types.ToolCall{}, false
	}
	callID := strings.TrimSpace(message.ID)
	if callID == "" {
		return types.ToolCall{}, false
	}
	questions := append([]codexsdk.AsyncUserInputQuestion(nil), message.Questions...)
	cardQuestions := make([]types.AskUserQuestionItem, 0, len(questions))
	for _, question := range questions {
		options := make([]types.AskUserQuestionOption, 0, len(question.Options))
		for _, option := range question.Options {
			options = append(options, types.AskUserQuestionOption{Label: option})
		}
		cardQuestions = append(cardQuestions, types.AskUserQuestionItem{
			Question: strings.TrimSpace(question.Title),
			Options:  options,
		})
	}
	raw, _ := json.Marshal(map[string]any{"questions": cardQuestions})
	return types.ToolCall{
		CallID:  callID,
		Title:   strings.TrimSpace(questions[0].Title),
		Status:  "running",
		Kind:    types.ToolKindAskUser,
		RawType: "request_user_input_async",
		Meta: map[string]any{
			"toolUseId": callID,
			"questions": cardQuestions,
			"rawType":   "request_user_input_async",
			"async":     true,
			"input":     strings.TrimSpace(string(raw)),
		},
	}, true
}

func (s *session) handleNonToolItem(item codexsdk.ThreadItem, started bool) bool {
	switch v := item.(type) {
	case *codexsdk.ReasoningItem:
		if started {
			return true
		}
		summary := strings.TrimSpace(strings.Join(v.Summary, "\n"))
		if summary != "" {
			s.emit(types.Event{Type: types.EventTypeThoughtChunk, SessionID: s.SessionID(), Data: types.ThoughtChunk{ID: v.ID, Content: summary}})
		}
		return true
	case *codexsdk.TodoListItem:
		items := make([]types.TodoItem, 0, len(v.Items))
		for _, item := range v.Items {
			content := strings.TrimSpace(item.Text)
			if content == "" {
				continue
			}
			status := "pending"
			if item.Completed {
				status = "completed"
			}
			items = append(items, types.TodoItem{Content: content, Status: status})
		}
		s.emit(types.Event{Type: types.EventTypeTodoUpdate, SessionID: s.SessionID(), Data: types.TodoUpdate{Items: items}})
		return true
	case *codexsdk.CompactedItem:
		status := "complete"
		if started {
			status = "running"
		}
		s.emit(types.Event{Type: types.EventTypeCompact, SessionID: s.SessionID(), Data: types.CompactNotice{ID: v.ID, Status: status, Summary: v.Summary}})
		return true
	case *codexsdk.UserMessageItem:
		return true
	case *codexsdk.EnteredReviewModeItem:
		if !started {
			log.Printf("[agent/codex] review_mode session=%s type=%s id=%s", s.sessionKey, v.GetType(), v.ID)
		}
		return true
	case *codexsdk.ExitedReviewModeItem:
		if !started {
			log.Printf("[agent/codex] review_mode session=%s type=%s id=%s", s.sessionKey, v.GetType(), v.ID)
		}
		return true
	case *codextypes.UnknownItem:
		switch v.GetType() {
		case "plan":
			plan, ok := parseUnknownPlan(v.Raw)
			if ok {
				s.emit(types.Event{Type: types.EventTypePlanUpdate, SessionID: s.SessionID(), Data: plan})
			}
			return true
		case "contextCompaction":
			compact := parseUnknownContextCompaction(v.Raw)
			s.emit(types.Event{Type: types.EventTypeCompact, SessionID: s.SessionID(), Data: compact})
			return true
		}
		return false
	default:
		switch item.GetType() {
		case "plan":
			return true
		case "contextCompaction":
			s.emit(types.Event{Type: types.EventTypeCompact, SessionID: s.SessionID(), Data: types.CompactNotice{Status: "complete"}})
			return true
		}
		return false
	}
}

func parseUnknownPlan(raw json.RawMessage) (types.PlanUpdate, bool) {
	var payload struct {
		ID   string `json:"id"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return types.PlanUpdate{}, false
	}
	content := strings.TrimSpace(payload.Text)
	if content == "" {
		return types.PlanUpdate{}, false
	}
	return types.PlanUpdate{ID: payload.ID, Content: content}, true
}

func parseUnknownContextCompaction(raw json.RawMessage) types.CompactNotice {
	var payload struct {
		ID      string `json:"id"`
		Summary string `json:"summary"`
	}
	_ = json.Unmarshal(raw, &payload)
	return types.CompactNotice{ID: payload.ID, Status: "complete", Summary: payload.Summary}
}

func (s *session) AnswerQuestion(ctx context.Context, answer types.AskUserAnswer) error {
	callID := strings.TrimSpace(answer.ToolUseID)
	if callID == "" {
		return errors.New("toolUseId required")
	}
	if len(answer.Answers) == 0 {
		return errors.New("answers required")
	}

	s.questionMu.Lock()
	waiter, ok := s.questionWaits[callID]
	s.questionMu.Unlock()
	if !ok {
		return errors.New("question is not pending: " + callID)
	}

	answers := make(map[string]string, len(answer.Answers))
	for key, value := range answer.Answers {
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if key != "" && value != "" {
			answers[key] = value
		}
	}
	if len(answers) == 0 {
		return errors.New("answers required")
	}

	select {
	case waiter <- codexAskUserAnswerResult{answers: answers}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *session) handleAskUserRequest(req codexsdk.AskUserRequest) (codexsdk.AskUserResponse, error) {
	callID := strings.TrimSpace(req.ItemID)
	if callID == "" {
		return codexsdk.AskUserResponse{}, errors.New("ask user question missing item id")
	}
	if len(req.Questions) == 0 {
		return codexsdk.AskUserResponse{}, errors.New("ask user question missing questions")
	}

	waiter := make(chan codexAskUserAnswerResult, 1)
	s.questionMu.Lock()
	if s.questionWaits == nil {
		s.questionWaits = make(map[string]chan codexAskUserAnswerResult)
	}
	if _, exists := s.questionWaits[callID]; exists {
		s.questionMu.Unlock()
		return codexsdk.AskUserResponse{}, errors.New("ask user question already pending: " + callID)
	}
	s.questionWaits[callID] = waiter
	s.questionMu.Unlock()
	defer func() {
		s.questionMu.Lock()
		delete(s.questionWaits, callID)
		s.questionMu.Unlock()
	}()

	toolCall := codexAskUserToolCall(callID, req)
	s.emit(types.Event{
		Type:      types.EventTypeToolCall,
		SessionID: s.SessionID(),
		Data:      toolCall,
	})

	result := <-waiter
	if result.err != nil {
		return codexsdk.AskUserResponse{}, result.err
	}
	response := codexAskUserResponse(req.Questions, result.answers)
	if len(response.Answers) == 0 {
		return codexsdk.AskUserResponse{}, errors.New("empty ask user answers")
	}
	return response, nil
}

func (s *session) cancelPendingQuestions(err error) {
	if err == nil {
		err = errors.New("turn canceled")
	}
	s.questionMu.Lock()
	waiters := make([]chan codexAskUserAnswerResult, 0, len(s.questionWaits))
	for callID, waiter := range s.questionWaits {
		waiters = append(waiters, waiter)
		delete(s.questionWaits, callID)
	}
	s.questionMu.Unlock()

	for _, waiter := range waiters {
		select {
		case waiter <- codexAskUserAnswerResult{err: err}:
		default:
		}
	}
}

func codexAskUserToolCall(callID string, req codexsdk.AskUserRequest) types.ToolCall {
	questions := make([]types.AskUserQuestionItem, 0, len(req.Questions))
	for _, question := range req.Questions {
		options := make([]types.AskUserQuestionOption, 0, len(question.Options))
		for _, option := range question.Options {
			options = append(options, types.AskUserQuestionOption{
				Label:       option.Label,
				Description: option.Description,
			})
		}
		questions = append(questions, types.AskUserQuestionItem{
			Question: question.Question,
			Header:   question.Header,
			Options:  options,
		})
	}

	raw, _ := json.Marshal(map[string]any{"questions": questions})
	meta := map[string]any{
		"toolUseId": callID,
		"questions": questions,
		"rawType":   "request_user_input",
		"input":     strings.TrimSpace(string(raw)),
	}
	if strings.TrimSpace(req.ThreadID) != "" {
		meta["threadId"] = strings.TrimSpace(req.ThreadID)
	}
	if strings.TrimSpace(req.TurnID) != "" {
		meta["turnId"] = strings.TrimSpace(req.TurnID)
	}
	return types.ToolCall{
		CallID:  callID,
		Title:   "ask user",
		Status:  "running",
		Kind:    types.ToolKindAskUser,
		RawType: "request_user_input",
		Meta:    meta,
	}
}

func codexAskUserResponse(questions []codexsdk.AskUserQuestion, answers map[string]string) codexsdk.AskUserResponse {
	response := codexsdk.AskUserResponse{Answers: make(map[string]codexsdk.AskUserAnswer)}
	for key, value := range answers {
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if key == "" || value == "" {
			continue
		}
		question, ok := codexQuestionForAnswerKey(key, questions)
		if !ok {
			continue
		}
		questionID := strings.TrimSpace(question.ID)
		if questionID == "" {
			continue
		}
		response.Answers[questionID] = codexsdk.AskUserAnswer{
			Answers: codexAskUserAnswerValues(question, value),
		}
	}
	return response
}

func codexQuestionForAnswerKey(key string, questions []codexsdk.AskUserQuestion) (codexsdk.AskUserQuestion, bool) {
	if strings.HasPrefix(key, "q_") {
		indexText := strings.TrimPrefix(key, "q_")
		for index, question := range questions {
			if indexText == strconv.Itoa(index) {
				return question, true
			}
		}
	}
	for _, question := range questions {
		if key == strings.TrimSpace(question.ID) {
			return question, true
		}
	}
	return codexsdk.AskUserQuestion{}, false
}

// The web UI submits one comma-separated string per question. Split entries
// that match option labels into separate answers and keep the remaining text
// as the freeform answer.
func codexAskUserAnswerValues(question codexsdk.AskUserQuestion, value string) []string {
	labels := make(map[string]struct{}, len(question.Options))
	for _, option := range question.Options {
		label := strings.TrimSpace(option.Label)
		if label != "" {
			labels[label] = struct{}{}
		}
	}
	var selected []string
	var custom []string
	for _, part := range strings.Split(value, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if _, ok := labels[part]; ok {
			selected = append(selected, part)
		} else {
			custom = append(custom, part)
		}
	}
	if len(custom) > 0 {
		selected = append(selected, strings.Join(custom, ", "))
	}
	if len(selected) == 0 {
		return []string{value}
	}
	return selected
}

func (s *session) CurrentModel() string {
	if s == nil {
		return ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return strings.TrimSpace(s.threadOpts.Model)
}

func (s *session) SetModel(_ context.Context, model string) error {
	if s == nil || s.client == nil {
		return errors.New("codex session not initialized")
	}
	threadID := strings.TrimSpace(s.SessionID())
	if threadID == "" {
		s.updateThreadIDFromThread()
		threadID = strings.TrimSpace(s.SessionID())
	}
	if threadID == "" {
		return errors.New("codex thread id unavailable")
	}
	opts := s.threadOpts
	opts.Model = strings.TrimSpace(model)
	opts.CollaborationMode = codexCollaborationMode(s.planMode)
	thread := s.client.ResumeThread(threadID, opts)
	s.mu.Lock()
	s.thread = thread
	s.threadOpts = opts
	s.threadID = threadID
	s.mu.Unlock()
	return nil
}

func (s *session) SetPlanMode(ctx context.Context, enabled bool) error {
	if s == nil || s.client == nil {
		return errors.New("codex session not initialized")
	}
	threadID := strings.TrimSpace(s.SessionID())
	if threadID == "" {
		s.updateThreadIDFromThread()
		threadID = strings.TrimSpace(s.SessionID())
	}
	if threadID == "" {
		return errors.New("codex thread id unavailable")
	}
	opts := s.threadOpts
	opts.CollaborationMode = codexCollaborationMode(enabled)
	thread := s.client.ResumeThread(threadID, opts)
	if err := thread.SetCollaborationMode(ctx, opts.CollaborationMode); err != nil {
		return err
	}
	s.mu.Lock()
	s.thread = thread
	s.threadOpts = opts
	s.threadID = threadID
	s.planMode = enabled
	s.mu.Unlock()
	return nil
}

func (s *session) ListModels(ctx context.Context) (types.ModelList, error) {
	if s == nil || s.client == nil {
		return types.ModelList{}, errors.New("codex session not initialized")
	}
	resp, err := s.client.ListModels(ctx, codexListModelsParams())
	if err != nil {
		return types.ModelList{}, err
	}
	models := make([]types.ModelInfo, 0, len(resp.Data))
	currentModelID := ""
	defaults, _ := s.RuntimeDefaults(ctx)
	for _, model := range resp.Data {
		name := strings.TrimSpace(model.DisplayName)
		if name == "" {
			name = strings.TrimSpace(model.Model)
		}
		models = append(models, types.ModelInfo{
			ID:            model.Model,
			Name:          name,
			Description:   model.Description,
			Hidden:        model.Hidden,
			SupportEffort: true,
			Efforts:       codexModelEfforts(model.SupportedReasoningEfforts),
		})
		if model.IsDefault && currentModelID == "" {
			currentModelID = model.Model
		}
	}
	if strings.TrimSpace(defaults.Model) != "" {
		currentModelID = strings.TrimSpace(defaults.Model)
	}
	models = providermodels.Supplement(s.agentName, "", models)
	return types.ModelList{
		CurrentModelID: currentModelID,
		Models:         models,
	}, nil
}

func codexListModelsParams() codexsdk.ModelListParams {
	includeHidden := true
	return codexsdk.ModelListParams{IncludeHidden: &includeHidden}
}

func codexModelEfforts(options []codexsdk.ReasoningEffortOption) []string {
	efforts := make([]string, 0, len(options))
	seen := make(map[string]struct{}, len(options))
	for _, option := range options {
		effort := strings.TrimSpace(string(option.ReasoningEffort))
		if effort == "" || effort == "none" {
			continue
		}
		if _, ok := seen[effort]; ok {
			continue
		}
		seen[effort] = struct{}{}
		efforts = append(efforts, effort)
	}
	return efforts
}

func (s *session) RuntimeDefaults(ctx context.Context) (types.RuntimeDefaults, error) {
	if s == nil || s.client == nil {
		return types.RuntimeDefaults{}, errors.New("codex session not initialized")
	}
	params := codexsdk.ConfigReadParams{
		IncludeLayers: false,
		Cwd:           strings.TrimSpace(s.threadOpts.WorkingDirectory),
	}
	resp, err := s.client.ReadConfig(ctx, params)
	if err != nil {
		log.Printf("[codex/runtime_defaults] config.read.error cwd=%q err=%v", params.Cwd, err)
		return types.RuntimeDefaults{}, err
	}
	defaults := types.RuntimeDefaults{}
	if resp == nil {
		log.Printf("[codex/runtime_defaults] config.read.empty cwd=%q", params.Cwd)
		return defaults, nil
	}
	if resp.Config.Model != nil {
		defaults.Model = strings.TrimSpace(*resp.Config.Model)
	}
	if resp.Config.ModelReasoningEffort != nil {
		defaults.Effort = strings.TrimSpace(string(*resp.Config.ModelReasoningEffort))
	}
	if resp.Config.ServiceTier != nil {
		if strings.TrimSpace(*resp.Config.ServiceTier) == "fast" {
			defaults.FastService = "on"
		} else {
			defaults.FastService = "off"
		}
	}
	return defaults, nil
}

func (s *session) SetMode(_ context.Context, _ string) error {
	return nil
}

func (s *session) ListModes(_ context.Context) (types.ModeList, error) {
	return types.ModeList{}, nil
}

func (s *session) ListCommands(ctx context.Context) (types.CommandList, error) {
	_ = ctx
	if s == nil || s.client == nil {
		return types.CommandList{}, errors.New("codex session not initialized")
	}
	supported := s.client.SupportedSlashCommands()
	commands := make([]types.CommandInfo, 0, len(supported))
	for _, command := range supported {
		name := strings.TrimSpace(command.Name)
		if name == "" {
			continue
		}
		commands = append(commands, types.CommandInfo{
			Name:         name,
			Description:  strings.TrimSpace(command.Description),
			ArgumentHint: strings.TrimSpace(command.ArgumentHint),
		})
	}
	log.Printf("[agent/codex] commands.cached session=%s count=%d", s.sessionKey, len(commands))
	return types.CommandList{Commands: commands}, nil
}

func (s *session) emitMessageDelta(msg *codexsdk.AgentMessageItem, textByID map[string]string) {
	delta := messageDelta(textByID[msg.ID], msg.Text)
	textByID[msg.ID] = msg.Text
	if delta == "" {
		return
	}
	s.emit(types.Event{Type: types.EventTypeMessageChunk, SessionID: s.SessionID(), Data: types.MessageChunk{Content: delta}})
}

func (s *session) emit(event types.Event) {
	s.mu.RLock()
	handler := s.onUpdate
	s.mu.RUnlock()
	if handler == nil {
		return
	}
	// Turn-scoped update state is not concurrency-safe; ask-user requests are
	// delivered from the app-server handler while the turn loop emits events.
	s.emitMu.Lock()
	defer s.emitMu.Unlock()
	handler(event)
}

func (s *session) OnUpdate(onUpdate func(types.Event)) {
	s.mu.Lock()
	s.onUpdate = onUpdate
	s.mu.Unlock()
}

func (s *session) CancelCurrentTurn() error {
	s.stopBackgroundTerminalPolling()
	s.cancelPendingQuestions(errors.New("turn canceled"))
	s.turn.Cancel()
	return nil
}

func (s *session) SessionID() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.threadID
}

func (s *session) ContextWindow(_ context.Context) (types.ContextWindow, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.contextWindow, nil
}

func (s *session) Close() error {
	if s == nil {
		return nil
	}
	s.stopBackgroundTerminalPolling()
	s.bgMu.Lock()
	s.bgTasks = nil
	s.bgMu.Unlock()
	if s.thread == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return s.closeThread(ctx)
}

func (s *session) closeThread(ctx context.Context) error {
	response, err := s.thread.Unsubscribe(ctx)
	if err != nil {
		return err
	}
	switch response.Status {
	case codextypes.ThreadUnsubscribeStatusNotLoaded:
		return nil
	case codextypes.ThreadUnsubscribeStatusUnsubscribed, codextypes.ThreadUnsubscribeStatusNotSubscribed:
	default:
		return fmt.Errorf("codex thread/unsubscribe returned unknown status %q", response.Status)
	}
	id := s.thread.ID()
	if id == nil || strings.TrimSpace(*id) == "" {
		return errors.New("codex thread id required to confirm unload")
	}
	// Unsubscribe acknowledges removal of the subscription, not completion of
	// shutdown. Loaded-list only drops the thread after shutdown has finished.
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		loaded, err := codexThreadLoaded(ctx, s.client, *id)
		if err != nil {
			return fmt.Errorf("confirm codex thread %s unloaded: %w", *id, err)
		}
		if !loaded {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for codex thread %s to unload: %w", *id, ctx.Err())
		case <-ticker.C:
		}
	}
}

func codexThreadLoaded(ctx context.Context, client *codexsdk.Codex, threadID string) (bool, error) {
	params := map[string]any{}
	for {
		var response struct {
			Data       *[]string `json:"data"`
			NextCursor *string   `json:"nextCursor"`
		}
		if err := client.AppServerRPCTyped(ctx, "thread/loaded/list", params, &response); err != nil {
			return false, err
		}
		if response.Data == nil {
			return false, errors.New("codex thread/loaded/list returned no data")
		}
		for _, id := range *response.Data {
			if id == threadID {
				return true, nil
			}
		}
		if response.NextCursor == nil || *response.NextCursor == "" {
			return false, nil
		}
		params["cursor"] = *response.NextCursor
	}
}

func (s *session) updateThreadIDFromThread() {
	if s == nil || s.thread == nil {
		return
	}
	id := s.thread.ID()
	if id == nil {
		return
	}
	s.setThreadID(*id)
}

func (s *session) setThreadID(id string) {
	if strings.TrimSpace(id) == "" {
		return
	}
	s.mu.Lock()
	s.threadID = id
	s.mu.Unlock()
}

func (s *session) logRawToolItem(item codexsdk.ThreadItem) {
	if s == nil || s.agentDebugLog == nil || !isToolItem(item) {
		return
	}
	raw, err := json.Marshal(item)
	if err != nil {
		return
	}
	s.agentDebugLog.AppendRaw(raw)
}

func (s *session) handleRawEvent(event *codexsdk.RawEvent) bool {
	if event == nil {
		return false
	}
	switch normalizeEventType(event.Type) {
	case "thread.status.changed":
		return true
	case "thread.tokenUsage.updated":
		usage, ok := parseContextWindow(event.Raw)
		if !ok {
			return false
		}
		s.mu.Lock()
		changed := !s.contextWindow.Equal(usage)
		s.contextWindow = usage
		s.mu.Unlock()
		if changed && usage.TotalTokens > 0 && usage.ModelContextWindow > 0 {
			s.emit(types.Event{
				Type:      types.EventTypeContextUpdate,
				SessionID: s.SessionID(),
				Data:      types.ContextUpdate{ContextWindow: usage},
			})
		}
		return true
	case "item.plan.delta":
		plan, ok := parsePlanDelta(event.Raw)
		if !ok {
			return false
		}
		plan = s.accumulatePlanUpdate(plan)
		s.emit(types.Event{Type: types.EventTypePlanUpdate, SessionID: s.SessionID(), Data: plan})
		return true
	case "turn.plan.updated":
		todo, ok := parseTurnPlanUpdate(event.Raw)
		if !ok {
			return false
		}
		s.emit(types.Event{Type: types.EventTypeTodoUpdate, SessionID: s.SessionID(), Data: todo})
		return true
	}
	return false
}

func (s *session) accumulatePlanUpdate(plan types.PlanUpdate) types.PlanUpdate {
	if !plan.Delta {
		return plan
	}
	id := strings.TrimSpace(plan.ID)
	if id == "" {
		return plan
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.planTextByID == nil {
		s.planTextByID = make(map[string]string)
	}
	next := s.planTextByID[id] + plan.Content
	s.planTextByID[id] = next
	plan.Content = next
	plan.Delta = false
	return plan
}

func normalizeEventType(value string) string {
	return strings.ReplaceAll(strings.TrimSpace(value), "/", ".")
}

func parsePlanDelta(raw json.RawMessage) (types.PlanUpdate, bool) {
	var payload struct {
		ItemID string `json:"itemId"`
		Delta  string `json:"delta"`
		Raw    struct {
			ItemID string `json:"itemId"`
			Delta  string `json:"delta"`
		} `json:"raw"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return types.PlanUpdate{}, false
	}
	itemID := firstNonEmpty(payload.ItemID, payload.Raw.ItemID)
	delta := firstNonEmpty(payload.Delta, payload.Raw.Delta)
	if strings.TrimSpace(itemID) == "" && strings.TrimSpace(delta) == "" {
		return types.PlanUpdate{}, false
	}
	return types.PlanUpdate{ID: itemID, Content: delta, Delta: true}, true
}

func parseTurnPlanUpdate(raw json.RawMessage) (types.TodoUpdate, bool) {
	var payload struct {
		Plan []struct {
			Step   string `json:"step"`
			Status string `json:"status"`
		} `json:"plan"`
		Raw struct {
			Plan []struct {
				Step   string `json:"step"`
				Status string `json:"status"`
			} `json:"plan"`
		} `json:"raw"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return types.TodoUpdate{}, false
	}
	steps := payload.Plan
	if len(steps) == 0 {
		steps = payload.Raw.Plan
	}
	if len(steps) == 0 {
		return types.TodoUpdate{}, false
	}
	items := make([]types.TodoItem, 0, len(steps))
	for _, step := range steps {
		content := strings.TrimSpace(step.Step)
		if content == "" {
			continue
		}
		items = append(items, types.TodoItem{Content: content, Status: normalizeTodoStatus(step.Status)})
	}
	return types.TodoUpdate{Items: items}, len(items) > 0
}

func normalizeTodoStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "complete", "done":
		return "completed"
	case "inprogress", "in_progress", "running":
		return "in_progress"
	default:
		return "pending"
	}
}

func parseContextWindow(raw json.RawMessage) (types.ContextWindow, bool) {
	var payload struct {
		TokenUsage struct {
			Last struct {
				TotalTokens int `json:"totalTokens"`
			} `json:"last"`
			Total struct {
				TotalTokens int `json:"totalTokens"`
			} `json:"total"`
			ModelContextWindow int `json:"modelContextWindow"`
		} `json:"tokenUsage"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return types.ContextWindow{}, false
	}
	totalTokens := payload.TokenUsage.Last.TotalTokens
	if totalTokens == 0 {
		totalTokens = payload.TokenUsage.Total.TotalTokens
	}
	if totalTokens == 0 && payload.TokenUsage.ModelContextWindow == 0 {
		return types.ContextWindow{}, false
	}
	return types.ContextWindow{
		TotalTokens:        totalTokens,
		ModelContextWindow: payload.TokenUsage.ModelContextWindow,
	}, true
}

func codexTokenUsage(usage codexsdk.Usage) *types.TokenUsage {
	inputTokens := max(0, usage.InputTokens)
	outputTokens := max(0, usage.OutputTokens)
	cacheReadTokens := max(0, usage.CachedInputTokens)
	if inputTokens == 0 && outputTokens == 0 && cacheReadTokens == 0 {
		return nil
	}
	inputTokens = max(inputTokens, cacheReadTokens)
	return &types.TokenUsage{
		InputTokens:     inputTokens,
		OutputTokens:    outputTokens,
		CacheReadTokens: &cacheReadTokens,
	}
}

func messageDelta(prev, next string) string {
	if next == "" {
		return ""
	}
	if prev == "" {
		return next
	}
	if strings.HasPrefix(next, prev) {
		return next[len(prev):]
	}
	return next
}

func mapToolItem(item codexsdk.ThreadItem, started bool) (types.ToolCall, bool) {
	switch v := item.(type) {
	case *codexsdk.CommandExecutionItem:
		status := normalizeStatus(string(v.Status), started)
		content := []types.ToolCallContentItem{}
		if v.AggregatedOutput != nil && strings.TrimSpace(*v.AggregatedOutput) != "" {
			content = append(content, types.ToolCallContentItem{Type: "text", Text: *v.AggregatedOutput})
		}
		meta := map[string]any{
			"rawType": "commandExecution",
			"command": v.Command,
		}
		if strings.TrimSpace(v.Source) != "" {
			meta["source"] = v.Source
		}
		if v.ExitCode != nil {
			meta["exitCode"] = *v.ExitCode
		}
		return types.ToolCall{
			CallID:  v.ID,
			Title:   codexCommandTitle(v.CommandActions, v.Command),
			Status:  status,
			Kind:    types.ToolKindExecute,
			Content: content,
			RawType: "commandExecution",
			Meta:    meta,
		}, true
	case *codexsdk.FileChangeItem:
		status := normalizeStatus(string(v.Status), started)
		locations := make([]types.ToolCallLocation, 0, len(v.Changes))
		content := []types.ToolCallContentItem{}
		for _, change := range v.Changes {
			if strings.TrimSpace(change.Path) == "" {
				continue
			}
			locations = append(locations, types.ToolCallLocation{Path: change.Path})
			if strings.TrimSpace(change.Diff) != "" {
				content = append(content, types.ToolCallContentItem{
					Type:       "text",
					Text:       change.Diff,
					Path:       change.Path,
					ChangeKind: string(change.Kind.Type),
				})
			}
		}
		if strings.TrimSpace(v.Output) != "" {
			content = append(content, types.ToolCallContentItem{Type: "text", Text: v.Output})
		}
		return types.ToolCall{
			CallID:    v.ID,
			Status:    status,
			Kind:      types.ToolKindEdit,
			Locations: locations,
			Content:   content,
			RawType:   "fileChange",
		}, true
	case *codexsdk.McpToolCallItem:
		status := normalizeStatus(string(v.Status), started)
		meta := map[string]any{
			"rawType": "mcpToolCall",
			"server":  v.Server,
			"tool":    v.Tool,
		}
		if input := encodeCodexToolInput(v.Arguments); input != "" {
			meta["input"] = input
		}
		title := firstNonEmpty(v.Tool, "mcp_tool")
		var content []types.ToolCallContentItem
		if v.Server == "cua_repl" && v.Tool == "js" {
			args := importedCodexInputObject(v.Arguments)
			title = firstNonEmpty(asString(args["title"]), title)
			content = codexJavaScriptContent(asString(args["code"]), v.Result, v.Error)
		} else {
			content = codexMcpToolContent(v.Result, v.Error)
		}
		return types.ToolCall{
			CallID:  v.ID,
			Title:   title,
			Status:  status,
			Kind:    types.ToolKindOther,
			Content: content,
			RawType: "mcpToolCall",
			Meta:    meta,
		}, true
	case *codexsdk.ImageViewItem:
		imgPath := strings.TrimSpace(v.Path)
		imgURL := strings.TrimSpace(v.URL)
		target := firstNonEmpty(imgPath, imgURL)
		content := []types.ToolCallContentItem{}
		if target != "" {
			content = append(content, types.ToolCallContentItem{
				Type: "image",
				Path: target,
				Text: "image",
			})
		}
		var locations []types.ToolCallLocation
		if imgPath != "" {
			locations = []types.ToolCallLocation{{Path: imgPath}}
		}
		meta := map[string]any{
			"rawType": "imageView",
		}
		if imgPath != "" {
			meta["path"] = imgPath
		}
		if imgURL != "" {
			meta["url"] = imgURL
		}
		return types.ToolCall{
			CallID:    v.ID,
			Title:     codexImageViewTitle(imgPath, imgURL),
			Status:    normalizeStatus("", started),
			Kind:      types.ToolKindRead,
			Content:   content,
			Locations: locations,
			RawType:   "imageView",
			Meta:      meta,
		}, true
	case *codexsdk.WebSearchItem:
		query := strings.TrimSpace(v.Query)
		content := []types.ToolCallContentItem{}
		if query != "" {
			content = append(content, types.ToolCallContentItem{Type: "text", Text: "**Query:** " + query})
		}
		return types.ToolCall{
			CallID:  v.ID,
			Title:   firstNonEmpty(query, "web search"),
			Status:  normalizeStatus("", started),
			Kind:    types.ToolKindWebSearch,
			Content: content,
			RawType: "webSearch",
			Meta: map[string]any{
				"rawType": "webSearch",
				"query":   query,
			},
		}, true
	case *codexsdk.ErrorItem:
		message := strings.TrimSpace(v.Message)
		if message == "" {
			message = "codex item error"
		}
		return types.ToolCall{
			CallID:  v.ID,
			Title:   "error",
			Status:  "failed",
			Kind:    types.ToolKindOther,
			Content: []types.ToolCallContentItem{{Type: "text", Text: message}},
			RawType: "error",
			Meta: map[string]any{
				"rawType": "error",
			},
		}, true
	case *codexsdk.CollabToolCallItem:
		status := normalizeStatus(v.Status, started)
		meta := map[string]any{
			"rawType":           "collabToolCall",
			"type":              v.Type,
			"tool":              v.Tool,
			"status":            status,
			"senderThreadId":    v.SenderThreadID,
			"receiverThreadIds": append([]string(nil), v.ReceiverThreadIDs...),
			"agentsStates":      v.AgentsStates,
		}
		if prompt := stringPtrValue(v.Prompt); prompt != "" {
			meta["prompt"] = prompt
		}
		if model := stringPtrValue(v.Model); model != "" {
			meta["model"] = model
		}
		if effort := stringPtrValue(v.ReasoningEffort); effort != "" {
			meta["reasoningEffort"] = effort
		}
		if v.Arguments != nil {
			meta["arguments"] = v.Arguments
		}
		if v.Result != nil {
			meta["result"] = v.Result
		}
		content := collabToolContent(v)
		content = append(content, errorContent(v.Error)...)
		return types.ToolCall{
			CallID:  v.ID,
			Title:   collabToolTitle(v),
			Status:  status,
			Kind:    types.ToolKindTask,
			Content: content,
			RawType: "collabToolCall",
			Meta:    meta,
		}, true
	case *codextypes.UnknownItem:
		return mapUnknownToolItem(v, started)
	default:
		return types.ToolCall{}, false
	}
}

func codexCommandTitle(actions []codexsdk.CommandAction, command string) string {
	command = firstNonEmpty(strings.TrimSpace(command), "command")
	if len(actions) != 1 {
		for _, action := range actions {
			if action.Type == codexsdk.CommandActionTypeUnknown {
				return command
			}
		}
		if len(actions) > 1 {
			return "Explore files · " + command
		}
		return command
	}

	action := actions[0]
	path := ""
	if action.Path != nil {
		path = strings.TrimSpace(*action.Path)
	}
	switch action.Type {
	case codexsdk.CommandActionTypeRead:
		name := firstNonEmpty(strings.TrimSpace(action.Name), path)
		if name != "" {
			return "Read " + name + " · " + command
		}
		return "Read file · " + command
	case codexsdk.CommandActionTypeListFiles:
		if path != "" {
			return "List files in " + path + " · " + command
		}
		return "List files · " + command
	case codexsdk.CommandActionTypeSearch:
		query := ""
		if action.Query != nil {
			query = strings.TrimSpace(*action.Query)
		}
		switch {
		case query != "" && path != "":
			return "Search for " + query + " in " + path + " · " + command
		case query != "":
			return "Search for " + query + " · " + command
		case path != "":
			return "Search in " + path + " · " + command
		default:
			return "Search files · " + command
		}
	default:
		return command
	}
}

func mapUnknownToolItem(item *codextypes.UnknownItem, started bool) (types.ToolCall, bool) {
	if item == nil {
		return types.ToolCall{}, false
	}
	switch item.GetType() {
	case "dynamicToolCall":
		return mapDynamicToolCall(item.Raw, started)
	case "hookPrompt":
		return mapHookPrompt(item.Raw, started)
	case "imageGeneration":
		return mapImageGeneration(item.Raw, started)
	default:
		return types.ToolCall{}, false
	}
}

func mapDynamicToolCall(raw json.RawMessage, started bool) (types.ToolCall, bool) {
	var payload struct {
		ID           string          `json:"id"`
		Namespace    *string         `json:"namespace"`
		Tool         string          `json:"tool"`
		Arguments    json.RawMessage `json:"arguments"`
		Status       string          `json:"status"`
		ContentItems []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			ImageURL string `json:"imageUrl"`
		} `json:"contentItems"`
		Success    *bool `json:"success"`
		DurationMs *int  `json:"durationMs"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return types.ToolCall{}, false
	}
	meta := map[string]any{
		"rawType": "dynamicToolCall",
		"tool":    payload.Tool,
	}
	if payload.Namespace != nil && strings.TrimSpace(*payload.Namespace) != "" {
		meta["namespace"] = strings.TrimSpace(*payload.Namespace)
	}
	if len(payload.Arguments) > 0 && string(payload.Arguments) != "null" {
		meta["arguments"] = string(payload.Arguments)
	}
	if payload.Success != nil {
		meta["success"] = *payload.Success
	}
	var durationMs int64
	if payload.DurationMs != nil {
		meta["durationMs"] = *payload.DurationMs
		if *payload.DurationMs > 0 {
			durationMs = int64(*payload.DurationMs)
		}
	}
	content := make([]types.ToolCallContentItem, 0, len(payload.ContentItems))
	for _, item := range payload.ContentItems {
		if strings.TrimSpace(item.Text) != "" {
			content = append(content, types.ToolCallContentItem{Type: "text", Text: item.Text})
		} else if strings.TrimSpace(item.ImageURL) != "" {
			content = append(content, types.ToolCallContentItem{Type: "text", Text: item.ImageURL})
		}
	}
	return types.ToolCall{
		CallID:     payload.ID,
		Title:      firstNonEmpty(payload.Tool, "dynamic tool"),
		Status:     normalizeStatus(payload.Status, started),
		Kind:       types.ToolKindOther,
		Content:    content,
		RawType:    "dynamicToolCall",
		Meta:       meta,
		DurationMs: durationMs,
	}, true
}

func mapHookPrompt(raw json.RawMessage, started bool) (types.ToolCall, bool) {
	var payload struct {
		ID        string `json:"id"`
		Fragments []struct {
			Text      string `json:"text"`
			HookRunID string `json:"hookRunId"`
		} `json:"fragments"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return types.ToolCall{}, false
	}
	parts := make([]string, 0, len(payload.Fragments))
	hookRunIDs := make([]string, 0, len(payload.Fragments))
	for _, fragment := range payload.Fragments {
		if text := strings.TrimSpace(fragment.Text); text != "" {
			parts = append(parts, text)
		}
		if id := strings.TrimSpace(fragment.HookRunID); id != "" {
			hookRunIDs = append(hookRunIDs, id)
		}
	}
	meta := map[string]any{"rawType": "hookPrompt"}
	if len(hookRunIDs) > 0 {
		meta["hookRunIds"] = hookRunIDs
	}
	content := []types.ToolCallContentItem{}
	if len(parts) > 0 {
		content = append(content, types.ToolCallContentItem{Type: "text", Text: strings.Join(parts, "\n\n")})
	}
	return types.ToolCall{
		CallID:  payload.ID,
		Title:   "hook prompt",
		Status:  normalizeStatus("", started),
		Kind:    types.ToolKindOther,
		Content: content,
		RawType: "hookPrompt",
		Meta:    meta,
	}, true
}

func mapImageGeneration(raw json.RawMessage, started bool) (types.ToolCall, bool) {
	var payload struct {
		ID            string  `json:"id"`
		Status        string  `json:"status"`
		RevisedPrompt *string `json:"revisedPrompt"`
		Result        string  `json:"result"`
		SavedPath     string  `json:"savedPath"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return types.ToolCall{}, false
	}
	content := []types.ToolCallContentItem{}
	if prompt := stringPtrValue(payload.RevisedPrompt); prompt != "" {
		content = append(content, types.ToolCallContentItem{Type: "text", Text: prompt})
	}
	if strings.TrimSpace(payload.Result) != "" {
		content = append(content, types.ToolCallContentItem{Type: "text", Text: payload.Result})
	}
	if strings.TrimSpace(payload.SavedPath) != "" {
		content = append(content, types.ToolCallContentItem{Type: "text", Text: payload.SavedPath})
	}
	return types.ToolCall{
		CallID:  payload.ID,
		Title:   "image generation",
		Status:  normalizeStatus(payload.Status, started),
		Kind:    types.ToolKindOther,
		Content: content,
		RawType: "imageGeneration",
		Meta: map[string]any{
			"rawType": "imageGeneration",
		},
	}, true
}

func isToolItem(item codexsdk.ThreadItem) bool {
	switch item.(type) {
	case *codexsdk.CommandExecutionItem, *codexsdk.FileChangeItem, *codexsdk.McpToolCallItem, *codexsdk.ImageViewItem, *codexsdk.WebSearchItem, *codexsdk.ErrorItem, *codexsdk.CollabToolCallItem:
		return true
	case *codextypes.UnknownItem:
		switch item.GetType() {
		case "dynamicToolCall", "hookPrompt", "imageGeneration":
			return true
		}
		return false
	default:
		return false
	}
}

func codexJavaScriptContent(code string, result *codexsdk.McpToolCallResult, callError *codexsdk.McpToolCallError) []types.ToolCallContentItem {
	var content []types.ToolCallContentItem
	appendBlock := func(language, value string) {
		if strings.TrimSpace(value) == "" {
			return
		}
		fence := "~~~"
		for strings.Contains(value, fence) {
			fence += "~"
		}
		content = append(content, types.ToolCallContentItem{
			Type: "text",
			Text: fence + language + "\n" + value + "\n" + fence,
		})
	}
	appendResult := func(value any) {
		if value == nil {
			return
		}
		if block, ok := value.(map[string]any); ok && block["type"] == "text" {
			value = block["text"]
		}
		if plain, ok := value.(string); ok {
			appendBlock("text", plain)
		} else if value != nil {
			if encoded, err := json.MarshalIndent(value, "", "  "); err == nil {
				appendBlock("json", string(encoded))
			}
		}
	}

	appendBlock("js", code)
	if result != nil {
		if blocks, ok := result.Content.([]any); ok {
			for _, block := range blocks {
				appendResult(block)
			}
		} else {
			appendResult(result.Content)
		}
		if result.StructuredContent != nil {
			if encoded, err := json.MarshalIndent(result.StructuredContent, "", "  "); err == nil {
				appendBlock("json", string(encoded))
			}
		}
	}
	if callError != nil {
		appendBlock("text", callError.Message)
	}
	return content
}

func errorContent(err *codexsdk.McpToolCallError) []types.ToolCallContentItem {
	if err == nil || strings.TrimSpace(err.Message) == "" {
		return []types.ToolCallContentItem{}
	}
	return []types.ToolCallContentItem{{Type: "text", Text: truncateCodexToolText(err.Message)}}
}

const (
	maxCodexToolTextBytes                 = 32 * 1024
	defaultBackgroundTerminalPollInterval = time.Second
	defaultBackgroundTerminalRPCTimeout   = 2 * time.Second
	maxBackgroundTerminalPollErrors       = 3
)

func truncateCodexToolText(text string) string {
	if len(text) <= maxCodexToolTextBytes {
		return text
	}
	cut := maxCodexToolTextBytes
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	truncatedChars := utf8.RuneCountInString(text[cut:])
	return text[:cut] + fmt.Sprintf("\n… [truncated %d chars]", truncatedChars)
}

func encodeCodexToolInput(raw any) string {
	if raw == nil {
		return ""
	}
	if text, ok := raw.(string); ok {
		return strings.TrimSpace(text)
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return ""
	}
	text := strings.TrimSpace(string(encoded))
	if text == "" || text == "null" {
		return ""
	}
	return text
}

func codexMcpToolContent(result *codexsdk.McpToolCallResult, callError *codexsdk.McpToolCallError) []types.ToolCallContentItem {
	content := []types.ToolCallContentItem{}
	appendText := func(text string) {
		if strings.TrimSpace(text) == "" {
			return
		}
		content = append(content, types.ToolCallContentItem{
			Type: "text",
			Text: truncateCodexToolText(text),
		})
	}
	appendJSON := func(value any) {
		if value == nil {
			return
		}
		encoded, err := json.MarshalIndent(value, "", "  ")
		if err != nil {
			return
		}
		text := strings.TrimSpace(string(encoded))
		if text == "" || text == "null" {
			return
		}
		appendText(text)
	}
	appendBlock := func(value any) {
		if value == nil {
			return
		}
		if plain, ok := value.(string); ok {
			appendText(plain)
			return
		}
		if block, ok := value.(map[string]any); ok {
			switch strings.ToLower(strings.TrimSpace(asString(block["type"]))) {
			case "text":
				if text, ok := block["text"].(string); ok {
					appendText(text)
					return
				}
			case "image":
				if imgPath := codexMcpImageBlockPath(block); imgPath != "" {
					alt := firstNonEmpty(strings.TrimSpace(asString(block["alt"])), strings.TrimSpace(asString(block["text"])), "image")
					content = append(content, types.ToolCallContentItem{
						Type: "image",
						Path: imgPath,
						Text: alt,
					})
					return
				}
			case "resource":
				if res, ok := block["resource"].(map[string]any); ok {
					if text, ok := res["text"].(string); ok && strings.TrimSpace(text) != "" {
						appendText(text)
						return
					}
				}
			}
			appendJSON(block)
			return
		}
		appendJSON(value)
	}

	if result != nil {
		if blocks, ok := result.Content.([]any); ok {
			for _, block := range blocks {
				appendBlock(block)
			}
		} else if result.Content != nil {
			appendBlock(result.Content)
		}
		if result.StructuredContent != nil {
			if plain, ok := result.StructuredContent.(string); ok {
				appendText(plain)
			} else {
				appendJSON(result.StructuredContent)
			}
		}
	}
	content = append(content, errorContent(callError)...)
	return content
}

func codexMcpImageBlockPath(block map[string]any) string {
	for _, key := range []string{"path", "url", "imageUrl", "image_url"} {
		if v := strings.TrimSpace(asString(block[key])); v != "" {
			return v
		}
	}
	data := strings.TrimSpace(asString(block["data"]))
	if data == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(data), "data:") {
		return data
	}
	mimeType := firstNonEmpty(strings.TrimSpace(asString(block["mimeType"])), strings.TrimSpace(asString(block["mime_type"])), "image/png")
	return "data:" + mimeType + ";base64," + data
}

func codexImageViewTitle(imgPath, imgURL string) string {
	if name := codexImageBaseName(imgPath); name != "" {
		return name
	}
	lower := strings.ToLower(imgURL)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		if parsed, err := url.Parse(imgURL); err == nil {
			if name := codexImageBaseName(parsed.Path); name != "" {
				return name
			}
		}
	}
	return "image"
}

func codexImageBaseName(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	raw = strings.ReplaceAll(raw, "\\", "/")
	raw = strings.TrimRight(raw, "/")
	if raw == "" {
		return ""
	}
	if idx := strings.LastIndex(raw, "/"); idx >= 0 {
		raw = raw[idx+1:]
	}
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "." || raw == ".." {
		return ""
	}
	return raw
}

type codexBackgroundTerminal struct {
	ItemID     string   `json:"itemId"`
	ProcessID  string   `json:"processId"`
	Command    string   `json:"command"`
	Cwd        string   `json:"cwd"`
	OSPid      *int     `json:"osPid,omitempty"`
	CPUPercent *float64 `json:"cpuPercent,omitempty"`
	RSSKb      *int64   `json:"rssKb,omitempty"`
}

func (s *session) HasBackgroundTasks() bool {
	if s == nil {
		return false
	}
	s.bgMu.Lock()
	defer s.bgMu.Unlock()
	return len(s.bgTasks) > 0
}

func (s *session) BackgroundTasks() []types.BackgroundTask {
	if s == nil {
		return nil
	}
	s.bgMu.Lock()
	defer s.bgMu.Unlock()
	if len(s.bgTasks) == 0 {
		return nil
	}
	out := make([]types.BackgroundTask, len(s.bgTasks))
	copy(out, s.bgTasks)
	return out
}

func (s *session) backgroundTerminalRPCTimeout() time.Duration {
	if s != nil && s.bgRPCTimeout > 0 {
		return s.bgRPCTimeout
	}
	return defaultBackgroundTerminalRPCTimeout
}

func (s *session) stopBackgroundTerminalPolling() {
	if s == nil {
		return
	}
	s.bgMu.Lock()
	cancel := s.bgPollCancel
	s.bgPollCancel = nil
	s.bgPollGen++
	s.bgMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *session) startBackgroundTerminalPolling(threadID string) {
	if s == nil || strings.TrimSpace(threadID) == "" {
		return
	}
	s.bgMu.Lock()
	if s.bgPollCancel != nil {
		s.bgPollCancel()
	}
	s.bgPollGen++
	gen := s.bgPollGen
	pollCtx, cancel := context.WithCancel(context.Background())
	s.bgPollCancel = cancel
	interval := s.bgPollInterval
	if interval <= 0 {
		interval = defaultBackgroundTerminalPollInterval
	}
	s.bgMu.Unlock()

	go s.pollBackgroundTerminals(pollCtx, gen, threadID, interval)
}

func (s *session) pollBackgroundTerminals(ctx context.Context, gen uint64, threadID string, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	defer func() {
		s.bgMu.Lock()
		if s.bgPollGen == gen {
			s.bgPollCancel = nil
		}
		s.bgMu.Unlock()
	}()

	consecutiveErrors := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if ctx.Err() != nil {
			return
		}

		s.mu.RLock()
		client := s.client
		s.mu.RUnlock()
		if client == nil {
			return
		}

		rpcCtx, cancel := context.WithTimeout(ctx, s.backgroundTerminalRPCTimeout())
		terminals, err := codexListBackgroundTerminals(rpcCtx, client, threadID)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			log.Printf("[agent/codex] background_terminals.poll.error session=%s err=%v", s.sessionKey, err)
			consecutiveErrors++
			if isCodexRPCMethodNotFound(err) || consecutiveErrors >= maxBackgroundTerminalPollErrors {
				if changed, active := s.updateBackgroundTasksIfGen(gen, nil); active && changed {
					s.emitBackgroundTasks(nil)
				}
				return
			}
			continue
		}
		consecutiveErrors = 0

		tasks := mapCodexBackgroundTerminals(terminals, nil)
		changed, active := s.updateBackgroundTasksIfGen(gen, tasks)
		if !active {
			return
		}
		if changed {
			s.emitBackgroundTasks(tasks)
		}
		if len(tasks) == 0 {
			return
		}
	}
}

func (s *session) updateBackgroundTasksIfGen(gen uint64, tasks []types.BackgroundTask) (changed bool, active bool) {
	s.bgMu.Lock()
	defer s.bgMu.Unlock()
	if s.bgPollGen != gen {
		return false, false
	}
	changed = !backgroundTasksEqual(s.bgTasks, tasks)
	if len(tasks) == 0 {
		s.bgTasks = nil
	} else {
		s.bgTasks = append([]types.BackgroundTask(nil), tasks...)
	}
	return changed, true
}

func (s *session) syncBackgroundTerminalsOnTurnComplete(inProgressUnifiedExec map[string]*codexsdk.CommandExecutionItem) {
	if s == nil {
		return
	}
	hadTracked := s.HasBackgroundTasks()
	if len(inProgressUnifiedExec) == 0 && !hadTracked {
		return
	}
	s.mu.RLock()
	client := s.client
	s.mu.RUnlock()
	threadID := strings.TrimSpace(s.SessionID())
	if threadID == "" {
		s.updateThreadIDFromThread()
		threadID = strings.TrimSpace(s.SessionID())
	}
	if client == nil || threadID == "" {
		return
	}

	rpcCtx, cancel := context.WithTimeout(context.Background(), s.backgroundTerminalRPCTimeout())
	terminals, err := codexListBackgroundTerminals(rpcCtx, client, threadID)
	cancel()
	if err != nil {
		log.Printf("[agent/codex] background_terminals.list.error session=%s err=%v", s.sessionKey, err)
		return
	}

	tasks := mapCodexBackgroundTerminals(terminals, inProgressUnifiedExec)
	s.emitBackgroundedCommandUpdates(terminals, inProgressUnifiedExec)

	s.bgMu.Lock()
	changed := !backgroundTasksEqual(s.bgTasks, tasks)
	if len(tasks) == 0 {
		s.bgTasks = nil
	} else {
		s.bgTasks = append([]types.BackgroundTask(nil), tasks...)
	}
	s.bgMu.Unlock()

	if changed {
		s.emitBackgroundTasks(tasks)
	}
	if len(tasks) > 0 {
		s.startBackgroundTerminalPolling(threadID)
	} else {
		s.stopBackgroundTerminalPolling()
	}
}

func (s *session) emitBackgroundedCommandUpdates(terminals []codexBackgroundTerminal, inProgressUnifiedExec map[string]*codexsdk.CommandExecutionItem) {
	if len(terminals) == 0 || len(inProgressUnifiedExec) == 0 {
		return
	}
	for _, term := range terminals {
		itemID := strings.TrimSpace(term.ItemID)
		if itemID == "" {
			continue
		}
		item, ok := inProgressUnifiedExec[itemID]
		if !ok || item == nil {
			continue
		}
		taskID := firstNonEmpty(strings.TrimSpace(term.ProcessID), itemID)
		toolCall, mapped := mapToolItem(item, true)
		if !mapped {
			continue
		}
		toolCall.Status = "running"
		if toolCall.Meta == nil {
			toolCall.Meta = make(map[string]any)
		}
		toolCall.Meta["backgrounded"] = true
		toolCall.Meta["backgroundTaskId"] = taskID
		if pid := strings.TrimSpace(term.ProcessID); pid != "" {
			toolCall.Meta["processId"] = pid
		}
		s.emit(types.Event{
			Type:      types.EventTypeToolUpdate,
			SessionID: s.SessionID(),
			Data:      toolCall,
		})
	}
}

func (s *session) emitBackgroundTasks(tasks []types.BackgroundTask) {
	if tasks == nil {
		tasks = []types.BackgroundTask{}
	}
	s.emit(types.Event{
		Type:      types.EventTypeBackgroundTasks,
		SessionID: s.SessionID(),
		Data:      types.BackgroundTasksUpdate{Tasks: tasks},
	})
}

func codexListBackgroundTerminals(ctx context.Context, client *codexsdk.Codex, threadID string) ([]codexBackgroundTerminal, error) {
	threadID = strings.TrimSpace(threadID)
	if client == nil || threadID == "" {
		return nil, nil
	}
	params := map[string]any{
		"threadId": threadID,
	}
	var out []codexBackgroundTerminal
	seenCursors := make(map[string]struct{})
	for {
		var response struct {
			Data       *[]codexBackgroundTerminal `json:"data"`
			NextCursor *string                    `json:"nextCursor"`
		}
		if err := client.AppServerRPCTyped(ctx, "thread/backgroundTerminals/list", params, &response); err != nil {
			return nil, err
		}
		if response.Data == nil {
			return nil, errors.New("codex thread/backgroundTerminals/list returned no data")
		}
		out = append(out, *response.Data...)
		if response.NextCursor == nil || strings.TrimSpace(*response.NextCursor) == "" {
			return out, nil
		}
		cursor := strings.TrimSpace(*response.NextCursor)
		if _, dup := seenCursors[cursor]; dup {
			return out, nil
		}
		seenCursors[cursor] = struct{}{}
		params["cursor"] = cursor
	}
}

func mapCodexBackgroundTerminals(terminals []codexBackgroundTerminal, inProgressUnifiedExec map[string]*codexsdk.CommandExecutionItem) []types.BackgroundTask {
	if len(terminals) == 0 {
		return nil
	}
	tasks := make([]types.BackgroundTask, 0, len(terminals))
	seen := make(map[string]struct{}, len(terminals))
	for _, term := range terminals {
		itemID := strings.TrimSpace(term.ItemID)
		processID := strings.TrimSpace(term.ProcessID)
		taskID := firstNonEmpty(processID, itemID)
		if taskID == "" {
			continue
		}
		if _, dup := seen[taskID]; dup {
			continue
		}
		seen[taskID] = struct{}{}
		command := strings.TrimSpace(term.Command)
		if command == "" && inProgressUnifiedExec != nil && itemID != "" {
			if item := inProgressUnifiedExec[itemID]; item != nil {
				command = strings.TrimSpace(item.Command)
			}
		}
		tasks = append(tasks, types.BackgroundTask{
			TaskID:      taskID,
			ToolUseID:   itemID,
			TaskType:    "backgroundTerminal",
			Description: truncateRunes(firstNonEmpty(command, "background terminal"), 120),
		})
	}
	return tasks
}

func trackUnifiedExecCommand(tracked map[string]*codexsdk.CommandExecutionItem, item *codexsdk.CommandExecutionItem, started bool) {
	if item == nil {
		return
	}
	id := strings.TrimSpace(item.ID)
	if id == "" {
		return
	}
	running := normalizeStatus(string(item.Status), started) == "running"
	if !running {
		delete(tracked, id)
		return
	}
	prev, existed := tracked[id]
	if !existed && !isUnifiedExecStartup(item.Source) {
		return
	}
	copyItem := *item
	if strings.TrimSpace(copyItem.Source) == "" && prev != nil {
		copyItem.Source = prev.Source
	}
	if strings.TrimSpace(copyItem.Command) == "" && prev != nil {
		copyItem.Command = prev.Command
	}
	if len(copyItem.CommandActions) == 0 && prev != nil && len(prev.CommandActions) > 0 {
		copyItem.CommandActions = prev.CommandActions
	}
	tracked[id] = &copyItem
}

func isUnifiedExecStartup(source string) bool {
	s := strings.TrimSpace(source)
	return strings.EqualFold(s, "unifiedExecStartup") || strings.EqualFold(s, "unified_exec_startup")
}

func backgroundTasksEqual(a, b []types.BackgroundTask) bool {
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

func isCodexRPCMethodNotFound(err error) bool {
	var rpcErr *codexsdk.RPCError
	return errors.As(err, &rpcErr) && rpcErr.Code == -32601
}

func collabToolContent(item *codexsdk.CollabToolCallItem) []types.ToolCallContentItem {
	if item == nil {
		return nil
	}
	if strings.EqualFold(strings.TrimSpace(item.Tool), "wait") {
		return nil
	}
	if prompt := stringPtrValue(item.Prompt); prompt != "" {
		return []types.ToolCallContentItem{{Type: "text", Text: prompt}}
	}
	return nil
}

func collabToolTitle(item *codexsdk.CollabToolCallItem) string {
	if item == nil {
		return "collab_tool"
	}
	receiver := firstNonEmpty(item.ReceiverThreadIDs...)
	tool := strings.TrimSpace(item.Tool)
	switch tool {
	case "spawnAgent":
		parts := make([]string, 0, 2)
		if model := stringPtrValue(item.Model); model != "" {
			parts = append(parts, model)
		}
		if effort := stringPtrValue(item.ReasoningEffort); effort != "" {
			parts = append(parts, effort)
		}
		settings := ""
		if len(parts) > 0 {
			settings = " (" + strings.Join(parts, " ") + ")"
		}
		prompt := truncateRunes(stringPtrValue(item.Prompt), 80)
		return strings.TrimSpace("Spawn " + receiver + settings + "  " + prompt)
	case "wait":
		return strings.TrimSpace("Waiting for " + receiver)
	default:
		return firstNonEmpty(tool, "collab_tool")
	}
}

func stringPtrValue(value *string) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(*value)
}

func truncateRunes(value string, limit int) string {
	runes := []rune(strings.TrimSpace(value))
	if limit <= 0 || len(runes) <= limit {
		return string(runes)
	}
	return string(runes[:limit]) + "..."
}

func normalizeStatus(status string, started bool) string {
	s := strings.ToLower(strings.TrimSpace(status))
	switch s {
	case "inprogress", "in_progress", "running", "pending":
		return "running"
	case "completed", "complete", "success":
		return "complete"
	case "failed", "error", "declined":
		return "failed"
	case "":
		if started {
			return "running"
		}
		return "complete"
	default:
		return s
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func preview(content string) string {
	trimmed := strings.TrimSpace(content)
	if len(trimmed) <= 300 {
		return trimmed
	}
	return trimmed[:300] + "...(truncated)"
}

func logUnhandledEvent(sessionKey, scope string, raw []byte) {
	const maxRawLogBytes = 1024
	if len(raw) > maxRawLogBytes {
		raw = append(raw[:maxRawLogBytes], []byte("...(truncated)")...)
	}
	log.Printf("[agent/codex] unhandled.%s raw=%s", scope, string(raw))
}
