package session

import (
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	agenttypes "mindfs/server/internal/agent/types"
)

const (
	TypeChat    = "chat"
	TypeView    = "view"
	TypeCommand = "command"
)

type Session struct {
	Key               string                   `json:"key"`
	HistoryRevision   int                      `json:"history_revision"`
	Type              string                   `json:"type"`
	ParentSessionKey  string                   `json:"parent_session_key,omitempty"`
	ParentToolCallID  string                   `json:"parent_tool_call_id,omitempty"`
	Source            string                   `json:"source,omitempty"`
	TaskID            string                   `json:"task_id,omitempty"`
	AgentCtxSeq       map[string]int           `json:"agent_ctx_seq,omitempty"`
	Model             string                   `json:"model,omitempty"`
	Shell             string                   `json:"shell,omitempty"`
	PlanMode          bool                     `json:"plan_mode,omitempty"`
	Name              string                   `json:"name"`
	Exchanges         []Exchange               `json:"exchanges"`
	RelatedFiles      []RelatedFile            `json:"related_files"`
	RelatedWorktree   *RelatedWorktree         `json:"related_worktree,omitempty"`
	LastContextWindow agenttypes.ContextWindow `json:"last_context_window,omitempty"`
	PinnedAt          *time.Time               `json:"pinned_at,omitempty"`
	CreatedAt         time.Time                `json:"created_at"`
	UpdatedAt         time.Time                `json:"updated_at"`
	ClosedAt          *time.Time               `json:"closed_at,omitempty"`
}

type Exchange struct {
	Seq              int                    `json:"seq"`
	Role             string                 `json:"role"`
	Agent            string                 `json:"agent,omitempty"`
	Model            string                 `json:"model,omitempty"`
	ModelDisplayName string                 `json:"model_display_name,omitempty"`
	Mode             string                 `json:"mode,omitempty"`
	Effort           string                 `json:"effort,omitempty"`
	FastService      string                 `json:"fast_service,omitempty"`
	Content          string                 `json:"content"`
	Selection        *ExchangeSelection     `json:"selection,omitempty"`
	TokenUsage       *agenttypes.TokenUsage `json:"token_usage,omitempty"`
	Timestamp        time.Time              `json:"timestamp"`
}

// ExchangeSelectionRange is one selected line range within a file.
type ExchangeSelectionRange struct {
	StartLine int `json:"start_line"`
	EndLine   int `json:"end_line"`
}

// ExchangeSelectionItem is one file selection attached to a user message.
type ExchangeSelectionItem struct {
	FilePath   string                   `json:"file_path"`
	StartLine  int                      `json:"start_line,omitempty"`
	EndLine    int                      `json:"end_line,omitempty"`
	LineRanges []ExchangeSelectionRange `json:"line_ranges,omitempty"`
	Text       string                   `json:"text,omitempty"`
}

// ExchangeSelection records the editor selections that were attached to a user
// message via ClientContext. It is persisted with the user exchange so clients
// can show the same file/line chips in the transcript that the agent received.
type ExchangeSelection struct {
	Items []ExchangeSelectionItem `json:"items,omitempty"`
}

// SteerUserAux records a user message injected mid-turn into an active
// assistant exchange without allocating a new exchange sequence number.
type SteerUserAux struct {
	ID        string             `json:"id"`
	Content   string             `json:"content"`
	Status    string             `json:"status,omitempty"`
	Timestamp time.Time          `json:"timestamp"`
	Selection *ExchangeSelection `json:"selection,omitempty"`
}

type ExchangeAux struct {
	Seq               int                        `json:"seq"`
	Line              int                        `json:"line"`
	ToolCall          *agenttypes.ToolCall       `json:"toolcall,omitempty"`
	Thought           string                     `json:"thought,omitempty"`
	ThoughtID         string                     `json:"thought_id,omitempty"`
	ThoughtDurationMs int64                      `json:"thought_duration_ms,omitempty"`
	Todo              *agenttypes.TodoUpdate     `json:"todo,omitempty"`
	Tasks             *agenttypes.TaskListUpdate `json:"tasks,omitempty"`
	Plan              *agenttypes.PlanUpdate     `json:"plan,omitempty"`
	Compact           *agenttypes.CompactNotice  `json:"compact,omitempty"`
	SteerUser         *SteerUserAux              `json:"steer_user,omitempty"`
}

