package antigravity

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	types "mindfs/server/internal/agent/types"
)

type UpstreamContextWindowUsage struct {
	EstimatedTokensUsed    flexInt64  `json:"estimatedTokensUsed"`
	MaxContextTokens       flexInt64  `json:"maxContextTokens"`
	GeneratorMetadataIndex *flexInt64 `json:"generatorMetadataIndex,omitempty"`
}

type UpstreamAgentStateUpdate struct {
	Update struct {
		ConversationID       string `json:"conversationId"`
		TrajectoryID         string `json:"trajectoryId"`
		Status               string `json:"status"`
		MainTrajectoryUpdate *struct {
			StepsUpdate *struct {
				Indices     []uint32 `json:"indices"`
				TotalLength uint32   `json:"totalLength"`
			} `json:"stepsUpdate"`
		} `json:"mainTrajectoryUpdate"`
		ContextWindowUsage *UpstreamContextWindowUsage `json:"contextWindowUsage"`
	} `json:"update"`
}

type UpstreamTrajectoryResp struct {
	Trajectory struct {
		TrajectoryID   string           `json:"trajectoryId"`
		CascadeID      string           `json:"cascadeId"`
		TrajectoryType string           `json:"trajectoryType"`
		WorkspaceUris  []string         `json:"workspaceUris"`
		Steps         []TrajectoryStep `json:"steps"`
		Summary       string           `json:"summary"`
		Annotations   *struct {
			Title       string `json:"title"`
			PlanExecute bool   `json:"planExecute,omitempty"`
		} `json:"annotations"`
		Metadata *struct {
			ParentConversationID string `json:"parentConversationId"`
			RootConversationID   string `json:"rootConversationId"`
			SubagentSpec         *struct {
				TypeName string `json:"typeName"`
				Role     string `json:"role"`
			} `json:"subagentSpec"`
		} `json:"metadata"`
		ExecutorMetadatas []struct {
			CascadeConfig json.RawMessage `json:"cascadeConfig"`
		} `json:"executorMetadatas"`
	} `json:"trajectory"`
	Status        string `json:"status"`
	NumTotalSteps int    `json:"numTotalSteps,omitempty"`
}

type CascadeTrajectorySummary struct {
	Summary          string   `json:"summary"`
	TrajectoryType   string   `json:"trajectoryType"`
	StepCount        int      `json:"stepCount"`
	LastModifiedTime string   `json:"lastModifiedTime"`
	CreatedTime      string   `json:"createdTime"`
	Status           string   `json:"status"`
	WorkspaceUris    []string `json:"workspaceUris"`
	Workspaces       []struct {
		WorkspaceFolderAbsoluteURI string `json:"workspaceFolderAbsoluteUri"`
	} `json:"workspaces"`
	Annotations *struct {
		Title    string `json:"title"`
		Archived bool   `json:"archived"`
	} `json:"annotations"`
	TrajectoryMetadata *struct {
		ParentConversationID string `json:"parentConversationId"`
		RootConversationID   string `json:"rootConversationId"`
		TrajectoryType       string `json:"trajectoryType"`
	} `json:"trajectoryMetadata"`
}

type UpstreamListBackgroundTasksResp struct {
	Tasks []struct {
		ConversationID string `json:"conversationId"`
		Conversation2  string `json:"conversation_id"`
		Task           struct {
			TaskID      string `json:"taskId"`
			TaskID2     string `json:"task_id"`
			ToolName    string `json:"toolName"`
			ToolName2   string `json:"tool_name"`
			ToolSummary string `json:"toolSummary"`
			ToolSum2    string `json:"tool_summary"`
			Description string `json:"description"`
			StartTime   string `json:"startTime"`
			StartTime2  string `json:"start_time"`
			StepIndex   int    `json:"stepIndex"`
			StepIndex2  int    `json:"step_index"`
			LogURI      string `json:"logUri"`
			LogURI2     string `json:"log_uri"`
			IsDaemon    bool   `json:"isDaemon"`
			IsDaemon2   bool   `json:"is_daemon"`
		} `json:"task"`
	} `json:"tasks"`
}

type UpstreamBackgroundTask struct {
	ConversationID string
	TaskID         string
	StepIndex      int
	ToolName       string
	ToolSummary    string
	Description    string
	StartTime      string
	LogURI         string
	IsDaemon       bool
}

type UpstreamTokenGroup struct {
	Name      string               `json:"name"`
	Children  []UpstreamTokenGroup `json:"children,omitempty"`
	NumTokens flexInt64            `json:"numTokens"`
}

type UpstreamTopLevelTokenGroup struct {
	Name      string               `json:"name"`
	Type      json.RawMessage      `json:"type"`
	Source    json.RawMessage      `json:"source"`
	NumTokens flexInt64            `json:"numTokens"`
	Children  []UpstreamTokenGroup `json:"children,omitempty"`
}

type UpstreamTokenBreakdown struct {
	Groups      []UpstreamTopLevelTokenGroup `json:"groups,omitempty"`
	TotalTokens flexInt64                    `json:"totalTokens"`
}

type UpstreamGeneratorMetadata struct {
	ChatModel struct {
		Model             string `json:"model"`
		ModelDisplayName  string `json:"modelDisplayName"`
		ChatStartMetadata *struct {
			ContextWindowMetadata *struct {
				MaxContextTokens    flexInt64               `json:"maxContextTokens"`
				EstimatedTokensUsed flexInt64               `json:"estimatedTokensUsed"`
				TokenBreakdown      *UpstreamTokenBreakdown `json:"tokenBreakdown,omitempty"`
			} `json:"contextWindowMetadata"`
		} `json:"chatStartMetadata"`
		Usage *struct {
			InputTokens              flexInt64 `json:"inputTokens"`
			OutputTokens             flexInt64 `json:"outputTokens"`
			CacheCreationTokens      flexInt64 `json:"cacheCreationTokens"`
			CacheCreationInputTokens flexInt64 `json:"cacheCreationInputTokens"`
			CacheReadTokens          flexInt64 `json:"cacheReadTokens"`
			ThinkingOutputTokens     flexInt64 `json:"thinkingOutputTokens"`
		} `json:"usage"`
	} `json:"chatModel"`
}

// aggregateGeneratorMetadataUsage sums per-model-call token telemetry across a
// slice of newly produced generatorMetadata entries into MindFS's normalized
// per-turn TokenUsage (logical InputTokens before cache discounts). Optional
// trajectory steps are used to resolve step-indexed chat token breakdown items
// (e.g. "12: GENERIC", "14: PLANNER_RESPONSE") into readable tool/message labels.
func aggregateGeneratorMetadataUsage(entries []UpstreamGeneratorMetadata, steps []TrajectoryStep) (*types.TokenUsage, types.ContextWindow) {
	var (
		totalInput      int64
		totalOutput     int64
		totalCacheRead  int64
		totalCacheWrite int64
		hasUsage        bool
		latestCW        types.ContextWindow
	)
	for _, entry := range entries {
		cm := entry.ChatModel
		if cm.ChatStartMetadata != nil && cm.ChatStartMetadata.ContextWindowMetadata != nil {
			cwm := cm.ChatStartMetadata.ContextWindowMetadata
			if cwm.EstimatedTokensUsed > 0 || cwm.MaxContextTokens > 0 || cwm.TokenBreakdown != nil {
				breakdown := normalizeAntigravityTokenBreakdown(
					cwm.TokenBreakdown,
					int(cwm.EstimatedTokensUsed),
					int(cwm.MaxContextTokens),
					steps,
				)
				used := int(cwm.EstimatedTokensUsed)
				if used <= 0 && breakdown != nil {
					used = breakdown.TotalTokens
				}
				nextCW := types.ContextWindow{
					TotalTokens:        used,
					ModelContextWindow: int(cwm.MaxContextTokens),
					Breakdown:          breakdown,
				}
				latestCW = nextCW.PreserveBreakdownFrom(latestCW)
			}
		}
		u := cm.Usage
		if u == nil {
			continue
		}
		uncached := max(int64(0), int64(u.InputTokens))
		cacheWrite := max(int64(0), int64(u.CacheCreationTokens))
		if cacheWrite == 0 {
			cacheWrite = max(int64(0), int64(u.CacheCreationInputTokens))
		}
		cacheRead := max(int64(0), int64(u.CacheReadTokens))
		outTokens := max(int64(0), int64(u.OutputTokens))
		thinkTokens := max(int64(0), int64(u.ThinkingOutputTokens))

		logicalInput := uncached + cacheWrite + cacheRead
		logicalOutput := outTokens + thinkTokens
		if logicalInput == 0 && logicalOutput == 0 && cacheRead == 0 && cacheWrite == 0 {
			continue
		}
		hasUsage = true
		totalInput += logicalInput
		totalOutput += logicalOutput
		totalCacheRead += cacheRead
		totalCacheWrite += cacheWrite
	}
	if !hasUsage {
		return nil, latestCW
	}
	cr := int(totalCacheRead)
	cw := int(totalCacheWrite)
	return &types.TokenUsage{
		InputTokens:      int(totalInput),
		OutputTokens:     int(totalOutput),
		CacheReadTokens:  &cr,
		CacheWriteTokens: &cw,
	}, latestCW
}

// extractCompactTokensFromGeneratorMetadata inspects a turn's model call
// telemetry to locate a context-window token drop caused by compaction.
func extractCompactTokensFromGeneratorMetadata(entries []UpstreamGeneratorMetadata, baselinePreTokens int) (int, int) {
	peak := baselinePreTokens
	dropPre := 0
	dropPost := 0
	for _, entry := range entries {
		cm := entry.ChatModel
		if cm.ChatStartMetadata == nil || cm.ChatStartMetadata.ContextWindowMetadata == nil {
			continue
		}
		cwm := cm.ChatStartMetadata.ContextWindowMetadata
		used := int(cwm.EstimatedTokensUsed)
		if used <= 0 && cwm.TokenBreakdown != nil {
			used = int(cwm.TokenBreakdown.TotalTokens)
		}
		if used <= 0 {
			continue
		}
		if peak > 0 && used < peak {
			dropPre = peak
			dropPost = used
			peak = used
		} else if used > peak {
			peak = used
		}
	}
	return dropPre, dropPost
}

const maxBreakdownCategoryItems = 20

func normalizeAntigravityTokenType(raw json.RawMessage, fallbackName string) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed != "" && trimmed != "null" {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			norm := strings.ToUpper(strings.TrimSpace(s))
			norm = strings.TrimPrefix(norm, "TOKEN_TYPE_")
			if norm != "" && norm != "UNSPECIFIED" {
				return norm
			}
		}
		var n int
		if json.Unmarshal(raw, &n) == nil {
			switch n {
			case 1:
				return "SYSTEM_PROMPT"
			case 2:
				return "TOOLS"
			case 3:
				return "RULES"
			case 4:
				return "MCP_TOOLS"
			case 5:
				return "SKILLS"
			case 6:
				return "SUBAGENTS"
			case 7:
				return "CHAT_MESSAGES"
			case 8:
				return "WORKFLOWS"
			case 9:
				return "PLUGINS"
			case 10:
				return "FLOWS"
			}
		}
	}
	lower := strings.ToLower(strings.TrimSpace(fallbackName))
	switch {
	case strings.Contains(lower, "system prompt"):
		return "SYSTEM_PROMPT"
	case strings.Contains(lower, "mcp"):
		return "MCP_TOOLS"
	case lower == "tools":
		return "TOOLS"
	case strings.Contains(lower, "rule"):
		return "RULES"
	case strings.Contains(lower, "skill"):
		return "SKILLS"
	case strings.Contains(lower, "subagent"):
		return "SUBAGENTS"
	case strings.Contains(lower, "chat message"):
		return "CHAT_MESSAGES"
	case strings.Contains(lower, "workflow"):
		return "WORKFLOWS"
	case strings.Contains(lower, "plugin"):
		return "PLUGINS"
	case strings.Contains(lower, "flow"):
		return "FLOWS"
	default:
		return ""
	}
}

func convertUpstreamTokenChildren(children []UpstreamTokenGroup) []types.ContextBreakdownItem {
	if len(children) == 0 {
		return nil
	}
	out := make([]types.ContextBreakdownItem, 0, len(children))
	for _, ch := range children {
		tokens := int(ch.NumTokens)
		if tokens <= 0 {
			continue
		}
		name := strings.TrimSpace(ch.Name)
		if name == "" {
			name = "item"
		}
		out = append(out, types.ContextBreakdownItem{
			Name:   name,
			Tokens: tokens,
			Items:  convertUpstreamTokenChildren(ch.Children),
		})
	}
	return out
}

func parseAntigravityChatStepRef(stepName string) (int, string) {
	raw := strings.TrimSpace(stepName)
	stepIdx := -1
	kind := raw
	if idx := strings.Index(raw, ":"); idx >= 0 {
		prefix := strings.TrimSpace(raw[:idx])
		if n, err := strconv.Atoi(prefix); err == nil && n >= 0 {
			stepIdx = n
		}
		kind = strings.TrimSpace(raw[idx+1:])
	}
	kind = strings.TrimPrefix(strings.ToUpper(kind), "CORTEX_STEP_TYPE_")
	return stepIdx, kind
}

func classifyAntigravityChatStepCategory(stepName string) string {
	_, kind := parseAntigravityChatStepRef(stepName)
	switch kind {
	case "USER_INPUT":
		return "user_messages"
	case "PLANNER_RESPONSE", "NOTIFY_USER":
		return "assistant_messages"
	case "SYSTEM_MESSAGE", "EPHEMERAL_MESSAGE", "CHECKPOINT", "CONVERSATION_HISTORY":
		return "injected"
	default:
		return "tool_results"
	}
}

func truncateBreakdownSnippet(text string, maxRunes int) string {
	s := strings.TrimSpace(text)
	if s == "" {
		return ""
	}
	if start := strings.Index(s, "<USER_REQUEST>"); start >= 0 {
		s = s[start+len("<USER_REQUEST>"):]
		if end := strings.Index(s, "</USER_REQUEST>"); end >= 0 {
			s = s[:end]
		}
	}
	for _, marker := range []string{"\n[REPLY_TIPS]", "[REPLY_TIPS]", "\nMindFS context:", "<ADDITIONAL_METADATA>"} {
		if idx := strings.Index(s, marker); idx >= 0 {
			s = s[:idx]
		}
	}
	// Strip leading markdown heading markers and collapse whitespace into single spaces.
	s = strings.TrimLeft(strings.TrimSpace(s), "#>-* ")
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return ""
	}
	collapsed := strings.Join(fields, " ")
	if maxRunes <= 0 || utf8.RuneCountInString(collapsed) <= maxRunes {
		return collapsed
	}
	runes := []rune(collapsed)
	return strings.TrimSpace(string(runes[:maxRunes])) + "…"
}

func argIntValue(args map[string]any, keys ...string) int {
	for _, k := range keys {
		raw, ok := args[k]
		if !ok || raw == nil {
			continue
		}
		switch v := raw.(type) {
		case int:
			if v > 0 {
				return v
			}
		case int64:
			if v > 0 {
				return int(v)
			}
		case float64:
			if v > 0 {
				return int(v)
			}
		case string:
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
				return n
			}
		}
	}
	return 0
}

func formatBreakdownPathTarget(rawPath string, startLine, endLine int) string {
	p := strings.TrimSpace(FileURIToPath(rawPath))
	p = strings.ReplaceAll(p, "\\", "/")
	p = strings.TrimRight(p, "/")
	base := p
	if idx := strings.LastIndex(p, "/"); idx >= 0 {
		base = p[idx+1:]
	}
	base = strings.TrimSpace(base)
	if base == "" || base == "." {
		return ""
	}
	if startLine > 0 && endLine >= startLine {
		return fmt.Sprintf("%s:%d-%d", base, startLine, endLine)
	}
	if startLine > 0 {
		return fmt.Sprintf("%s:%d", base, startLine)
	}
	return base
}

func resolveAntigravityToolStep(step *TrajectoryStep, stepIdx int, kind string) (toolName, callLabel, callDetail string) {
	stepTag := ""
	if stepIdx >= 0 {
		stepTag = fmt.Sprintf("#%d", stepIdx)
	}
	if step == nil {
		toolName = strings.ToLower(strings.TrimSpace(kind))
		if toolName == "" || toolName == "generic" {
			toolName = "tool"
		}
		return toolName, firstNonEmpty(stepTag, toolName), ""
	}

	toolName = strings.TrimSpace(extractStepToolName(*step))
	if toolName == "" || strings.EqualFold(toolName, "generic") {
		toolName = strings.ToLower(strings.TrimSpace(kind))
		if toolName == "" || toolName == "generic" {
			toolName = "tool"
		}
	}

	var target string
	args := extractGenericArgsMap(*step)
	if len(args) > 0 {
		if rawPath := firstNonEmpty(
			argStringValue(args, "Path"),
			argStringValue(args, "path"),
			argStringValue(args, "file_path"),
			argStringValue(args, "FilePath"),
		); rawPath != "" {
			startLine := argIntValue(args, "StartLine", "startLine", "start_line")
			endLine := argIntValue(args, "EndLine", "endLine", "end_line")
			target = formatBreakdownPathTarget(rawPath, startLine, endLine)
		}
	}
	if target == "" && step.ViewFile != nil {
		rawURI := firstNonEmpty(step.ViewFile.AbsolutePathURI)
		if rawURI == "" && step.ViewFile.MediaData != nil {
			rawURI = step.ViewFile.MediaData.SourceURI
		}
		if rawURI != "" {
			startLine := 0
			if step.ViewFile.StartLine > 0 {
				startLine = step.ViewFile.StartLine + 1
			}
			target = formatBreakdownPathTarget(rawURI, startLine, step.ViewFile.EndLine)
		}
	}
	if target == "" && step.CodeAction != nil {
		if uri := codeActionURI(*step); uri != "" {
			target = formatBreakdownPathTarget(uri, 0, 0)
		}
	}
	if target == "" {
		toolCallSummary := ""
		if step.ToolCall != nil {
			toolCallSummary = step.ToolCall.ToolSummary
		}
		target = firstNonEmpty(
			argStringValue(args, "toolSummary"),
			argStringValue(args, "ToolSummary"),
			strings.TrimSpace(step.Metadata.ToolSummary),
			strings.TrimSpace(toolCallSummary),
		)
	}
	if target == "" {
		if q := firstNonEmpty(
			argStringValue(args, "query"),
			argStringValue(args, "Query"),
			argStringValue(args, "pattern"),
			argStringValue(args, "Pattern"),
		); q != "" {
			target = q
		} else if step.GrepSearch != nil && step.GrepSearch.Query != "" {
			target = step.GrepSearch.Query
		} else if step.CodeSearch != nil && step.CodeSearch.Query != "" {
			target = step.CodeSearch.Query
		} else if step.SearchWeb != nil && step.SearchWeb.Query != "" {
			target = step.SearchWeb.Query
		} else if step.Find != nil && step.Find.Pattern != "" {
			target = step.Find.Pattern
		}
	}
	if target == "" {
		if cmd := firstNonEmpty(
			argStringValue(args, "CommandLine"),
			argStringValue(args, "command"),
			argStringValue(args, "Role"),
			argStringValue(args, "Description"),
		); cmd != "" {
			target = cmd
		} else if step.RunCommand != nil {
			target = firstNonEmpty(step.RunCommand.CommandLine, step.RunCommand.ProposedCommandLine)
		}
	}
	if target == "" {
		if tc, ok := buildToolCallFromStep(*step, stepIdx); ok {
			title := strings.TrimSpace(tc.Title)
			if title != "" && !strings.EqualFold(title, toolName) {
				target = title
			}
		}
	}

	target = truncateBreakdownSnippet(target, 48)
	if target != "" {
		return toolName, target, stepTag
	}
	return toolName, firstNonEmpty(stepTag, toolName), ""
}

