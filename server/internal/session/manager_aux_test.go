package session

import (
	"context"
	"testing"

	agenttypes "mindfs/server/internal/agent/types"
	rootfs "mindfs/server/internal/fs"
)

func TestUpdateExchangeAuxToolCallRewritesPersistedAnswer(t *testing.T) {
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := NewManager(root)
	created, err := manager.Create(context.Background(), CreateInput{Type: TypeChat, Name: "Ask"})
	if err != nil {
		t.Fatal(err)
	}
	call := agenttypes.ToolCall{
		CallID: "call-ask",
		Title:  "Run ask_question",
		Status: "pending",
		Kind:   agenttypes.ToolKindAskUser,
		Meta: map[string]any{
			"questions": []agenttypes.AskUserQuestionItem{{Question: "Pick"}},
		},
	}
	if err := manager.AddExchangeAux(context.Background(), created.Key, ExchangeAux{Seq: 2, Line: 0, ToolCall: &call}); err != nil {
		t.Fatal(err)
	}

	answeredAt := "2026-12-01T00:00:00Z"
	err = manager.UpdateExchangeAuxToolCall(context.Background(), created.Key, "call-ask", func(toolCall *agenttypes.ToolCall) {
		toolCall.Status = "complete"
		toolCall.Meta["answers"] = map[string]string{"q_0": "A"}
		toolCall.Meta["answeredAt"] = answeredAt
	})
	if err != nil {
		t.Fatalf("update aux: %v", err)
	}

	full, err := manager.GetFullToolCall(context.Background(), created.Key, "call-ask")
	if err != nil {
		t.Fatalf("get full tool call: %v", err)
	}
	if full.Status != "complete" {
		t.Fatalf("status = %q, want complete", full.Status)
	}
	answers, ok := full.Meta["answers"].(map[string]any)
	if !ok || answers["q_0"] != "A" {
		t.Fatalf("answers = %#v, want persisted answer", full.Meta["answers"])
	}
	if full.Meta["answeredAt"] != answeredAt {
		t.Fatalf("answeredAt = %#v, want %q", full.Meta["answeredAt"], answeredAt)
	}
}

func TestUpdateExchangeAuxToolCallUpdatesPendingStateOnly(t *testing.T) {
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := NewManager(root)
	created, err := manager.Create(context.Background(), CreateInput{Type: TypeChat, Name: "Ask"})
	if err != nil {
		t.Fatal(err)
	}
	call := agenttypes.ToolCall{
		CallID: "call-pending",
		Status: "pending",
		Kind:   agenttypes.ToolKindAskUser,
		Meta:   map[string]any{"questions": []agenttypes.AskUserQuestionItem{{Question: "Pick"}}},
	}
	if err := manager.UpsertPendingExchangeAux(context.Background(), created.Key, ExchangeAux{ToolCall: &call}); err != nil {
		t.Fatal(err)
	}
	// The turn has not been flushed to disk yet; the pending map update is
	// enough and must not be reported as a missing aux record.
	if err := manager.UpdateExchangeAuxToolCall(context.Background(), created.Key, "call-pending", func(toolCall *agenttypes.ToolCall) {
		toolCall.Status = "complete"
	}); err != nil {
		t.Fatalf("update pending aux: %v", err)
	}
	full, err := manager.GetFullToolCall(context.Background(), created.Key, "call-pending")
	if err != nil {
		t.Fatalf("get full tool call: %v", err)
	}
	if full.Status != "complete" {
		t.Fatalf("status = %q, want complete", full.Status)
	}
}

