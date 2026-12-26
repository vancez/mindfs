package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"mindfs/server/internal/agent/logs"
	types "mindfs/server/internal/agent/types"

	acpsdk "github.com/coder/acp-go-sdk"
)

type OpenOptions struct {
	AgentName             string
	SessionKey            string
	Model                 string
	Mode                  string
	Effort                string
	Probe                 bool
	RootPath              string
	Command               string
	Args                  []string
	Env                   map[string]string
	Cwd                   string
	ResumeSessionID       string
	InitialAnsweredAskIDs []string
}

type Runtime struct {
	processCtx context.Context
	mu         sync.Mutex
	processes  map[string]*Process
	closeHints map[string]string
	closed     bool
}

func NewRuntime(processCtx context.Context) *Runtime {
	return &Runtime{
		processCtx: processCtx,
		processes:  make(map[string]*Process),
		closeHints: make(map[string]string),
	}
}

func (r *Runtime) OpenSession(ctx context.Context, opts OpenOptions) (types.Session, error) {
	if opts.SessionKey == "" {
		return nil, errors.New("session key required")
	}
	proc, err := r.getOrCreateProcess(opts)
	if err != nil {
		return nil, err
	}

	if strings.TrimSpace(opts.ResumeSessionID) != "" {
		if err := proc.ResumeSession(ctx, opts.SessionKey, opts.ResumeSessionID, opts.Cwd); err != nil {
			return nil, err
		}
	} else {
		if err := proc.NewSession(ctx, opts.SessionKey, opts.RootPath); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(opts.Model) != "" {
		if err := proc.SetModel(ctx, opts.SessionKey, opts.Model); err != nil {
			proc.ForgetSession(opts.SessionKey)
			return nil, err
		}
	}
	if strings.TrimSpace(opts.Mode) != "" {
		if err := proc.SetMode(ctx, opts.SessionKey, opts.Mode); err != nil {
			proc.ForgetSession(opts.SessionKey)
			return nil, err
		}
	}
	if strings.TrimSpace(opts.Effort) != "" {
		if err := proc.SetThoughtLevel(ctx, opts.SessionKey, opts.Effort); err != nil {
			proc.ForgetSession(opts.SessionKey)
			return nil, err
		}
	}
	return newSession(opts, proc), nil
}

func newSession(opts OpenOptions, proc *Process) *session {
	s := &session{
		proc:          proc,
		sessionKey:    opts.SessionKey,
		probe:         opts.Probe,
		agentDebugLog: logs.NewAgentLogger(opts.RootPath, opts.SessionKey, opts.AgentName),
	}
	for _, callID := range opts.InitialAnsweredAskIDs {
		s.markAskAnswered(callID)
	}
	return s
}

func mapCommandState(commands []acpsdk.AvailableCommand) types.CommandList {
	if len(commands) == 0 {
		return types.CommandList{}
	}
	items := make([]types.CommandInfo, 0, len(commands))
	for _, command := range commands {
		argumentHint := ""
		if command.Input != nil && command.Input.Unstructured != nil {
			argumentHint = strings.TrimSpace(command.Input.Unstructured.Hint)
		}
		items = append(items, types.CommandInfo{
			Name:         command.Name,
			Description:  command.Description,
			ArgumentHint: argumentHint,
		})
	}
	return types.CommandList{Commands: items}
}

func mapModelState(state *acpsdk.SessionModelState) types.ModelList {
	if state == nil {
		return types.ModelList{}
	}
	models := make([]types.ModelInfo, 0, len(state.AvailableModels))
	for _, model := range state.AvailableModels {
		models = append(models, types.ModelInfo{
			ID:          strings.TrimSpace(string(model.ModelId)),
			Name:        firstNonEmpty(strings.TrimSpace(model.Name), strings.TrimSpace(string(model.ModelId))),
			Description: stringPtrValue(model.Description),
		})
	}
	return types.ModelList{
		CurrentModelID: strings.TrimSpace(string(state.CurrentModelId)),
		Models:         models,
	}
}

func mapModeState(state *acpsdk.SessionModeState) types.ModeList {
	if state == nil {
		return types.ModeList{}
	}
	modes := make([]types.ModeInfo, 0, len(state.AvailableModes))
	for _, mode := range state.AvailableModes {
		description := ""
		if mode.Description != nil {
			description = *mode.Description
		}
		modes = append(modes, types.ModeInfo{
			ID:          string(mode.Id),
			Name:        mode.Name,
			Description: description,
		})
	}
	return types.ModeList{
		CurrentModeID: string(state.CurrentModeId),
		Modes:         modes,
	}
}

func (r *Runtime) CloseSession(sessionKey string) {
	for _, proc := range r.listProcesses() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = proc.CloseSession(ctx, sessionKey)
		cancel()
	}
}

func (r *Runtime) Close(agentName string) error {
	if strings.TrimSpace(agentName) == "" {
		return nil
	}
	r.mu.Lock()
	proc := r.processes[agentName]
	delete(r.processes, agentName)
	delete(r.closeHints, agentName)
	r.mu.Unlock()
	if proc != nil {
		closeErr := proc.Close()
		if hint, ok := waitForRecentStderrHint(proc, 750*time.Millisecond); ok {
			r.mu.Lock()
			r.closeHints[agentName] = hint
			r.mu.Unlock()
		}
		return closeErr
	}
	return nil
}

