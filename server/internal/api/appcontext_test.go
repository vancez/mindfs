package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/session"
)

func TestNextSessionWorktreeNameUsesDateAndNextSequence(t *testing.T) {
	now := time.Date(2026, time.July, 30, 15, 30, 0, 0, time.Local)
	got := nextSessionWorktreeName(now, []string{
		"task-12",
		"session-0729-09",
		"session-0730-01",
		"session-0730-03",
		"session-0730-invalid",
	})
	if got != "session-0730-04" {
		t.Fatalf("nextSessionWorktreeName() = %q, want %q", got, "session-0730-04")
	}
}

func TestNextSessionWorktreeNameStartsAtOne(t *testing.T) {
	now := time.Date(2026, time.July, 30, 15, 30, 0, 0, time.Local)
	if got := nextSessionWorktreeName(now, nil); got != "session-0730-01" {
		t.Fatalf("nextSessionWorktreeName() = %q, want %q", got, "session-0730-01")
	}
}

func TestBroadcastSubSessionDoneSkipsNotification(t *testing.T) {
	original := sendSessionDoneNotification
	t.Cleanup(func() { sendSessionDoneNotification = original })

	notified := make(map[string]int)
	sendSessionDoneNotification = func(_ *AppContext, _, sessionKey, _ string, _ PendingSessionSnapshot) {
		notified[sessionKey]++
	}

	app := &AppContext{}
	hub := app.GetSessionStreamHub()

	hub.SetPendingReply("root", "child-1", "Bash")
	app.BroadcastSubSessionDone("root", "child-1")
	if notified["child-1"] != 0 {
		t.Fatalf("sub-session completion notified %d times, want 0", notified["child-1"])
	}
	if snapshot := hub.PendingSessionSnapshot("child-1"); snapshot.SessionTitle != "" {
		t.Fatalf("sub-session pending state was not cleared: %#v", snapshot)
	}

	hub.SetPendingReply("root", "parent-1", "Parent")
	app.BroadcastSessionDone("root", "parent-1", "req-1")
	if notified["parent-1"] != 1 {
		t.Fatalf("parent completion notified %d times, want 1", notified["parent-1"])
	}

	// When background tasks (including running subagents) are still active,
	// intermediate turn completion must not fire a done notification.
	hub.SetSessionBackgroundTasks("root", "parent-bg", []agenttypes.BackgroundTask{
		{TaskID: "subagent:c1", TaskType: "subagent", Description: "Worker"},
	})
	hub.SetPendingReply("root", "parent-bg", "Parent BG")
	app.BroadcastSessionDone("root", "parent-bg", "req-2")
	if notified["parent-bg"] != 0 {
		t.Fatalf("parent with active background tasks notified %d times, want 0", notified["parent-bg"])
	}
	// Once background tasks clear, the final turn completion notifies once.
	hub.SetSessionBackgroundTasks("root", "parent-bg", nil)
	hub.SetPendingReply("root", "parent-bg", "Parent BG")
	app.BroadcastSessionDone("root", "parent-bg", "req-3")
	if notified["parent-bg"] != 1 {
		t.Fatalf("parent after background tasks cleared notified %d times, want 1", notified["parent-bg"])
	}
}

func TestListRootsRemovesDeletedManagedDirWithoutRecreatingIt(t *testing.T) {
	parent := t.TempDir()
	registry := fs.NewRegistry(filepath.Join(parent, "registry.json"))
	projectPath := filepath.Join(parent, "project")
	if err := os.Mkdir(projectPath, 0o755); err != nil {
		t.Fatalf("Mkdir project returned error: %v", err)
	}
	if _, err := registry.Upsert(projectPath); err != nil {
		t.Fatalf("Upsert returned error: %v", err)
	}
	if err := os.RemoveAll(projectPath); err != nil {
		t.Fatalf("RemoveAll project returned error: %v", err)
	}

	app := &AppContext{Dirs: registry}
	if roots := app.ListRoots(); len(roots) != 0 {
		t.Fatalf("ListRoots returned %d roots, want 0", len(roots))
	}
	if roots := registry.List(); len(roots) != 0 {
		t.Fatalf("registry still has %d roots, want 0", len(roots))
	}
	if _, err := os.Stat(projectPath); !os.IsNotExist(err) {
		t.Fatalf("deleted project was recreated or stat failed unexpectedly: %v", err)
	}
}

