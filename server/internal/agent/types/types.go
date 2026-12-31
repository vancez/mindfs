package types

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Session is the interface for all agent sessions.
type Session interface {
	// SendMessage sends a message to the current session.
	SendMessage(ctx context.Context, content string) error

	// AnswerQuestion sends a response for a pending AskUserQuestion tool call.
	AnswerQuestion(ctx context.Context, answer AskUserAnswer) error

	// CurrentModel returns the model currently used by the runtime session.
	CurrentModel() string

	// SetModel updates the model used by the current session.
	SetModel(ctx context.Context, model string) error

	// ListModels returns the models visible to the current session/runtime.
	ListModels(ctx context.Context) (ModelList, error)

	// SetMode updates the mode used by the current session.
	SetMode(ctx context.Context, mode string) error

	// SetPlanMode updates the plan mode used by the current session.
	SetPlanMode(ctx context.Context, enabled bool) error

	// ListModes returns the modes visible to the current session/runtime.
	ListModes(ctx context.Context) (ModeList, error)

	// ListCommands returns the commands visible to the current session/runtime.
	ListCommands(ctx context.Context) (CommandList, error)

	// CancelCurrentTurn cancels the in-flight turn, if any.
	CancelCurrentTurn() error

	// OnUpdate registers a callback for streaming updates.
	OnUpdate(onUpdate func(Event))

	// SessionID returns the current session ID.
	SessionID() string

	// ContextWindow returns the latest known context window usage for the session.
	ContextWindow(ctx context.Context) (ContextWindow, error)

	// Close terminates the session (not the process).
	Close() error
}

// CommandWaiter optionally waits for the agent to publish its slash commands.
// ACP publishes commands asynchronously after the session is created, so
// callers that need a complete list right away can wait for the first update.
type CommandWaiter interface {
	WaitCommands(ctx context.Context, timeout time.Duration) error
}

// EffortSetter optionally updates the thinking/reasoning effort on a live
// session without reopening it (e.g., ACP session/set_config_option).
type EffortSetter interface {
	SetEffort(ctx context.Context, effort string) error
}

var (
	// ErrSteerUnsupported reports that the runtime or underlying CLI does not
	// support mid-turn steer and the caller must fall back to normal queueing.
	ErrSteerUnsupported = errors.New("steer not supported by agent runtime")
	// ErrSteerNoActiveTurn reports that there is no active turn to steer into
	// (including when a turn finished before steer was accepted) and the caller
	// must fall back to normal send/queue without losing the message.
	ErrSteerNoActiveTurn = errors.New("no active turn to steer")
)

// Steerer optionally injects a user message into an in-flight turn at the next
// model boundary without canceling the turn or interrupting running tools.
type Steerer interface {
	SteerMessage(ctx context.Context, content string) error
}

// SteerCapabilityReporter optionally reports whether a runtime session
// currently supports mid-turn steer (e.g., based on negotiated CLI capabilities).
type SteerCapabilityReporter interface {
	SupportsSteer() bool
}

// SideQuestionPromoter optionally promotes a native side-question (/btw)
// runtime session into a standalone upstream conversation when detached.
type SideQuestionPromoter interface {
	PromoteSideQuestion(ctx context.Context) (string, error)
}

type ForkPointKind string

const (
	ForkPointClaudeMessageUUID ForkPointKind = "claude_message_uuid"
	ForkPointCodexUserOrdinal  ForkPointKind = "codex_user_ordinal"
	ForkPointAntigravityStep   ForkPointKind = "antigravity_step"
)

type ResolveForkPointInput struct {
	RootPath       string
	AgentSessionID string
	AgentTurnIndex int
}

type ResolveForkPointOutput struct {
	Kind                 ForkPointKind
	AgentSessionID       string
	ClaudeMessageUUID    string
	CodexUserOrdinal     int
	AntigravityStepIndex int
}

// ErrForkPointTurnUnavailable indicates that the requested agent turn index
// does not map to a completed native fork point (for example out of range,
// missing response steps, or still running), as opposed to an infrastructure
// or transport error.
var ErrForkPointTurnUnavailable = errors.New("fork point turn unavailable")

