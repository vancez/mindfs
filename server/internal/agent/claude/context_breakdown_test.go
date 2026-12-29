package claude

import (
	"context"
	"testing"
	"time"

	types "mindfs/server/internal/agent/types"

	claudeagent "github.com/roasbeef/claude-agent-sdk-go"
)

func TestNormalizeClaudeContextUsageWithMessageBreakdownAndDetails(t *testing.T) {
	threshold := 753432.0
	resp := &claudeagent.SDKControlGetContextUsageResponse{
		TotalTokens:          119480,
		MaxTokens:            786432,
		RawMaxTokens:         786432,
		IsAutoCompactEnabled: true,
		AutoCompactThreshold: &threshold,
		Categories: []claudeagent.ContextUsageCategory{
			{Name: "System prompt", Tokens: 1764},
			{Name: "System tools", Tokens: 6432},
			{Name: "MCP server instructions", Tokens: 887},
			{Name: "MCP tools", Tokens: 936},
			{Name: "MCP tools (deferred)", Tokens: 3401, IsDeferred: true},
			{Name: "System tools (deferred)", Tokens: 5451, IsDeferred: true},
			{Name: "Memory files", Tokens: 424},
			{Name: "Skills", Tokens: 2410},
			{Name: "Messages", Tokens: 106627},
			{Name: "Autocompact buffer", Tokens: 33000},
			{Name: "Free space", Tokens: 633952},
		},
		MemoryFiles: []claudeagent.ContextUsageMemoryFile{
			{Path: `C:\Users\Vance\.claude\CLAUDE.md`, Type: "User", Tokens: 331},
			{Path: `C:\Users\Vance\.claude\projects\D--mindfs\memory\MEMORY.md`, Type: "AutoMem", Tokens: 93},
		},
		McpTools: []claudeagent.ContextUsageMcpTool{
			{Name: "mcp__audio-studio__edit_audio", ServerName: "audio-studio", Tokens: 936, IsLoaded: true},
			{Name: "mcp__audio-studio__cancel_song", ServerName: "audio-studio", Tokens: 78, IsLoaded: false},
		},
		Skills: &claudeagent.ContextUsageSkills{
			TotalSkills:    2,
			IncludedSkills: 2,
			Tokens:         2410,
			SkillFrontmatter: []claudeagent.ContextUsageSkillSource{
				{Name: "acemusic", Source: "userSettings", Tokens: 338},
				{Name: "dataviz", Source: "built-in", Tokens: 482},
			},
		},
		MessageBreakdown: &claudeagent.ContextUsageMessageBreakdown{
			UserMessageTokens:      1200,
			AssistantMessageTokens: 45000,
			ToolCallTokens:         5000,
			ToolResultTokens:       55000,
			AttachmentTokens:       427,
			ToolCallsByType: []claudeagent.ContextUsageToolCallType{
				{Name: "Read", CallTokens: 1200, ResultTokens: 40000},
				{Name: "Bash", CallTokens: 3800, ResultTokens: 15000},
			},
			AttachmentsByType: []claudeagent.ContextUsageAttachment{
				{Name: "image.png", Tokens: 427},
			},
		},
	}

	got := normalizeClaudeContextUsage(resp)
	if got == nil {
		t.Fatal("expected non-nil breakdown")
	}
	if got.TotalTokens != 119480 || got.ModelContextWindow != 786432 || got.AutoCompactThreshold != 753432 {
		t.Fatalf("unexpected header metrics: %+v", got)
	}
	byKey := map[string]types.ContextBreakdownCategory{}
	for _, cat := range got.Categories {
		byKey[cat.Key] = cat
	}
	if byKey["system_prompt"].Tokens != 1764 {
		t.Fatalf("system_prompt = %#v", byKey["system_prompt"])
	}
	if byKey["tools"].Tokens != 6432+887+936 {
		t.Fatalf("tools = %#v", byKey["tools"])
	}
	// Deferred MCP tool must not appear in loaded tools detail items.
	for _, item := range byKey["tools"].Items {
		if item.Name == "mcp__audio-studio__cancel_song" {
			t.Fatalf("deferred mcp tool leaked into tools items: %#v", byKey["tools"].Items)
		}
	}
	if byKey["injected"].Tokens != 424+427 {
		t.Fatalf("injected = %#v", byKey["injected"])
	}
	if byKey["skills"].Tokens != 2410 || len(byKey["skills"].Items) != 2 || byKey["skills"].Items[0].Name != "dataviz" {
		t.Fatalf("skills = %#v", byKey["skills"])
	}
	if byKey["user_messages"].Tokens != 1200 {
		t.Fatalf("user_messages = %#v", byKey["user_messages"])
	}
	if byKey["assistant_messages"].Tokens != 50000 {
		t.Fatalf("assistant_messages = %#v", byKey["assistant_messages"])
	}
	if byKey["tool_results"].Tokens != 55000 || len(byKey["tool_results"].Items) != 2 || byKey["tool_results"].Items[0].Name != "Read" {
		t.Fatalf("tool_results = %#v", byKey["tool_results"])
	}
}