func (r *Runtime) RecentCloseHint(agentName string) (string, bool) {
	if strings.TrimSpace(agentName) == "" {
		return "", false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	hint, ok := r.closeHints[agentName]
	if !ok || strings.TrimSpace(hint) == "" {
		return "", false
	}
	delete(r.closeHints, agentName)
	return hint, true
}

func waitForRecentStderrHint(proc *Process, wait time.Duration) (string, bool) {
	if proc == nil {
		return "", false
	}
	deadline := time.Now().Add(wait)
	for {
		if hint, ok := proc.RecentStderrHint(); ok {
			return hint, true
		}
		if time.Now().After(deadline) {
			return "", false
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func (r *Runtime) CloseAll() {
	closeProcessesConcurrently(r.listProcessesAndReset(), (*Process).Close)
}

func closeProcessesConcurrently(procs []*Process, closeProcess func(*Process) error) {
	var closeWG sync.WaitGroup
	for _, proc := range procs {
		if proc == nil {
			continue
		}
		closeWG.Add(1)
		go func(proc *Process) {
			defer closeWG.Done()
			if err := closeProcess(proc); err != nil {
				log.Printf("[agent/acp] process.close_all.error agent=%s err=%v", proc.agentLabel(), err)
			}
		}(proc)
	}
	closeWG.Wait()
}

func (r *Runtime) listProcesses() []*Process {
	r.mu.Lock()
	defer r.mu.Unlock()
	procs := make([]*Process, 0, len(r.processes))
	for _, proc := range r.processes {
		procs = append(procs, proc)
	}
	return procs
}

// ProcessIDs returns the live shared process PID keyed by configured agent.
func (r *Runtime) ProcessIDs() map[string]int {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]int, len(r.processes))
	for agentName, proc := range r.processes {
		if pid := proc.ProcessID(); pid > 0 {
			out[agentName] = pid
		}
	}
	return out
}

func (r *Runtime) listProcessesAndReset() []*Process {
	r.mu.Lock()
	defer r.mu.Unlock()
	procs := make([]*Process, 0, len(r.processes))
	for _, proc := range r.processes {
		procs = append(procs, proc)
	}
	r.closed = true
	r.processes = make(map[string]*Process)
	return procs
}

func (r *Runtime) getOrCreateProcess(opts OpenOptions) (*Process, error) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, errors.New("agent runtime closed")
	}
	if proc, ok := r.processes[opts.AgentName]; ok {
		r.mu.Unlock()
		return proc, nil
	}
	r.mu.Unlock()

	proc, err := Start(r.processCtx, opts.AgentName, opts.Command, opts.Args, opts.Cwd, opts.Env)
	if err != nil {
		return nil, err
	}

	if err := proc.Initialize(r.processCtx); err != nil {
		proc.Close()
		return nil, err
	}

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		proc.Close()
		return nil, errors.New("agent runtime closed")
	}
	if existing, ok := r.processes[opts.AgentName]; ok {
		r.mu.Unlock()
		proc.Close()
		return existing, nil
	}
	r.processes[opts.AgentName] = proc
	r.mu.Unlock()
	return proc, nil
}

// RunUsageCommand queries "/usage" over the shared ACP process so Antigravity
// quota checks reuse the already-running server instead of spawning a new CLI
// process (and its MCP servers) on every refresh.
func (r *Runtime) RunUsageCommand(ctx context.Context, opts OpenOptions) (string, bool, error) {
	if r == nil {
		return "", false, errors.New("acp runtime not initialized")
	}
	if strings.TrimSpace(opts.AgentName) == "" {
		return "", false, errors.New("agent name required")
	}
	proc, err := r.getOrCreateProcess(opts)
	if err != nil {
		return "", false, err
	}
	if proc.isExited() {
		r.evictProcess(opts.AgentName, proc)
		proc, err = r.getOrCreateProcess(opts)
		if err != nil {
			return "", false, err
		}
	}
	out, supported, err := proc.RunInternalUsageCommand(ctx, opts.Cwd)
	if err != nil && proc.isExited() {
		r.evictProcess(opts.AgentName, proc)
	}
	return out, supported, err
}

func (r *Runtime) evictProcess(agentName string, target *Process) {
	if r == nil || target == nil {
		return
	}
	r.mu.Lock()
	if r.processes[agentName] == target {
		delete(r.processes, agentName)
	}
	r.mu.Unlock()
}

type session struct {
	proc          *Process
	sessionKey    string
	probe         bool
	agentDebugLog *logs.AgentLogger
	converter     acpEventConverter

	answeredAsksMu sync.Mutex
	answeredAsks   map[string]struct{}
}

func (s *session) SendMessage(ctx context.Context, content string) error {
	return s.proc.SendMessage(ctx, s.sessionKey, content)
}

func (s *session) AnswerQuestion(_ context.Context, answer types.AskUserAnswer) error {
	// ACP agents execute their own tools, so the client cannot resolve an
	// ask-question tool call in place. The caller falls back to delivering the
	// answers as a follow-up user message.
	s.markAskAnswered(answer.ToolUseID)
	return types.ErrAskUserUnsupported
}

// Agents that never receive a tool result re-emit their ask call on later
// turns. Remember answered calls so the converter cannot resurrect a question
// the user already resolved.
func (s *session) markAskAnswered(callID string) {
	if s == nil || strings.TrimSpace(callID) == "" {
		return
	}
	s.answeredAsksMu.Lock()
	if s.answeredAsks == nil {
		s.answeredAsks = make(map[string]struct{})
	}
	s.answeredAsks[callID] = struct{}{}
	s.answeredAsksMu.Unlock()
}

