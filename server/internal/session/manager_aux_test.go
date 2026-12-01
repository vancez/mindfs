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