type ForkPointResolver interface {
	ResolveForkPointByAgentTurnIndex(ctx context.Context, in ResolveForkPointInput) (ResolveForkPointOutput, error)
}

type ForkSessionInput struct {
	SessionKey         string
	AgentName          string
	Model              string
	Mode               string
	Effort             string
	FastService        string
	PlanMode           bool
	RootPath           string
	SourceAgentSession string
	ForkPoint          ResolveForkPointOutput
}

type ForkSessionOutput struct {
	AgentSessionID string
}

type SessionForker interface {
	ForkSession(ctx context.Context, in ForkSessionInput) (ForkSessionOutput, error)
}

type ContextBreakdownItem struct {
	Name   string                 `json:"name"`
	Tokens int                    `json:"tokens"`
	Detail string                 `json:"detail,omitempty"`
	Items  []ContextBreakdownItem `json:"items,omitempty"`
}

func (item ContextBreakdownItem) Clone() ContextBreakdownItem {
	out := ContextBreakdownItem{
		Name:   item.Name,
		Tokens: item.Tokens,
		Detail: item.Detail,
	}
	if len(item.Items) > 0 {
		out.Items = make([]ContextBreakdownItem, len(item.Items))
		for i, child := range item.Items {
			out.Items[i] = child.Clone()
		}
	}
	return out
}

func (item ContextBreakdownItem) Equal(other ContextBreakdownItem) bool {
	if item.Name != other.Name || item.Tokens != other.Tokens || item.Detail != other.Detail || len(item.Items) != len(other.Items) {
		return false
	}
	for i := range item.Items {
		if !item.Items[i].Equal(other.Items[i]) {
			return false
		}
	}
	return true
}

type ContextBreakdownCategory struct {
	Key    string                 `json:"key"`
	Tokens int                    `json:"tokens"`
	Items  []ContextBreakdownItem `json:"items,omitempty"`
}

func (cat ContextBreakdownCategory) Clone() ContextBreakdownCategory {
	out := ContextBreakdownCategory{
		Key:    cat.Key,
		Tokens: cat.Tokens,
	}
	if len(cat.Items) > 0 {
		out.Items = make([]ContextBreakdownItem, len(cat.Items))
		for i, item := range cat.Items {
			out.Items[i] = item.Clone()
		}
	}
	return out
}

func (cat ContextBreakdownCategory) Equal(other ContextBreakdownCategory) bool {
	if cat.Key != other.Key || cat.Tokens != other.Tokens || len(cat.Items) != len(other.Items) {
		return false
	}
	for i := range cat.Items {
		if !cat.Items[i].Equal(other.Items[i]) {
			return false
		}
	}
	return true
}

// ContextBreakdown holds native per-category context window usage reported by
// agents that expose a structured breakdown protocol (e.g. Claude
// get_context_usage and Antigravity ContextWindowMetadata.tokenBreakdown).
type ContextBreakdown struct {
	TotalTokens          int                        `json:"totalTokens"`
	ModelContextWindow   int                        `json:"modelContextWindow"`
	AutoCompactThreshold int                        `json:"autoCompactThreshold,omitempty"`
	Categories           []ContextBreakdownCategory `json:"categories,omitempty"`
}

func (b *ContextBreakdown) Clone() *ContextBreakdown {
	if b == nil {
		return nil
	}
	out := &ContextBreakdown{
		TotalTokens:          b.TotalTokens,
		ModelContextWindow:   b.ModelContextWindow,
		AutoCompactThreshold: b.AutoCompactThreshold,
	}
	if len(b.Categories) > 0 {
		out.Categories = make([]ContextBreakdownCategory, len(b.Categories))
		for i, cat := range b.Categories {
			out.Categories[i] = cat.Clone()
		}
	}
	return out
}

