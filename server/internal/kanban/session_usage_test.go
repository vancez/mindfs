package kanban

import (
	"context"
	"errors"
	"testing"

	agenttypes "mindfs/server/internal/agent/types"
)

type sessionUsageRunner struct {
	groupTestRunner
	usage map[string]agenttypes.ContextWindow
	errs  map[string]error
}

func (r *sessionUsageRunner) SessionContextWindow(_ context.Context, _, key string) (agenttypes.ContextWindow, error) {
	if err := r.errs[key]; err != nil {
		return agenttypes.ContextWindow{}, err
	}
	return r.usage[key], nil
}

func setTaskSessions(t *testing.T, store *TaskStore, taskID, mainKey, runKey string) {
	t.Helper()
	ctx := context.Background()
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	task.MainSessionKey = mainKey
	if err := store.UpdateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	runs, err := store.ListStageRuns(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	run := runs[0]
	run.SessionKey = runKey
	if err := store.UpdateStageRunExecution(ctx, run); err != nil {
		t.Fatal(err)
	}
}

func findDetail(details []TaskDetail, taskID string) *TaskDetail {
	for i := range details {
		if details[i].Task.ID == taskID {
			return &details[i]
		}
	}
	return nil
}

func TestTaskDetailIncludesSessionContextUsage(t *testing.T) {
	ctx := context.Background()
	s, store, p := orchestrationFixture(t)
	withUsage := child(t, s, p, "with usage")
	duplicate := child(t, s, p, "deduped session")
	withoutUsage := child(t, s, p, "without usage")
	setTaskSessions(t, store, withUsage.Task.ID, "main-session", "stage-session")
	setTaskSessions(t, store, duplicate.Task.ID, "shared-session", "shared-session")
	setTaskSessions(t, store, withoutUsage.Task.ID, "missing-session", "zero-session")

	s.Runner = &sessionUsageRunner{
		usage: map[string]agenttypes.ContextWindow{
			"main-session":   {TotalTokens: 120_000, ModelContextWindow: 200_000},
			"stage-session":  {TotalTokens: 8_000, ModelContextWindow: 200_000},
			"shared-session": {TotalTokens: 50_000, ModelContextWindow: 100_000},
		},
		errs: map[string]error{"missing-session": errors.New("session missing")},
	}

	detail, err := s.GetTask(ctx, p.Task.RootID, withUsage.Task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.SessionUsage) != 2 {
		t.Fatalf("session usage = %#v, want main and stage sessions", detail.SessionUsage)
	}
	if detail.SessionUsage[0].SessionKey != "main-session" || detail.SessionUsage[0].ContextWindow.TotalTokens != 120_000 || detail.SessionUsage[0].ContextWindow.ModelContextWindow != 200_000 {
		t.Fatalf("first session usage = %#v", detail.SessionUsage[0])
	}
	if detail.SessionUsage[1].SessionKey != "stage-session" || detail.SessionUsage[1].ContextWindow.TotalTokens != 8_000 {
		t.Fatalf("second session usage = %#v", detail.SessionUsage[1])
	}

	deduped, err := s.GetTask(ctx, p.Task.RootID, duplicate.Task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(deduped.SessionUsage) != 1 || deduped.SessionUsage[0].SessionKey != "shared-session" {
		t.Fatalf("deduped session usage = %#v, want one shared session", deduped.SessionUsage)
	}

	unknown, err := s.GetTask(ctx, p.Task.RootID, withoutUsage.Task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(unknown.SessionUsage) != 0 {
		t.Fatalf("unknown session usage = %#v, want empty", unknown.SessionUsage)
	}

	graph, err := s.GroupGraph(ctx, p.Task.RootID, p.Task.GroupID)
	if err != nil {
		t.Fatal(err)
	}
	graphDetail := findDetail(graph.Tasks, withUsage.Task.ID)
	if graphDetail == nil || len(graphDetail.SessionUsage) != 2 || graphDetail.SessionUsage[0].SessionKey != "main-session" {
		t.Fatalf("group graph session usage = %#v", graphDetail)
	}
	if graphUnknown := findDetail(graph.Tasks, withoutUsage.Task.ID); graphUnknown == nil || len(graphUnknown.SessionUsage) != 0 {
		t.Fatalf("group graph unknown session usage = %#v", graphUnknown)
	}

	items, err := s.ListTaskDetails(ctx, p.Task.RootID, ListTasksOptions{})
	if err != nil {
		t.Fatal(err)
	}
	listDetail := findDetail(items, duplicate.Task.ID)
	if listDetail == nil || len(listDetail.SessionUsage) != 0 {
		t.Fatalf("task list should not load session usage = %#v", listDetail)
	}

	s.Runner = &fakeRunner{}
	plain, err := s.GetTask(ctx, p.Task.RootID, withUsage.Task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(plain.SessionUsage) != 0 {
		t.Fatalf("runner without provider returned session usage: %#v", plain.SessionUsage)
	}
}