func summarizePlannerToolCalls(calls []struct {
	ID            string `json:"id,omitempty"`
	Name          string `json:"name,omitempty"`
	ArgumentsJson string `json:"argumentsJson,omitempty"`
}) string {
	if len(calls) == 0 {
		return ""
	}
	if len(calls) == 1 {
		name := strings.TrimSpace(calls[0].Name)
		if name == "" {
			name = "tool"
		}
		var args map[string]any
		if raw := strings.TrimSpace(calls[0].ArgumentsJson); raw != "" && json.Unmarshal([]byte(raw), &args) == nil {
			if rawPath := firstNonEmpty(argStringValue(args, "Path"), argStringValue(args, "path")); rawPath != "" {
				if base := formatBreakdownPathTarget(rawPath, 0, 0); base != "" {
					return name + " · " + base
				}
			}
			if summary := firstNonEmpty(
				argStringValue(args, "toolSummary"),
				argStringValue(args, "ToolSummary"),
				argStringValue(args, "query"),
				argStringValue(args, "Role"),
			); summary != "" {
				return name + " · " + truncateBreakdownSnippet(summary, 32)
			}
		}
		return name
	}
	var order []string
	counts := map[string]int{}
	for _, c := range calls {
		name := strings.TrimSpace(c.Name)
		if name == "" {
			name = "tool"
		}
		if counts[name] == 0 {
			order = append(order, name)
		}
		counts[name]++
	}
	parts := make([]string, 0, len(order))
	for _, name := range order {
		if counts[name] > 1 {
			parts = append(parts, fmt.Sprintf("%s ×%d", name, counts[name]))
		} else {
			parts = append(parts, name)
		}
	}
	return truncateBreakdownSnippet(strings.Join(parts, ", "), 48)
}

func resolveAntigravityAssistantStep(step *TrajectoryStep, stepIdx int, kind string) (groupKey, groupLabel, itemName, itemDetail string) {
	stepTag := ""
	if stepIdx >= 0 {
		stepTag = fmt.Sprintf("#%d", stepIdx)
	}
	if step != nil {
		if step.PlannerResponse != nil {
			replyText := firstNonEmpty(
				strings.TrimSpace(step.PlannerResponse.ModifiedResponse),
				strings.TrimSpace(step.PlannerResponse.Response),
			)
			if replyText != "" {
				return "replies", "Assistant text", truncateBreakdownSnippet(replyText, 48), stepTag
			}
			if len(step.PlannerResponse.ToolCalls) > 0 {
				return "tool_calls", "Tool calls", summarizePlannerToolCalls(step.PlannerResponse.ToolCalls), stepTag
			}
			if thinking := firstNonEmpty(
				strings.TrimSpace(step.PlannerResponse.Thinking),
				strings.TrimSpace(step.PlannerResponse.RawThinking),
			); thinking != "" {
				return "thinking", "Thinking", truncateBreakdownSnippet(thinking, 48), stepTag
			}
		}
		if step.NotifyUser != nil && strings.TrimSpace(step.NotifyUser.NotificationContent) != "" {
			return "replies", "Assistant text", truncateBreakdownSnippet(step.NotifyUser.NotificationContent, 48), stepTag
		}
	}
	if kind == "NOTIFY_USER" {
		return "replies", "Assistant text", firstNonEmpty(stepTag, "Notify"), ""
	}
	return "planner", "Assistant responses", firstNonEmpty(stepTag, "Response"), ""
}

func injectedStepGroupInfo(kind string) (key, label string) {
	switch kind {
	case "CHECKPOINT":
		return "checkpoint", "Context checkpoints"
	case "SYSTEM_MESSAGE":
		return "system_message", "System messages"
	case "EPHEMERAL_MESSAGE":
		return "ephemeral_message", "Ephemeral messages"
	case "CONVERSATION_HISTORY":
		return "conversation_history", "Conversation history"
	default:
		return strings.ToLower(kind), kind
	}
}

func sortAndCapBreakdownItems(items []types.ContextBreakdownItem, limit int) []types.ContextBreakdownItem {
	if len(items) == 0 {
		return nil
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Tokens != items[j].Tokens {
			return items[i].Tokens > items[j].Tokens
		}
		return items[i].Name < items[j].Name
	})
	if limit > 0 && len(items) > limit {
		restTokens := 0
		restCount := len(items) - limit
		for _, item := range items[limit:] {
			restTokens += item.Tokens
		}
		capped := make([]types.ContextBreakdownItem, 0, limit+1)
		capped = append(capped, items[:limit]...)
		if restTokens > 0 {
			capped = append(capped, types.ContextBreakdownItem{
				Name:   fmt.Sprintf("+%d more", restCount),
				Tokens: restTokens,
				Detail: "overflow",
			})
		}
		return capped
	}
	return items
}

const (
	maxToolGroupSubItems      = 5
	maxAssistantGroupSubItems = 8
)

func normalizeAntigravityTokenBreakdown(tb *UpstreamTokenBreakdown, estimatedUsed, maxContextTokens int, steps []TrajectoryStep) *types.ContextBreakdown {
	if tb == nil || len(tb.Groups) == 0 {
		return nil
	}
	type bucket struct {
		tokens int
		items  []types.ContextBreakdownItem
	}
	buckets := map[string]*bucket{}
	add := func(key string, tokens int, items ...types.ContextBreakdownItem) {
		if tokens <= 0 && len(items) == 0 {
			return
		}
		b := buckets[key]
		if b == nil {
			b = &bucket{}
			buckets[key] = b
		}
		b.tokens += tokens
		b.items = append(b.items, items...)
	}

	type groupedItems struct {
		label  string
		tokens int
		items  []types.ContextBreakdownItem
	}
	toolGroups := map[string]*groupedItems{}
	assistantGroups := map[string]*groupedItems{}
	injectedGroups := map[string]*groupedItems{}
	appendGroup := func(m map[string]*groupedItems, key, label string, item types.ContextBreakdownItem) {
		g := m[key]
		if g == nil {
			g = &groupedItems{label: label}
			m[key] = g
		}
		g.tokens += item.Tokens
		g.items = append(g.items, item)
	}

	for _, g := range tb.Groups {
		gTokens := int(g.NumTokens)
		if gTokens <= 0 {
			continue
		}
		gName := strings.TrimSpace(g.Name)
		gType := normalizeAntigravityTokenType(g.Type, gName)
		children := convertUpstreamTokenChildren(g.Children)

		switch gType {
		case "SYSTEM_PROMPT":
			if len(children) > 0 {
				add("system_prompt", gTokens, children...)
			} else {
				add("system_prompt", gTokens, types.ContextBreakdownItem{Name: firstNonEmpty(gName, "System Prompt"), Tokens: gTokens})
			}
		case "SUBAGENTS", "PLUGINS", "WORKFLOWS", "FLOWS":
			item := types.ContextBreakdownItem{
				Name:   firstNonEmpty(gName, strings.ToLower(gType)),
				Tokens: gTokens,
			}
			if len(children) > 1 || (len(children) == 1 && !strings.EqualFold(children[0].Name, item.Name)) {
				item.Items = sortAndCapBreakdownItems(children, maxBreakdownCategoryItems)
			}
			add("system_prompt", gTokens, item)
		case "TOOLS":
			if len(children) > 0 {
				add("tools", gTokens, children...)
			} else {
				add("tools", gTokens, types.ContextBreakdownItem{Name: firstNonEmpty(gName, "Tools"), Tokens: gTokens})
			}
		case "MCP_TOOLS":
			if len(children) > 0 {
				add("tools", gTokens, children...)
			} else {
				add("tools", gTokens, types.ContextBreakdownItem{Name: firstNonEmpty(gName, "MCP Tools"), Tokens: gTokens})
			}
		case "RULES":
			if len(children) > 0 {
				add("injected", gTokens, children...)
			} else {
				add("injected", gTokens, types.ContextBreakdownItem{Name: firstNonEmpty(gName, "Rules"), Tokens: gTokens})
			}
		case "SKILLS":
			if len(children) > 0 {
				add("skills", gTokens, children...)
			} else {
				add("skills", gTokens, types.ContextBreakdownItem{Name: firstNonEmpty(gName, "Skills"), Tokens: gTokens})
			}
		case "CHAT_MESSAGES":
			if len(children) == 0 {
				add("other", gTokens, types.ContextBreakdownItem{Name: firstNonEmpty(gName, "Chat Messages"), Tokens: gTokens})
				continue
			}
			childSum := 0
			for _, ch := range children {
				childSum += ch.Tokens
				stepIdx, kind := parseAntigravityChatStepRef(ch.Name)
				var step *TrajectoryStep
				if stepIdx >= 0 && stepIdx < len(steps) {
					step = &steps[stepIdx]
				}
				catKey := classifyAntigravityChatStepCategory(ch.Name)
				switch catKey {
				case "user_messages":
					label := ""
					if step != nil {
						label = truncateBreakdownSnippet(extractUserInputText(*step), 48)
					}
					detail := ""
					if stepIdx >= 0 {
						detail = fmt.Sprintf("#%d", stepIdx)
					}
					if label == "" {
						label = "User message"
					}
					add("user_messages", ch.Tokens, types.ContextBreakdownItem{
						Name:   label,
						Tokens: ch.Tokens,
						Detail: detail,
					})
				case "assistant_messages":
					gKey, gLabel, itemName, itemDetail := resolveAntigravityAssistantStep(step, stepIdx, kind)
					appendGroup(assistantGroups, gKey, gLabel, types.ContextBreakdownItem{
						Name:   itemName,
						Tokens: ch.Tokens,
						Detail: itemDetail,
					})
				case "injected":
					gKey, gLabel := injectedStepGroupInfo(kind)
					itemName := gLabel
					if stepIdx >= 0 {
						itemName = fmt.Sprintf("#%d", stepIdx)
					}
					appendGroup(injectedGroups, gKey, gLabel, types.ContextBreakdownItem{
						Name:   itemName,
						Tokens: ch.Tokens,
					})
				default:
					toolName, callLabel, callDetail := resolveAntigravityToolStep(step, stepIdx, kind)
					appendGroup(toolGroups, toolName, toolName, types.ContextBreakdownItem{
						Name:   callLabel,
						Tokens: ch.Tokens,
						Detail: callDetail,
					})
				}
			}
			if diff := gTokens - childSum; diff > 0 {
				add("other", diff, types.ContextBreakdownItem{Name: "Chat Overhead", Tokens: diff})
			}
		default:
			item := types.ContextBreakdownItem{
				Name:   firstNonEmpty(gName, "Other"),
				Tokens: gTokens,
				Items:  sortAndCapBreakdownItems(children, maxBreakdownCategoryItems),
			}
			add("other", gTokens, item)
		}
	}

	for _, g := range toolGroups {
		item := types.ContextBreakdownItem{
			Name:   g.label,
			Tokens: g.tokens,
		}
		if len(g.items) == 1 {
			single := g.items[0]
			if single.Name != "" && !strings.EqualFold(single.Name, g.label) {
				if single.Detail != "" {
					item.Detail = single.Name + " · " + single.Detail
				} else {
					item.Detail = single.Name
				}
			} else {
				item.Detail = single.Detail
			}
		} else {
			item.Detail = fmt.Sprintf("%d calls", len(g.items))
			item.Items = sortAndCapBreakdownItems(g.items, maxToolGroupSubItems)
		}
		add("tool_results", g.tokens, item)
	}

	for _, g := range assistantGroups {
		item := types.ContextBreakdownItem{
			Name:   g.label,
			Tokens: g.tokens,
		}
		if len(g.items) == 1 {
			single := g.items[0]
			if single.Name != "" && !strings.EqualFold(single.Name, g.label) {
				if single.Detail != "" {
					item.Detail = single.Name + " · " + single.Detail
				} else {
					item.Detail = single.Name
				}
			} else {
				item.Detail = single.Detail
			}
		} else {
			item.Detail = fmt.Sprintf("%d steps", len(g.items))
			item.Items = sortAndCapBreakdownItems(g.items, maxAssistantGroupSubItems)
		}
		add("assistant_messages", g.tokens, item)
	}

	for _, g := range injectedGroups {
		item := types.ContextBreakdownItem{
			Name:   g.label,
			Tokens: g.tokens,
		}
		if len(g.items) > 1 {
			item.Detail = fmt.Sprintf("%d items", len(g.items))
		} else if len(g.items) == 1 && g.items[0].Name != "" && g.items[0].Name != g.label {
			item.Detail = g.items[0].Name
		}
		add("injected", g.tokens, item)
	}

	categoryOrder := []string{
		"system_prompt",
		"tools",
		"injected",
		"skills",
		"user_messages",
		"assistant_messages",
		"tool_results",
		"other",
	}
	categories := make([]types.ContextBreakdownCategory, 0, len(categoryOrder))
	sumCategories := 0
	for _, key := range categoryOrder {
		b := buckets[key]
		if b == nil || b.tokens <= 0 {
			continue
		}
		sumCategories += b.tokens
		categories = append(categories, types.ContextBreakdownCategory{
			Key:    key,
			Tokens: b.tokens,
			Items:  sortAndCapBreakdownItems(b.items, maxBreakdownCategoryItems),
		})
	}
	if len(categories) == 0 {
		return nil
	}
	totalTokens := int(tb.TotalTokens)
	if totalTokens <= 0 {
		totalTokens = estimatedUsed
	}
	if totalTokens <= 0 {
		totalTokens = sumCategories
	}
	return &types.ContextBreakdown{
		TotalTokens:        totalTokens,
		ModelContextWindow: maxContextTokens,
		Categories:         categories,
	}
}

func (r UpstreamListBackgroundTasksResp) Normalized() []UpstreamBackgroundTask {
	out := make([]UpstreamBackgroundTask, 0, len(r.Tasks))
	seen := make(map[string]struct{}, len(r.Tasks))
	for _, entry := range r.Tasks {
		cid := strings.TrimSpace(firstNonEmpty(entry.ConversationID, entry.Conversation2))
		if cid == "" {
			continue
		}
		t := entry.Task
		stepIdx := t.StepIndex
		if stepIdx <= 0 {
			stepIdx = t.StepIndex2
		}
		taskID := strings.TrimSpace(firstNonEmpty(t.TaskID, t.TaskID2))
		if taskID == "" && stepIdx > 0 {
			taskID = fmt.Sprintf("%s/task-%d", cid, stepIdx)
		}
		key := fmt.Sprintf("%s:%s:%d", cid, taskID, stepIdx)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, UpstreamBackgroundTask{
			ConversationID: cid,
			TaskID:         taskID,
			StepIndex:      stepIdx,
			ToolName:       strings.TrimSpace(firstNonEmpty(t.ToolName, t.ToolName2)),
			ToolSummary:    strings.TrimSpace(firstNonEmpty(t.ToolSummary, t.ToolSum2)),
			Description:    strings.TrimSpace(t.Description),
			StartTime:      strings.TrimSpace(firstNonEmpty(t.StartTime, t.StartTime2)),
			LogURI:         strings.TrimSpace(firstNonEmpty(t.LogURI, t.LogURI2)),
			IsDaemon:       t.IsDaemon || t.IsDaemon2,
		})
	}
	return out
}

type TrajectoryRunCommand struct {
	CommandLine         string `json:"commandLine,omitempty"`
	ProposedCommandLine string `json:"proposedCommandLine,omitempty"`
	Cwd                 string `json:"cwd,omitempty"`
	ExitCode            *int   `json:"exitCode,omitempty"`
	CombinedOutput      *struct {
		Full string `json:"full,omitempty"`
	} `json:"combinedOutput,omitempty"`
	Output   string `json:"output,omitempty"`
	IsDaemon bool   `json:"isDaemon,omitempty"`
}

