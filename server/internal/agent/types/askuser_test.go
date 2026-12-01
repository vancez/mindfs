package types

import (
	"encoding/json"
	"testing"
)

func TestNormalizeAskUserQuestionsACPShape(t *testing.T) {
	raw := map[string]any{
		"questions": []any{
			map[string]any{
				"question":        "Pick a rule set",
				"is_multi_select": false,
				"options":         []any{"Three cards", "Four players"},
			},
			map[string]any{
				"question":    "Pick stacks",
				"multiSelect": true,
				"options": []any{
					map[string]any{"label": "TS", "description": "TypeScript"},
				},
			},
		},
	}
	questions := NormalizeAskUserQuestions(raw)
	if len(questions) != 2 {
		t.Fatalf("questions = %#v, want 2", questions)
	}
	if questions[0].Question != "Pick a rule set" || questions[0].MultiSelect {
		t.Fatalf("questions[0] = %#v", questions[0])
	}
	if len(questions[0].Options) != 2 || questions[0].Options[0].Label != "Three cards" {
		t.Fatalf("questions[0].Options = %#v, want string options normalized", questions[0].Options)
	}
	if !questions[1].MultiSelect {
		t.Fatalf("questions[1].MultiSelect = false, want true")
	}
	if len(questions[1].Options) != 1 || questions[1].Options[0].Description != "TypeScript" {
		t.Fatalf("questions[1].Options = %#v, want object option", questions[1].Options)
	}
}

func TestNormalizeAskUserQuestionsFencedJSON(t *testing.T) {
	input := "~~~json\n{\"questions\":[{\"question\":\"Continue?\",\"options\":[\"Yes\",\"No\"]}]}\n~~~"
	questions := NormalizeAskUserQuestions(input)
	if len(questions) != 1 || questions[0].Question != "Continue?" {
		t.Fatalf("questions = %#v, want fenced JSON parsed", questions)
	}
	if len(questions[0].Options) != 2 || questions[0].Options[1].Label != "No" {
		t.Fatalf("options = %#v", questions[0].Options)
	}
}

func TestNormalizeAskUserQuestionsJSONDecodedMeta(t *testing.T) {
	// Aux files round-trip meta through JSON, so questions arrive as nested
	// maps instead of typed items.
	payload, err := json.Marshal(map[string]any{
		"questions": []map[string]any{{
			"question":        "Pick",
			"is_multi_select": true,
			"options":         []string{"A", "B"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var meta map[string]any
	if err := json.Unmarshal(payload, &meta); err != nil {
		t.Fatal(err)
	}
	questions := AskUserQuestionsFromMeta(meta)
	if len(questions) != 1 || !questions[0].MultiSelect {
		t.Fatalf("questions = %#v, want decoded multi-select question", questions)
	}
	if len(questions[0].Options) != 2 || questions[0].Options[0].Label != "A" {
		t.Fatalf("options = %#v", questions[0].Options)
	}
}

func TestAskUserQuestionsFromMetaFallsBackToInput(t *testing.T) {
	typed := []AskUserQuestionItem{{Question: "Typed?"}}
	if questions := AskUserQuestionsFromMeta(map[string]any{"questions": typed}); len(questions) != 1 {
		t.Fatalf("typed questions = %#v", questions)
	}
	fenced := "~~~json\n{\"questions\":[{\"question\":\"Fenced?\"}]}\n~~~"
	questions := AskUserQuestionsFromMeta(map[string]any{"input": fenced})
	if len(questions) != 1 || questions[0].Question != "Fenced?" {
		t.Fatalf("input fallback = %#v", questions)
	}
}
