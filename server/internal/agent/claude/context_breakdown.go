package claude

import (
	"context"
	"fmt"
	"math"
	"path/filepath"
	"sort"
	"strings"
	"time"

	types "mindfs/server/internal/agent/types"

	claudeagent "github.com/roasbeef/claude-agent-sdk-go"
)

const (
	claudeContextUsageTimeout   = 4 * time.Second
	maxClaudeBreakdownCatItems  = 20
)

func (s *session) invalidateContextBreakdown() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.contextBreakdownGen++
	s.mu.Unlock()
}

func (s *session) scheduleContextBreakdownRefresh() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.closed || (s.getContextUsage == nil && s.stream == nil) {
		s.mu.Unlock()
		return
	}
	s.contextBreakdownGen++
	gen := s.contextBreakdownGen
	fetcher := s.getContextUsage
	stream := s.stream
	s.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), claudeContextUsageTimeout)
		defer cancel()
		var (
			resp *claudeagent.SDKControlGetContextUsageResponse
			err  error
		)
		if fetcher != nil {
			resp, err = fetcher(ctx)
		} else if stream != nil {
			resp, err = stream.GetContextUsage(ctx)
		}
		if err != nil || resp == nil {
			return
		}
		breakdown := normalizeClaudeContextUsage(resp)
		if breakdown == nil {
			return
		}
		s.mu.Lock()
		if s.closed || s.contextBreakdownGen != gen {
			s.mu.Unlock()
			return
		}
		if s.context.TotalTokens <= 0 && breakdown.TotalTokens > 0 {
			s.context.TotalTokens = breakdown.TotalTokens
		}
		if s.context.ModelContextWindow <= 0 && breakdown.ModelContextWindow > 0 {
			s.context.ModelContextWindow = breakdown.ModelContextWindow
		}
		if breakdown.ModelContextWindow <= 0 && s.context.ModelContextWindow > 0 {
			breakdown.ModelContextWindow = s.context.ModelContextWindow
		}
		if breakdown.TotalTokens <= 0 && s.context.TotalTokens > 0 {
			breakdown.TotalTokens = s.context.TotalTokens
		}
		s.context.Breakdown = breakdown
		cw := s.context.Clone()
		s.mu.Unlock()

		s.emit(types.Event{
			Type:      types.EventTypeContextUpdate,
			SessionID: s.SessionID(),
			Silent:    true,
			Data:      types.ContextUpdate{ContextWindow: cw},
		})
	}()
}