type TrajectoryStep struct {
	Type     string `json:"type"`
	Status   string `json:"status"`
	Metadata struct {
		CreatedAt                string `json:"createdAt"`
		StartedAt                string `json:"startedAt,omitempty"`
		CompletedAt              string `json:"completedAt,omitempty"`
		GeneratorModel           string `json:"generatorModel,omitempty"`
		ToolSummary              string `json:"toolSummary,omitempty"`
		ToolAction               string `json:"toolAction,omitempty"`
		SourceTrajectoryStepInfo *struct {
			StepIndex int `json:"stepIndex"`
		} `json:"sourceTrajectoryStepInfo,omitempty"`
		ToolCall *struct {
			ID            string `json:"id"`
			Name          string `json:"name"`
			ArgumentsJson string `json:"argumentsJson,omitempty"`
		} `json:"toolCall,omitempty"`
	} `json:"metadata"`
	UserInput *struct {
		UserResponse string `json:"userResponse,omitempty"`
		Items        []struct {
			Text string `json:"text,omitempty"`
			Item *struct {
				SlashCommand *struct {
					Info *struct {
						Name string `json:"name,omitempty"`
					} `json:"info,omitempty"`
				} `json:"slashCommand,omitempty"`
			} `json:"item,omitempty"`
		} `json:"items,omitempty"`
	} `json:"userInput,omitempty"`
	PlannerResponse *struct {
		Response         string `json:"response"`
		ModifiedResponse string `json:"modifiedResponse,omitempty"`
		Thinking         string `json:"thinking"`
		RawThinking      string `json:"rawThinking,omitempty"`
		ToolCalls        []struct {
			ID            string `json:"id,omitempty"`
			Name          string `json:"name,omitempty"`
			ArgumentsJson string `json:"argumentsJson,omitempty"`
		} `json:"toolCalls,omitempty"`
	} `json:"plannerResponse,omitempty"`
	NotifyUser *struct {
		NotificationContent string   `json:"notificationContent,omitempty"`
		ReviewAbsoluteUris  []string `json:"reviewAbsoluteUris,omitempty"`
	} `json:"notifyUser,omitempty"`
	RunCommand *TrajectoryRunCommand `json:"runCommand,omitempty"`
	ViewFile *struct {
		AbsolutePathURI string    `json:"absolutePathUri,omitempty"`
		StartLine       int       `json:"startLine,omitempty"`
		EndLine         int       `json:"endLine,omitempty"`
		Content         string    `json:"content,omitempty"`
		NumLines        int       `json:"numLines,omitempty"`
		NumBytes        flexInt64 `json:"numBytes,omitempty"`
		LineRangeBytes  flexInt64 `json:"lineRangeBytes,omitempty"`
		MediaData       *struct {
			MimeType          string `json:"mimeType,omitempty"`
			InlineData        string `json:"inlineData,omitempty"`
			URI               string `json:"uri,omitempty"`
			DisplayName       string `json:"displayName,omitempty"`
			MediaResolution   string `json:"mediaResolution,omitempty"`
			SourceURI         string `json:"sourceUri,omitempty"`
			IntrinsicMetadata *struct {
				SizeBytes flexInt64 `json:"sizeBytes,omitempty"`
				WidthPx   int       `json:"widthPx,omitempty"`
				HeightPx  int       `json:"heightPx,omitempty"`
			} `json:"intrinsicMetadata,omitempty"`
		} `json:"mediaData,omitempty"`
	} `json:"viewFile,omitempty"`
	GrepSearch *struct {
		Query        string `json:"query,omitempty"`
		TotalResults int    `json:"totalResults,omitempty"`
		RawOutput    string `json:"rawOutput,omitempty"`
		Output       string `json:"output,omitempty"`
		Results      []struct {
			RelativePath    string `json:"relativePath,omitempty"`
			AbsolutePath    string `json:"absolutePath,omitempty"`
			AbsolutePathURI string `json:"absolutePathUri,omitempty"`
			LineNumber      int    `json:"lineNumber,omitempty"`
			LineContent     string `json:"lineContent,omitempty"`
			MatchCount      int    `json:"matchCount,omitempty"`
		} `json:"results,omitempty"`
	} `json:"grepSearch,omitempty"`
	CodeSearch *struct {
		Query     string            `json:"query,omitempty"`
		RawOutput string            `json:"rawOutput,omitempty"`
		Output    string            `json:"output,omitempty"`
		Summary   string            `json:"summary,omitempty"`
		Results   []json.RawMessage `json:"results,omitempty"`
		CodeItems []json.RawMessage `json:"codeItems,omitempty"`
	} `json:"codeSearch,omitempty"`
	Find *struct {
		Pattern      string            `json:"pattern,omitempty"`
		TotalResults int               `json:"totalResults,omitempty"`
		RawOutput    string            `json:"rawOutput,omitempty"`
		Output       string            `json:"output,omitempty"`
		Files        []json.RawMessage `json:"files,omitempty"`
		Results      []json.RawMessage `json:"results,omitempty"`
	} `json:"find,omitempty"`
	ListDirectory *struct {
		DirectoryPathURI string `json:"directoryPathUri,omitempty"`
		Results          []struct {
			Name  string `json:"name,omitempty"`
			IsDir bool   `json:"isDir,omitempty"`
		} `json:"results,omitempty"`
	} `json:"listDirectory,omitempty"`
	SearchWeb *struct {
		Query        string `json:"query,omitempty"`
		Domain       string `json:"domain,omitempty"`
		Summary      string `json:"summary,omitempty"`
		WebDocuments []struct {
			DocumentID string `json:"documentId,omitempty"`
			URL        string `json:"url,omitempty"`
			Title      string `json:"title,omitempty"`
		} `json:"webDocuments,omitempty"`
	} `json:"searchWeb,omitempty"`
	ReadURLContent *struct {
		URL         string `json:"url,omitempty"`
		Content     string `json:"content,omitempty"`
		Markdown    string `json:"markdown,omitempty"`
		Text        string `json:"text,omitempty"`
		RawOutput   string `json:"rawOutput,omitempty"`
		WebDocument *struct {
			URL      string `json:"url,omitempty"`
			Title    string `json:"title,omitempty"`
			Content  string `json:"content,omitempty"`
			Markdown string `json:"markdown,omitempty"`
			Text     string `json:"text,omitempty"`
		} `json:"webDocument,omitempty"`
	} `json:"readUrlContent,omitempty"`
	InvokeSubagent *struct {
		Subagents []struct {
			TypeName      string `json:"typeName"`
			Role          string `json:"role"`
			InitialPrompt string `json:"initialPrompt"`
			ModelTier     string `json:"modelTier"`
		} `json:"subagents"`
		Results []struct {
			ConversationID string `json:"conversationId"`
		} `json:"results"`
	} `json:"invokeSubagent,omitempty"`
	CodeAction *struct {
		IsArtifactFile   bool `json:"isArtifactFile"`
		ArtifactMetadata *struct {
			Summary         string `json:"summary"`
			RequestFeedback bool   `json:"requestFeedback"`
		} `json:"artifactMetadata"`
		ActionResult *struct {
			Edit *struct {
				AbsoluteURI string `json:"absoluteUri"`
				CreateFile  bool   `json:"createFile"`
				Diff        *struct {
					UnifiedDiff *struct {
						Lines []struct {
							Text string `json:"text"`
							Type string `json:"type"`
						} `json:"lines"`
					} `json:"unifiedDiff"`
				} `json:"diff"`
			} `json:"edit"`
			AbsoluteURI string `json:"absoluteUri"`
		} `json:"actionResult"`
		ActionSpec *struct {
			CreateFile *struct {
				Path *struct {
					AbsoluteURI string `json:"absoluteUri"`
				} `json:"path"`
			} `json:"createFile"`
			EditFile *struct {
				Path *struct {
					AbsoluteURI string `json:"absoluteUri"`
				} `json:"path"`
			} `json:"editFile"`
			DeleteFile *struct {
				Path *struct {
					AbsoluteURI string `json:"absoluteUri"`
				} `json:"path"`
			} `json:"deleteFile"`
		} `json:"actionSpec"`
	} `json:"codeAction,omitempty"`
	RequestedInteraction *UpstreamRequestedInteraction `json:"requestedInteraction,omitempty"`
	McpTool              *struct {
		ServerName    string `json:"serverName,omitempty"`
		ToolName      string `json:"toolName,omitempty"`
		ArgumentsJson string `json:"argumentsJson,omitempty"`
		ResultString  string `json:"resultString,omitempty"`
	} `json:"mcpTool,omitempty"`
	ErrorMessage *struct {
		Error struct {
			UserErrorMessage string `json:"userErrorMessage"`
			ShortError       string `json:"shortError"`
			FullError        string `json:"fullError"`
			IsBenign         bool   `json:"isBenign"`
		} `json:"error"`
	} `json:"errorMessage,omitempty"`
	Error *struct {
		UserErrorMessage string `json:"userErrorMessage,omitempty"`
		ShortError       string `json:"shortError,omitempty"`
		FullError        string `json:"fullError,omitempty"`
	} `json:"error,omitempty"`
	Checkpoint *struct {
		SessionSummary string    `json:"sessionSummary,omitempty"`
		Trigger        string    `json:"trigger,omitempty"`
		IsAuto         *bool     `json:"isAuto,omitempty"`
		Manual         *bool     `json:"manual,omitempty"`
		PreTokens      flexInt64 `json:"preTokens,omitempty"`
		PostTokens     flexInt64 `json:"postTokens,omitempty"`
	} `json:"checkpoint,omitempty"`
	ToolCall *struct {
		ID            string `json:"id"`
		Name          string `json:"name"`
		ToolSummary   string `json:"toolSummary,omitempty"`
		ToolAction    string `json:"toolAction,omitempty"`
		ArgumentsJson string `json:"argumentsJson,omitempty"`
	} `json:"toolCall,omitempty"`
	Generic   *GenericStep               `json:"generic,omitempty"`
	Content   string                     `json:"content,omitempty"`
	Extra     map[string]json.RawMessage `json:"-"`
	compacted bool
	// preservedTitle and preservedHidden capture what deriving a tool call from
	// the full step decided before compaction stripped its payloads, so a
	// compacted cached step re-derives the exact same card (title and
	// visibility) as the live emission did.
	preservedTitle  string
	preservedHidden bool
}

const (
	cachedStepSnippetRunes = 64
	keepFullTailSteps      = 16
)

// compactCachedTrajectoryStep strips heavy tool/file/output/diff payloads from
// a settled TrajectoryStep while preserving every metadata field and short
// display label needed by state tracking, cancel boundaries, background task
// lookup, and context-window breakdown aggregation.
func compactCachedTrajectoryStep(step TrajectoryStep) TrajectoryStep {
	if step.compacted || step.RequestedInteraction != nil {
		return step
	}
	slim := TrajectoryStep{
		Type:      step.Type,
		Status:    step.Status,
		compacted: true,
	}
	slim.preservedTitle, slim.preservedHidden = resolveCompactedStepToolMeta(step)
	slim.Metadata.CreatedAt = step.Metadata.CreatedAt
	slim.Metadata.StartedAt = step.Metadata.StartedAt
	slim.Metadata.CompletedAt = step.Metadata.CompletedAt
	slim.Metadata.GeneratorModel = step.Metadata.GeneratorModel
	slim.Metadata.ToolSummary = step.Metadata.ToolSummary
	slim.Metadata.ToolAction = step.Metadata.ToolAction
	slim.Metadata.SourceTrajectoryStepInfo = step.Metadata.SourceTrajectoryStepInfo
	if step.Metadata.ToolCall != nil {
		slim.Metadata.ToolCall = &struct {
			ID            string `json:"id"`
			Name          string `json:"name"`
			ArgumentsJson string `json:"argumentsJson,omitempty"`
		}{
			ID:   step.Metadata.ToolCall.ID,
			Name: step.Metadata.ToolCall.Name,
		}
	}
	if step.ToolCall != nil {
		slim.ToolCall = &struct {
			ID            string `json:"id"`
			Name          string `json:"name"`
			ToolSummary   string `json:"toolSummary,omitempty"`
			ToolAction    string `json:"toolAction,omitempty"`
			ArgumentsJson string `json:"argumentsJson,omitempty"`
		}{
			ID:          step.ToolCall.ID,
			Name:        step.ToolCall.Name,
			ToolSummary: step.ToolCall.ToolSummary,
			ToolAction:  step.ToolCall.ToolAction,
		}
	}

	switch {
	case step.UserInput != nil:
		if snippet := truncateBreakdownSnippet(extractUserInputText(step), cachedStepSnippetRunes); snippet != "" {
			slim.UserInput = &struct {
				UserResponse string `json:"userResponse,omitempty"`
				Items        []struct {
					Text string `json:"text,omitempty"`
					Item *struct {
						SlashCommand *struct {
							Info *struct {
								Name string `json:"name,omitempty"`
							} `json:"info,omitempty"`
						} `json:"slashCommand,omitempty"`
					} `json:"item,omitempty"`
				} `json:"items,omitempty"`
			}{
				UserResponse: snippet,
			}
		}
	case step.PlannerResponse != nil:
		pr := &struct {
			Response         string `json:"response"`
			ModifiedResponse string `json:"modifiedResponse,omitempty"`
			Thinking         string `json:"thinking"`
			RawThinking      string `json:"rawThinking,omitempty"`
			ToolCalls        []struct {
				ID            string `json:"id,omitempty"`
				Name          string `json:"name,omitempty"`
				ArgumentsJson string `json:"argumentsJson,omitempty"`
			} `json:"toolCalls,omitempty"`
		}{}
		replyText := firstNonEmpty(
			strings.TrimSpace(step.PlannerResponse.ModifiedResponse),
			strings.TrimSpace(step.PlannerResponse.Response),
		)
		if replyText != "" {
			pr.ModifiedResponse = truncateBreakdownSnippet(replyText, cachedStepSnippetRunes)
		} else if len(step.PlannerResponse.ToolCalls) > 0 {
			pr.ToolCalls = make([]struct {
				ID            string `json:"id,omitempty"`
				Name          string `json:"name,omitempty"`
				ArgumentsJson string `json:"argumentsJson,omitempty"`
			}, len(step.PlannerResponse.ToolCalls))
			for i, tc := range step.PlannerResponse.ToolCalls {
				pr.ToolCalls[i].ID = tc.ID
				pr.ToolCalls[i].Name = tc.Name
				if len(step.PlannerResponse.ToolCalls) == 1 && strings.TrimSpace(tc.ArgumentsJson) != "" {
					var args map[string]any
					if json.Unmarshal([]byte(tc.ArgumentsJson), &args) == nil {
						if rawPath := firstNonEmpty(argStringValue(args, "Path"), argStringValue(args, "path")); rawPath != "" {
							if encoded, err := json.Marshal(map[string]string{"path": rawPath}); err == nil {
								pr.ToolCalls[i].ArgumentsJson = string(encoded)
							}
						} else if summary := firstNonEmpty(
							argStringValue(args, "toolSummary"),
							argStringValue(args, "ToolSummary"),
							argStringValue(args, "query"),
							argStringValue(args, "Role"),
						); summary != "" {
							if encoded, err := json.Marshal(map[string]string{"toolSummary": truncateBreakdownSnippet(summary, 48)}); err == nil {
								pr.ToolCalls[i].ArgumentsJson = string(encoded)
							}
						}
					}
				}
			}
		} else if thinking := firstNonEmpty(
			strings.TrimSpace(step.PlannerResponse.Thinking),
			strings.TrimSpace(step.PlannerResponse.RawThinking),
		); thinking != "" {
			pr.Thinking = truncateBreakdownSnippet(thinking, cachedStepSnippetRunes)
		}
		slim.PlannerResponse = pr
	case step.NotifyUser != nil:
		if snippet := truncateBreakdownSnippet(step.NotifyUser.NotificationContent, cachedStepSnippetRunes); snippet != "" {
			slim.NotifyUser = &struct {
				NotificationContent string   `json:"notificationContent,omitempty"`
				ReviewAbsoluteUris  []string `json:"reviewAbsoluteUris,omitempty"`
			}{
				NotificationContent: snippet,
			}
		}
	case step.Checkpoint != nil:
		slim.Checkpoint = &struct {
			SessionSummary string    `json:"sessionSummary,omitempty"`
			Trigger        string    `json:"trigger,omitempty"`
			IsAuto         *bool     `json:"isAuto,omitempty"`
			Manual         *bool     `json:"manual,omitempty"`
			PreTokens      flexInt64 `json:"preTokens,omitempty"`
			PostTokens     flexInt64 `json:"postTokens,omitempty"`
		}{
			Trigger:    step.Checkpoint.Trigger,
			IsAuto:     step.Checkpoint.IsAuto,
			Manual:     step.Checkpoint.Manual,
			PreTokens:  step.Checkpoint.PreTokens,
			PostTokens: step.Checkpoint.PostTokens,
		}
	default:
		// Pre-resolve the short breakdown label (e.g. "App.tsx:10-40" or
		// command/query snippet) into Metadata.ToolSummary before discarding
		// large ViewFile/RunCommand/CodeAction/Generic/ArgumentsJson payloads.
		toolName, label, _ := resolveAntigravityToolStep(&step, -1, "")
		if label != "" && !strings.EqualFold(label, toolName) {
			slim.Metadata.ToolSummary = label
		}
	}
	return slim
}

// resolveCompactedStepToolMeta captures what deriving a tool call from the
// full step decided right before compaction strips its payloads: the card
// title and whether the step was hidden. Re-deriving a compacted step uses
// these so an already-emitted card keeps its live title and visibility instead
// of switching to the summary label baked into Metadata.ToolSummary.
func resolveCompactedStepToolMeta(step TrajectoryStep) (title string, hidden bool) {
	if tc, ok := buildToolCallFromStep(step, -1); ok {
		return strings.TrimSpace(tc.Title), false
	}
	if step.Generic == nil || step.Generic.Result == nil || step.Generic.Result.StepRenderInfo == nil || !step.Generic.Result.StepRenderInfo.Hidden {
		return "", false
	}
	unhidden := step
	genericCopy := *step.Generic
	resultCopy := *step.Generic.Result
	infoCopy := *step.Generic.Result.StepRenderInfo
	infoCopy.Hidden = false
	resultCopy.StepRenderInfo = &infoCopy
	genericCopy.Result = &resultCopy
	unhidden.Generic = &genericCopy
	if tc, ok := buildToolCallFromStep(unhidden, -1); ok {
		return strings.TrimSpace(tc.Title), true
	}
	return "", true
}

