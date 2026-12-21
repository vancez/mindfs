package session

import (
	"context"
	"testing"

	agenttypes "mindfs/server/internal/agent/types"
	rootfs "mindfs/server/internal/fs"
)

func TestCompactExchangeAuxKeepsThoughts(t *testing.T) {
	thought := ExchangeAux{Seq: 2, Line: 4, Thought: "weigh the options", ThoughtID: "thought-1"}
	got, ok := CompactExchangeAux(thought)
	if !ok {
		t.Fatal("thought-only aux was dropped")
	}
	if got.Thought != thought.Thought || got.ThoughtID != thought.ThoughtID || got.Line != thought.Line {
		t.Fatalf("thought aux changed: %+v", got)
	}

	if _, ok := CompactExchangeAux(ExchangeAux{Seq: 2}); ok {
		t.Fatal("empty aux should still be dropped")
	}

	toolCall := agenttypes.ToolCall{CallID: "call-1", Kind: agenttypes.ToolKindRead, Status: "complete"}
	got, ok = CompactExchangeAux(ExchangeAux{
		Seq:      2,
		Thought:  "thinking attached to a tool call",
		ToolCall: &toolCall,
	})
	if !ok || got.ToolCall == nil || got.ToolCall.CallID != "call-1" {
		t.Fatalf("tool call aux dropped: %+v", got)
	}
	if got.Thought != "" {
		t.Fatalf("tool call aux should not duplicate thinking: %+v", got)
	}
}

func TestLoadExchangeAuxReturnsPersistedThoughts(t *testing.T) {
	ctx := context.Background()
	manager := NewManager(rootfs.NewRootInfo("thoughts", "thoughts", t.TempDir()))
	key := "thought-session"
	thought := ExchangeAux{Seq: 2, Line: 3, Thought: "considering options", ThoughtID: "thought-1"}
	if err := manager.AddExchangeAux(ctx, key, thought); err != nil {
		t.Fatal(err)
	}

	aux, err := manager.GetExchangeAux(ctx, key, 0)
	if err != nil {
		t.Fatal(err)
	}
	items := aux[thought.Seq]
	if len(items) != 1 {
		t.Fatalf("expected one thought aux for seq %d, got %+v", thought.Seq, aux)
	}
	if items[0].Thought != thought.Thought || items[0].ThoughtID != thought.ThoughtID || items[0].Line != thought.Line {
		t.Fatalf("thought aux did not round-trip: %+v", items[0])
	}
}

func TestLoadExchangeAuxOnlyInlinesRecentUserShellOutputs(t *testing.T) {
	ctx := context.Background()
	manager := NewManager(rootfs.NewRootInfo("cmd", "cmd", t.TempDir()))
	key := "command-session"

	for i := 1; i <= 5; i++ {
		seq := i * 2
		callID := "cmd-" + string(rune('0'+i))
		output := "output-" + string(rune('0'+i))
		if err := manager.AddExchangeAux(ctx, key, ExchangeAux{
			Seq:  seq,
			Line: 0,
			ToolCall: &agenttypes.ToolCall{
				CallID:  callID,
				Title:   "echo " + output,
				Status:  "success",
				Kind:    agenttypes.ToolKindExecute,
				RawType: "commandExecution",
				Content: []agenttypes.ToolCallContentItem{{Type: "text", Text: output}},
				Meta: map[string]any{
					"source":  "userShell",
					"phase":   "final",
					"command": "echo " + output,
					"shell":   "/bin/bash",
				},
			},
		}); err != nil {
			t.Fatalf("add aux %d: %v", i, err)
		}
	}

	aux, err := manager.GetExchangeAux(ctx, key, 0)
	if err != nil {
		t.Fatalf("GetExchangeAux: %v", err)
	}

	// Older userShell entries strip inline content but remain fetchable on demand.
	for i := 1; i <= 2; i++ {
		seq := i * 2
		callID := "cmd-" + string(rune('0'+i))
		output := "output-" + string(rune('0'+i))
		if len(aux[seq]) != 1 || aux[seq][0].ToolCall == nil {
			t.Fatalf("seq %d missing toolcall: %+v", seq, aux[seq])
		}
		if len(aux[seq][0].ToolCall.Content) != 0 {
			t.Fatalf("older seq %d should strip inline content, got %+v", seq, aux[seq][0].ToolCall.Content)
		}
		if aux[seq][0].ToolCall.Meta["source"] != "userShell" {
			t.Fatalf("older seq %d lost userShell meta: %+v", seq, aux[seq][0].ToolCall.Meta)
		}
		full, err := manager.GetFullToolCall(ctx, key, callID)
		if err != nil {
			t.Fatalf("GetFullToolCall(%s): %v", callID, err)
		}
		if len(full.Content) != 1 || full.Content[0].Text != output {
			t.Fatalf("GetFullToolCall(%s) content = %+v, want %q", callID, full.Content, output)
		}
	}

	// The most recent maxInlineUserShellAuxCount (3) userShell entries keep inline content.
	for i := 3; i <= 5; i++ {
		seq := i * 2
		output := "output-" + string(rune('0'+i))
		if len(aux[seq]) != 1 || aux[seq][0].ToolCall == nil {
			t.Fatalf("seq %d missing toolcall: %+v", seq, aux[seq])
		}
		if len(aux[seq][0].ToolCall.Content) != 1 || aux[seq][0].ToolCall.Content[0].Text != output {
			t.Fatalf("recent seq %d content = %+v, want %q", seq, aux[seq][0].ToolCall.Content, output)
		}
	}
}
