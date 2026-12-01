package usecase

import (
	"strings"
	"testing"

	agenttypes "mindfs/server/internal/agent/types"
)

func TestBuildAskUserAnswerMessage(t *testing.T) {
	questions := []agenttypes.AskUserQuestionItem{
		{Question: "Which rule set?"},
		{Question: "Which stack?"},
	}
	message := buildAskUserAnswerMessage(questions, map[string]string{
		"q_0": "Three cards",
		"q_1": "TypeScript",
	})
	for _, want := range []string{
		"回答你刚才的提问",
		"1. Which rule set?",
		"答：Three cards",
		"2. Which stack?",
		"答：TypeScript",
	} {
		if !strings.Contains(message, want) {
			t.Fatalf("message = %q, missing %q", message, want)
		}
	}
}

func TestBuildAskUserAnswerMessageFallbacks(t *testing.T) {
	// Question text is accepted as an answer key.
	message := buildAskUserAnswerMessage(
		[]agenttypes.AskUserQuestionItem{{Question: "Pick one"}},
		map[string]string{"Pick one": "A"},
	)
	if !strings.Contains(message, "答：A") {
		t.Fatalf("message = %q, want question-text key matched", message)
	}

	// Without recovered questions the raw keys still reach the agent.
	raw := buildAskUserAnswerMessage(nil, map[string]string{"q_0": "B"})
	if !strings.Contains(raw, "q_0：B") {
		t.Fatalf("raw message = %q, want raw answer key", raw)
	}
}