// ToolCallSearchOptions controls how SearchToolCalls matches persisted tool
// call text. Zero value matches case-insensitive plain substrings.
type ToolCallSearchOptions struct {
	CaseSensitive bool
	WholeWord     bool
	Regex         bool
}

func isASCIIWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') ||
		(b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') ||
		b == '_'
}

func satisfiesWholeWordBytes(text string, start, end int) bool {
	if end <= start || start < 0 || end > len(text) {
		return false
	}
	if isASCIIWordByte(text[start]) && start > 0 && isASCIIWordByte(text[start-1]) {
		return false
	}
	if isASCIIWordByte(text[end-1]) && end < len(text) && isASCIIWordByte(text[end]) {
		return false
	}
	return true
}

// NewToolCallMatcher compiles a text predicate matching the web transcript
// search options. Empty/whitespace-only queries return (nil, nil).
func NewToolCallMatcher(query string, opts ToolCallSearchOptions) (func(string) bool, error) {
	if strings.TrimSpace(query) == "" {
		return nil, nil
	}
	if opts.Regex {
		flags := "(?m)"
		if !opts.CaseSensitive {
			flags = "(?im)"
		}
		re, err := regexp.Compile(flags + "(?:" + query + ")")
		if err != nil {
			return nil, err
		}
		return func(text string) bool {
			if text == "" {
				return false
			}
			for offset := 0; offset < len(text); {
				loc := re.FindStringIndex(text[offset:])
				if loc == nil {
					return false
				}
				start := offset + loc[0]
				end := offset + loc[1]
				if end > start && (!opts.WholeWord || satisfiesWholeWordBytes(text, start, end)) {
					return true
				}
				_, size := utf8.DecodeRuneInString(text[start:])
				if size <= 0 {
					size = 1
				}
				offset = start + size
			}
			return false
		}, nil
	}
	needle := strings.TrimSpace(query)
	if !opts.CaseSensitive {
		needle = strings.ToLower(needle)
	}
	return func(text string) bool {
		if text == "" {
			return false
		}
		haystack := text
		if !opts.CaseSensitive {
			haystack = strings.ToLower(text)
		}
		if !opts.WholeWord {
			return strings.Contains(haystack, needle)
		}
		for offset := 0; offset <= len(haystack)-len(needle); {
			rel := strings.Index(haystack[offset:], needle)
			if rel < 0 {
				return false
			}
			start := offset + rel
			end := start + len(needle)
			if satisfiesWholeWordBytes(haystack, start, end) {
				return true
			}
			_, size := utf8.DecodeRuneInString(haystack[start:])
			if size <= 0 {
				size = 1
			}
			offset = start + size
		}
		return false
	}, nil
}

// ToolCallMatches reports whether any text the web transcript search indexes
// for a tool call satisfies matches.
func ToolCallMatches(toolCall agenttypes.ToolCall, matches func(string) bool) bool {
	if matches == nil {
		return false
	}
	if matches(toolCall.Title) {
		return true
	}
	if toolCall.Meta != nil {
		for _, key := range []string{"title", "prompt", "command", "output", "input"} {
			if value, ok := toolCall.Meta[key].(string); ok && matches(value) {
				return true
			}
		}
	}
	for _, item := range toolCall.Content {
		if item.Type == "diff" {
			if item.OldText != nil && matches(*item.OldText) {
				return true
			}
			if matches(item.NewText) {
				return true
			}
			continue
		}
		if matches(item.Text) {
			return true
		}
	}
	for _, location := range toolCall.Locations {
		if matches(location.Path) {
			return true
		}
	}
	return false
}