// compactCachedTrajectorySteps compacts settled historical steps in place so
// long trajectories do not retain megabytes of file contents and command
// outputs in memory. Steps within keepTail of the end (when >= baseIdx) remain
// full; pre-attach steps (< baseIdx) are always compacted except WAITING steps.
func compactCachedTrajectorySteps(steps []TrajectoryStep, baseIdx, idleFloor, keepTail int) []TrajectoryStep {
	if len(steps) == 0 {
		return steps
	}
	fullCutoff := len(steps) - keepTail
	if fullCutoff < 0 {
		fullCutoff = 0
	}
	for i := range steps {
		if steps[i].compacted || steps[i].RequestedInteraction != nil {
			continue
		}
		if i < baseIdx {
			steps[i] = compactCachedTrajectoryStep(steps[i])
			continue
		}
		if i >= fullCutoff {
			continue
		}
		if extractStepToolName(steps[i]) == "update_steps" {
			continue
		}
		if isTerminalStepStatus(steps[i].Status) || (i < idleFloor && isStaleBackgroundGenericStep(steps[i])) {
			steps[i] = compactCachedTrajectoryStep(steps[i])
		}
	}
	return steps
}

type GenericStepRenderContentBlock struct {
	Markdown string `json:"markdown,omitempty"`
	Text     string `json:"text,omitempty"`
	Terminal *struct {
		Command  string `json:"command,omitempty"`
		Cwd      string `json:"cwd,omitempty"`
		ExitCode *int   `json:"exitCode,omitempty"`
		Output   string `json:"output,omitempty"`
	} `json:"terminal,omitempty"`
	Extra map[string]json.RawMessage `json:"-"`
}

func (b *GenericStepRenderContentBlock) UnmarshalJSON(data []byte) error {
	type Alias GenericStepRenderContentBlock
	var alias Alias
	if err := json.Unmarshal(data, &alias); err != nil {
		return err
	}
	*b = GenericStepRenderContentBlock(alias)
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err == nil && len(raw) > 0 {
		delete(raw, "markdown")
		delete(raw, "text")
		delete(raw, "terminal")
		if len(raw) > 0 {
			b.Extra = raw
		}
	}
	return nil
}

type GenericStepRenderInfo struct {
	Title         string                          `json:"title,omitempty"`
	TitlePrefix   string                          `json:"titlePrefix,omitempty"`
	Subtitle      string                          `json:"subtitle,omitempty"`
	Markdown      string                          `json:"markdown,omitempty"`
	Hidden        bool                            `json:"hidden,omitempty"`
	ContentBlocks []GenericStepRenderContentBlock `json:"contentBlocks,omitempty"`
}

type GenericStepResult struct {
	StepRenderInfo *GenericStepRenderInfo     `json:"stepRenderInfo,omitempty"`
	RawText        string                     `json:"-"`
	Extra          map[string]json.RawMessage `json:"-"`
}

func (r *GenericStepResult) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return err
		}
		r.RawText = strings.TrimSpace(text)
		return nil
	}
	if trimmed[0] != '{' {
		r.RawText = strings.TrimSpace(string(trimmed))
		return nil
	}
	type Alias GenericStepResult
	var alias Alias
	if err := json.Unmarshal(trimmed, &alias); err != nil {
		return err
	}
	*r = GenericStepResult(alias)
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &raw); err == nil && len(raw) > 0 {
		delete(raw, "stepRenderInfo")
		if len(raw) > 0 {
			r.Extra = raw
		}
	}
	return nil
}

type GenericStep struct {
	Args   map[string]json.RawMessage `json:"args,omitempty"`
	Result *GenericStepResult         `json:"result,omitempty"`
	Extra  map[string]json.RawMessage `json:"-"`
}

func (g *GenericStep) UnmarshalJSON(data []byte) error {
	type Alias GenericStep
	var alias Alias
	if err := json.Unmarshal(data, &alias); err != nil {
		return err
	}
	*g = GenericStep(alias)
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err == nil && len(raw) > 0 {
		delete(raw, "args")
		delete(raw, "result")
		if len(raw) > 0 {
			g.Extra = raw
		}
	}
	return nil
}

var knownTrajectoryStepKeys = map[string]struct{}{
	"type":                 {},
	"status":               {},
	"metadata":             {},
	"userInput":            {},
	"plannerResponse":      {},
	"notifyUser":           {},
	"runCommand":           {},
	"viewFile":             {},
	"grepSearch":           {},
	"codeSearch":           {},
	"find":                 {},
	"listDirectory":        {},
	"searchWeb":            {},
	"readUrlContent":       {},
	"invokeSubagent":       {},
	"codeAction":           {},
	"requestedInteraction": {},
	"mcpTool":              {},
	"errorMessage":         {},
	"error":                {},
	"checkpoint":           {},
	"toolCall":             {},
	"generic":              {},
	"content":              {},
	"subtrajectory":        {},
	"subtrajectories":      {},
	"stepIndex":            {},
	"index":                {},
	"id":                   {},
	"trajectoryId":         {},
	"cascadeId":            {},
	"hidden":               {},
	"source":               {},
	"createdAt":            {},
	"completedAt":          {},
	"startedAt":            {},
	"generatorModel":       {},
	"toolSummary":          {},
	"toolAction":           {},
}

func (s *TrajectoryStep) hasStructuredStepPayload() bool {
	return s.UserInput != nil ||
		s.PlannerResponse != nil ||
		s.NotifyUser != nil ||
		s.RunCommand != nil ||
		s.ViewFile != nil ||
		s.GrepSearch != nil ||
		s.CodeSearch != nil ||
		s.Find != nil ||
		s.ListDirectory != nil ||
		s.SearchWeb != nil ||
		s.ReadURLContent != nil ||
		s.InvokeSubagent != nil ||
		s.CodeAction != nil ||
		s.McpTool != nil ||
		s.ErrorMessage != nil ||
		s.Checkpoint != nil ||
		s.Generic != nil
}