func (s *session) isAskAnswered(callID string) bool {
	if s == nil || strings.TrimSpace(callID) == "" {
		return false
	}
	s.answeredAsksMu.Lock()
	_, ok := s.answeredAsks[callID]
	s.answeredAsksMu.Unlock()
	return ok
}

func (s *session) CurrentModel() string {
	if s == nil || s.proc == nil {
		return ""
	}
	if current := strings.TrimSpace(mapModelConfigOptions(s.proc.SessionConfigOptions(s.sessionKey)).CurrentModelID); current != "" {
		return current
	}
	return strings.TrimSpace(mapModelState(s.proc.SessionModelState(s.sessionKey)).CurrentModelID)
}

func (s *session) SetModel(ctx context.Context, model string) error {
	if s == nil || s.proc == nil {
		return errors.New("acp session not initialized")
	}
	return s.proc.SetModel(ctx, s.sessionKey, model)
}

func (s *session) ListModels(ctx context.Context) (types.ModelList, error) {
	if s == nil || s.proc == nil {
		return types.ModelList{}, errors.New("acp session not initialized")
	}
	options := s.proc.SessionConfigOptions(s.sessionKey)
	if models := mapModelConfigOptions(options); len(models.Models) > 0 || models.CurrentModelID != "" {
		if s.probe && len(models.Models) > 1 {
			initialEffort := configOptionCurrentValue(options, acpsdk.SessionConfigOptionCategoryThoughtLevel)
			var restoredOptions []acpsdk.SessionConfigOption
			models, restoredOptions = probeModelThoughtLevels(ctx, options, models, func(probeCtx context.Context, modelID string) ([]acpsdk.SessionConfigOption, error) {
				if err := s.proc.SetModel(probeCtx, s.sessionKey, modelID); err != nil {
					return nil, err
				}
				return s.proc.SessionConfigOptions(s.sessionKey), nil
			})
			if initialEffort != "" && ctx.Err() == nil && configOptionCurrentValue(restoredOptions, acpsdk.SessionConfigOptionCategoryThoughtLevel) != initialEffort {
				restoreCtx, cancel := context.WithTimeout(ctx, thoughtLevelProbeTimeout)
				_ = s.proc.SetThoughtLevel(restoreCtx, s.sessionKey, initialEffort)
				cancel()
			}
		}
		return models, nil
	}
	return mapModelState(s.proc.SessionModelState(s.sessionKey)), nil
}

func (s *session) SetMode(ctx context.Context, mode string) error {
	if s == nil || s.proc == nil {
		return errors.New("acp session not initialized")
	}
	return s.proc.SetMode(ctx, s.sessionKey, mode)
}

func (s *session) SetEffort(ctx context.Context, effort string) error {
	if s == nil || s.proc == nil {
		return errors.New("acp session not initialized")
	}
	return s.proc.SetThoughtLevel(ctx, s.sessionKey, effort)
}

func (s *session) SetPlanMode(_ context.Context, _ bool) error {
	return nil
}

func (s *session) ListModes(_ context.Context) (types.ModeList, error) {
	if s == nil || s.proc == nil {
		return types.ModeList{}, errors.New("acp session not initialized")
	}
	if modes := mapModeConfigOptions(s.proc.SessionConfigOptions(s.sessionKey)); len(modes.Modes) > 0 || modes.CurrentModeID != "" {
		return modes, nil
	}
	return mapModeState(s.proc.SessionModeState(s.sessionKey)), nil
}

func (s *session) ListCommands(_ context.Context) (types.CommandList, error) {
	if s == nil || s.proc == nil {
		return types.CommandList{}, errors.New("acp session not initialized")
	}
	return mapCommandState(s.proc.SessionCommands(s.sessionKey)), nil
}

func (s *session) WaitCommands(ctx context.Context, timeout time.Duration) error {
	if s == nil || s.proc == nil {
		return errors.New("acp session not initialized")
	}
	return s.proc.WaitCommands(ctx, s.sessionKey, timeout)
}

func (s *session) CancelCurrentTurn() error {
	return s.proc.CancelCurrentTurn(s.sessionKey)
}

func (s *session) OnUpdate(onUpdate func(types.Event)) {
	s.proc.SetOnUpdate(s.sessionKey, func(update SessionUpdate) {
		s.logRawToolUpdate(update)
		if update.Type == UpdateTypeUserMessage {
			return
		}
		if onUpdate != nil {
			if update.Type == UpdateTypeMessageDone {
				s.converter.ResetTurn()
				contextWindow, _ := s.ContextWindow(context.Background())
				onUpdate(types.Event{
					Type:      types.EventTypeMessageDone,
					SessionID: update.SessionID,
					Data:      types.MessageDone{ContextWindow: contextWindow, TokenUsage: update.TokenUsage},
				})
				return
			}
			if update.Type == UpdateTypeContextUpdate {
				contextWindow, _ := s.ContextWindow(context.Background())
				onUpdate(types.Event{
					Type:      types.EventTypeContextUpdate,
					SessionID: update.SessionID,
					Data:      types.ContextUpdate{ContextWindow: contextWindow},
				})
				return
			}
			ev := s.converter.Convert(update)
			if ev.Type == "" {
				return
			}
			if toolCall, ok := ev.Data.(types.ToolCall); ok && toolCall.Kind == types.ToolKindAskUser && s.isAskAnswered(toolCall.CallID) {
				return
			}
			onUpdate(ev)
		}
	})
}

func (s *session) SessionID() string {
	return s.proc.SessionID(s.sessionKey)
}