func sortAndCapClaudeBreakdownItems(items []types.ContextBreakdownItem, limit int) []types.ContextBreakdownItem {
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

func normalizeClaudeContextUsage(resp *claudeagent.SDKControlGetContextUsageResponse) *types.ContextBreakdown {
	if resp == nil {
		return nil
	}

	type bucket struct {
		tokens int
		items  []types.ContextBreakdownItem
	}
	buckets := map[string]*bucket{}
	addTokens := func(key string, tokens int) {
		if tokens <= 0 {
			return
		}
		b := buckets[key]
		if b == nil {
			b = &bucket{}
			buckets[key] = b
		}
		b.tokens += tokens
	}
	addItems := func(key string, items ...types.ContextBreakdownItem) {
		if len(items) == 0 {
			return
		}
		b := buckets[key]
		if b == nil {
			b = &bucket{}
			buckets[key] = b
		}
		for _, item := range items {
			if item.Tokens > 0 {
				b.items = append(b.items, item)
			}
		}
	}

	var (
		systemToolsCatTokens     int
		mcpInstructionsCatTokens int
		messagesCatTokens        int
	)
	for _, cat := range resp.Categories {
		if cat.IsDeferred || cat.Tokens <= 0 {
			continue
		}
		lower := strings.ToLower(strings.TrimSpace(cat.Name))
		switch {
		case lower == "free space" || strings.Contains(lower, "autocompact"):
			continue
		case strings.Contains(lower, "deferred"):
			continue
		case lower == "system prompt":
			addTokens("system_prompt", cat.Tokens)
		case lower == "custom agents" || lower == "agents":
			addTokens("system_prompt", cat.Tokens)
		case lower == "system tools":
			systemToolsCatTokens += cat.Tokens
			addTokens("tools", cat.Tokens)
		case lower == "mcp tools":
			addTokens("tools", cat.Tokens)
		case strings.Contains(lower, "mcp") && strings.Contains(lower, "instruction"):
			mcpInstructionsCatTokens += cat.Tokens
			addTokens("tools", cat.Tokens)
		case lower == "memory files":
			addTokens("injected", cat.Tokens)
		case lower == "skills":
			addTokens("skills", cat.Tokens)
		case lower == "messages":
			messagesCatTokens += cat.Tokens
		default:
			addTokens("other", cat.Tokens)
			addItems("other", types.ContextBreakdownItem{
				Name:   strings.TrimSpace(cat.Name),
				Tokens: cat.Tokens,
			})
		}
	}

	// System prompt detail items.
	for _, sec := range resp.SystemPromptSections {
		if sec.Tokens > 0 {
			addItems("system_prompt", types.ContextBreakdownItem{
				Name:   strings.TrimSpace(sec.Name),
				Tokens: sec.Tokens,
			})
		}
	}
	for _, ag := range resp.Agents {
		if ag.Tokens > 0 {
			addItems("system_prompt", types.ContextBreakdownItem{
				Name:   firstNonEmpty(strings.TrimSpace(ag.AgentType), "Agent"),
				Detail: strings.TrimSpace(ag.Source),
				Tokens: ag.Tokens,
			})
		}
	}

	// Tool definition detail items.
	hasToolDetailItems := false
	for _, st := range resp.SystemTools {
		if st.Tokens > 0 {
			hasToolDetailItems = true
			addItems("tools", types.ContextBreakdownItem{
				Name:   strings.TrimSpace(st.Name),
				Tokens: st.Tokens,
			})
		}
	}
	if !hasToolDetailItems && systemToolsCatTokens > 0 {
		addItems("tools", types.ContextBreakdownItem{
			Name:   "System tools",
			Tokens: systemToolsCatTokens,
		})
	}
	for _, mt := range resp.McpTools {
		if mt.Tokens > 0 && mt.IsLoaded {
			addItems("tools", types.ContextBreakdownItem{
				Name:   strings.TrimSpace(mt.Name),
				Detail: strings.TrimSpace(mt.ServerName),
				Tokens: mt.Tokens,
			})
		}
	}
	if mcpInstructionsCatTokens > 0 {
		addItems("tools", types.ContextBreakdownItem{
			Name:   "MCP server instructions",
			Tokens: mcpInstructionsCatTokens,
		})
	}

	// Injected memory files.
	for _, mf := range resp.MemoryFiles {
		if mf.Tokens <= 0 {
			continue
		}
		rawPath := strings.TrimSpace(mf.Path)
		name := filepath.Base(rawPath)
		if name == "" || name == "." || name == string(filepath.Separator) {
			name = firstNonEmpty(strings.TrimSpace(mf.Type), "Memory")
		}
		detail := rawPath
		if typ := strings.TrimSpace(mf.Type); typ != "" {
			if detail != "" {
				detail = typ + " · " + detail
			} else {
				detail = typ
			}
		}
		addItems("injected", types.ContextBreakdownItem{
			Name:   name,
			Detail: detail,
			Tokens: mf.Tokens,
		})
	}

	// Skills detail items.
	if resp.Skills != nil {
		if buckets["skills"] == nil && resp.Skills.Tokens > 0 {
			addTokens("skills", resp.Skills.Tokens)
		}
		for _, sk := range resp.Skills.SkillFrontmatter {
			if sk.Tokens > 0 {
				addItems("skills", types.ContextBreakdownItem{
					Name:   strings.TrimSpace(sk.Name),
					Detail: strings.TrimSpace(sk.Source),
					Tokens: sk.Tokens,
				})
			}
		}
	}

	// Message breakdown (native split into user / assistant+toolCalls / toolResults / attachments).
	if mb := resp.MessageBreakdown; mb != nil {
		if mb.AttachmentTokens > 0 {
			addTokens("injected", mb.AttachmentTokens)
			if len(mb.AttachmentsByType) > 0 {
				for _, att := range mb.AttachmentsByType {
					if att.Tokens > 0 {
						addItems("injected", types.ContextBreakdownItem{
							Name:   strings.TrimSpace(att.Name),
							Tokens: att.Tokens,
						})
					}
				}
			} else {
				addItems("injected", types.ContextBreakdownItem{
					Name:   "Attachments",
					Tokens: mb.AttachmentTokens,
				})
			}
		}
		if mb.UserMessageTokens > 0 {
			addTokens("user_messages", mb.UserMessageTokens)
		}
		assistantTotal := max(0, mb.AssistantMessageTokens) + max(0, mb.ToolCallTokens)
		if assistantTotal > 0 {
			addTokens("assistant_messages", assistantTotal)
			var callSubItems []types.ContextBreakdownItem
			for _, tc := range mb.ToolCallsByType {
				if tc.CallTokens > 0 {
					callSubItems = append(callSubItems, types.ContextBreakdownItem{
						Name:   strings.TrimSpace(tc.Name),
						Tokens: tc.CallTokens,
					})
				}
			}
			if mb.AssistantMessageTokens > 0 && (mb.ToolCallTokens > 0 || len(callSubItems) > 0) {
				addItems("assistant_messages", types.ContextBreakdownItem{
					Name:   "Assistant replies",
					Tokens: mb.AssistantMessageTokens,
				})
			}
			if mb.ToolCallTokens > 0 {
				addItems("assistant_messages", types.ContextBreakdownItem{
					Name:   "Tool calls",
					Tokens: mb.ToolCallTokens,
					Items:  sortAndCapClaudeBreakdownItems(callSubItems, maxClaudeBreakdownCatItems),
				})
			}
		}
		if mb.ToolResultTokens > 0 {
			addTokens("tool_results", mb.ToolResultTokens)
			for _, tc := range mb.ToolCallsByType {
				if tc.ResultTokens > 0 {
					addItems("tool_results", types.ContextBreakdownItem{
						Name:   strings.TrimSpace(tc.Name),
						Tokens: tc.ResultTokens,
					})
				}
			}
		}
		if mb.RedirectedContextTokens > 0 {
			addTokens("other", mb.RedirectedContextTokens)
			addItems("other", types.ContextBreakdownItem{
				Name:   "Redirected context",
				Tokens: mb.RedirectedContextTokens,
			})
		}
		if mb.UnattributedTokens > 0 {
			addTokens("other", mb.UnattributedTokens)
			addItems("other", types.ContextBreakdownItem{
				Name:   "Unattributed",
				Tokens: mb.UnattributedTokens,
			})
		}
	} else if messagesCatTokens > 0 {
		addTokens("messages", messagesCatTokens)
	}

	categoryOrder := []string{
		"system_prompt",
		"tools",
		"injected",
		"skills",
		"user_messages",
		"assistant_messages",
		"tool_results",
		"messages",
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
			Items:  sortAndCapClaudeBreakdownItems(b.items, maxClaudeBreakdownCatItems),
		})
	}
	if len(categories) == 0 {
		return nil
	}

	totalTokens := resp.TotalTokens
	if totalTokens <= 0 {
		totalTokens = sumCategories
	}
	modelWindow := resp.RawMaxTokens
	if modelWindow <= 0 {
		modelWindow = resp.MaxTokens
	}
	autoCompactThreshold := 0
	if resp.IsAutoCompactEnabled && resp.AutoCompactThreshold != nil && *resp.AutoCompactThreshold > 0 {
		autoCompactThreshold = int(math.Round(*resp.AutoCompactThreshold))
	}

	return &types.ContextBreakdown{
		TotalTokens:          totalTokens,
		ModelContextWindow:   modelWindow,
		AutoCompactThreshold: autoCompactThreshold,
		Categories:           categories,
	}
}