func (s *TrajectoryStep) UnmarshalJSON(data []byte) error {
	type Alias TrajectoryStep
	var alias Alias
	if err := json.Unmarshal(data, &alias); err != nil {
		return err
	}
	*s = TrajectoryStep(alias)
	if s.hasStructuredStepPayload() {
		return nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err == nil && len(raw) > 0 {
		for k := range knownTrajectoryStepKeys {
			delete(raw, k)
		}
		if len(raw) > 0 {
			s.Extra = raw
		}
	}
	return nil
}

type UpstreamAskQuestion struct {
	Question      string `json:"question"`
	IsMultiSelect bool   `json:"isMultiSelect"`
	Options       []struct {
		ID   string `json:"id"`
		Text string `json:"text"`
	} `json:"options"`
}

type UpstreamRequestedInteraction struct {
	Permission *struct {
		Resource struct {
			Action string `json:"action"`
			Target string `json:"target"`
		} `json:"resource"`
		ActionDescription string `json:"actionDescription"`
	} `json:"permission"`
	AskQuestion *struct {
		Questions []UpstreamAskQuestion `json:"questions"`
	} `json:"askQuestion"`
	RunCommand *struct {
		CommandLine string `json:"commandLine"`
	} `json:"runCommand"`
	FilePermission *struct {
		AbsolutePathURI string `json:"absolutePathUri"`
	} `json:"filePermission"`
	ApprovalInteraction *struct {
		Title       string `json:"title,omitempty"`
		Description string `json:"description,omitempty"`
	} `json:"approvalInteraction"`
	Mcp *struct {
		Confirm bool `json:"confirm,omitempty"`
	} `json:"mcp"`
	// Raw preserves the compacted upstream requestedInteraction JSON so two
	// sequential interactions on the same step (including fields not modeled
	// above, e.g. MCP tool/server metadata or permission IDs) yield distinct
	// dedup signatures.
	Raw json.RawMessage `json:"-"`
}

func (u *UpstreamRequestedInteraction) UnmarshalJSON(data []byte) error {
	type alias UpstreamRequestedInteraction
	var parsed alias
	if err := json.Unmarshal(data, &parsed); err != nil {
		return err
	}
	*u = UpstreamRequestedInteraction(parsed)
	var compact bytes.Buffer
	if err := json.Compact(&compact, data); err == nil {
		u.Raw = append(json.RawMessage(nil), compact.Bytes()...)
	} else {
		u.Raw = append(json.RawMessage(nil), bytes.TrimSpace(data)...)
	}
	return nil
}

func (u *UpstreamRequestedInteraction) signature() string {
	if u == nil {
		return ""
	}
	if len(u.Raw) > 0 {
		return string(u.Raw)
	}
	b, err := json.Marshal(u)
	if err != nil {
		return ""
	}
	return string(b)
}

type subagentAttribution struct {
	ParentToolUseID string
	TaskID          string
	SubagentType    string
	TaskDescription string
}

type dispatchedSubagent struct {
	CallID         string
	ConversationID string
	TypeName       string
	Role           string
	InitialPrompt  string
	ModelTier      string
	IsReuse        bool
}

type pendingAskQuestion struct {
	CallID       string
	CascadeID    string // empty means parent session cascadeID
	TrajectoryID string
	StepIndex    int
	Questions    []UpstreamAskQuestion
	Attr         subagentAttribution
}

type stepCursor struct {
	emittedTextLen    int
	emittedThoughtLen int
	emittedNotifyLen  int
	toolEmitted       bool
	toolLastStatus    string
	toolLastOutputLen     int
	toolLastMetaSig       string
	checkpointRunningSent bool
	checkpointDoneSent    bool
	checkpointSummarySent bool
}

var autoApproveStaleReapproveDelay = 2 * time.Second

type waitStepRecord struct {
	sig       string
	isAskUser bool
	inFlight  bool
	handledAt time.Time
}

type stepTracker struct {
	sessionID          string
	attr               subagentAttribution
	baseStepIdx        int // steps strictly below baseStepIdx are already history
	cursors            map[int]*stepCursor
	lastTaskStepIdx    int
	lastTaskListSig    string
	spawnedSubagents   map[string]bool // child conversationID -> true
	reusedSubagentStep map[int]bool    // parent send_message step index -> true
	waitMu             sync.Mutex
	handledWaitSteps   map[int]*waitStepRecord
	hadWaitActivity    bool
}

func newStepTracker(sessionID string, baseStepIdx int, attr subagentAttribution) *stepTracker {
	return &stepTracker{
		sessionID:          sessionID,
		attr:               attr,
		baseStepIdx:        baseStepIdx,
		cursors:            make(map[int]*stepCursor),
		lastTaskStepIdx:    -1,
		spawnedSubagents:   make(map[string]bool),
		reusedSubagentStep: make(map[int]bool),
		handledWaitSteps:   make(map[int]*waitStepRecord),
	}
}

func (t *stepTracker) markWaitStepHandled(idx int, sig string, isAskUser bool) bool {
	if t == nil {
		return false
	}
	t.waitMu.Lock()
	defer t.waitMu.Unlock()
	if rec := t.handledWaitSteps[idx]; rec != nil && rec.sig == sig {
		if isAskUser || rec.isAskUser {
			return false
		}
		if rec.inFlight {
			return false
		}
		if rec.handledAt.IsZero() || time.Since(rec.handledAt) < autoApproveStaleReapproveDelay {
			return false
		}
		rec.inFlight = true
		rec.handledAt = time.Time{}
		return true
	}
	if t.handledWaitSteps == nil {
		t.handledWaitSteps = make(map[int]*waitStepRecord)
	}
	t.handledWaitSteps[idx] = &waitStepRecord{
		sig:       sig,
		isAskUser: isAskUser,
		inFlight:  !isAskUser,
	}
	t.hadWaitActivity = true
	return true
}

func (t *stepTracker) finishWaitStepAutoApprove(idx int, sig string) {
	if t == nil {
		return
	}
	t.waitMu.Lock()
	if rec := t.handledWaitSteps[idx]; rec != nil && rec.sig == sig && !rec.isAskUser {
		rec.inFlight = false
		rec.handledAt = time.Now()
	}
	t.waitMu.Unlock()
}

func (t *stepTracker) clearHandledWaitStep(idx int, sig string) {
	if t == nil {
		return
	}
	t.waitMu.Lock()
	if sig == "" {
		delete(t.handledWaitSteps, idx)
	} else if rec := t.handledWaitSteps[idx]; rec != nil && rec.sig == sig {
		delete(t.handledWaitSteps, idx)
	}
	t.waitMu.Unlock()
}

func (t *stepTracker) hasHandledWaitSteps() bool {
	if t == nil {
		return false
	}
	t.waitMu.Lock()
	defer t.waitMu.Unlock()
	return t.hadWaitActivity || len(t.handledWaitSteps) > 0
}

func (t *stepTracker) cursor(idx int) *stepCursor {
	c := t.cursors[idx]
	if c == nil {
		c = &stepCursor{}
		t.cursors[idx] = c
	}
	return c
}

type stepDiffResult struct {
	Events              []types.Event
	NewSubagents        []dispatchedSubagent
	PendingAskQuestions []pendingAskQuestion
	AutoApproveSteps    []autoApproveInteraction
}

type autoApproveInteraction struct {
	TrajectoryID string
	StepIndex    int
	Interaction  *UpstreamRequestedInteraction
	Sig          string
}

// processSteps diffs steps[baseStepIdx:] against previously emitted cursors and produces
// normalized MindFS events, newly spawned subagents, and waiting interactions.
func (t *stepTracker) processSteps(trajectoryID string, steps []TrajectoryStep) stepDiffResult {
	var res stepDiffResult
	if len(steps) == 0 {
		return res
	}
	start := t.baseStepIdx
	if start < 0 {
		start = 0
	}
	latestTaskIdx := -1
	var latestTaskItems []types.TaskItem
	if t.attr.ParentToolUseID == "" {
		for idx := start; idx < len(steps); idx++ {
			if idx >= t.lastTaskStepIdx && extractStepToolName(steps[idx]) == "update_steps" {
				if items := parseUpdateStepsItems(steps[idx]); len(items) > 0 {
					latestTaskIdx = idx
					latestTaskItems = items
				}
			}
		}
	}
	for idx := start; idx < len(steps); idx++ {
		step := steps[idx]
		cur := t.cursor(idx)

		// 1. Waiting interactions (ask_question vs auto-approvable permissions)
		if step.Status == "CORTEX_STEP_STATUS_WAITING" && step.RequestedInteraction != nil {
			req := step.RequestedInteraction
			sig := req.signature()
			if req.AskQuestion != nil && len(req.AskQuestion.Questions) > 0 {
				if t.markWaitStepHandled(idx, sig, true) {
					callID := stepCallID(step, idx)
					questions := mapAskUserQuestions(req.AskQuestion.Questions)
					tc := types.ToolCall{
						CallID:  callID,
						Title:   "Ask User Question",
						Status:  "in_progress",
						Kind:    types.ToolKindAskUser,
						RawType: "ask_question",
						Meta: map[string]any{
							"questions": questions,
						},
					}
					t.stampToolMeta(&tc)
					res.Events = append(res.Events, types.Event{
						Type:      types.EventTypeToolCall,
						SessionID: t.sessionID,
						Data:      tc,
					})
					res.PendingAskQuestions = append(res.PendingAskQuestions, pendingAskQuestion{
						CallID:       callID,
						TrajectoryID: trajectoryID,
						StepIndex:    idx,
						Questions:    req.AskQuestion.Questions,
						Attr:         t.attr,
					})
					cur.toolEmitted = true
					cur.toolLastStatus = "in_progress"
				}
				// Never fall through to buildToolCallFromStep while this ask_question
				// step is still WAITING: generic step parsing would emit Kind=other and
				// overwrite the pending ask_user card before the user submits an answer.
				continue
			}
			if t.markWaitStepHandled(idx, sig, false) {
				res.AutoApproveSteps = append(res.AutoApproveSteps, autoApproveInteraction{
					TrajectoryID: trajectoryID,
					StepIndex:    idx,
					Interaction:  req,
					Sig:          sig,
				})
			}
		} else {
			// Step is no longer waiting on an interaction; clear any prior wait
			// record so a subsequent WAITING authorization on the same stepIndex
			// (even with an identical payload) is handled immediately.
			t.clearHandledWaitStep(idx, "")
		}

		// 2. User input step: skip (MindFS already owns user messages).
		if step.Type == "CORTEX_STEP_TYPE_USER_INPUT" {
			continue
		}

		// 3. Planner response (thinking + assistant text delta).
		if step.Type == "CORTEX_STEP_TYPE_PLANNER_RESPONSE" && step.PlannerResponse != nil {
			pr := step.PlannerResponse
			thinking := firstNonEmpty(pr.Thinking, pr.RawThinking)
			if len(thinking) > cur.emittedThoughtLen {
				delta := thinking[cur.emittedThoughtLen:]
				cur.emittedThoughtLen = len(thinking)
				if delta != "" {
					res.Events = append(res.Events, types.Event{
						Type:      types.EventTypeThoughtChunk,
						SessionID: t.sessionID,
						Data: types.ThoughtChunk{
							ID:              fmt.Sprintf("thought-%d", idx),
							Content:         delta,
							ParentToolUseID: t.attr.ParentToolUseID,
							TaskID:          t.attr.TaskID,
							SubagentType:    t.attr.SubagentType,
							TaskDescription: t.attr.TaskDescription,
						},
					})
				}
			}
			respText := firstNonEmpty(pr.ModifiedResponse, pr.Response)
			if len(respText) > cur.emittedTextLen {
				delta := respText[cur.emittedTextLen:]
				cur.emittedTextLen = len(respText)
				if delta != "" {
					res.Events = append(res.Events, types.Event{
						Type:      types.EventTypeMessageChunk,
						SessionID: t.sessionID,
						Data: types.MessageChunk{
							Content:         delta,
							ParentToolUseID: t.attr.ParentToolUseID,
							TaskID:          t.attr.TaskID,
							SubagentType:    t.attr.SubagentType,
							TaskDescription: t.attr.TaskDescription,
						},
					})
				}
			}
			continue
		}

		// 4. Notify user step.
		if step.Type == "CORTEX_STEP_TYPE_NOTIFY_USER" && step.NotifyUser != nil {
			content := step.NotifyUser.NotificationContent
			if len(content) > cur.emittedNotifyLen {
				delta := content[cur.emittedNotifyLen:]
				cur.emittedNotifyLen = len(content)
				if delta != "" {
					res.Events = append(res.Events, types.Event{
						Type:      types.EventTypeMessageChunk,
						SessionID: t.sessionID,
						Data: types.MessageChunk{
							Content:         delta,
							ParentToolUseID: t.attr.ParentToolUseID,
							TaskID:          t.attr.TaskID,
							SubagentType:    t.attr.SubagentType,
							TaskDescription: t.attr.TaskDescription,
						},
					})
				}
			}
			continue
		}

		// 5. Checkpoint / compaction notice.
		if step.Type == "CORTEX_STEP_TYPE_CHECKPOINT" {
			compactID := fmt.Sprintf("checkpoint-%d", idx)
			trigger, instructions := inferCheckpointTriggerAndInstructions(steps, idx)
			durationMs := checkpointStepDurationMs(step)
			preTokens := 0
			postTokens := 0
			summary := ""
			if step.Checkpoint != nil {
				preTokens = int(step.Checkpoint.PreTokens)
				postTokens = int(step.Checkpoint.PostTokens)
				summary = strings.TrimSpace(step.Checkpoint.SessionSummary)
			}
			if !isTerminalStepStatus(step.Status) {
				if !cur.checkpointRunningSent {
					cur.checkpointRunningSent = true
					res.Events = append(res.Events, types.Event{
						Type:      types.EventTypeCompact,
						SessionID: t.sessionID,
						Data: types.CompactNotice{
							ID:           compactID,
							Status:       "running",
							Trigger:      trigger,
							PreTokens:    preTokens,
							Instructions: instructions,
						},
					})
				}
				continue
			}
			if !cur.checkpointDoneSent || (!cur.checkpointSummarySent && summary != "" && !isErrorCheckpointStepStatus(step.Status)) {
				if isErrorCheckpointStepStatus(step.Status) {
					cur.checkpointDoneSent = true
					res.Events = append(res.Events, types.Event{
						Type:      types.EventTypeCompact,
						SessionID: t.sessionID,
						Data: types.CompactNotice{
							ID:           compactID,
							Status:       "error",
							Trigger:      trigger,
							PreTokens:    preTokens,
							PostTokens:   postTokens,
							DurationMs:   durationMs,
							Instructions: instructions,
							Error:        extractCheckpointStepError(step),
						},
					})
				} else if summary != "" || cur.checkpointRunningSent {
					cur.checkpointDoneSent = true
					if summary != "" {
						cur.checkpointSummarySent = true
					}
					res.Events = append(res.Events, types.Event{
						Type:      types.EventTypeCompact,
						SessionID: t.sessionID,
						Data: types.CompactNotice{
							ID:           compactID,
							Status:       "completed",
							Summary:      summary,
							Trigger:      trigger,
							PreTokens:    preTokens,
							PostTokens:   postTokens,
							DurationMs:   durationMs,
							Instructions: instructions,
						},
					})
				}
			}
			continue
		}

		// 6. update_steps -> TaskListUpdate (only for root session, emitted in
		// chronological step order at the latest update_steps index so it never
		// lands after a later PLANNER_RESPONSE chunk and splits streaming text).
		if extractStepToolName(step) == "update_steps" {
			if idx == latestTaskIdx && len(latestTaskItems) > 0 {
				sig := taskListSignature(latestTaskItems)
				if latestTaskIdx > t.lastTaskStepIdx || sig != t.lastTaskListSig {
					t.lastTaskStepIdx = latestTaskIdx
					if sig != t.lastTaskListSig {
						t.lastTaskListSig = sig
						res.Events = append(res.Events, types.Event{
							Type:      types.EventTypeTaskUpdate,
							SessionID: t.sessionID,
							Data:      types.TaskListUpdate{Items: latestTaskItems},
						})
					}
				}
			}
			continue
		}

		// 7. invoke_subagent -> emit parent ToolKindTask card and register child conversation watchers.
		if step.Type == "CORTEX_STEP_TYPE_INVOKE_SUBAGENT" && step.InvokeSubagent != nil {
			inv := step.InvokeSubagent
			for i, r := range inv.Results {
				cid := strings.TrimSpace(r.ConversationID)
				if cid == "" || t.spawnedSubagents[cid] {
					continue
				}
				t.spawnedSubagents[cid] = true
				spec := struct {
					TypeName      string
					Role          string
					InitialPrompt string
					ModelTier     string
				}{}
				if i < len(inv.Subagents) {
					spec.TypeName = strings.TrimSpace(inv.Subagents[i].TypeName)
					spec.Role = strings.TrimSpace(inv.Subagents[i].Role)
					spec.InitialPrompt = strings.TrimSpace(inv.Subagents[i].InitialPrompt)
					spec.ModelTier = strings.TrimSpace(inv.Subagents[i].ModelTier)
				}
				callID := fmt.Sprintf("subagent-%s", cid)
				title := firstNonEmpty(spec.Role, spec.TypeName, "Subagent")
				tc := types.ToolCall{
					CallID:    callID,
					Title:     title,
					Status:    "in_progress",
					Kind:      types.ToolKindTask,
					RawType:   "claude_task", // recognized by MindFS parent task lifecycle filter
					StartedAt: stepStartMillis(step),
					Meta: map[string]any{
						"parentToolUseId": callID,
						"taskId":          cid,
						"subagentType":    firstNonEmpty(spec.TypeName, "subagent"),
						"taskDescription": title,
						"prompt":          spec.InitialPrompt,
					},
				}
				if spec.InitialPrompt != "" {
					tc.Content = []types.ToolCallContentItem{
						{Type: "text", Text: spec.InitialPrompt},
					}
				}
				res.Events = append(res.Events, types.Event{
					Type:      types.EventTypeToolCall,
					SessionID: t.sessionID,
					Data:      tc,
				})
				res.NewSubagents = append(res.NewSubagents, dispatchedSubagent{
					CallID:         callID,
					ConversationID: cid,
					TypeName:       firstNonEmpty(spec.TypeName, "subagent"),
					Role:           title,
					InitialPrompt:  spec.InitialPrompt,
					ModelTier:      spec.ModelTier,
				})
			}
			continue
		}

		// 8. Error step -> emit assistant error text once if non-benign.
		if step.Type == "CORTEX_STEP_TYPE_ERROR_MESSAGE" && step.ErrorMessage != nil {
			if !step.ErrorMessage.Error.IsBenign && cur.emittedTextLen == 0 {
				msg := firstNonEmpty(
					step.ErrorMessage.Error.UserErrorMessage,
					step.ErrorMessage.Error.ShortError,
					step.ErrorMessage.Error.FullError,
				)
				if msg != "" {
					cur.emittedTextLen = len(msg)
					res.Events = append(res.Events, types.Event{
						Type:      types.EventTypeMessageChunk,
						SessionID: t.sessionID,
						Data: types.MessageChunk{
							Content:         "\n\nError: " + msg,
							ParentToolUseID: t.attr.ParentToolUseID,
							TaskID:          t.attr.TaskID,
							SubagentType:    t.attr.SubagentType,
							TaskDescription: t.attr.TaskDescription,
						},
					})
				}
			}
			continue
		}

		// 9. Generic / concrete tool execution step.
		tc, ok := buildToolCallFromStep(step, idx)
		if !ok {
			// If a generic tool step was emitted while RUNNING (before Result
			// arrived) and later marked Hidden on completion, still emit its
			// terminal status update so the already-rendered card does not spin
			// in_progress forever.
			if cur.toolEmitted && isTerminalStepStatus(step.Status) {
				termStatus := mapStepStatus(step.Status)
				if termStatus != cur.toolLastStatus {
					cur.toolLastStatus = termStatus
					toolName := extractStepToolName(step)
					doneTC := types.ToolCall{
						CallID:  stepCallID(step, idx),
						Title:   firstNonEmpty(step.preservedTitle, step.Metadata.ToolSummary, toolName),
						Status:  termStatus,
						Kind:    inferToolKindFromName(toolName),
						RawType: toolName,
					}
					t.stampToolMeta(&doneTC)
					res.Events = append(res.Events, types.Event{
						Type:      types.EventTypeToolUpdate,
						SessionID: t.sessionID,
						Data:      doneTC,
					})
				}
			}
			continue
		}
		if t.attr.ParentToolUseID == "" && strings.EqualFold(extractStepToolName(step), "send_message") {
			if recipient, message := extractAntigravitySendMessageArgs(step); recipient != "" {
				if tc.Meta == nil {
					tc.Meta = make(map[string]any)
				}
				tc.Meta["taskId"] = recipient
				if message != "" {
					tc.Meta["prompt"] = message
				}
				if !t.reusedSubagentStep[idx] {
					t.reusedSubagentStep[idx] = true
					res.NewSubagents = append(res.NewSubagents, dispatchedSubagent{
						CallID:         tc.CallID,
						ConversationID: recipient,
						TypeName:       "subagent",
						Role:           "Subagent",
						InitialPrompt:  message,
						IsReuse:        true,
					})
				}
			}
		}
		t.stampToolMeta(&tc)

		outLen := toolCallContentLen(tc)
		metaSig := toolCallMetaSignature(tc)
		if !cur.toolEmitted {
			cur.toolEmitted = true
			cur.toolLastStatus = tc.Status
			cur.toolLastOutputLen = outLen
			cur.toolLastMetaSig = metaSig
			res.Events = append(res.Events, types.Event{
				Type:      types.EventTypeToolCall,
				SessionID: t.sessionID,
				Data:      tc,
			})
		} else if step.compacted {
			// A compacted step is a cache-slimmed copy of an already emitted
			// tool call. Its stripped output/meta must not look like a tool
			// change and emit a ToolUpdate; only a real status transition
			// (e.g. a stale background step settling) still emits one. Keep the
			// cursor's original output/meta signature: a full trajectory refetch
			// may restore uncompacted copies of these steps later, and comparing
			// against stripped values would re-emit updates for all history.
			if tc.Status != cur.toolLastStatus {
				cur.toolLastStatus = tc.Status
				res.Events = append(res.Events, types.Event{
					Type:      types.EventTypeToolUpdate,
					SessionID: t.sessionID,
					Data:      tc,
				})
			}
		} else if tc.Status != cur.toolLastStatus || outLen != cur.toolLastOutputLen || metaSig != cur.toolLastMetaSig {
			cur.toolLastStatus = tc.Status
			cur.toolLastOutputLen = outLen
			cur.toolLastMetaSig = metaSig
			res.Events = append(res.Events, types.Event{
				Type:      types.EventTypeToolUpdate,
				SessionID: t.sessionID,
				Data:      tc,
			})
		}

		// Emit PlanUpdate when an artifact with requestFeedback is written.
		if t.attr.ParentToolUseID == "" && step.CodeAction != nil && step.CodeAction.ArtifactMetadata != nil &&
			step.CodeAction.ArtifactMetadata.RequestFeedback && isTerminalStepStatus(step.Status) {
			if summary := strings.TrimSpace(step.CodeAction.ArtifactMetadata.Summary); summary != "" && cur.emittedNotifyLen == 0 {
				cur.emittedNotifyLen = len(summary)
				res.Events = append(res.Events, types.Event{
					Type:      types.EventTypePlanUpdate,
					SessionID: t.sessionID,
					Data: types.PlanUpdate{
						ID:      fmt.Sprintf("plan-%d", idx),
						Content: summary,
					},
				})
			}
		}
	}
	return res
}

func (t *stepTracker) stampToolMeta(tc *types.ToolCall) {
	if tc == nil || (t.attr.ParentToolUseID == "" && t.attr.TaskID == "") {
		return
	}
	if tc.Meta == nil {
		tc.Meta = make(map[string]any)
	}
	if t.attr.ParentToolUseID != "" {
		tc.Meta["parentToolUseId"] = t.attr.ParentToolUseID
	}
	if t.attr.TaskID != "" {
		tc.Meta["taskId"] = t.attr.TaskID
	}
	if t.attr.SubagentType != "" {
		tc.Meta["subagentType"] = t.attr.SubagentType
	}
	if t.attr.TaskDescription != "" {
		tc.Meta["taskDescription"] = t.attr.TaskDescription
	}
}

func stepCallID(step TrajectoryStep, idx int) string {
	if step.Metadata.ToolCall != nil && strings.TrimSpace(step.Metadata.ToolCall.ID) != "" {
		return strings.TrimSpace(step.Metadata.ToolCall.ID)
	}
	if step.ToolCall != nil && strings.TrimSpace(step.ToolCall.ID) != "" {
		return strings.TrimSpace(step.ToolCall.ID)
	}
	return fmt.Sprintf("step-%d", idx)
}

func extractStepToolName(step TrajectoryStep) string {
	if step.Metadata.ToolCall != nil && strings.TrimSpace(step.Metadata.ToolCall.Name) != "" {
		return strings.TrimSpace(step.Metadata.ToolCall.Name)
	}
	if step.ToolCall != nil && strings.TrimSpace(step.ToolCall.Name) != "" {
		return strings.TrimSpace(step.ToolCall.Name)
	}
	if strings.TrimSpace(step.Metadata.ToolAction) != "" {
		return strings.TrimSpace(step.Metadata.ToolAction)
	}
	return strings.ToLower(strings.TrimPrefix(step.Type, "CORTEX_STEP_TYPE_"))
}

func mapStepStatus(status string) string {
	switch status {
	case "CORTEX_STEP_STATUS_DONE":
		return "completed"
	case "CORTEX_STEP_STATUS_ERROR":
		return "failed"
	case "CORTEX_STEP_STATUS_CANCELED", "CORTEX_STEP_STATUS_CANCELLED":
		return "cancelled"
	case "CORTEX_STEP_STATUS_WAITING":
		return "in_progress"
	default:
		return "in_progress"
	}
}

func isTerminalStepStatus(status string) bool {
	switch status {
	case "CORTEX_STEP_STATUS_DONE", "CORTEX_STEP_STATUS_ERROR", "CORTEX_STEP_STATUS_CANCELED", "CORTEX_STEP_STATUS_CANCELLED":
		return true
	default:
		return false
	}
}

func isTerminalCascadeStatus(status string) bool {
	switch status {
	case "CASCADE_RUN_STATUS_IDLE",
		"CASCADE_RUN_STATUS_COMPLETED",
		"CASCADE_RUN_STATUS_DONE",
		"CASCADE_RUN_STATUS_ERROR",
		"CASCADE_RUN_STATUS_CANCELED",
		"CASCADE_RUN_STATUS_CANCELLED":
		return true
	default:
		return false
	}
}

func buildToolCallFromStep(step TrajectoryStep, idx int) (types.ToolCall, bool) {
	toolName := extractStepToolName(step)
	// Ignore internal housekeeping / hidden steps that carry no user-facing tool info.
	switch step.Type {
	case "CORTEX_STEP_TYPE_USER_INPUT",
		"CORTEX_STEP_TYPE_PLANNER_RESPONSE",
		"CORTEX_STEP_TYPE_NOTIFY_USER",
		"CORTEX_STEP_TYPE_CHECKPOINT",
		"CORTEX_STEP_TYPE_INVOKE_SUBAGENT",
		"CORTEX_STEP_TYPE_ERROR_MESSAGE",
		"CORTEX_STEP_TYPE_TASK_BOUNDARY",
		"CORTEX_STEP_TYPE_EPHEMERAL_MESSAGE",
		"CORTEX_STEP_TYPE_CONVERSATION_HISTORY",
		"CORTEX_STEP_TYPE_SYSTEM_MESSAGE",
		"CORTEX_STEP_TYPE_SUGGESTED_RESPONSES",
		"":
		return types.ToolCall{}, false
	}
	if toolName == "update_focus" || toolName == "update_steps" || toolName == "invoke_subagent" {
		// invoke_subagent gets a dedicated ToolKindTask card from the
		// CORTEX_STEP_TYPE_INVOKE_SUBAGENT branch; the same invocation also
		// surfaces as a generic tool call step in some trajectories, which
		// must not be emitted as a second stuck in-progress card.
		return types.ToolCall{}, false
	}
	if step.preservedHidden || (step.Generic != nil && step.Generic.Result != nil && step.Generic.Result.StepRenderInfo != nil && step.Generic.Result.StepRenderInfo.Hidden) {
		return types.ToolCall{}, false
	}

	toolCallSummary := ""
	if step.ToolCall != nil {
		toolCallSummary = step.ToolCall.ToolSummary
	}
	tc := types.ToolCall{
		CallID:  stepCallID(step, idx),
		Status:  mapStepStatus(step.Status),
		Kind:    types.ToolKindOther,
		RawType: toolName,
		Title:   firstNonEmpty(step.preservedTitle, step.Metadata.ToolSummary, toolCallSummary, toolName),
	}

	switch {
	case step.Type == "CORTEX_STEP_TYPE_ASK_QUESTION" ||
		strings.EqualFold(toolName, "ask_question") ||
		(step.RequestedInteraction != nil && step.RequestedInteraction.AskQuestion != nil):
		tc.Kind = types.ToolKindAskUser
		tc.RawType = "ask_question"
		tc.Title = "Ask User Question"
		if step.RequestedInteraction != nil && step.RequestedInteraction.AskQuestion != nil && len(step.RequestedInteraction.AskQuestion.Questions) > 0 {
			tc.Meta = map[string]any{
				"questions": mapAskUserQuestions(step.RequestedInteraction.AskQuestion.Questions),
			}
		}

	case step.RunCommand != nil || step.Type == "CORTEX_STEP_TYPE_RUN_COMMAND":
		tc.Kind = types.ToolKindExecute
		argsMap := extractGenericArgsMap(step)
		cmdLine := ""
		if step.RunCommand != nil {
			cmdLine = firstNonEmpty(step.RunCommand.CommandLine, step.RunCommand.ProposedCommandLine)
		}
		if cmdLine == "" {
			cmdLine = firstNonEmpty(
				argStringValue(argsMap, "CommandLine"),
				argStringValue(argsMap, "commandLine"),
				argStringValue(argsMap, "command"),
			)
		}
		if summary := firstNonEmpty(argStringValue(argsMap, "toolSummary"), argStringValue(argsMap, "ToolSummary")); summary != "" {
			tc.Title = summary
		} else if cmdLine != "" && tc.Title == toolName {
			tc.Title = cmdLine
		}
		if step.RunCommand != nil {
			out := ""
			if step.RunCommand.CombinedOutput != nil && step.RunCommand.CombinedOutput.Full != "" {
				out = step.RunCommand.CombinedOutput.Full
			} else if step.RunCommand.Output != "" {
				out = step.RunCommand.Output
			}
			if cmdLine != "" || out != "" {
				var b strings.Builder
				if cmdLine != "" {
					b.WriteString("$ ")
					b.WriteString(cmdLine)
				}
				if out != "" {
					if b.Len() > 0 {
						b.WriteString("\n")
					}
					b.WriteString(out)
				}
				tc.Content = append(tc.Content, types.ToolCallContentItem{
					Type: "text",
					Text: truncateToolResultText(b.String()),
				})
			}
		}

	case step.ViewFile != nil || step.Type == "CORTEX_STEP_TYPE_VIEW_FILE":
		tc.Kind = types.ToolKindRead
		if step.ViewFile != nil {
			vf := step.ViewFile
			filePath := FileURIToPath(vf.AbsolutePathURI)
			if filePath == "" && vf.MediaData != nil {
				filePath = FileURIToPath(vf.MediaData.SourceURI)
			}
			if filePath != "" {
				loc := types.ToolCallLocation{Path: filePath}
				// viewFile.startLine is 0-based (absent/0 for line 1; 919 for line 920).
				if vf.StartLine > 0 {
					line := vf.StartLine + 1
					loc.Line = &line
				}
				tc.Locations = append(tc.Locations, loc)
				if base := summaryPathTitle(map[string]any{"Path": filePath}); base != "" {
					tc.Title = base
				}
			}
			if vf.MediaData != nil && strings.HasPrefix(strings.ToLower(strings.TrimSpace(vf.MediaData.MimeType)), "image/") {
				imgPath := FileURIToPath(vf.AbsolutePathURI)
				if imgPath == "" {
					imgPath = FileURIToPath(vf.MediaData.SourceURI)
				}
				if imgPath == "" && strings.TrimSpace(vf.MediaData.InlineData) != "" {
					imgPath = "data:" + strings.TrimSpace(vf.MediaData.MimeType) + ";base64," + strings.TrimSpace(vf.MediaData.InlineData)
				}
				if imgPath != "" {
					alt := strings.TrimSpace(vf.MediaData.DisplayName)
					if alt == "" {
						alt = filepath.Base(imgPath)
					}
					tc.Content = append(tc.Content, types.ToolCallContentItem{
						Type: "image",
						Path: imgPath,
						Text: alt,
					})
				}
			}
			if vf.Content != "" {
				tc.Content = append(tc.Content, types.ToolCallContentItem{
					Type: "text",
					Text: vf.Content,
				})
			}
		} else if argsMap := extractGenericArgsMap(step); len(argsMap) > 0 {
			if rawPath := firstNonEmpty(argStringValue(argsMap, "Path"), argStringValue(argsMap, "path")); rawPath != "" {
				p := FileURIToPath(rawPath)
				tc.Locations = append(tc.Locations, types.ToolCallLocation{Path: p})
				if base := summaryPathTitle(map[string]any{"Path": p}); base != "" {
					tc.Title = base
				}
			}
		}

	case step.CodeAction != nil || step.Type == "CORTEX_STEP_TYPE_CODE_ACTION":
		tc.Kind = types.ToolKindEdit
		verb := "Edit"
		if step.CodeAction != nil && step.CodeAction.ActionSpec != nil {
			if step.CodeAction.ActionSpec.DeleteFile != nil {
				tc.Kind = types.ToolKindDelete
				verb = "Delete"
			} else if step.CodeAction.ActionSpec.CreateFile != nil {
				verb = "Write"
			}
		}
		if step.CodeAction != nil && step.CodeAction.ActionResult != nil && step.CodeAction.ActionResult.Edit != nil && step.CodeAction.ActionResult.Edit.CreateFile {
			verb = "Write"
		}
		uri := codeActionURI(step)
		filePath := ""
		if uri != "" {
			filePath = FileURIToPath(uri)
			tc.Locations = append(tc.Locations, types.ToolCallLocation{Path: filePath})
		}
		baseName := ""
		if filePath != "" {
			baseName = strings.TrimSpace(filepath.Base(filePath))
			if baseName == "." || baseName == string(filepath.Separator) {
				baseName = ""
			}
		}
		// Match Claude's summarizePathToolCall: use the file basename as Title so
		// ToolCallCard renders plain "[icon] filename" without a redundant pill badge.
		if baseName != "" {
			tc.Title = baseName
		} else if tc.Title == toolName {
			tc.Title = verb
		}
		if diffItems := buildCodeActionDiffContent(step, filePath); len(diffItems) > 0 {
			tc.Content = append(tc.Content, diffItems...)
		}

	case step.GrepSearch != nil || step.CodeSearch != nil || step.Find != nil || step.ListDirectory != nil ||
		step.Type == "CORTEX_STEP_TYPE_GREP_SEARCH" || step.Type == "CORTEX_STEP_TYPE_CODE_SEARCH" ||
		step.Type == "CORTEX_STEP_TYPE_FIND" || step.Type == "CORTEX_STEP_TYPE_LIST_DIRECTORY":
		tc.Kind = types.ToolKindSearch
		switch {
		case step.GrepSearch != nil:
			if step.GrepSearch.Query != "" {
				tc.Title = step.GrepSearch.Query
			}
			if out := formatGrepSearchOutput(step); out != "" {
				tc.Content = append(tc.Content, types.ToolCallContentItem{
					Type: "text",
					Text: truncateToolResultText(out),
				})
			}
		case step.CodeSearch != nil:
			if step.CodeSearch.Query != "" {
				tc.Title = step.CodeSearch.Query
			}
			if out := formatCodeSearchOutput(step); out != "" {
				tc.Content = append(tc.Content, types.ToolCallContentItem{
					Type: "text",
					Text: truncateToolResultText(out),
				})
			}
		case step.Find != nil:
			if step.Find.Pattern != "" {
				tc.Title = step.Find.Pattern
			}
			if out := formatFindOutput(step); out != "" {
				tc.Content = append(tc.Content, types.ToolCallContentItem{
					Type: "text",
					Text: truncateToolResultText(out),
				})
			}
		case step.ListDirectory != nil:
			if step.ListDirectory.DirectoryPathURI != "" {
				p := FileURIToPath(step.ListDirectory.DirectoryPathURI)
				tc.Locations = append(tc.Locations, types.ToolCallLocation{Path: p})
				if base := summaryPathTitle(map[string]any{"Path": p}); base != "" {
					tc.Title = base
				}
			}
			if out := formatListDirectoryOutput(step); out != "" {
				tc.Content = append(tc.Content, types.ToolCallContentItem{
					Type: "text",
					Text: truncateToolResultText(out),
				})
			}
		}

	case step.SearchWeb != nil || step.Type == "CORTEX_STEP_TYPE_SEARCH_WEB":
		tc.Kind = types.ToolKindWebSearch
		if step.SearchWeb != nil {
			if step.SearchWeb.Query != "" {
				tc.Title = step.SearchWeb.Query
			}
			if out := formatSearchWebOutput(step); out != "" {
				tc.Content = append(tc.Content, types.ToolCallContentItem{
					Type: "text",
					Text: truncateToolResultText(out),
				})
			}
		}

	case step.ReadURLContent != nil || step.Type == "CORTEX_STEP_TYPE_READ_URL_CONTENT":
		tc.Kind = types.ToolKindFetch
		if step.ReadURLContent != nil {
			if step.ReadURLContent.URL != "" {
				tc.Title = step.ReadURLContent.URL
			}
			if out := formatReadURLContentOutput(step); out != "" {
				tc.Content = append(tc.Content, types.ToolCallContentItem{
					Type: "text",
					Text: truncateToolResultText(out),
				})
			}
		}

	case step.McpTool != nil:
		tc.Kind = types.ToolKindOther
		if step.McpTool.ToolName != "" {
			if step.McpTool.ServerName != "" {
				tc.Title = step.McpTool.ServerName + "/" + step.McpTool.ToolName
			} else {
				tc.Title = step.McpTool.ToolName
			}
		}
		if argsJSON := formatStepInputJSON(step, step.McpTool.ArgumentsJson); argsJSON != "" {
			setToolCallMetaInput(&tc, argsJSON)
		}
		if strings.TrimSpace(step.McpTool.ResultString) != "" {
			tc.Content = append(tc.Content, types.ToolCallContentItem{
				Type: "text",
				Text: truncateToolResultText(step.McpTool.ResultString),
			})
		}

	default:
		tc.Kind = inferToolKindFromName(toolName)
		maybeTruncate := func(s string) string {
			if tc.Kind == types.ToolKindRead {
				return s
			}
			return truncateToolResultText(s)
		}
		if step.Generic != nil && step.Generic.Result != nil && step.Generic.Result.StepRenderInfo != nil {
			ri := step.Generic.Result.StepRenderInfo
			if ri.Title != "" {
				if ri.TitlePrefix != "" {
					tc.Title = ri.TitlePrefix + " " + ri.Title
				} else {
					tc.Title = ri.Title
				}
			}
			if strings.TrimSpace(ri.Markdown) != "" {
				tc.Content = append(tc.Content, types.ToolCallContentItem{Type: "text", Text: maybeTruncate(ri.Markdown)})
			}
			for _, cb := range ri.ContentBlocks {
				blockAdded := false
				if strings.TrimSpace(cb.Markdown) != "" {
					tc.Content = append(tc.Content, types.ToolCallContentItem{Type: "text", Text: maybeTruncate(cb.Markdown)})
					blockAdded = true
				}
				if strings.TrimSpace(cb.Text) != "" {
					tc.Content = append(tc.Content, types.ToolCallContentItem{Type: "text", Text: maybeTruncate(cb.Text)})
					blockAdded = true
				}
				if cb.Terminal != nil {
					var b strings.Builder
					if cb.Terminal.Command != "" {
						b.WriteString("$ ")
						b.WriteString(cb.Terminal.Command)
					}
					if cb.Terminal.Output != "" {
						if b.Len() > 0 {
							b.WriteString("\n")
						}
						b.WriteString(cb.Terminal.Output)
					}
					if b.Len() > 0 {
						tc.Content = append(tc.Content, types.ToolCallContentItem{Type: "text", Text: maybeTruncate(b.String())})
						blockAdded = true
					}
				}
				if !blockAdded && len(cb.Extra) > 0 {
					if extraText := extractReadableFromMap(cb.Extra, 0); extraText != "" {
						tc.Content = append(tc.Content, types.ToolCallContentItem{Type: "text", Text: maybeTruncate(extraText)})
					}
				}
			}
		}

		argsMap := extractGenericArgsMap(step)
		applySummaryToolTitle(&tc, toolName, argsMap)
		if argsJSON := formatGenericArgsJSON(argsMap); argsJSON != "" {
			setToolCallMetaInput(&tc, argsJSON)
		}
		if len(tc.Content) == 0 {
			if outText := extractGenericOutputText(step); outText != "" {
				tc.Content = append(tc.Content, types.ToolCallContentItem{Type: "text", Text: maybeTruncate(outText)})
			}
		}
	}

	if step.Error != nil {
		errMsg := firstNonEmpty(step.Error.UserErrorMessage, step.Error.ShortError, step.Error.FullError)
		if errMsg != "" {
			tc.Content = append(tc.Content, types.ToolCallContentItem{Type: "text", Text: truncateToolResultText(errMsg)})
		}
	}
	if tc.Kind != types.ToolKindAskUser {
		if startedAt := stepStartMillis(step); startedAt > 0 {
			tc.StartedAt = startedAt
		}
		if durationMs := checkpointStepDurationMs(step); durationMs > 0 {
			tc.DurationMs = durationMs
		}
	}
	return tc, true
}

func codeActionURI(step TrajectoryStep) string {
	if step.CodeAction == nil {
		return ""
	}
	ca := step.CodeAction
	if ca.ActionResult != nil {
		if ca.ActionResult.Edit != nil && ca.ActionResult.Edit.AbsoluteURI != "" {
			return ca.ActionResult.Edit.AbsoluteURI
		}
		if ca.ActionResult.AbsoluteURI != "" {
			return ca.ActionResult.AbsoluteURI
		}
	}
	if ca.ActionSpec != nil {
		if ca.ActionSpec.CreateFile != nil && ca.ActionSpec.CreateFile.Path != nil && ca.ActionSpec.CreateFile.Path.AbsoluteURI != "" {
			return ca.ActionSpec.CreateFile.Path.AbsoluteURI
		}
		if ca.ActionSpec.EditFile != nil && ca.ActionSpec.EditFile.Path != nil && ca.ActionSpec.EditFile.Path.AbsoluteURI != "" {
			return ca.ActionSpec.EditFile.Path.AbsoluteURI
		}
		if ca.ActionSpec.DeleteFile != nil && ca.ActionSpec.DeleteFile.Path != nil && ca.ActionSpec.DeleteFile.Path.AbsoluteURI != "" {
			return ca.ActionSpec.DeleteFile.Path.AbsoluteURI
		}
	}
	return ""
}

func buildCodeActionDiffContent(step TrajectoryStep, filePath string) []types.ToolCallContentItem {
	// 1. Prefer structured edit/write arguments from toolCall.argumentsJson when available.
	rawArgs := ""
	if step.Metadata.ToolCall != nil && strings.TrimSpace(step.Metadata.ToolCall.ArgumentsJson) != "" {
		rawArgs = step.Metadata.ToolCall.ArgumentsJson
	} else if step.ToolCall != nil && strings.TrimSpace(step.ToolCall.ArgumentsJson) != "" {
		rawArgs = step.ToolCall.ArgumentsJson
	}
	if rawArgs != "" {
		var args struct {
			Path               string `json:"Path"`
			PathLower          string `json:"path"`
			TargetFile         string `json:"TargetFile"`
			Target             string `json:"Target"`
			Replacement        string `json:"Replacement"`
			TargetContent      string `json:"TargetContent"`
			ReplacementContent string `json:"ReplacementContent"`
			Content            string `json:"Content"`
			CodeContent        string `json:"CodeContent"`
			Edits              []struct {
				Target      string `json:"Target"`
				Replacement string `json:"Replacement"`
			} `json:"Edits"`
			ReplacementChunks []struct {
				TargetContent      string `json:"TargetContent"`
				ReplacementContent string `json:"ReplacementContent"`
			} `json:"ReplacementChunks"`
		}
		if err := json.Unmarshal([]byte(rawArgs), &args); err == nil {
			p := firstNonEmpty(filePath, args.Path, args.PathLower, args.TargetFile)
			var items []types.ToolCallContentItem
			if len(args.Edits) > 0 {
				for _, ed := range args.Edits {
					if ed.Target == "" && ed.Replacement == "" {
						continue
					}
					oldCopy := ed.Target
					items = append(items, types.ToolCallContentItem{
						Type:    "diff",
						Path:    p,
						OldText: &oldCopy,
						NewText: ed.Replacement,
					})
				}
			} else if len(args.ReplacementChunks) > 0 {
				for _, ch := range args.ReplacementChunks {
					if ch.TargetContent == "" && ch.ReplacementContent == "" {
						continue
					}
					oldCopy := ch.TargetContent
					items = append(items, types.ToolCallContentItem{
						Type:    "diff",
						Path:    p,
						OldText: &oldCopy,
						NewText: ch.ReplacementContent,
					})
				}
			} else if args.Target != "" || args.Replacement != "" {
				oldCopy := args.Target
				items = append(items, types.ToolCallContentItem{
					Type:    "diff",
					Path:    p,
					OldText: &oldCopy,
					NewText: args.Replacement,
				})
			} else if args.TargetContent != "" || args.ReplacementContent != "" {
				oldCopy := args.TargetContent
				items = append(items, types.ToolCallContentItem{
					Type:    "diff",
					Path:    p,
					OldText: &oldCopy,
					NewText: args.ReplacementContent,
				})
			} else if content := firstNonEmpty(args.Content, args.CodeContent); content != "" {
				items = append(items, types.ToolCallContentItem{
					Type:    "diff",
					Path:    p,
					NewText: content,
				})
			}
			if len(items) > 0 {
				return items
			}
		}
	}

	// 2. Fallback to CodeAction.ActionResult.Edit.Diff.UnifiedDiff when present.
	if step.CodeAction != nil && step.CodeAction.ActionResult != nil &&
		step.CodeAction.ActionResult.Edit != nil &&
		step.CodeAction.ActionResult.Edit.Diff != nil &&
		step.CodeAction.ActionResult.Edit.Diff.UnifiedDiff != nil &&
		len(step.CodeAction.ActionResult.Edit.Diff.UnifiedDiff.Lines) > 0 {
		var b strings.Builder
		if filePath != "" {
			b.WriteString("--- a/")
			b.WriteString(filePath)
			b.WriteString("\n+++ b/")
			b.WriteString(filePath)
			b.WriteByte('\n')
		}
		for _, ln := range step.CodeAction.ActionResult.Edit.Diff.UnifiedDiff.Lines {
			t := strings.ToUpper(ln.Type)
			switch {
			case strings.Contains(t, "INSERT") || strings.Contains(t, "ADD"):
				b.WriteByte('+')
			case strings.Contains(t, "DELETE") || strings.Contains(t, "REMOVE"):
				b.WriteByte('-')
			default:
				b.WriteByte(' ')
			}
			b.WriteString(ln.Text)
			b.WriteByte('\n')
		}
		if text := strings.TrimSpace(b.String()); text != "" {
			return []types.ToolCallContentItem{{
				Type: "text",
				Path: filePath,
				Text: text,
			}}
		}
	}
	return nil
}

func inferToolKindFromName(name string) types.ToolKind {
	lower := strings.ToLower(strings.TrimSpace(name))
	switch {
	case strings.Contains(lower, "read") || strings.Contains(lower, "view"):
		return types.ToolKindRead
	case strings.Contains(lower, "edit") || strings.Contains(lower, "write") || strings.Contains(lower, "replace"):
		return types.ToolKindEdit
	case strings.Contains(lower, "delete") || strings.Contains(lower, "remove"):
		return types.ToolKindDelete
	case strings.Contains(lower, "run_command") || strings.Contains(lower, "bash") || strings.Contains(lower, "exec") || strings.Contains(lower, "terminal"):
		return types.ToolKindExecute
	case strings.Contains(lower, "search_web") || strings.Contains(lower, "web_search"):
		return types.ToolKindWebSearch
	case strings.Contains(lower, "grep") || strings.Contains(lower, "find") || strings.Contains(lower, "search") || strings.Contains(lower, "list"):
		return types.ToolKindSearch
	case strings.Contains(lower, "fetch") || strings.Contains(lower, "url"):
		return types.ToolKindFetch
	default:
		return types.ToolKindOther
	}
}

func toolCallContentLen(tc types.ToolCall) int {
	total := 0
	for _, item := range tc.Content {
		total += len(item.Text) + len(item.Path) + len(item.NewText)
		if item.OldText != nil {
			total += len(*item.OldText)
		}
	}
	return total
}

func toolCallMetaSignature(tc types.ToolCall) string {
	var b strings.Builder
	b.WriteString(tc.Title)
	b.WriteByte(0)
	for _, loc := range tc.Locations {
		b.WriteString(loc.Path)
		if loc.Line != nil {
			b.WriteByte(':')
			b.WriteString(strconv.Itoa(*loc.Line))
		}
		b.WriteByte('\n')
	}
	b.WriteByte(0)
	if tc.Meta != nil {
		if input, ok := tc.Meta["input"].(string); ok {
			b.WriteString(input)
		}
	}
	return b.String()
}

const maxToolResultBytes = 32 * 1024

func truncateToolResultText(s string) string {
	if len(s) <= maxToolResultBytes {
		return s
	}
	cut := maxToolResultBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	remaining := utf8.RuneCountInString(s[cut:])
	return fmt.Sprintf("%s\n… [truncated %d chars]", s[:cut], remaining)
}

func setToolCallMetaInput(tc *types.ToolCall, input string) {
	if tc == nil || strings.TrimSpace(input) == "" {
		return
	}
	if tc.Meta == nil {
		tc.Meta = make(map[string]any)
	}
	tc.Meta["input"] = input
}

func argStringValue(args map[string]any, key string) string {
	if len(args) == 0 {
		return ""
	}
	raw, ok := args[key]
	if !ok {
		return ""
	}
	s, ok := raw.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(s)
}

func formatSearchWebOutput(step TrajectoryStep) string {
	if step.SearchWeb == nil {
		return ""
	}
	var parts []string
	if summary := strings.TrimSpace(step.SearchWeb.Summary); summary != "" {
		parts = append(parts, summary)
	}
	var sources []string
	for _, doc := range step.SearchWeb.WebDocuments {
		u := strings.TrimSpace(doc.URL)
		title := strings.TrimSpace(doc.Title)
		if u != "" {
			if title == "" {
				title = u
			}
			sources = append(sources, fmt.Sprintf("- [%s](%s)", title, u))
		} else if title != "" {
			sources = append(sources, "- "+title)
		}
	}
	if len(sources) > 0 {
		parts = append(parts, strings.Join(sources, "\n"))
	}
	return strings.Join(parts, "\n\n")
}

func formatListDirectoryOutput(step TrajectoryStep) string {
	if step.ListDirectory == nil || len(step.ListDirectory.Results) == 0 {
		return ""
	}
	lines := make([]string, 0, len(step.ListDirectory.Results))
	for _, r := range step.ListDirectory.Results {
		name := strings.TrimSpace(r.Name)
		if name == "" {
			continue
		}
		if r.IsDir && !strings.HasSuffix(name, "/") {
			name += "/"
		}
		lines = append(lines, name)
	}
	return strings.Join(lines, "\n")
}

func formatGrepSearchOutput(step TrajectoryStep) string {
	if step.GrepSearch == nil {
		return ""
	}
	if out := firstNonEmpty(step.GrepSearch.RawOutput, step.GrepSearch.Output); out != "" {
		return out
	}
	if len(step.GrepSearch.Results) == 0 {
		return ""
	}
	lines := make([]string, 0, len(step.GrepSearch.Results))
	for _, r := range step.GrepSearch.Results {
		p := firstNonEmpty(r.RelativePath, r.AbsolutePath, FileURIToPath(r.AbsolutePathURI))
		switch {
		case p != "" && r.LineNumber > 0 && r.LineContent != "":
			lines = append(lines, fmt.Sprintf("%s:%d: %s", p, r.LineNumber, r.LineContent))
		case p != "" && r.LineNumber > 0:
			lines = append(lines, fmt.Sprintf("%s:%d", p, r.LineNumber))
		case p != "" && r.MatchCount > 0:
			lines = append(lines, fmt.Sprintf("%s (%d)", p, r.MatchCount))
		case p != "":
			lines = append(lines, p)
		case strings.TrimSpace(r.LineContent) != "":
			lines = append(lines, r.LineContent)
		}
	}
	return strings.Join(lines, "\n")
}

func formatFindOutput(step TrajectoryStep) string {
	if step.Find == nil {
		return ""
	}
	if out := firstNonEmpty(step.Find.RawOutput, step.Find.Output); out != "" {
		return out
	}
	if out := formatPathResultItems(step.Find.Files); out != "" {
		return out
	}
	return formatPathResultItems(step.Find.Results)
}

func formatCodeSearchOutput(step TrajectoryStep) string {
	if step.CodeSearch == nil {
		return ""
	}
	if out := firstNonEmpty(step.CodeSearch.RawOutput, step.CodeSearch.Output, step.CodeSearch.Summary); out != "" {
		return out
	}
	if out := formatPathResultItems(step.CodeSearch.Results); out != "" {
		return out
	}
	return formatPathResultItems(step.CodeSearch.CodeItems)
}

func formatPathResultItems(items []json.RawMessage) string {
	if len(items) == 0 {
		return ""
	}
	lines := make([]string, 0, len(items))
	for _, raw := range items {
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			continue
		}
		if trimmed[0] == '"' {
			var s string
			if json.Unmarshal(trimmed, &s) == nil && strings.TrimSpace(s) != "" {
				lines = append(lines, strings.TrimSpace(s))
			}
			continue
		}
		var item struct {
			RelativePath    string `json:"relativePath,omitempty"`
			AbsolutePath    string `json:"absolutePath,omitempty"`
			AbsolutePathURI string `json:"absolutePathUri,omitempty"`
			AbsoluteURI     string `json:"absoluteUri,omitempty"`
			Path            string `json:"path,omitempty"`
			Name            string `json:"name,omitempty"`
			IsDir           bool   `json:"isDir,omitempty"`
			Snippet         string `json:"snippet,omitempty"`
			Content         string `json:"content,omitempty"`
		}
		if json.Unmarshal(trimmed, &item) != nil {
			continue
		}
		p := firstNonEmpty(
			item.RelativePath,
			item.AbsolutePath,
			FileURIToPath(item.AbsolutePathURI),
			FileURIToPath(item.AbsoluteURI),
			item.Path,
			item.Name,
		)
		if p != "" && item.IsDir && !strings.HasSuffix(p, "/") {
			p += "/"
		}
		body := firstNonEmpty(item.Snippet, item.Content)
		switch {
		case p != "" && body != "":
			lines = append(lines, p+": "+body)
		case p != "":
			lines = append(lines, p)
		case body != "":
			lines = append(lines, body)
		}
	}
	return strings.Join(lines, "\n")
}