func (s *session) ContextWindow(_ context.Context) (types.ContextWindow, error) {
	if s == nil || s.proc == nil {
		return types.ContextWindow{}, errors.New("acp session not initialized")
	}
	return s.proc.SessionContextWindow(s.sessionKey), nil
}

func (s *session) RuntimeDefaults(context.Context) (types.RuntimeDefaults, error) {
	if s == nil || s.proc == nil {
		return types.RuntimeDefaults{}, errors.New("acp session not initialized")
	}
	options := s.proc.SessionConfigOptions(s.sessionKey)
	model := configOptionCurrentValue(options, acpsdk.SessionConfigOptionCategoryModel)
	if model == "" {
		model = mapModelState(s.proc.SessionModelState(s.sessionKey)).CurrentModelID
	}
	return types.RuntimeDefaults{
		Model:  model,
		Effort: configOptionCurrentValue(options, acpsdk.SessionConfigOptionCategoryThoughtLevel),
	}, nil
}

func (s *session) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return s.proc.CloseSession(ctx, s.sessionKey)
}

func (s *session) logRawToolUpdate(update SessionUpdate) {
	if s == nil || s.agentDebugLog == nil {
		return
	}
	if update.Type != UpdateTypeToolCall && update.Type != UpdateTypeToolUpdate {
		return
	}
	raw, err := json.Marshal(update.Raw)
	if err != nil {
		return
	}
	s.agentDebugLog.AppendRaw(raw)
}

type acpEventConverter struct {
	mu             sync.Mutex
	todoCallIDs    map[string]struct{}
	contentCallIDs map[string]struct{}
	callKinds      map[string]types.ToolKind
	askCalls       map[string][]types.AskUserQuestionItem
}

func (c *acpEventConverter) ResetTurn() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.todoCallIDs = nil
	c.contentCallIDs = nil
	c.callKinds = nil
	c.askCalls = nil
	c.mu.Unlock()
}

func (c *acpEventConverter) markAskCall(callID string, questions []types.AskUserQuestionItem) {
	if c == nil || strings.TrimSpace(callID) == "" || len(questions) == 0 {
		return
	}
	c.mu.Lock()
	if c.askCalls == nil {
		c.askCalls = make(map[string][]types.AskUserQuestionItem)
	}
	c.askCalls[callID] = append([]types.AskUserQuestionItem(nil), questions...)
	c.mu.Unlock()
}

func (c *acpEventConverter) trackedAskCall(callID string) ([]types.AskUserQuestionItem, bool) {
	if c == nil || strings.TrimSpace(callID) == "" {
		return nil, false
	}
	c.mu.Lock()
	questions, ok := c.askCalls[callID]
	c.mu.Unlock()
	if !ok || len(questions) == 0 {
		return nil, false
	}
	return questions, true
}

// askQuestions reports whether a tool call asks the user a question. The
// payload decides, not the title: agents name these tools differently
// ("Run ask_question", "ask user", ...), but they all serialize a questions
// array. The ACP kind must stay empty or "other" so file, execute and other
// structured tools never get remapped.
func (c *acpEventConverter) askQuestions(callID, kind string, rawInput, rawOutput any) ([]types.AskUserQuestionItem, bool) {
	if questions, ok := c.trackedAskCall(callID); ok {
		return questions, true
	}
	normalizedKind := strings.ToLower(strings.TrimSpace(kind))
	if normalizedKind != "" && normalizedKind != "other" {
		return nil, false
	}
	questions := types.NormalizeAskUserQuestions(rawInput)
	if len(questions) == 0 {
		questions = types.NormalizeAskUserQuestions(rawOutput)
	}
	if len(questions) == 0 {
		return nil, false
	}
	c.markAskCall(callID, questions)
	return questions, true
}

// The ACP agent completes its internal ask tool right after reporting it, so
// the card is kept pending until the answer is recorded; otherwise the
// question collapses before the user can act on it.
func acpAskUserToolCall(callID, title string, questions []types.AskUserQuestionItem) types.ToolCall {
	return types.ToolCall{
		CallID: callID,
		Title:  title,
		Status: "pending",
		Kind:   types.ToolKindAskUser,
		Meta:   map[string]any{"questions": questions},
	}
}

func (c *acpEventConverter) markTodoCall(callID string) {
	if c == nil || strings.TrimSpace(callID) == "" {
		return
	}
	c.mu.Lock()
	if c.todoCallIDs == nil {
		c.todoCallIDs = make(map[string]struct{})
	}
	c.todoCallIDs[callID] = struct{}{}
	c.mu.Unlock()
}

func (c *acpEventConverter) isTodoCall(callID string) bool {
	if c == nil || strings.TrimSpace(callID) == "" {
		return false
	}
	c.mu.Lock()
	_, ok := c.todoCallIDs[callID]
	c.mu.Unlock()
	return ok
}

func (c *acpEventConverter) markCallContent(callID string) {
	if c == nil || strings.TrimSpace(callID) == "" {
		return
	}
	c.mu.Lock()
	if c.contentCallIDs == nil {
		c.contentCallIDs = make(map[string]struct{})
	}
	c.contentCallIDs[callID] = struct{}{}
	c.mu.Unlock()
}

func (c *acpEventConverter) hasCallContent(callID string) bool {
	if c == nil || strings.TrimSpace(callID) == "" {
		return false
	}
	c.mu.Lock()
	_, ok := c.contentCallIDs[callID]
	c.mu.Unlock()
	return ok
}

