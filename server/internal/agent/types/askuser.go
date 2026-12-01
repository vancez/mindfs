package types

import (
	"encoding/json"
	"errors"
	"strings"
)

// ErrAskUserUnsupported reports that a runtime cannot resolve a pending
// ask-user tool call in place. Callers should deliver the answers through the
// runtime's normal message channel instead.
var ErrAskUserUnsupported = errors.New("agent runtime cannot deliver ask-user answers")

// NormalizeAskUserQuestions converts the loosely shaped payloads agents use
// for ask-user tool calls into typed questions. It accepts a raw tool input
// (object with a questions array), a JSON string, possibly wrapped in a fenced
// code block, a decoded questions array, or typed items kept in memory.
func NormalizeAskUserQuestions(raw any) []AskUserQuestionItem {
	switch value := decodeAskValue(raw).(type) {
	case []AskUserQuestionItem:
		return normalizeTypedAskQuestions(value)
	case []any:
		return normalizeAskQuestionList(value)
	case map[string]any:
		if items, ok := value["questions"]; ok {
			return NormalizeAskUserQuestions(items)
		}
		if metadata, ok := value["metadata"].(map[string]any); ok {
			if items, ok := metadata["questions"]; ok {
				return NormalizeAskUserQuestions(items)
			}
		}
	}
	return nil
}

// AskUserQuestionsFromMeta recovers ask-user questions from a persisted tool
// call meta map. It accepts both the structured questions entry and the raw
// formatted input recorded by earlier builds.
func AskUserQuestionsFromMeta(meta map[string]any) []AskUserQuestionItem {
	if len(meta) == 0 {
		return nil
	}
	if questions := NormalizeAskUserQuestions(meta["questions"]); len(questions) > 0 {
		return questions
	}
	return NormalizeAskUserQuestions(meta["input"])
}

func decodeAskValue(raw any) any {
	switch value := raw.(type) {
	case nil:
		return nil
	case []byte:
		var decoded any
		if err := json.Unmarshal(value, &decoded); err == nil {
			return decoded
		}
	case json.RawMessage:
		var decoded any
		if err := json.Unmarshal(value, &decoded); err == nil {
			return decoded
		}
	case string:
		text := stripAskJSONFence(value)
		if text == "" {
			return nil
		}
		var decoded any
		if err := json.Unmarshal([]byte(text), &decoded); err == nil {
			return decoded
		}
	}
	return raw
}

func stripAskJSONFence(text string) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return ""
	}
	if nl := strings.IndexByte(trimmed, '\n'); nl >= 0 {
		first := strings.TrimSpace(trimmed[:nl])
		if strings.HasPrefix(first, "```") || strings.HasPrefix(first, "~~~") {
			trimmed = trimmed[nl+1:]
		}
	}
	trimmed = strings.TrimSpace(trimmed)
	if idx := strings.LastIndexByte(trimmed, '\n'); idx >= 0 {
		last := strings.TrimSpace(trimmed[idx+1:])
		if strings.HasPrefix(last, "```") || strings.HasPrefix(last, "~~~") {
			trimmed = strings.TrimSpace(trimmed[:idx])
		}
	}
	return trimmed
}

func normalizeAskQuestionList(list []any) []AskUserQuestionItem {
	items := make([]AskUserQuestionItem, 0, len(list))
	for _, entry := range list {
		item, ok := askQuestionItem(entry)
		if ok {
			items = append(items, item)
		}
	}
	if len(items) == 0 {
		return nil
	}
	return items
}

func askQuestionItem(raw any) (AskUserQuestionItem, bool) {
	data, ok := raw.(map[string]any)
	if !ok {
		return AskUserQuestionItem{}, false
	}
	item := AskUserQuestionItem{
		Question:    askStringField(data, "question"),
		Header:      firstAskString(askStringField(data, "header"), askStringField(data, "title")),
		Options:     askQuestionOptions(data["options"]),
		MultiSelect: askBoolField(data, "multiSelect") || askBoolField(data, "multi_select") || askBoolField(data, "is_multi_select"),
	}
	if item.Question == "" && item.Header == "" {
		return AskUserQuestionItem{}, false
	}
	return item, true
}

func askQuestionOptions(raw any) []AskUserQuestionOption {
	switch list := raw.(type) {
	case []AskUserQuestionOption:
		return normalizeAskOptions(list)
	case []string:
		options := make([]AskUserQuestionOption, 0, len(list))
		for _, label := range list {
			options = append(options, AskUserQuestionOption{Label: label})
		}
		return normalizeAskOptions(options)
	case []any:
		options := make([]AskUserQuestionOption, 0, len(list))
		for _, entry := range list {
			switch value := entry.(type) {
			case string:
				options = append(options, AskUserQuestionOption{Label: value})
			case map[string]any:
				label := firstAskString(
					askStringField(value, "label"),
					askStringField(value, "value"),
					askStringField(value, "name"),
					askStringField(value, "title"),
				)
				options = append(options, AskUserQuestionOption{
					Label:       label,
					Description: askStringField(value, "description"),
				})
			}
		}
		return normalizeAskOptions(options)
	default:
		return nil
	}
}

func normalizeTypedAskQuestions(items []AskUserQuestionItem) []AskUserQuestionItem {
	out := make([]AskUserQuestionItem, 0, len(items))
	for _, item := range items {
		item.Question = strings.TrimSpace(item.Question)
		item.Header = strings.TrimSpace(item.Header)
		item.Options = normalizeAskOptions(item.Options)
		if item.Question == "" && item.Header == "" {
			continue
		}
		out = append(out, item)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func normalizeAskOptions(options []AskUserQuestionOption) []AskUserQuestionOption {
	out := make([]AskUserQuestionOption, 0, len(options))
	seen := make(map[string]struct{}, len(options))
	for _, option := range options {
		label := strings.TrimSpace(option.Label)
		if label == "" {
			continue
		}
		if _, ok := seen[label]; ok {
			continue
		}
		seen[label] = struct{}{}
		out = append(out, AskUserQuestionOption{Label: label, Description: strings.TrimSpace(option.Description)})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func askStringField(data map[string]any, key string) string {
	raw, ok := data[key]
	if !ok {
		return ""
	}
	text, ok := raw.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(text)
}

func askBoolField(data map[string]any, key string) bool {
	value, ok := data[key].(bool)
	return ok && value
}

func firstAskString(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