func TestClaudeResultMessageCapturesContextBreakdownAsync(t *testing.T) {
	threshold := 180000.0
	updated := make(chan types.Event, 4)
	s := &session{
		sessionKey: "sess-claude-breakdown",
		sessionID:  "claude-1",
		context:    types.ContextWindow{TotalTokens: 12000, ModelContextWindow: 200000},
		getContextUsage: func(ctx context.Context) (*claudeagent.SDKControlGetContextUsageResponse, error) {
			return &claudeagent.SDKControlGetContextUsageResponse{
				TotalTokens:          12000,
				MaxTokens:            200000,
				RawMaxTokens:         200000,
				IsAutoCompactEnabled: true,
				AutoCompactThreshold: &threshold,
				Categories: []claudeagent.ContextUsageCategory{
					{Name: "System prompt", Tokens: 2000},
					{Name: "Messages", Tokens: 10000},
				},
				MessageBreakdown: &claudeagent.ContextUsageMessageBreakdown{
					UserMessageTokens:      1000,
					AssistantMessageTokens: 4000,
					ToolResultTokens:       5000,
				},
			}, nil
		},
		onUpdate: func(ev types.Event) {
			updated <- ev
		},
	}

	s.handleResultMessage(claudeagent.ResultMessage{
		Subtype: "success",
		Status:  "success",
		Usage:   &claudeagent.NonNullableUsage{InputTokens: 12000, OutputTokens: 100},
	}, nil)

	deadline := time.After(2 * time.Second)
	var gotContextUpdate *types.Event
	for gotContextUpdate == nil {
		select {
		case ev := <-updated:
			if ev.Type == types.EventTypeContextUpdate {
				evCopy := ev
				gotContextUpdate = &evCopy
			}
		case <-deadline:
			t.Fatal("timed out waiting for async silent context_update")
		}
	}
	if !gotContextUpdate.Silent {
		t.Fatal("expected Silent=true on post-turn context_update")
	}
	cu, ok := gotContextUpdate.Data.(types.ContextUpdate)
	if !ok || cu.ContextWindow.Breakdown == nil {
		t.Fatalf("unexpected context_update payload: %#v", gotContextUpdate.Data)
	}
	if cu.ContextWindow.Breakdown.AutoCompactThreshold != 180000 || len(cu.ContextWindow.Breakdown.Categories) != 4 {
		t.Fatalf("unexpected breakdown: %#v", cu.ContextWindow.Breakdown)
	}
	cw, _ := s.ContextWindow(context.Background())
	if cw.Breakdown == nil || cw.Breakdown.TotalTokens != 12000 {
		t.Fatalf("session.ContextWindow did not retain breakdown: %#v", cw)
	}
}