func (c *acpEventConverter) recordCallKind(callID string, kind types.ToolKind) types.ToolKind {
	if c == nil || strings.TrimSpace(callID) == "" {
		return kind
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if kind != "" {
		if c.callKinds == nil {
			c.callKinds = make(map[string]types.ToolKind)
		}
		c.callKinds[callID] = kind
		return kind
	}
	if prev, ok := c.callKinds[callID]; ok {
		return prev
	}
	return ""
}

func convertEvent(update SessionUpdate) types.Event {
	var stateless acpEventConverter
	return stateless.Convert(update)
}

func (c *acpEventConverter) Convert(update SessionUpdate) types.Event {
	ev := types.Event{
		Type:      types.EventType(update.Type),
		SessionID: update.SessionID,
	}
	raw := update.Raw
	switch update.Type {
	case UpdateTypeMessageChunk:
		if raw.AgentMessageChunk != nil && raw.AgentMessageChunk.Content.Text != nil {
			ev.Data = types.MessageChunk{Content: raw.AgentMessageChunk.Content.Text.Text}
		} else {
			logUnhandledConvertEvent(update, "agent_message_chunk")
		}
	case UpdateTypeThoughtChunk:
		if raw.AgentThoughtChunk != nil && raw.AgentThoughtChunk.Content.Text != nil {
			ev.Data = types.ThoughtChunk{Content: raw.AgentThoughtChunk.Content.Text.Text}
		} else {
			logUnhandledConvertEvent(update, "agent_thought_chunk")
		}
	case UpdateTypeToolCall:
		if raw.ToolCall != nil {
			callID := string(raw.ToolCall.ToolCallId)
			if isACPStepsTool(raw.ToolCall.Title, string(raw.ToolCall.Kind)) {
				c.markTodoCall(callID)
				if items := extractACPStepsTodos(raw.ToolCall.RawInput, raw.ToolCall.RawOutput); len(items) > 0 {
					return types.Event{
						Type:      types.EventTypeTodoUpdate,
						SessionID: update.SessionID,
						Data:      types.TodoUpdate{Items: items},
					}
				}
				return types.Event{}
			}
			if isACPTodoTool(raw.ToolCall.Title, string(raw.ToolCall.Kind), raw.ToolCall.RawInput, raw.ToolCall.RawOutput) {
				c.markTodoCall(callID)
				return types.Event{}
			}
			if questions, ok := c.askQuestions(callID, string(raw.ToolCall.Kind), raw.ToolCall.RawInput, raw.ToolCall.RawOutput); ok {
				return types.Event{
					Type:      types.EventTypeToolCall,
					SessionID: update.SessionID,
					Data:      acpAskUserToolCall(callID, raw.ToolCall.Title, questions),
				}
			}
			locations := make([]types.ToolCallLocation, 0, len(raw.ToolCall.Locations))
			for _, loc := range raw.ToolCall.Locations {
				locations = append(locations, types.ToolCallLocation{Path: loc.Path, Line: loc.Line})
			}
			status := "running"
			if raw.ToolCall.Status != "" {
				status = string(raw.ToolCall.Status)
			}
			kind := types.ToolKind(raw.ToolCall.Kind)
			effectiveKind := c.recordCallKind(callID, kind)
			content := convertToolCallContent(raw.ToolCall.Content)
			if len(content) > 0 {
				c.markCallContent(callID)
			} else if !c.hasCallContent(callID) && shouldFallbackACPRawOutput(effectiveKind) {
				if output := formatACPToolPayload(raw.ToolCall.RawOutput); output != "" {
					content = []types.ToolCallContentItem{{Type: "text", Text: output}}
				}
			}
			ev.Data = types.ToolCall{
				CallID:    callID,
				Title:     raw.ToolCall.Title,
				Status:    status,
				Kind:      kind,
				Content:   content,
				Locations: locations,
				Meta:      buildACPToolCallMeta(effectiveKind, raw.ToolCall.RawInput),
			}
		} else {
			logUnhandledConvertEvent(update, "tool_call")
		}
	case UpdateTypeToolUpdate:
		if raw.ToolCallUpdate != nil {
			callID := string(raw.ToolCallUpdate.ToolCallId)
			name := ""
			if raw.ToolCallUpdate.Title != nil {
				name = *raw.ToolCallUpdate.Title
			}
			rawKind := ""
			if raw.ToolCallUpdate.Kind != nil {
				rawKind = string(*raw.ToolCallUpdate.Kind)
			}
			trackedTodo := c.isTodoCall(callID)
			if isACPStepsTool(name, rawKind) || trackedTodo {
				c.markTodoCall(callID)
				if items := extractACPStepsTodos(raw.ToolCallUpdate.RawInput, raw.ToolCallUpdate.RawOutput); len(items) > 0 {
					return types.Event{
						Type:      types.EventTypeTodoUpdate,
						SessionID: update.SessionID,
						Data:      types.TodoUpdate{Items: items},
					}
				}
				return types.Event{}
			}
			if isACPTodoTool(name, rawKind, raw.ToolCallUpdate.RawInput, raw.ToolCallUpdate.RawOutput) {
				c.markTodoCall(callID)
				return types.Event{}
			}
			if questions, ok := c.askQuestions(callID, rawKind, raw.ToolCallUpdate.RawInput, raw.ToolCallUpdate.RawOutput); ok {
				return types.Event{
					Type:      types.EventType(update.Type),
					SessionID: update.SessionID,
					Data:      acpAskUserToolCall(callID, name, questions),
				}
			}
			status := "complete"
			if raw.ToolCallUpdate.Status != nil {
				switch *raw.ToolCallUpdate.Status {
				case acpsdk.ToolCallStatusFailed:
					status = "failed"
				case acpsdk.ToolCallStatusPending:
					status = "pending"
				case acpsdk.ToolCallStatusInProgress:
					status = "in_progress"
				case acpsdk.ToolCallStatusCompleted:
					status = "complete"
				}
			}
			kind := types.ToolKind("")
			if raw.ToolCallUpdate.Kind != nil {
				kind = types.ToolKind(*raw.ToolCallUpdate.Kind)
			}
			effectiveKind := c.recordCallKind(callID, kind)
			locations := make([]types.ToolCallLocation, 0, len(raw.ToolCallUpdate.Locations))
			for _, loc := range raw.ToolCallUpdate.Locations {
				locations = append(locations, types.ToolCallLocation{Path: loc.Path, Line: loc.Line})
			}
			content := convertToolCallContent(raw.ToolCallUpdate.Content)
			if len(content) > 0 {
				c.markCallContent(callID)
			} else if !c.hasCallContent(callID) && shouldFallbackACPRawOutput(effectiveKind) {
				if output := formatACPToolPayload(raw.ToolCallUpdate.RawOutput); output != "" {
					content = []types.ToolCallContentItem{{Type: "text", Text: output}}
				}
			}
			ev.Data = types.ToolCall{
				CallID:    callID,
				Title:     name,
				Status:    status,
				Kind:      kind,
				Content:   content,
				Locations: locations,
				Meta:      buildACPToolCallMeta(effectiveKind, raw.ToolCallUpdate.RawInput),
			}
		} else {
			logUnhandledConvertEvent(update, "tool_call_update")
		}
	case UpdateTypePlan:
		if raw.Plan != nil {
			ev.Type = types.EventTypeTodoUpdate
			ev.Data = types.TodoUpdate{Items: convertACPPlanEntriesToTodos(raw.Plan.Entries)}
		} else if raw.PlanUpdate != nil {
			ev.Type, ev.Data = convertACPPlanUpdate(*raw.PlanUpdate)
		} else {
			logUnhandledConvertEvent(update, "plan")
		}
	default:
		logUnhandledConvertEvent(update, "update_type")
	}
	return ev
}

func isACPStepsTool(title, kind string) bool {
	normalizedKind := strings.ToLower(strings.TrimSpace(kind))
	if normalizedKind != "" && normalizedKind != "other" && normalizedKind != "todo" {
		return false
	}
	normalizedTitle := strings.ToLower(strings.TrimSpace(title))
	return normalizedTitle == "update_steps" || normalizedTitle == "run update_steps"
}

func extractACPStepsTodos(rawInput, rawOutput any) []types.TodoItem {
	for _, source := range []any{rawInput, rawOutput} {
		items := extractACPStepsFromValue(source)
		if len(items) > 0 {
			return items
		}
	}
	return nil
}

func extractACPStepsFromValue(value any) []types.TodoItem {
	normalized := normalizeACPValue(value)
	data, ok := normalized.(map[string]any)
	if !ok {
		return nil
	}
	rawSteps, ok := data["steps"]
	if !ok {
		if metadata, ok := data["metadata"].(map[string]any); ok {
			rawSteps, ok = metadata["steps"]
		}
	}
	if !ok {
		return nil
	}
	list, ok := normalizeACPValue(rawSteps).([]any)
	if !ok || len(list) == 0 {
		return nil
	}
	items := make([]types.TodoItem, 0, len(list))
	for _, entry := range list {
		itemMap, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		content := firstNonEmpty(
			acpStringField(itemMap, "title"),
			acpStringField(itemMap, "content"),
			acpStringField(itemMap, "text"),
		)
		if content == "" {
			continue
		}
		items = append(items, types.TodoItem{
			Content: content,
			Status:  normalizeACPStepStatus(acpStringField(itemMap, "status")),
		})
	}
	return items
}

func acpStringField(data map[string]any, key string) string {
	raw, ok := data[key]
	if !ok || raw == nil {
		return ""
	}
	text, ok := raw.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(text)
}

func normalizeACPStepStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "done", "completed":
		return "completed"
	case "in_progress", "running":
		return "in_progress"
	case "skipped":
		return "skipped"
	case "failed", "error":
		return "failed"
	default:
		return "pending"
	}
}