func TestGetRootContextRemovesDeletedManagedDirWithoutRecreatingIt(t *testing.T) {
	parent := t.TempDir()
	registry := fs.NewRegistry(filepath.Join(parent, "registry.json"))
	projectPath := filepath.Join(parent, "project")
	if err := os.Mkdir(projectPath, 0o755); err != nil {
		t.Fatalf("Mkdir project returned error: %v", err)
	}
	dir, err := registry.Upsert(projectPath)
	if err != nil {
		t.Fatalf("Upsert returned error: %v", err)
	}
	if err := os.RemoveAll(projectPath); err != nil {
		t.Fatalf("RemoveAll project returned error: %v", err)
	}

	app := &AppContext{Dirs: registry}
	if _, err := app.GetSessionManager(dir.ID); err == nil {
		t.Fatal("GetSessionManager returned nil error for deleted root")
	}
	if roots := registry.List(); len(roots) != 0 {
		t.Fatalf("registry still has %d roots, want 0", len(roots))
	}
	if _, err := os.Stat(projectPath); !os.IsNotExist(err) {
		t.Fatalf("deleted project was recreated or stat failed unexpectedly: %v", err)
	}
}

func TestValidateTaskAgentStage(t *testing.T) {
	statuses := []agent.Status{
		{
			Name:      "antigravity",
			Available: true,
			Models: []agenttypes.ModelInfo{
				{ID: "gemini-4-neon", Name: "Gemini Neon", SupportEffort: true, Efforts: []string{"low", "medium", "high", "xhigh"}},
				{ID: "plain-model", Name: "Plain", SupportEffort: false},
			},
			Modes: []agenttypes.ModeInfo{
				{ID: "default", Name: "Default"},
				{ID: "accept-edits", Name: "Accept edits"},
			},
			Efforts: []string{"low", "medium", "high", "xhigh"},
		},
		{
			Name:      "unprobed",
			Available: false,
		},
	}

	if err := validateTaskAgentStage(kanban.StageTemplate{Agent: "antigravity", Model: "gemini-4-neon", Mode: "accept-edits", Effort: "xhigh"}, statuses); err != nil {
		t.Fatalf("valid stage rejected: %v", err)
	}
	if err := validateTaskAgentStage(kanban.StageTemplate{Agent: "antigravity", Effort: "medium"}, statuses); err != nil {
		t.Fatalf("valid default-model effort rejected: %v", err)
	}
	if err := validateTaskAgentStage(kanban.StageTemplate{Agent: "unprobed", Model: "custom", Mode: "plan", Effort: "high"}, statuses); err != nil {
		t.Fatalf("unprobed agent stage rejected: %v", err)
	}
	for _, tc := range []struct {
		name  string
		stage kanban.StageTemplate
		want  string
	}{
		{name: "unknown agent", stage: kanban.StageTemplate{Agent: "missing"}, want: "unknown agent"},
		{name: "invalid model", stage: kanban.StageTemplate{Agent: "antigravity", Model: "bad-model"}, want: "model"},
		{name: "invalid mode", stage: kanban.StageTemplate{Agent: "antigravity", Mode: "bad-mode"}, want: "mode"},
		{name: "invalid effort", stage: kanban.StageTemplate{Agent: "antigravity", Model: "gemini-4-neon", Effort: "ultra"}, want: "effort"},
		{name: "effort unsupported by model", stage: kanban.StageTemplate{Agent: "antigravity", Model: "plain-model", Effort: "high"}, want: "not supported by model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateTaskAgentStage(tc.stage, statuses)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestEnsureAgentSessionRecordsTaskWorktree(t *testing.T) {
	parent := t.TempDir()
	registry := fs.NewRegistry(filepath.Join(parent, "registry.json"))
	projectPath := filepath.Join(parent, "project")
	worktreePath := filepath.Join(projectPath, ".worktree", "task-7")
	if err := os.MkdirAll(worktreePath, 0o755); err != nil {
		t.Fatalf("MkdirAll worktreePath: %v", err)
	}
	dir, err := registry.Upsert(projectPath)
	if err != nil {
		t.Fatalf("Upsert project: %v", err)
	}

	app := &AppContext{Dirs: registry}
	key, err := app.EnsureAgentSession(context.Background(), kanban.AgentStageExecution{
		RootID:          dir.ID,
		RuntimeRootPath: worktreePath,
		Task: kanban.Task{
			ID:               "task-7",
			TaskNumber:       7,
			TaskTemplateName: "Feature",
			WorktreeBranch:   "feat/task-7",
		},
		Stage: kanban.StageTemplate{
			Agent: "codex",
		},
	})
	if err != nil {
		t.Fatalf("EnsureAgentSession: %v", err)
	}
	manager, err := app.GetSessionManager(dir.ID)
	if err != nil {
		t.Fatalf("GetSessionManager: %v", err)
	}
	sess, err := manager.Get(context.Background(), key, 0)
	if err != nil {
		t.Fatalf("manager.Get: %v", err)
	}
	if sess.RelatedWorktree == nil {
		t.Fatal("RelatedWorktree is nil, want recorded task worktree")
	}
	if sess.RelatedWorktree.Path != filepath.Clean(worktreePath) {
		t.Fatalf("RelatedWorktree.Path = %q, want %q", sess.RelatedWorktree.Path, filepath.Clean(worktreePath))
	}
	if sess.RelatedWorktree.Branch != "feat/task-7" {
		t.Fatalf("RelatedWorktree.Branch = %q, want %q", sess.RelatedWorktree.Branch, "feat/task-7")
	}
}

func TestRemoveRootReleasesDBsAndBlocksStaleManagerReopen(t *testing.T) {
	parent := t.TempDir()
	registry := fs.NewRegistry(filepath.Join(parent, "registry.json"))
	projectPath := filepath.Join(parent, "project")
	if err := os.Mkdir(projectPath, 0o755); err != nil {
		t.Fatalf("Mkdir project: %v", err)
	}
	dir, err := registry.Upsert(projectPath)
	if err != nil {
		t.Fatalf("Upsert project: %v", err)
	}

	app := &AppContext{Dirs: registry}
	app.Kanban = kanban.NewService(kanban.NewTemplateStoreAt(t.TempDir()), app)
	t.Cleanup(func() { app.Kanban.Close() })

	ctx := context.Background()
	manager, err := app.GetSessionManager(dir.ID)
	if err != nil {
		t.Fatalf("GetSessionManager: %v", err)
	}
	if _, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "Hello"}); err != nil {
		t.Fatalf("manager.Create: %v", err)
	}
	if _, err := app.Kanban.ListTasks(ctx, dir.ID, kanban.ListTasksOptions{}); err != nil {
		t.Fatalf("Kanban.ListTasks: %v", err)
	}

	if _, err := app.RemoveRoot(projectPath); err != nil {
		t.Fatalf("RemoveRoot: %v", err)
	}

	// Previously fetched session manager must refuse to re-open session-list.db.
	if _, err := manager.Count(ctx, session.ListOptions{}); !errors.Is(err, session.ErrManagerClosed) {
		t.Fatalf("stale manager.Count err = %v, want ErrManagerClosed", err)
	}
	if _, err := app.GetSessionManager(dir.ID); err == nil {
		t.Fatal("GetSessionManager succeeded after RemoveRoot")
	}
	if _, err := app.Kanban.ListTasks(ctx, dir.ID, kanban.ListTasksOptions{}); err == nil {
		t.Fatal("Kanban.ListTasks succeeded after RemoveRoot")
	}

	// On Windows, RemoveAll fails if either session-list.db or task-kanban.db is still open.
	if err := os.RemoveAll(projectPath); err != nil {
		t.Fatalf("RemoveAll project after RemoveRoot: %v", err)
	}
}

