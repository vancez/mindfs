package kanban

import (
	"context"
	"strings"
)

// attachSessionUsage fills TaskDetail.SessionUsage from the task's execution
// sessions. Lookup is best-effort: unavailable usage is simply omitted.
func (s *Service) attachSessionUsage(ctx context.Context, detail *TaskDetail) {
	if s == nil || detail == nil {
		return
	}
	provider, ok := s.Runner.(SessionContextWindowProvider)
	if !ok {
		return
	}
	keys := taskSessionKeys(detail)
	if len(keys) == 0 {
		return
	}
	usage := make([]TaskSessionUsage, 0, len(keys))
	for _, key := range keys {
		contextWindow, err := provider.SessionContextWindow(ctx, detail.Task.RootID, key)
		if err != nil || contextWindow.TotalTokens <= 0 {
			continue
		}
		usage = append(usage, TaskSessionUsage{SessionKey: key, ContextWindow: contextWindow})
	}
	if len(usage) > 0 {
		detail.SessionUsage = usage
	}
}

func taskSessionKeys(detail *TaskDetail) []string {
	seen := make(map[string]bool, len(detail.StageRuns)+1)
	keys := make([]string, 0, len(detail.StageRuns)+1)
	add := func(key string) {
		key = strings.TrimSpace(key)
		if key == "" || seen[key] {
			return
		}
		seen[key] = true
		keys = append(keys, key)
	}
	add(detail.Task.MainSessionKey)
	for _, run := range detail.StageRuns {
		add(run.SessionKey)
	}
	return keys
}