// ToolCallMatchesQuery reports whether any text the web transcript search
// indexes for a tool call contains query (already lower-cased and trimmed).
func ToolCallMatchesQuery(toolCall agenttypes.ToolCall, lowerQuery string) bool {
	return ToolCallMatches(toolCall, func(text string) bool {
		return text != "" && strings.Contains(strings.ToLower(text), lowerQuery)
	})
}

func CompactExchangeAux(aux ExchangeAux) (ExchangeAux, bool) {
	if aux.ToolCall == nil {
		// Thinking is persisted as its own aux entry. Dropping it here makes
		// completed turns lose their reasoning as soon as the client syncs the
		// session from the server, even though the entry is on disk.
		if strings.TrimSpace(aux.Thought) != "" ||
			aux.Todo != nil ||
			aux.Tasks != nil ||
			aux.Plan != nil ||
			aux.Compact != nil ||
			aux.SteerUser != nil {
			return aux, true
		}
		return ExchangeAux{}, false
	}

	toolCall := CompactToolCall(*aux.ToolCall)
	aux.ToolCall = &toolCall
	aux.Thought = ""
	return aux, true
}

func CompactToolCall(toolCall agenttypes.ToolCall) agenttypes.ToolCall {
	preserveContent := PreserveToolCallContent(toolCall.Kind)
	switch {
	case preserveContent:
	case PreserveCommandExecutionContent(toolCall):
		toolCall.Content = truncateToolCallContent(toolCall.Content, maxExecToolCallContentBytes)
	default:
		toolCall.Content = nil
	}
	if !preserveContent {
		toolCall.Meta = compactToolCallMeta(toolCall.Meta)
	}
	return toolCall
}