func (b *ContextBreakdown) Equal(other *ContextBreakdown) bool {
	if b == nil && other == nil {
		return true
	}
	if b == nil || other == nil {
		return false
	}
	if b.TotalTokens != other.TotalTokens ||
		b.ModelContextWindow != other.ModelContextWindow ||
		b.AutoCompactThreshold != other.AutoCompactThreshold ||
		len(b.Categories) != len(other.Categories) {
		return false
	}
	for i := range b.Categories {
		if !b.Categories[i].Equal(other.Categories[i]) {
			return false
		}
	}
	return true
}

type ContextWindow struct {
	TotalTokens        int               `json:"totalTokens"`
	ModelContextWindow int               `json:"modelContextWindow"`
	Breakdown          *ContextBreakdown `json:"breakdown,omitempty"`
}

func (c ContextWindow) Clone() ContextWindow {
	return ContextWindow{
		TotalTokens:        c.TotalTokens,
		ModelContextWindow: c.ModelContextWindow,
		Breakdown:          c.Breakdown.Clone(),
	}
}

func (c ContextWindow) Equal(other ContextWindow) bool {
	return c.TotalTokens == other.TotalTokens &&
		c.ModelContextWindow == other.ModelContextWindow &&
		c.Breakdown.Equal(other.Breakdown)
}

// PreserveBreakdownFrom carries over prev.Breakdown when c does not include a
// fresh breakdown and represents the same or monotonically growing context
// window (for example, post-reply token count updates that omit per-category
// breakdowns). A token decrease (compaction) or context-window resize drops
// the stale breakdown.
func (c ContextWindow) PreserveBreakdownFrom(prev ContextWindow) ContextWindow {
	out := c.Clone()
	if out.ModelContextWindow <= 0 && prev.ModelContextWindow > 0 {
		out.ModelContextWindow = prev.ModelContextWindow
	}
	if out.Breakdown != nil || prev.Breakdown == nil {
		return out
	}
	if out.ModelContextWindow > 0 && prev.ModelContextWindow > 0 && out.ModelContextWindow != prev.ModelContextWindow {
		return out
	}
	// Only drop a prior breakdown when the context shrinks substantially
	// (>20%, i.e. compaction), not on minor estimator jitter or ephemeral
	// message fluctuations between turn metadata and live usage streams.
	if out.TotalTokens > 0 && prev.TotalTokens > 0 && out.TotalTokens*10 < prev.TotalTokens*8 {
		return out
	}
	out.Breakdown = prev.Breakdown.Clone()
	return out
}

// TokenUsage is the normalized usage for one agent turn. InputTokens is the
// logical input size before cache discounts. CacheReadTokens is nil when the
// backend does not report cache telemetry.
type TokenUsage struct {
	InputTokens      int  `json:"inputTokens"`
	OutputTokens     int  `json:"outputTokens"`
	CacheReadTokens  *int `json:"cacheReadTokens,omitempty"`
	CacheWriteTokens *int `json:"cacheWriteTokens,omitempty"`
}

type OpenSessionInput struct {
	SessionKey            string
	AgentName             string
	Model                 string
	Mode                  string
	Effort                string
	FastService           string
	PlanMode              bool
	Probe                 bool
	RootPath              string
	DeveloperInstructions string
	AgentSessionID        string
	AgentCtxSeq           int
	ForkPoint             ResolveForkPointOutput
	// SideQuestion requests a native side-question (/btw) branch when supported
	// by the backend (e.g., Antigravity's StartCascade with
	// CORTEX_TRAJECTORY_TYPE_SIDE_QUESTION) instead of a standalone fork.
	SideQuestion          bool
	// InitialTaskList seeds session task-list state after a resume so snapshot
	// events do not lose tasks created before the agent process restarted.
	InitialTaskList *TaskListUpdate
	// InitialAnsweredAskIDs seeds already-answered ask_user calls after a
	// runtime reopen so an agent re-emitting an old call cannot resurrect the
	// question card over its completed state.
	InitialAnsweredAskIDs []string
}

type RuntimeDefaults struct {
	Model       string `json:"model,omitempty"`
	Effort      string `json:"effort,omitempty"`
	FastService string `json:"fast_service,omitempty"`
}