func TestKanbanTaskStoreMissingRootDoesNotDeadlock(t *testing.T) {
	parent := t.TempDir()
	registry := fs.NewRegistry(filepath.Join(parent, "registry.json"))
	projectPath := filepath.Join(parent, "project")
	if err := os.Mkdir(projectPath, 0o755); err != nil {
		t.Fatalf("Mkdir project: %v", err)
	}
	dir, err := registry.Upsert(projectPath)
	if err != nil {
		t.Fatalf("Upsert project: %v", err)
	}
	if err := os.RemoveAll(projectPath); err != nil {
		t.Fatalf("RemoveAll project: %v", err)
	}

	app := &AppContext{Dirs: registry}
	app.Kanban = kanban.NewService(kanban.NewTemplateStoreAt(t.TempDir()), app)
	t.Cleanup(func() { app.Kanban.Close() })

	done := make(chan error, 1)
	go func() {
		_, err := app.Kanban.ListTasks(context.Background(), dir.ID, kanban.ListTasksOptions{})
		done <- err
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("ListTasks succeeded for missing root, want error")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Kanban.ListTasks deadlocked while auto-removing missing root")
	}

	if roots := registry.List(); len(roots) != 0 {
		t.Fatalf("registry still has %d roots, want 0", len(roots))
	}
}