func compactToolCallMeta(meta map[string]any) map[string]any {
	if len(meta) == 0 {
		return meta
	}
	out := make(map[string]any, len(meta))
	for key, value := range meta {
		switch key {
		case "output":
			continue
		default:
			out[key] = value
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func PreserveToolCallContent(kind agenttypes.ToolKind) bool {
	switch kind {
	case agenttypes.ToolKindEdit,
		agenttypes.ToolKindDelete,
		agenttypes.ToolKindMove,
		agenttypes.ToolKindAskUser,
		agenttypes.ToolKindTodo,
		agenttypes.ToolKindTask:
		return true
	default:
		return false
	}
}

const maxExecToolCallContentBytes = 128 * 1024
const truncationMarker = "\n...(truncated)"

func PreserveCommandExecutionContent(toolCall agenttypes.ToolCall) bool {
	if toolCall.Kind != agenttypes.ToolKindExecute || toolCall.RawType != "commandExecution" {
		return false
	}
	if toolCall.Meta == nil {
		return false
	}
	source, _ := toolCall.Meta["source"].(string)
	return strings.EqualFold(strings.TrimSpace(source), "userShell")
}

func InferCommandShellFromAux(aux map[int][]ExchangeAux) string {
	bestSeq := 0
	shell := ""
	for seq, items := range aux {
		if seq < bestSeq {
			continue
		}
		for _, item := range items {
			if item.ToolCall == nil || item.ToolCall.Meta == nil {
				continue
			}
			toolCall := item.ToolCall
			if toolCall.Kind != agenttypes.ToolKindExecute || toolCall.RawType != "commandExecution" {
				continue
			}
			source, _ := toolCall.Meta["source"].(string)
			phase, _ := toolCall.Meta["phase"].(string)
			value, _ := toolCall.Meta["shell"].(string)
			value = strings.TrimSpace(value)
			if !strings.EqualFold(strings.TrimSpace(source), "userShell") || strings.TrimSpace(phase) != "final" || value == "" {
				continue
			}
			bestSeq = seq
			shell = value
		}
	}
	return shell
}

func truncateToolCallContent(items []agenttypes.ToolCallContentItem, maxBytes int) []agenttypes.ToolCallContentItem {
	if maxBytes <= 0 || len(items) == 0 {
		return nil
	}
	out := make([]agenttypes.ToolCallContentItem, 0, len(items))
	remaining := maxBytes
	for _, item := range items {
		if remaining <= 0 {
			break
		}
		if item.Type == "text" {
			limit := remaining
			if len(item.Text) > limit {
				if remaining <= len(truncationMarker) {
					item.Text = truncationMarker[:remaining]
					out = append(out, item)
					break
				}
				limit -= len(truncationMarker)
			}
			text, used, truncated := truncateStringBytes(item.Text, limit)
			item.Text = text
			remaining -= used
			if truncated {
				item.Text += truncationMarker
				out = append(out, item)
				break
			}
		}
		out = append(out, item)
	}
	return out
}

func truncateStringBytes(value string, maxBytes int) (string, int, bool) {
	if maxBytes <= 0 {
		return "", 0, value != ""
	}
	if len(value) <= maxBytes {
		return value, len(value), false
	}
	end := maxBytes
	for end > 0 && (value[end]&0xC0) == 0x80 {
		end--
	}
	if end == 0 {
		return "", 0, true
	}
	return value[:end], end, true
}

type RelatedFile struct {
	RootID           string `json:"root_id,omitempty"`
	RepoPath         string `json:"repo_path,omitempty"`
	RepoName         string `json:"repo_name,omitempty"`
	RepoKind         string `json:"repo_kind,omitempty"`
	Path             string `json:"path"`
	Head             string `json:"head,omitempty"`
	Relation         string `json:"relation"`
	CreatedBySession bool   `json:"created_by_session"`
}

type RelatedWorktree struct {
	RootID    string    `json:"root_id"`
	Path      string    `json:"path"`
	Branch    string    `json:"branch,omitempty"`
	Head      string    `json:"head,omitempty"`
	Current   *bool     `json:"current,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

type SearchOptions struct {
	Query string
	Limit int
}

type SearchHit struct {
	Key              string           `json:"key"`
	Type             string           `json:"type"`
	ParentSessionKey string           `json:"parent_session_key,omitempty"`
	ParentToolCallID string           `json:"parent_tool_call_id,omitempty"`
	Source           string           `json:"source,omitempty"`
	TaskID           string           `json:"task_id,omitempty"`
	Agent            string           `json:"agent,omitempty"`
	Model            string           `json:"model,omitempty"`
	Shell            string           `json:"shell,omitempty"`
	Name             string           `json:"name"`
	RelatedWorktree  *RelatedWorktree `json:"related_worktree,omitempty"`
	CreatedAt        time.Time        `json:"created_at"`
	UpdatedAt        time.Time        `json:"updated_at"`
	ClosedAt         *time.Time       `json:"closed_at,omitempty"`
	MatchType        string           `json:"match_type"`
	MatchScore       int              `json:"match_score"`
	Seq              int              `json:"seq"`
	Snippet          string           `json:"snippet,omitempty"`
}

// InferAgentFromSession derives the display agent from session data.
func InferAgentFromSession(s *Session) string {
	if s == nil {
		return ""
	}
	for i := len(s.Exchanges) - 1; i >= 0; i-- {
		if agent := strings.TrimSpace(s.Exchanges[i].Agent); agent != "" {
			return agent
		}
	}
	if len(s.AgentCtxSeq) == 1 {
		for agent := range s.AgentCtxSeq {
			return agent
		}
	}
	return ""
}

// InferEffortFromSession derives the latest non-empty effort from session data.
func InferEffortFromSession(s *Session) string {
	if s == nil || len(s.Exchanges) == 0 {
		return ""
	}
	return strings.TrimSpace(s.Exchanges[len(s.Exchanges)-1].Effort)
}

// InferFastServiceFromSession derives the latest fast-service setting from session data.
func InferFastServiceFromSession(s *Session) string {
	if s == nil || len(s.Exchanges) == 0 {
		return ""
	}
	return strings.TrimSpace(s.Exchanges[len(s.Exchanges)-1].FastService)
}

// InferModeFromSession derives the latest non-empty mode from session data.
func InferModeFromSession(s *Session) string {
	if s == nil || len(s.Exchanges) == 0 {
		return ""
	}
	return strings.TrimSpace(s.Exchanges[len(s.Exchanges)-1].Mode)
}