type DefaultsReader interface {
	RuntimeDefaults(ctx context.Context) (RuntimeDefaults, error)
}

type ThreadEventSubscriber interface {
	SubscribeThreadEvents(ctx context.Context) error
}

// BackgroundTaskTracker optionally reports background tasks (such as Claude
// local_bash commands) that continue running after a turn finishes.
type BackgroundTaskTracker interface {
	HasBackgroundTasks() bool
	BackgroundTasks() []BackgroundTask
}

type ExternalSessionSummary struct {
	Agent          string    `json:"agent"`
	AgentSessionID string    `json:"agent_session_id"`
	Cwd            string    `json:"cwd,omitempty"`
	Title          string    `json:"title,omitempty"`
	FirstUserText  string    `json:"-"`
	UpdatedAt      time.Time `json:"updated_at"`
}

type ListExternalSessionsInput struct {
	RootPath    string
	Agent       string
	BeforeTime  time.Time
	AfterTime   time.Time
	Limit       int
	FilterBound bool
}

type ListExternalSessionsResult struct {
	Items []ExternalSessionSummary `json:"items"`
}

type ExternalSessionVisitFunc func(ExternalSessionSummary) (bool, error)

type ImportExternalSessionInput struct {
	RootPath       string
	Agent          string
	AgentSessionID string
	AfterTimestamp time.Time
	Cursor         ExternalSessionCursor
	// LookupCursor is supplied only for automatic sync, for independent child logs.
	LookupCursor func(agentSessionID string) (ExternalSessionCursor, error)
}

type ExternalSessionCursor struct {
	SourcePath string
	// Offset is the size of the successfully synchronized file snapshot.
	// Incremental parser offsets/state are maintained separately in historycache.
	Offset          int64
	ModTimeUnixNano int64
}

type ImportedExchange struct {
	Role      string
	Content   string
	Timestamp time.Time
	Aux       []ImportedExchangeAux
}

// ImportedExchangeAux is structured historical content attached to an imported
// exchange. Seq is assigned by the session manager when the exchange is
// persisted; importers only need to preserve its position within the assistant
// text and the normalized payload.
type ImportedExchangeAux struct {
	Line              int
	Thought           string
	ThoughtID         string
	ThoughtDurationMs int64
	ToolCall          *ToolCall
	Plan              *PlanUpdate
}

type ImportedExternalSession struct {
	Agent          string
	AgentSessionID string
	Cwd            string
	Title          string
	Exchanges      []ImportedExchange
	Subagents      []ImportedSubagentSession
	Cursor         ExternalSessionCursor
}

// ImportedSubagentSession describes an externally persisted child agent session.
// ParentAgentSessionID is empty when the child belongs directly to the imported
// root session; otherwise it references another item in Subagents.
type ImportedSubagentSession struct {
	AgentSessionID       string
	ParentAgentSessionID string
	ParentToolCallID     string
	Title                string
	Model                string
	Exchanges            []ImportedExchange
	Cursor               ExternalSessionCursor
	Unchanged            bool
}

type ExternalSessionImporter interface {
	AgentName() string
	ListExternalSessions(ctx context.Context, in ListExternalSessionsInput) (ListExternalSessionsResult, error)
	ImportExternalSession(ctx context.Context, in ImportExternalSessionInput) (ImportedExternalSession, error)
}

type StreamingExternalSessionImporter interface {
	ExternalSessionImporter
	ScanExternalSessions(ctx context.Context, in ListExternalSessionsInput, visit ExternalSessionVisitFunc) error
}

type ModelInfo struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Description   string   `json:"description,omitempty"`
	Hidden        bool     `json:"hidden,omitempty"`
	SupportEffort bool     `json:"supportEffort,omitempty"`
	Efforts       []string `json:"efforts,omitempty"`
}

type ModelList struct {
	CurrentModelID string      `json:"current_model_id,omitempty"`
	Models         []ModelInfo `json:"models,omitempty"`
}

type ModeInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type ModeList struct {
	CurrentModeID string     `json:"current_mode_id,omitempty"`
	Modes         []ModeInfo `json:"modes,omitempty"`
}