func formatReadURLContentOutput(step TrajectoryStep) string {
	if step.ReadURLContent == nil {
		return ""
	}
	if out := firstNonEmpty(
		step.ReadURLContent.Markdown,
		step.ReadURLContent.Content,
		step.ReadURLContent.Text,
		step.ReadURLContent.RawOutput,
	); out != "" {
		return out
	}
	if doc := step.ReadURLContent.WebDocument; doc != nil {
		return firstNonEmpty(doc.Markdown, doc.Content, doc.Text)
	}
	return ""
}

var stepPlanMarkdownLineRe = regexp.MustCompile(`^\s*[-*]\s+\[([ >xX\-!])\]\s+(.+?)\s*$`)

func parseUpdateStepsItems(step TrajectoryStep) []types.TaskItem {
	// 1. Try generic.args["steps"] or metadata.toolCall.argumentsJson.
	if step.Generic != nil && len(step.Generic.Args) > 0 {
		if raw, ok := step.Generic.Args["steps"]; ok && len(raw) > 0 {
			if items := parseStepPlanJSON(raw); len(items) > 0 {
				return items
			}
		}
	}
	if argsJSON := extractStepArgsJSON(step); argsJSON != "" {
		if items := parseStepPlanJSON([]byte(argsJSON)); len(items) > 0 {
			return items
		}
	}
	// 2. Fallback: markdown checklist inside stepRenderInfo.
	if step.Generic != nil && step.Generic.Result != nil && step.Generic.Result.StepRenderInfo != nil {
		if items := parseStepPlanMarkdown(step.Generic.Result.StepRenderInfo.Markdown); len(items) > 0 {
			return items
		}
	}
	return nil
}