func shouldFallbackACPRawOutput(kind types.ToolKind) bool {
	switch kind {
	case types.ToolKindEdit, types.ToolKindDelete, types.ToolKindMove:
		return false
	default:
		return true
	}
}

func buildACPToolCallMeta(kind types.ToolKind, rawInput any) map[string]any {
	switch kind {
	case "", types.ToolKindRead, types.ToolKindExecute, types.ToolKindEdit, types.ToolKindDelete, types.ToolKindMove:
		return nil
	}
	inputText := formatACPToolPayload(rawInput)
	if inputText == "" {
		return nil
	}
	return map[string]any{
		"input": inputText,
	}
}

func formatACPToolPayload(value any) string {
	if value == nil {
		return ""
	}
	switch v := value.(type) {
	case string:
		trimmed := strings.TrimSpace(v)
		if isEmptyACPJSONLiteral(trimmed) {
			return ""
		}
		return v
	case []byte:
		return formatACPRawJSONBytes(v)
	case json.RawMessage:
		return formatACPRawJSONBytes(v)
	}
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return ""
	}
	trimmed := strings.TrimSpace(string(encoded))
	if isEmptyACPJSONLiteral(trimmed) {
		return ""
	}
	return formatFencedJSON(trimmed)
}

func formatACPRawJSONBytes(raw []byte) string {
	trimmed := strings.TrimSpace(string(raw))
	if isEmptyACPJSONLiteral(trimmed) {
		return ""
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return string(raw)
	}
	return formatACPToolPayload(decoded)
}