type CommandInfo struct {
	Name         string `json:"name"`
	Description  string `json:"description,omitempty"`
	ArgumentHint string `json:"argument_hint,omitempty"`
}

type CommandList struct {
	Commands []CommandInfo `json:"commands,omitempty"`
}

// EventType defines the type of a session event.
type EventType string

const (
	EventTypeMessageChunk    EventType = "message_chunk"
	EventTypeThoughtChunk    EventType = "thought_chunk"
	EventTypeToolCall        EventType = "tool_call"
	EventTypeToolUpdate      EventType = "tool_update"
	EventTypeTodoUpdate      EventType = "todo_update"
	EventTypeTaskUpdate      EventType = "task_update"
	EventTypePlanUpdate      EventType = "plan_update"
	EventTypeCompact         EventType = "compact_notice"
	EventTypeLogin           EventType = "login_notice"
	EventTypeMessageDone     EventType = "message_done"
	EventTypeTurnStart       EventType = "turn_start"
	EventTypeContextUpdate   EventType = "context_update"
	EventTypeRecovery        EventType = "recovery"
	EventTypeBackgroundTasks EventType = "background_tasks"
	EventTypeSteerUser       EventType = "steer_user"
)

// Event is a normalized session update emitted by any agent backend.
type Event struct {
	Type      EventType
	SessionID string
	Data      any
	// Silent marks an out-of-band update (e.g. a background tool call settling
	// while the session is idle) that should reach the timeline without opening
	// a new turn.
	Silent bool
}

type MessageChunk struct {
	Content         string `json:"content"`
	ParentToolUseID string `json:"parentToolUseId,omitempty"`
	TaskID          string `json:"taskId,omitempty"`
	SubagentType    string `json:"subagentType,omitempty"`
	TaskDescription string `json:"taskDescription,omitempty"`
}

type ThoughtChunk struct {
	ID              string `json:"id,omitempty"`
	Content         string `json:"content"`
	StartedAt       int64  `json:"startedAt,omitempty"`
	DurationMs      int64  `json:"durationMs,omitempty"`
	ParentToolUseID string `json:"parentToolUseId,omitempty"`
	TaskID          string `json:"taskId,omitempty"`
	SubagentType    string `json:"subagentType,omitempty"`
	TaskDescription string `json:"taskDescription,omitempty"`
}

type MessageDone struct {
	ContextWindow   ContextWindow `json:"contextWindow"`
	TokenUsage      *TokenUsage   `json:"tokenUsage,omitempty"`
	ParentToolUseID string        `json:"parentToolUseId,omitempty"`
	TaskID          string        `json:"taskId,omitempty"`
	SubagentType    string        `json:"subagentType,omitempty"`
	TaskDescription string        `json:"taskDescription,omitempty"`
}

// ContextUpdate carries live context-window usage between turn boundaries.
// Subagent updates reuse the same event with the child's ref fields so the
// router can attribute them to a synthetic child session.
type ContextUpdate struct {
	ContextWindow   ContextWindow `json:"contextWindow"`
	TokenUsage      *TokenUsage   `json:"tokenUsage,omitempty"`
	ParentToolUseID string        `json:"parentToolUseId,omitempty"`
	TaskID          string        `json:"taskId,omitempty"`
	SubagentType    string        `json:"subagentType,omitempty"`
	TaskDescription string        `json:"taskDescription,omitempty"`
}

type RecoveryStatus struct {
	Message string `json:"message"`
}

// SteerUser represents a user message injected mid-turn without canceling the
// active turn.
type SteerUser struct {
	ID        string `json:"id"`
	Content   string `json:"content"`
	Status    string `json:"status,omitempty"`
	Timestamp string `json:"timestamp,omitempty"`
	Seq       int    `json:"seq,omitempty"`
	Line      int    `json:"line,omitempty"`
}