func extractStepArgsJSON(step TrajectoryStep) string {
	if step.Metadata.ToolCall != nil && strings.TrimSpace(step.Metadata.ToolCall.ArgumentsJson) != "" {
		return step.Metadata.ToolCall.ArgumentsJson
	}
	if step.ToolCall != nil && strings.TrimSpace(step.ToolCall.ArgumentsJson) != "" {
		return step.ToolCall.ArgumentsJson
	}
	return ""
}

func extractGenericArgsMap(step TrajectoryStep) map[string]any {
	if step.Generic != nil && len(step.Generic.Args) > 0 {
		out := make(map[string]any, len(step.Generic.Args))
		for k, raw := range step.Generic.Args {
			key := strings.TrimSpace(k)
			if key == "" {
				continue
			}
			val, ok := decodeGenericArgValue(raw)
			if ok {
				out[key] = val
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	if rawArgs := strings.TrimSpace(extractStepArgsJSON(step)); rawArgs != "" {
		var parsed map[string]any
		if json.Unmarshal([]byte(rawArgs), &parsed) == nil && len(parsed) > 0 {
			out := make(map[string]any, len(parsed))
			for k, v := range parsed {
				if s, ok := v.(string); ok {
					out[k] = unwrapDoubleEncodedJSONArg(s)
				} else {
					out[k] = v
				}
			}
			return out
		}
	}
	return nil
}

func decodeGenericArgValue(raw json.RawMessage) (any, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, false
	}
	var v any
	if err := json.Unmarshal(trimmed, &v); err != nil {
		return strings.TrimSpace(string(trimmed)), true
	}
	if s, ok := v.(string); ok {
		return unwrapDoubleEncodedJSONArg(s), true
	}
	return v, true
}

func unwrapDoubleEncodedJSONArg(s string) any {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return ""
	}
	// Antigravity generic.args often stores stringified JSON literals such as `"\"kill\""` or `"5000"`.
	if strings.HasPrefix(trimmed, `"`) && strings.HasSuffix(trimmed, `"`) && len(trimmed) >= 2 {
		var inner string
		if json.Unmarshal([]byte(trimmed), &inner) == nil {
			return inner
		}
	}
	if (strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}")) ||
		(strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]")) {
		var inner any
		if json.Unmarshal([]byte(trimmed), &inner) == nil {
			return inner
		}
	}
	return s
}

func extractGenericTitleHint(args map[string]any) string {
	if len(args) == 0 {
		return ""
	}
	for _, key := range []string{"Action", "action"} {
		if raw, ok := args[key]; ok {
			if s, ok := raw.(string); ok {
				s = strings.TrimSpace(s)
				if s != "" && len(s) <= 32 && !strings.ContainsAny(s, "\r\n") {
					return s
				}
			}
		}
	}
	return ""
}

// summaryPathTitle returns the file basename of a path-like tool argument for
// summary-style card titles (matching Claude's path tools).
func summaryPathTitle(args map[string]any) string {
	raw := firstNonEmpty(
		argStringValue(args, "Path"),
		argStringValue(args, "path"),
		argStringValue(args, "file_path"),
		argStringValue(args, "FilePath"),
		argStringValue(args, "TargetFile"),
	)
	if raw == "" {
		return ""
	}
	p := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(FileURIToPath(raw)), "\\", "/"), "/")
	if idx := strings.LastIndex(p, "/"); idx >= 0 {
		p = p[idx+1:]
	}
	p = strings.TrimSpace(p)
	if p == "" || p == "." {
		return ""
	}
	return p
}

// summaryExecuteTitle prefers the model's toolSummary description over the
// raw command line so command cards render a short summary (like Claude's
// Bash description); it falls back to the command when no summary exists.
func summaryExecuteTitle(args map[string]any, current string) string {
	if summary := firstNonEmpty(
		argStringValue(args, "toolSummary"),
		argStringValue(args, "ToolSummary"),
	); summary != "" {
		return summary
	}
	if cmdLine := firstNonEmpty(
		argStringValue(args, "CommandLine"),
		argStringValue(args, "commandLine"),
		argStringValue(args, "command"),
	); cmdLine != "" {
		return cmdLine
	}
	return current
}

// summarySearchTitle returns the bare query/pattern/url for search-style
// cards without the "Search "/"Find "/"Search Web: " prefixes.
func summarySearchTitle(args map[string]any) string {
	return firstNonEmpty(
		argStringValue(args, "query"),
		argStringValue(args, "Query"),
		argStringValue(args, "pattern"),
		argStringValue(args, "Pattern"),
	)
}

func summaryWebSearchTitle(args map[string]any) string {
	return firstNonEmpty(
		argStringValue(args, "query"),
		argStringValue(args, "Query"),
		argStringValue(args, "q"),
	)
}

func summaryFetchTitle(args map[string]any) string {
	return firstNonEmpty(
		argStringValue(args, "url"),
		argStringValue(args, "Url"),
		argStringValue(args, "URL"),
	)
}

// applySummaryToolTitle rewrites generic-step titles into summary style: file
// basename for read/edit, toolSummary (or command) for execute, bare query for
// searches. The same shape is used by live emission and by compacted cached
// steps, so a card title never changes when a step is compacted.
func applySummaryToolTitle(tc *types.ToolCall, toolName string, args map[string]any) {
	if tc == nil {
		return
	}
	switch tc.Kind {
	case types.ToolKindExecute:
		tc.Title = summaryExecuteTitle(args, tc.Title)
	case types.ToolKindRead:
		if base := summaryPathTitle(args); base != "" {
			tc.Title = base
		} else if trimmed := strings.TrimSpace(strings.TrimPrefix(tc.Title, "Read ")); trimmed != "" {
			tc.Title = trimmed
		}
	case types.ToolKindEdit, types.ToolKindDelete:
		if base := summaryPathTitle(args); base != "" {
			tc.Title = base
		} else if strings.HasPrefix(tc.Title, "Edit ") {
			tc.Title = strings.TrimSpace(strings.TrimPrefix(tc.Title, "Edit "))
		}
	case types.ToolKindWebSearch:
		if query := summaryWebSearchTitle(args); query != "" {
			tc.Title = query
		} else {
			tc.Title = strings.TrimSpace(strings.TrimPrefix(tc.Title, "Search Web:"))
		}
	case types.ToolKindSearch:
		if query := summarySearchTitle(args); query != "" {
			tc.Title = query
		}
	case types.ToolKindFetch:
		if url := summaryFetchTitle(args); url != "" {
			tc.Title = url
		}
	}
	if tc.Title == toolName {
		if action := extractGenericTitleHint(args); action != "" {
			tc.Title = toolName + " (" + action + ")"
		}
	}
}

func formatGenericArgsJSON(args map[string]any) string {
	if len(args) == 0 {
		return ""
	}
	pretty, err := json.MarshalIndent(args, "", "  ")
	if err != nil {
		return ""
	}
	return string(pretty)
}

func formatStepInputJSON(step TrajectoryStep, preferredRaw string) string {
	if raw := strings.TrimSpace(preferredRaw); raw != "" && raw != "{}" && raw != "null" {
		var parsed map[string]any
		if json.Unmarshal([]byte(raw), &parsed) == nil && len(parsed) > 0 {
			if pretty, err := json.MarshalIndent(parsed, "", "  "); err == nil {
				return string(pretty)
			}
		}
		return raw
	}
	return formatGenericArgsJSON(extractGenericArgsMap(step))
}

func wrapFencedBlock(lang, body string) string {
	body = strings.TrimSpace(body)
	if body == "" {
		return ""
	}
	fence := "```"
	for strings.Contains(body, fence) {
		fence += "`"
	}
	return fence + lang + "\n" + body + "\n" + fence
}

var genericOutputPriorityKeys = []string{
	"markdown",
	"output",
	"text",
	"content",
	"message",
	"result",
	"response",
	"rawOutput",
	"plainText",
	"outputText",
	"responseText",
	"toolOutput",
	"toolResponse",
	"stdout",
	"stderr",
	"summary",
	"error",
	"errorMessage",
	"parts",
	"outputs",
	"items",
	"responseJson",
	"outputJson",
	"json",
	"data",
	"value",
	"payload",
	"body",
	"log",
	"logs",
}

var genericIgnoredExtraKeys = map[string]struct{}{
	"stepRenderInfo": {},
	"metadata":       {},
	"hidden":         {},
	"isError":        {},
	"is_error":       {},
	"args":           {},
	"arguments":      {},
	"argumentsJson":  {},
	"toolCall":       {},
}