func TestSearchToolCallsSearchesFullPersistedContent(t *testing.T) {
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := NewManager(root)
	created, err := manager.Create(context.Background(), CreateInput{Type: TypeChat, Name: "Search"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	oldText := "removed needle line"
	calls := []agenttypes.ToolCall{
		{
			CallID: "call-exec",
			Title:  "Run shell",
			Status: "complete",
			Kind:   agenttypes.ToolKindExecute,
			Meta:   map[string]any{"command": "echo remote-output"},
		},
		{
			CallID: "call-exec",
			Title:  "Run shell",
			Status: "complete",
			Kind:   agenttypes.ToolKindExecute,
			Meta:   map[string]any{"command": "echo remote-output"},
			Content: []agenttypes.ToolCallContentItem{{
				Type: "text",
				Text: "--edge-skip-compat-layer-relaunch",
			}},
		},
		{
			CallID: "call-read",
			Title:  "Inspect file",
			Status: "complete",
			Kind:   agenttypes.ToolKindRead,
			Locations: []agenttypes.ToolCallLocation{{
				Path: "src/compat_adapter.go",
			}},
		},
		{
			CallID: "call-diff",
			Title:  "Edit file",
			Status: "complete",
			Kind:   agenttypes.ToolKindEdit,
			Content: []agenttypes.ToolCallContentItem{{
				Type:    "diff",
				OldText: &oldText,
				NewText: "added line",
			}},
		},
		{
			CallID:  "call-other",
			Title:   "Unrelated",
			Status:  "complete",
			Kind:    agenttypes.ToolKindRead,
			Content: []agenttypes.ToolCallContentItem{{Type: "text", Text: "nothing here"}},
		},
	}
	for _, call := range calls {
		toolCall := call
		if err := manager.AddExchangeAux(ctx, created.Key, ExchangeAux{Seq: 2, Line: 0, ToolCall: &toolCall}); err != nil {
			t.Fatal(err)
		}
	}

	hits, err := manager.SearchToolCalls(ctx, created.Key, "  COMPAT ")
	if err != nil {
		t.Fatalf("search tool calls: %v", err)
	}
	if len(hits) != 2 {
		t.Fatalf("compat hits = %d, want 2: %#v", len(hits), hits)
	}
	if hits[0].CallID != "call-exec" || len(hits[0].Content) != 1 {
		t.Fatalf("merged execute snapshot = %#v, want content from later entry", hits[0])
	}
	if hits[1].CallID != "call-read" {
		t.Fatalf("second hit = %q, want call-read", hits[1].CallID)
	}

	needleHits, err := manager.SearchToolCalls(ctx, created.Key, "needle")
	if err != nil {
		t.Fatalf("search diff content: %v", err)
	}
	if len(needleHits) != 1 || needleHits[0].CallID != "call-diff" {
		t.Fatalf("needle hits = %#v, want call-diff", needleHits)
	}

	empty, err := manager.SearchToolCalls(ctx, created.Key, "   ")
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty query hits = %#v, err = %v", empty, err)
	}

	// Case-sensitive search distinguishes case in persisted content.
	caseMiss, err := manager.SearchToolCallsWithOptions(ctx, created.Key, "COMPAT", ToolCallSearchOptions{CaseSensitive: true})
	if err != nil || len(caseMiss) != 0 {
		t.Fatalf("case-sensitive COMPAT hits = %#v, err = %v, want 0", caseMiss, err)
	}
	caseHit, err := manager.SearchToolCallsWithOptions(ctx, created.Key, "compat", ToolCallSearchOptions{CaseSensitive: true})
	if err != nil || len(caseHit) != 2 {
		t.Fatalf("case-sensitive compat hits = %d, err = %v, want 2", len(caseHit), err)
	}

	// Whole-word search matches hyphen-bounded `compat` in `--edge-skip-compat-layer-relaunch`,
	// but rejects `compat_adapter` because `_` is a word character.
	wordHits, err := manager.SearchToolCallsWithOptions(ctx, created.Key, "compat", ToolCallSearchOptions{WholeWord: true})
	if err != nil || len(wordHits) != 1 || wordHits[0].CallID != "call-exec" {
		t.Fatalf("whole-word compat hits = %#v, err = %v, want only call-exec", wordHits, err)
	}

	// Regex search matches pattern across persisted tool output.
	regexHits, err := manager.SearchToolCallsWithOptions(ctx, created.Key, "skip-compat-\\w+", ToolCallSearchOptions{Regex: true})
	if err != nil || len(regexHits) != 1 || regexHits[0].CallID != "call-exec" {
		t.Fatalf("regex hits = %#v, err = %v, want only call-exec", regexHits, err)
	}

	// Invalid regex returns an error cleanly.
	if _, err := manager.SearchToolCallsWithOptions(ctx, created.Key, "[unclosed", ToolCallSearchOptions{Regex: true}); err == nil {
		t.Fatalf("expected error for invalid regex")
	}
}

func TestUpsertPendingExchangeAuxPreservesAskUserKindAgainstOther(t *testing.T) {
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := NewManager(root)
	created, err := manager.Create(context.Background(), CreateInput{Type: TypeChat, Name: "Ask"})
	if err != nil {
		t.Fatal(err)
	}
	askCall := agenttypes.ToolCall{
		CallID: "call-ask-1",
		Title:  "Ask User Question",
		Status: "in_progress",
		Kind:   agenttypes.ToolKindAskUser,
		Meta:   map[string]any{"questions": []agenttypes.AskUserQuestionItem{{Question: "Pick"}}},
	}
	if err := manager.UpsertPendingExchangeAux(context.Background(), created.Key, ExchangeAux{ToolCall: &askCall}); err != nil {
		t.Fatal(err)
	}
	downgraded := agenttypes.ToolCall{
		CallID: "call-ask-1",
		Title:  "ask_question",
		Status: "in_progress",
		Kind:   agenttypes.ToolKindOther,
	}
	if err := manager.UpsertPendingExchangeAux(context.Background(), created.Key, ExchangeAux{ToolCall: &downgraded}); err != nil {
		t.Fatal(err)
	}
	full, err := manager.GetFullToolCall(context.Background(), created.Key, "call-ask-1")
	if err != nil {
		t.Fatalf("get full tool call: %v", err)
	}
	if full.Kind != agenttypes.ToolKindAskUser {
		t.Fatalf("kind = %q, want %q", full.Kind, agenttypes.ToolKindAskUser)
	}
}