// BackgroundTask represents a non-blocking background task (such as a Claude
// local_bash command) that may outlive the turn that launched it and later
// trigger an autonomous follow-up reply.
type BackgroundTask struct {
	TaskID      string `json:"taskId"`
	ToolUseID   string `json:"toolUseId,omitempty"`
	TaskType    string `json:"taskType,omitempty"`
	Description string `json:"description,omitempty"`
	// Subagent attribution for background tasks launched inside a subagent
	// conversation. ParentToolUseID is the parent Agent/invoke_subagent card
	// call id, SubagentTaskID is the subagent's task/conversation id, and
	// SubagentDescription is the human label of that subagent.
	ParentToolUseID     string `json:"parentToolUseId,omitempty"`
	SubagentTaskID      string `json:"subagentTaskId,omitempty"`
	SubagentDescription string `json:"subagentDescription,omitempty"`
}

// BackgroundTasksUpdate carries the full snapshot of currently running
// background tasks for a session.
type BackgroundTasksUpdate struct {
	Tasks []BackgroundTask `json:"tasks"`
}

type TodoItem struct {
	Content    string `json:"content"`
	ActiveForm string `json:"activeForm,omitempty"`
	Status     string `json:"status"`
}

type TodoUpdate struct {
	Items []TodoItem `json:"items"`
}

// TaskItem is one entry of the agent's session task list (Claude TaskCreate /
// TaskUpdate / TaskList / TaskGet). Status is normalized to MindFS task-tool
// statuses: pending, running, complete, failed, cancelled.
type TaskItem struct {
	ID          string `json:"id"`
	Subject     string `json:"subject"`
	Description string `json:"description,omitempty"`
	ActiveForm  string `json:"activeForm,omitempty"`
	Status      string `json:"status"`
}

// TaskListUpdate is a full snapshot of the session task list. Each event
// replaces the previous snapshot.
type TaskListUpdate struct {
	Items []TaskItem `json:"items"`
}

type PlanUpdate struct {
	ID      string `json:"id,omitempty"`
	Content string `json:"content"`
	Delta   bool   `json:"delta,omitempty"`
}

type CompactNotice struct {
	ID                      string   `json:"id,omitempty"`
	Status                  string   `json:"status,omitempty"`
	Summary                 string   `json:"summary,omitempty"`
	Trigger                 string   `json:"trigger,omitempty"`
	PreTokens               int      `json:"preTokens,omitempty"`
	PostTokens              int      `json:"postTokens,omitempty"`
	DurationMs              int64    `json:"durationMs,omitempty"`
	CumulativeDroppedTokens int      `json:"cumulativeDroppedTokens,omitempty"`
	PreservedMessages       int      `json:"preservedMessages,omitempty"`
	FileReferences          []string `json:"fileReferences,omitempty"`
	Instructions            string   `json:"instructions,omitempty"`
	Error                   string   `json:"error,omitempty"`
}

// MergeCompactNotice combines an incremental compact update onto an earlier
// notice with the same ID, preserving non-empty fields that the later update
// omits.
func MergeCompactNotice(prev, next CompactNotice) CompactNotice {
	out := prev
	if strings.TrimSpace(next.ID) != "" {
		out.ID = next.ID
	}
	if strings.TrimSpace(next.Status) != "" {
		out.Status = next.Status
	}
	if strings.TrimSpace(next.Summary) != "" {
		out.Summary = next.Summary
	}
	if strings.TrimSpace(next.Trigger) != "" {
		out.Trigger = next.Trigger
	}
	if next.PreTokens > 0 {
		out.PreTokens = next.PreTokens
	}
	if next.PostTokens > 0 {
		out.PostTokens = next.PostTokens
	}
	if next.DurationMs > 0 {
		out.DurationMs = next.DurationMs
	}
	if next.CumulativeDroppedTokens > 0 {
		out.CumulativeDroppedTokens = next.CumulativeDroppedTokens
	}
	if next.PreservedMessages > 0 {
		out.PreservedMessages = next.PreservedMessages
	}
	if len(next.FileReferences) > 0 {
		out.FileReferences = append([]string(nil), next.FileReferences...)
	}
	if strings.TrimSpace(next.Instructions) != "" {
		out.Instructions = next.Instructions
	}
	if strings.TrimSpace(next.Error) != "" {
		out.Error = next.Error
	}
	return out
}