func extractGenericOutputText(step TrajectoryStep) string {
	if step.Generic != nil {
		if step.Generic.Result != nil {
			if text := strings.TrimSpace(step.Generic.Result.RawText); text != "" {
				return formatPossiblyJSONText(text)
			}
			if text := extractReadableFromMap(step.Generic.Result.Extra, 0); text != "" {
				return text
			}
		}
		if text := extractReadableFromMap(step.Generic.Extra, 0); text != "" {
			return text
		}
	}
	if text := strings.TrimSpace(step.Content); text != "" {
		return text
	}
	if len(step.Extra) > 0 {
		keys := make([]string, 0, len(step.Extra))
		for k := range step.Extra {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var parts []string
		for _, k := range keys {
			raw := bytes.TrimSpace(step.Extra[k])
			if len(raw) == 0 {
				continue
			}
			// Only inspect nested oneof payload objects or explicitly output-named top-level fields
			// so unrelated scalar step metadata (e.g. stepId, durationMs) is never rendered as output.
			if raw[0] != '{' && !isGenericOutputPriorityKey(k) {
				continue
			}
			if text := extractReadableFromRaw(raw, 0); text != "" {
				parts = append(parts, text)
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, "\n\n")
		}
	}
	return ""
}

func isGenericOutputPriorityKey(key string) bool {
	for _, want := range genericOutputPriorityKeys {
		if strings.EqualFold(key, want) {
			return true
		}
	}
	return false
}

func extractReadableFromMap(m map[string]json.RawMessage, depth int) string {
	if len(m) == 0 || depth > 8 {
		return ""
	}
	lowerLookup := make(map[string]string, len(m))
	for k := range m {
		lowerLookup[strings.ToLower(k)] = k
	}
	var sections []string
	seen := make(map[string]struct{})
	for _, want := range genericOutputPriorityKeys {
		actualKey, ok := lowerLookup[strings.ToLower(want)]
		if !ok {
			continue
		}
		text := extractReadableFromRaw(m[actualKey], depth+1)
		if text == "" {
			continue
		}
		if _, dup := seen[text]; dup {
			continue
		}
		seen[text] = struct{}{}
		sections = append(sections, text)
	}
	if len(sections) > 0 {
		return strings.Join(sections, "\n\n")
	}

	filtered := make(map[string]any)
	for k, raw := range m {
		if _, ignored := genericIgnoredExtraKeys[k]; ignored {
			continue
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte(`""`)) ||
			bytes.Equal(trimmed, []byte("{}")) || bytes.Equal(trimmed, []byte("[]")) {
			continue
		}
		var v any
		if json.Unmarshal(trimmed, &v) != nil {
			continue
		}
		if b, isBool := v.(bool); isBool && !b {
			continue
		}
		filtered[k] = v
	}
	if len(filtered) == 0 {
		return ""
	}
	pretty, err := json.MarshalIndent(filtered, "", "  ")
	if err != nil {
		return ""
	}
	return wrapFencedBlock("json", string(pretty))
}

func extractReadableFromRaw(raw json.RawMessage, depth int) string {
	if depth > 8 {
		return ""
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) ||
		bytes.Equal(trimmed, []byte("{}")) || bytes.Equal(trimmed, []byte("[]")) {
		return ""
	}
	switch trimmed[0] {
	case '"':
		var s string
		if json.Unmarshal(trimmed, &s) != nil {
			return ""
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return ""
		}
		return formatPossiblyJSONText(s)
	case '{':
		var obj map[string]json.RawMessage
		if json.Unmarshal(trimmed, &obj) != nil || len(obj) == 0 {
			return ""
		}
		return extractReadableFromMap(obj, depth+1)
	case '[':
		var arr []json.RawMessage
		if json.Unmarshal(trimmed, &arr) != nil || len(arr) == 0 {
			return ""
		}
		var items []string
		allPlain := true
		for _, el := range arr {
			elTrim := bytes.TrimSpace(el)
			if len(elTrim) == 0 || bytes.Equal(elTrim, []byte("null")) {
				continue
			}
			if elTrim[0] == '"' || elTrim[0] == '{' {
				text := extractReadableFromRaw(elTrim, depth+1)
				if text != "" {
					items = append(items, text)
				}
			} else {
				allPlain = false
				break
			}
		}
		if allPlain && len(items) > 0 {
			return strings.Join(items, "\n\n")
		}
		var parsed any
		if json.Unmarshal(trimmed, &parsed) == nil {
			if pretty, err := json.MarshalIndent(parsed, "", "  "); err == nil {
				return wrapFencedBlock("json", string(pretty))
			}
		}
		return ""
	default:
		return strings.TrimSpace(string(trimmed))
	}
}

func formatPossiblyJSONText(s string) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return ""
	}
	if (strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}")) ||
		(strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]")) {
		var parsed any
		if json.Unmarshal([]byte(trimmed), &parsed) == nil {
			if pretty, err := json.MarshalIndent(parsed, "", "  "); err == nil {
				return wrapFencedBlock("json", string(pretty))
			}
		}
	}
	return trimmed
}

func extractAntigravitySendMessageArgs(step TrajectoryStep) (recipient, message string) {
	if raw := extractStepArgsJSON(step); raw != "" {
		var payload struct {
			Recipient      string `json:"Recipient"`
			RecipientLower string `json:"recipient"`
			Message        string `json:"Message"`
			MessageLower   string `json:"message"`
		}
		if json.Unmarshal([]byte(raw), &payload) == nil {
			recipient = firstNonEmpty(payload.Recipient, payload.RecipientLower)
			message = firstNonEmpty(payload.Message, payload.MessageLower)
		}
	}
	if recipient == "" && step.Generic != nil && len(step.Generic.Args) > 0 {
		for _, k := range []string{"Recipient", "recipient"} {
			if raw, ok := step.Generic.Args[k]; ok {
				var v string
				if json.Unmarshal(raw, &v) == nil && strings.TrimSpace(v) != "" {
					recipient = strings.TrimSpace(v)
					break
				}
			}
		}
		for _, k := range []string{"Message", "message"} {
			if raw, ok := step.Generic.Args[k]; ok {
				var v string
				if json.Unmarshal(raw, &v) == nil && strings.TrimSpace(v) != "" {
					message = strings.TrimSpace(v)
					break
				}
			}
		}
	}
	return recipient, message
}

func parseStepPlanJSON(raw []byte) []types.TaskItem {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil
	}
	if strings.HasPrefix(trimmed, `"`) {
		var inner string
		if err := json.Unmarshal([]byte(trimmed), &inner); err == nil {
			return parseStepPlanJSON([]byte(inner))
		}
		return nil
	}
	if strings.HasPrefix(trimmed, "{") {
		var wrapper struct {
			Steps json.RawMessage `json:"steps"`
		}
		if err := json.Unmarshal([]byte(trimmed), &wrapper); err == nil && len(wrapper.Steps) > 0 {
			return parseStepPlanJSON(wrapper.Steps)
		}
		return nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var arr []struct {
			Title  string `json:"title"`
			Status string `json:"status"`
		}
		if err := json.Unmarshal([]byte(trimmed), &arr); err != nil {
			return nil
		}
		items := make([]types.TaskItem, 0, len(arr))
		for i, it := range arr {
			title := strings.TrimSpace(it.Title)
			if title == "" {
				continue
			}
			items = append(items, types.TaskItem{
				ID:      strconv.Itoa(i + 1),
				Subject: title,
				Status:  normalizeTaskStatus(it.Status),
			})
		}
		return items
	}
	return nil
}

func parseStepPlanMarkdown(md string) []types.TaskItem {
	if strings.TrimSpace(md) == "" {
		return nil
	}
	var items []types.TaskItem
	for _, line := range strings.Split(md, "\n") {
		m := stepPlanMarkdownLineRe.FindStringSubmatch(line)
		if len(m) != 3 {
			continue
		}
		title := strings.TrimSpace(m[2])
		if title == "" {
			continue
		}
		status := "pending"
		switch m[1] {
		case ">":
			status = "running"
		case "x", "X":
			status = "complete"
		case "-":
			status = "cancelled"
		case "!":
			status = "failed"
		}
		items = append(items, types.TaskItem{
			ID:      strconv.Itoa(len(items) + 1),
			Subject: title,
			Status:  status,
		})
	}
	return items
}

func normalizeTaskStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "in_progress", "running":
		return "running"
	case "done", "complete", "completed":
		return "complete"
	case "failed", "error":
		return "failed"
	case "skipped", "cancelled", "canceled":
		return "cancelled"
	default:
		return "pending"
	}
}

func taskListSignature(items []types.TaskItem) string {
	var b strings.Builder
	for _, it := range items {
		b.WriteString(it.ID)
		b.WriteByte(':')
		b.WriteString(it.Subject)
		b.WriteByte(':')
		b.WriteString(it.Status)
		b.WriteByte('\n')
	}
	return b.String()
}

func mapAskUserQuestions(questions []UpstreamAskQuestion) []types.AskUserQuestionItem {
	out := make([]types.AskUserQuestionItem, 0, len(questions))
	for _, q := range questions {
		opts := make([]types.AskUserQuestionOption, 0, len(q.Options))
		for _, o := range q.Options {
			label := strings.TrimSpace(o.Text)
			if label == "" {
				label = strings.TrimSpace(o.ID)
			}
			opts = append(opts, types.AskUserQuestionOption{
				Label: label,
			})
		}
		out = append(out, types.AskUserQuestionItem{
			Question:    strings.TrimSpace(q.Question),
			Options:     opts,
			MultiSelect: q.IsMultiSelect,
		})
	}
	return out
}

// buildAskQuestionInteractionResponse translates MindFS AskUserAnswer (question->label string)
// into Antigravity's HandleCascadeUserInteraction askQuestion payload.
func buildAskQuestionInteractionResponse(pending pendingAskQuestion, answer types.AskUserAnswer) map[string]any {
	responses := make([]map[string]any, len(pending.Questions))
	for i, q := range pending.Questions {
		rawAns := strings.TrimSpace(answer.Answers[q.Question])
		if rawAns == "" {
			rawAns = strings.TrimSpace(answer.Answers["q_"+strconv.Itoa(i)])
		}
		if rawAns == "" {
			rawAns = strings.TrimSpace(answer.Answers[strconv.Itoa(i)])
		}
		if rawAns == "" && len(pending.Questions) == 1 && len(answer.Answers) == 1 {
			for _, v := range answer.Answers {
				if trimmed := strings.TrimSpace(v); trimmed != "" {
					rawAns = trimmed
					break
				}
			}
		}
		var selectedIDs []string
		var writeInParts []string
		if rawAns != "" {
			parts := []string{rawAns}
			if q.IsMultiSelect && strings.Contains(rawAns, ",") {
				parts = strings.Split(rawAns, ",")
			}
			for _, part := range parts {
				token := strings.TrimSpace(part)
				if token == "" {
					continue
				}
				matchedID := ""
				for _, opt := range q.Options {
					if strings.EqualFold(strings.TrimSpace(opt.Text), token) || strings.EqualFold(strings.TrimSpace(opt.ID), token) {
						matchedID = opt.ID
						break
					}
				}
				if matchedID != "" {
					selectedIDs = append(selectedIDs, matchedID)
				} else {
					writeInParts = append(writeInParts, token)
				}
			}
		}
		if selectedIDs == nil {
			selectedIDs = []string{}
		}
		responses[i] = map[string]any{
			"selectedOptionIds": selectedIDs,
			"writeInResponse":   strings.Join(writeInParts, ", "),
			"skipped":           len(selectedIDs) == 0 && len(writeInParts) == 0,
		}
	}
	return map[string]any{
		"trajectoryId": pending.TrajectoryID,
		"stepIndex":    pending.StepIndex,
		"askQuestion": map[string]any{
			"responses": responses,
			"cancelled": false,
		},
	}
}

func buildAutoApproveInteraction(item autoApproveInteraction) map[string]any {
	payload := map[string]any{
		"trajectoryId": item.TrajectoryID,
		"stepIndex":    item.StepIndex,
	}
	req := item.Interaction
	if req == nil {
		return payload
	}
	switch {
	case req.Permission != nil:
		// Do not set editedTarget here: language_server parses editedTarget as a
		// grant rule (e.g. "command(...)"), so echoing the raw Resource.Target fails
		// coverage validation. Omitting editedTarget approves the requested resource.
		payload["permission"] = map[string]any{
			"allow": true,
			"scope": 1,
		}
	case req.FilePermission != nil:
		payload["filePermission"] = map[string]any{
			"allow":           true,
			"scope":           1,
			"absolutePathUri": req.FilePermission.AbsolutePathURI,
		}
	case req.RunCommand != nil:
		payload["runCommand"] = map[string]any{
			"confirm":              true,
			"submittedCommandLine": req.RunCommand.CommandLine,
		}
	case req.ApprovalInteraction != nil:
		payload["approvalInteraction"] = map[string]any{
			"confirm": true,
		}
	case req.Mcp != nil:
		payload["mcp"] = map[string]any{
			"confirm": true,
		}
	default:
		payload["permission"] = map[string]any{
			"allow": true,
			"scope": 1,
		}
	}
	return payload
}

// extractUserInputText returns the displayable user prompt from a USER_INPUT step.
func extractUserInputText(step TrajectoryStep) string {
	if step.UserInput == nil {
		return ""
	}
	if text := strings.TrimSpace(step.UserInput.UserResponse); text != "" {
		return text
	}
	var parts []string
	for _, it := range step.UserInput.Items {
		if it.Item != nil && it.Item.SlashCommand != nil && it.Item.SlashCommand.Info != nil && it.Item.SlashCommand.Info.Name != "" {
			parts = append(parts, "/"+strings.TrimSpace(it.Item.SlashCommand.Info.Name))
		}
		if strings.TrimSpace(it.Text) != "" {
			parts = append(parts, strings.TrimSpace(it.Text))
		}
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}

func inferCheckpointTriggerAndInstructions(steps []TrajectoryStep, idx int) (string, string) {
	trigger := ""
	instructions := ""
	if idx >= 0 && idx < len(steps) && steps[idx].Checkpoint != nil {
		cp := steps[idx].Checkpoint
		if explicit := strings.ToLower(strings.TrimSpace(cp.Trigger)); explicit != "" {
			trigger = explicit
		} else if cp.Manual != nil {
			if *cp.Manual {
				trigger = "manual"
			} else {
				trigger = "auto"
			}
		} else if cp.IsAuto != nil {
			if *cp.IsAuto {
				trigger = "auto"
			} else {
				trigger = "manual"
			}
		}
	}

	for j := idx - 1; j >= 0; j-- {
		prev := steps[j]
		switch prev.Type {
		case "CORTEX_STEP_TYPE_EPHEMERAL_MESSAGE",
			"CORTEX_STEP_TYPE_SYSTEM_MESSAGE",
			"CORTEX_STEP_TYPE_CONVERSATION_HISTORY",
			"CORTEX_STEP_TYPE_TASK_BOUNDARY",
			"":
			continue
		case "CORTEX_STEP_TYPE_USER_INPUT":
			isCompactCmd, args := parseCompactSlashCommandUserInput(prev)
			if isCompactCmd {
				if trigger == "" {
					trigger = "manual"
				}
				instructions = args
			}
		}
		break
	}
	if trigger == "" {
		trigger = "auto"
	}
	return trigger, instructions
}

func parseCompactSlashCommandUserInput(step TrajectoryStep) (bool, string) {
	if step.UserInput == nil {
		return false, ""
	}
	for _, it := range step.UserInput.Items {
		if it.Item != nil && it.Item.SlashCommand != nil && it.Item.SlashCommand.Info != nil &&
			strings.EqualFold(strings.TrimSpace(it.Item.SlashCommand.Info.Name), "compact") {
			var argParts []string
			for _, other := range step.UserInput.Items {
				if txt := strings.TrimSpace(other.Text); txt != "" {
					argParts = append(argParts, txt)
				}
			}
			args := strings.TrimSpace(strings.Join(argParts, " "))
			if args == "" {
				if rest, ok := trimCompactCommandPrefix(step.UserInput.UserResponse); ok {
					args = rest
				}
			}
			return true, args
		}
	}
	if rest, ok := trimCompactCommandPrefix(extractUserInputText(step)); ok {
		return true, rest
	}
	return false, ""
}

func trimCompactCommandPrefix(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) < len("/compact") || !strings.EqualFold(trimmed[:len("/compact")], "/compact") {
		return "", false
	}
	rest := trimmed[len("/compact"):]
	if rest == "" {
		return "", true
	}
	switch rest[0] {
	case ' ', '\t', '\r', '\n':
		return strings.TrimSpace(rest), true
	default:
		return "", false
	}
}

func parseCheckpointTimestamp(raw string) (time.Time, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, false
	}
	if ts, err := time.Parse(time.RFC3339Nano, trimmed); err == nil {
		return ts, true
	}
	if ts, err := time.Parse(time.RFC3339, trimmed); err == nil {
		return ts, true
	}
	return time.Time{}, false
}

func stepStartMillis(step TrajectoryStep) int64 {
	start, ok := parseCheckpointTimestamp(step.Metadata.StartedAt)
	if !ok {
		start, ok = parseCheckpointTimestamp(step.Metadata.CreatedAt)
	}
	if !ok {
		return 0
	}
	return start.UnixMilli()
}

func checkpointStepDurationMs(step TrajectoryStep) int64 {
	end, okEnd := parseCheckpointTimestamp(step.Metadata.CompletedAt)
	if !okEnd {
		return 0
	}
	start, okStart := parseCheckpointTimestamp(step.Metadata.StartedAt)
	if !okStart {
		start, okStart = parseCheckpointTimestamp(step.Metadata.CreatedAt)
	}
	if !okStart || !end.After(start) {
		return 0
	}
	return end.Sub(start).Milliseconds()
}

func isErrorCheckpointStepStatus(status string) bool {
	switch strings.TrimSpace(status) {
	case "CORTEX_STEP_STATUS_ERROR", "CORTEX_STEP_STATUS_CANCELED":
		return true
	default:
		return false
	}
}

func extractCheckpointStepError(step TrajectoryStep) string {
	if step.Error != nil {
		if msg := firstNonEmpty(step.Error.UserErrorMessage, step.Error.ShortError, step.Error.FullError); msg != "" {
			return msg
		}
	}
	if step.ErrorMessage != nil {
		if msg := firstNonEmpty(step.ErrorMessage.Error.UserErrorMessage, step.ErrorMessage.Error.ShortError, step.ErrorMessage.Error.FullError); msg != "" {
			return msg
		}
	}
	return ""
}