func isEmptyACPJSONLiteral(trimmed string) bool {
	return trimmed == "" || trimmed == "{}" || trimmed == "[]" || trimmed == "null"
}

func formatFencedJSON(text string) string {
	fenceLen := 3
	run := 0
	for i := 0; i < len(text); i++ {
		if text[i] == '~' {
			run++
			if run >= fenceLen {
				fenceLen = run + 1
			}
		} else {
			run = 0
		}
	}
	fence := strings.Repeat("~", fenceLen)
	return fence + "json\n" + text + "\n" + fence
}

func isACPTodoTool(title, kind string, rawInput, rawOutput any) bool {
	normalizedKind := strings.ToLower(strings.TrimSpace(kind))
	if normalizedKind != "" && normalizedKind != "other" && normalizedKind != "todo" {
		return false
	}
	normalizedTitle := strings.ToLower(strings.TrimSpace(title))
	if normalizedTitle == "todowrite" {
		return true
	}
	return strings.HasSuffix(normalizedTitle, " todos") && (hasACPTodosPayload(rawInput) || hasACPTodosPayload(rawOutput))
}

func hasACPTodosPayload(value any) bool {
	normalized := normalizeACPValue(value)
	data, ok := normalized.(map[string]any)
	if !ok {
		return false
	}
	if _, ok := data["todos"]; ok {
		return true
	}
	metadata, ok := data["metadata"].(map[string]any)
	if !ok {
		return false
	}
	_, ok = metadata["todos"]
	return ok
}

func normalizeACPValue(value any) any {
	switch v := value.(type) {
	case []byte:
		var decoded any
		if err := json.Unmarshal(v, &decoded); err == nil {
			return decoded
		}
	case json.RawMessage:
		var decoded any
		if err := json.Unmarshal(v, &decoded); err == nil {
			return decoded
		}
	case string:
		var decoded any
		if err := json.Unmarshal([]byte(v), &decoded); err == nil {
			return decoded
		}
	}
	return value
}

func convertACPPlanUpdate(update acpsdk.SessionPlanUpdate) (types.EventType, any) {
	content := update.Plan
	switch {
	case content.Markdown != nil:
		return types.EventTypePlanUpdate, types.PlanUpdate{
			ID:      string(content.Markdown.Id),
			Content: strings.TrimSpace(content.Markdown.Content),
		}
	case content.Items != nil:
		return types.EventTypeTodoUpdate, types.TodoUpdate{Items: convertACPPlanEntriesToTodos(content.Items.Entries)}
	case content.File != nil:
		return types.EventTypePlanUpdate, types.PlanUpdate{
			ID:      string(content.File.Id),
			Content: strings.TrimSpace("Plan file: " + content.File.Uri),
		}
	default:
		return types.EventTypePlanUpdate, types.PlanUpdate{}
	}
}

func acpPlanUpdateID(update acpsdk.SessionPlanUpdate) string {
	content := update.Plan
	switch {
	case content.Markdown != nil:
		return string(content.Markdown.Id)
	case content.Items != nil:
		return string(content.Items.Id)
	case content.File != nil:
		return string(content.File.Id)
	default:
		return ""
	}
}

func convertACPPlanEntriesToTodos(entries []acpsdk.PlanEntry) []types.TodoItem {
	if len(entries) == 0 {
		return nil
	}
	items := make([]types.TodoItem, 0, len(entries))
	for _, entry := range entries {
		content := strings.TrimSpace(entry.Content)
		if content == "" {
			continue
		}
		items = append(items, types.TodoItem{
			Content: content,
			Status:  normalizeACPPlanStatus(entry.Status),
		})
	}
	return items
}

func normalizeACPPlanStatus(status acpsdk.PlanEntryStatus) string {
	switch status {
	case acpsdk.PlanEntryStatusCompleted:
		return "completed"
	case acpsdk.PlanEntryStatusInProgress:
		return "in_progress"
	default:
		return "pending"
	}
}

func logUnhandledConvertEvent(update SessionUpdate, scope string) {
	log.Printf(
		"[agent/acp] unhandled.%s raw=%s",
		scope,
		truncateRawJSON(update.Raw),
	)
}

func truncateRawJSON(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return `{"marshal_error":true}`
	}
	const maxRawLogBytes = 1024
	if len(raw) > maxRawLogBytes {
		raw = append(raw[:maxRawLogBytes], []byte("...(truncated)")...)
	}
	return string(raw)
}

const maxACPInlineImageBase64Bytes = 1536 * 1024