type LoginNotice struct {
	Status          string `json:"status"`
	LoginID         string `json:"loginId,omitempty"`
	VerificationURL string `json:"verificationUrl,omitempty"`
	UserCode        string `json:"userCode,omitempty"`
	Error           string `json:"error,omitempty"`
	AuthMode        string `json:"authMode,omitempty"`
	PlanType        string `json:"planType,omitempty"`
}

type AskUserQuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type AskUserQuestionItem struct {
	Question    string                  `json:"question"`
	Header      string                  `json:"header,omitempty"`
	Options     []AskUserQuestionOption `json:"options,omitempty"`
	MultiSelect bool                    `json:"multiSelect,omitempty"`
}

type AskUserAnswer struct {
	ToolUseID string            `json:"toolUseId"`
	Answers   map[string]string `json:"answers"`
}

type ToolKind string

const (
	ToolKindRead       ToolKind = "read"
	ToolKindEdit       ToolKind = "edit"
	ToolKindDelete     ToolKind = "delete"
	ToolKindMove       ToolKind = "move"
	ToolKindSearch     ToolKind = "search"
	ToolKindWebSearch  ToolKind = "web_search"
	ToolKindExecute    ToolKind = "execute"
	ToolKindThink      ToolKind = "think"
	ToolKindFetch      ToolKind = "fetch"
	ToolKindTask       ToolKind = "task"
	ToolKindAskUser    ToolKind = "ask_user"
	ToolKindTodo       ToolKind = "todo"
	ToolKindSwitchMode ToolKind = "switch_mode"
	ToolKindOther      ToolKind = "other"
)

type ToolCallLocation struct {
	Path string `json:"path"`
	Line *int   `json:"line,omitempty"`
}

type ToolCallContentItem struct {
	Type       string  `json:"type"`
	Text       string  `json:"text,omitempty"`
	Path       string  `json:"path,omitempty"`
	ChangeKind string  `json:"changeKind,omitempty"`
	OldText    *string `json:"oldText,omitempty"`
	NewText    string  `json:"newText,omitempty"`
}

type ToolCall struct {
	CallID     string                `json:"callId"`
	Title      string                `json:"title,omitempty"`
	Status     string                `json:"status"`
	Kind       ToolKind              `json:"kind"`
	Content    []ToolCallContentItem `json:"content,omitempty"`
	Locations  []ToolCallLocation    `json:"locations,omitempty"`
	RawType    string                `json:"rawType,omitempty"`
	Meta       map[string]any        `json:"meta,omitempty"`
	StartedAt  int64                 `json:"startedAt,omitempty"`
	DurationMs int64                 `json:"durationMs,omitempty"`
}

func (tc ToolCall) IsWriteOperation() bool {
	switch tc.Kind {
	case ToolKindEdit, ToolKindDelete, ToolKindMove:
		return true
	default:
		return false
	}
}

func (tc ToolCall) GetAffectedPaths() []string {
	paths := make([]string, 0, len(tc.Locations))
	for _, loc := range tc.Locations {
		if loc.Path != "" {
			paths = append(paths, loc.Path)
		}
	}
	return paths
}

type TurnCanceler struct {
	mu     sync.RWMutex
	cancel context.CancelFunc
	turnID uint64
}

func (t *TurnCanceler) Begin(parent context.Context) (context.Context, uint64) {
	turnCtx, cancel := context.WithCancel(parent)
	turnID := atomic.AddUint64(&t.turnID, 1)

	t.mu.Lock()
	t.cancel = cancel
	t.turnID = turnID
	t.mu.Unlock()

	return turnCtx, turnID
}

func (t *TurnCanceler) Cancel() {
	t.mu.RLock()
	cancel := t.cancel
	t.mu.RUnlock()
	if cancel != nil {
		cancel()
	}
}

func (t *TurnCanceler) End(turnID uint64) {
	t.mu.Lock()
	if t.turnID == turnID {
		t.cancel = nil
	}
	t.mu.Unlock()
}