func convertToolCallContent(items []acpsdk.ToolCallContent) []types.ToolCallContentItem {
	if len(items) == 0 {
		return nil
	}
	out := make([]types.ToolCallContentItem, 0, len(items))
	for _, item := range items {
		if item.Content != nil {
			if converted, ok := convertContentBlock(item.Content.Content); ok {
				out = append(out, converted)
			}
			continue
		}
		if item.Diff != nil {
			out = append(out, convertDiffContent(item.Diff))
			continue
		}
		if item.Terminal != nil {
			out = append(out, convertTerminalContent(item.Terminal))
			continue
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func convertContentBlock(block acpsdk.ContentBlock) (types.ToolCallContentItem, bool) {
	if block.Text != nil {
		return types.ToolCallContentItem{Type: "text", Text: block.Text.Text}, true
	}
	if block.Resource != nil {
		return convertResourceContent(block.Resource.Resource)
	}
	if block.ResourceLink != nil {
		return convertResourceLinkContent(block.ResourceLink)
	}
	if block.Image != nil {
		return convertImageContent(block.Image), true
	}
	if block.Audio != nil {
		return convertAudioContent(block.Audio), true
	}
	return types.ToolCallContentItem{}, false
}

func convertResourceContent(res acpsdk.EmbeddedResourceResource) (types.ToolCallContentItem, bool) {
	if res.TextResourceContents != nil {
		return types.ToolCallContentItem{
			Type: "text",
			Text: res.TextResourceContents.Text,
		}, true
	}
	if res.BlobResourceContents != nil {
		return convertBlobResourceContent(res.BlobResourceContents), true
	}
	return types.ToolCallContentItem{}, false
}

func convertBlobResourceContent(blobRes *acpsdk.BlobResourceContents) types.ToolCallContentItem {
	uri := strings.TrimSpace(blobRes.Uri)
	mime := stringPtrValue(blobRes.MimeType)
	blob := strings.TrimSpace(blobRes.Blob)
	if isACPImageMimeType(mime) && blob != "" && len(blob) <= maxACPInlineImageBase64Bytes {
		return types.ToolCallContentItem{
			Type: "image",
			Path: "data:" + strings.ToLower(mime) + ";base64," + blob,
			Text: "image",
		}
	}
	return types.ToolCallContentItem{
		Type: "text",
		Text: formatACPResourceBlobPlaceholder(uri, mime, base64DecodedByteCount(blob)),
	}
}

func convertResourceLinkContent(link *acpsdk.ContentBlockResourceLink) (types.ToolCallContentItem, bool) {
	uri := strings.TrimSpace(link.Uri)
	label := firstNonEmpty(stringPtrValue(link.Title), strings.TrimSpace(link.Name), uri)
	if uri == "" {
		if label == "" {
			return types.ToolCallContentItem{}, false
		}
		return types.ToolCallContentItem{Type: "text", Text: label}, true
	}
	return types.ToolCallContentItem{
		Type: "text",
		Text: fmt.Sprintf("[%s](%s)", label, uri),
	}, true
}

func convertImageContent(img *acpsdk.ContentBlockImage) types.ToolCallContentItem {
	mime := strings.TrimSpace(img.MimeType)
	data := strings.TrimSpace(img.Data)
	uri := stringPtrValue(img.Uri)
	if isACPImageMimeType(mime) && data != "" && len(data) <= maxACPInlineImageBase64Bytes {
		return types.ToolCallContentItem{
			Type: "image",
			Path: "data:" + strings.ToLower(mime) + ";base64," + data,
			Text: "image",
		}
	}
	if data == "" && isACPDirectImageURL(uri) {
		return types.ToolCallContentItem{
			Type: "image",
			Path: uri,
			Text: "image",
		}
	}
	return types.ToolCallContentItem{
		Type: "text",
		Text: formatACPImagePlaceholder(uri, mime, base64DecodedByteCount(data)),
	}
}

func convertAudioContent(audio *acpsdk.ContentBlockAudio) types.ToolCallContentItem {
	mime := strings.TrimSpace(audio.MimeType)
	if mime == "" {
		return types.ToolCallContentItem{Type: "text", Text: "[audio]"}
	}
	return types.ToolCallContentItem{
		Type: "text",
		Text: fmt.Sprintf("[audio %s]", mime),
	}
}

func convertTerminalContent(term *acpsdk.ToolCallContentTerminal) types.ToolCallContentItem {
	terminalID := strings.TrimSpace(term.TerminalId)
	if terminalID == "" {
		return types.ToolCallContentItem{Type: "text", Text: "Terminal"}
	}
	return types.ToolCallContentItem{
		Type: "text",
		Text: "Terminal " + terminalID,
	}
}

func isACPImageMimeType(mime string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(mime)), "image/")
}

func isACPDirectImageURL(raw string) bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasPrefix(lower, "http://") ||
		strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(lower, "data:") ||
		strings.HasPrefix(lower, "blob:")
}

func formatACPResourceBlobPlaceholder(uri, mime string, byteCount int) string {
	parts := make([]string, 0, 4)
	parts = append(parts, "resource")
	if uri != "" {
		parts = append(parts, uri)
	}
	if mime != "" {
		parts = append(parts, mime)
	}
	parts = append(parts, fmt.Sprintf("%d bytes", byteCount))
	return "[" + strings.Join(parts, " ") + "]"
}

func formatACPImagePlaceholder(uri, mime string, byteCount int) string {
	parts := make([]string, 0, 4)
	parts = append(parts, "image")
	if uri != "" {
		parts = append(parts, uri)
	}
	if mime != "" {
		parts = append(parts, mime)
	}
	if byteCount > 0 {
		parts = append(parts, fmt.Sprintf("%d bytes", byteCount))
	}
	return "[" + strings.Join(parts, " ") + "]"
}

func base64DecodedByteCount(encoded string) int {
	if encoded == "" {
		return 0
	}
	nonWS := 0
	var last1, last2 byte
	for i := 0; i < len(encoded); i++ {
		ch := encoded[i]
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
			continue
		}
		nonWS++
		last2 = last1
		last1 = ch
	}
	if nonWS == 0 {
		return 0
	}
	decoded := (nonWS / 4) * 3
	switch nonWS % 4 {
	case 0:
		if last1 == '=' {
			decoded--
			if last2 == '=' {
				decoded--
			}
		}
	case 2:
		decoded++
	case 3:
		decoded += 2
	}
	if decoded < 0 {
		return 0
	}
	return decoded
}
