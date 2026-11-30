package kanban

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

type deleteTestRunner struct {
	fakeRunner
	deleted []string
}

func (r *deleteTestRunner) TaskDeleted(_ string, id string) {
	r.deleted = append(r.deleted, id)
}

func countRows(t *testing.T, store *TaskStore, query string, args ...any) int {
	t.Helper()
	var n int
	if err := store.db.QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func newDeleteTestService(t *testing.T) (*Service, *TaskStore, fs.RootInfo, TaskDetail) {
	t.Helper()
	ctx := context.Background()
	root := fs.NewRootInfo("root", "root", t.TempDir())
	templates := NewTemplateStoreAt(t.TempDir())
	svc := NewService(templates, testRoots{root: root})
	t.Cleanup(svc.Close)
	tmpl, err := templates.SaveTaskTemplate(TaskTemplate{
		Name: "Single stage",
		Stages: []TaskTemplateStage{{
			Position: 0,
			Snapshot: StageTemplate{Name: "Describe", Role: RoleUser},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	detail, err := svc.CreateTask(ctx, CreateTaskInput{RootID: root.ID, TaskTemplateID: tmpl.ID, Input: "done"})
	if err != nil {
		t.Fatal(err)
	}
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	return svc, store, root, detail
}

func TestDeleteFinishedTaskCleansRecordsAndKeepsWorktree(t *testing.T) {
	ctx := context.Background()
	svc, store, root, detail := newDeleteTestService(t)
	if _, err := svc.Complete(ctx, MoveInput{RootID: root.ID, TaskID: detail.Task.ID}); err != nil {
		t.Fatal(err)
	}
	task, err := store.GetTask(ctx, detail.Task.ID)
	if err != nil {
		t.Fatal(err)
	}
	worktree := filepath.Join(t.TempDir(), "worktree")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	task.Published = true
	task.MainSessionKey = "main-session"
	task.WorktreePath = worktree
	if err := store.UpdateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := store.AddEvent(ctx, TaskEvent{ID: "event-out", TaskID: task.ID, Type: "completed", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.AddEvent(ctx, TaskEvent{ID: "event-in", TaskID: "group-x", ReceiverTaskID: task.ID, Type: "message", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO task_dependencies (task_id, depends_on) VALUES (?, ?)`, task.ID, "upstream"); err != nil {
		t.Fatal(err)
	}

	runner := &deleteTestRunner{}
	svc.Runner = runner
	if err := svc.DeleteTask(ctx, root.ID, task.ID); err != nil {
		t.Fatalf("DeleteTask finished task: %v", err)
	}
	if _, err := store.GetTask(ctx, task.ID); err == nil {
		t.Fatal("finished task still readable after delete")
	}
	for _, tc := range []struct {
		query string
		args  []any
	}{
		{`SELECT COUNT(*) FROM tasks WHERE id=?`, []any{task.ID}},
		{`SELECT COUNT(*) FROM stage_runs WHERE task_id=?`, []any{task.ID}},
		{`SELECT COUNT(*) FROM task_events WHERE task_id=? OR receiver_task_id=?`, []any{task.ID, task.ID}},
		{`SELECT COUNT(*) FROM task_dependencies WHERE task_id=?`, []any{task.ID}},
	} {
		if n := countRows(t, store, tc.query, tc.args...); n != 0 {
			t.Fatalf("%s = %d rows, want 0", tc.query, n)
		}
	}
	if _, err := os.Stat(worktree); err != nil {
		t.Fatalf("worktree removed with task: %v", err)
	}
	if len(runner.deleted) != 1 || runner.deleted[0] != task.ID {
		t.Fatalf("deleted notifications = %v, want [%s]", runner.deleted, task.ID)
	}
}

func TestDeleteFinishedGroupTaskBumpsPlan(t *testing.T) {
	ctx := context.Background()
	s, store, g := groupFixture(t)
	detail := groupTask(t, s, g, "group work")
	task, err := store.GetTask(ctx, detail.Task.ID)
	if err != nil {
		t.Fatal(err)
	}
	task.Status = StatusSuccess
	task.Published = true
	if err := store.UpdateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	before, err := store.getGroup(ctx, g.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AddEvent(ctx, TaskEvent{ID: newID("event"), TaskID: g.ID, ReceiverTaskID: task.ID, Type: "message", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteTask(ctx, g.RootID, task.ID); err != nil {
		t.Fatalf("DeleteTask finished group task: %v", err)
	}
	after, err := store.getGroup(ctx, g.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.PlanVersion != before.PlanVersion+1 {
		t.Fatalf("plan version = %d, want %d", after.PlanVersion, before.PlanVersion+1)
	}
	if n := countRows(t, store, `SELECT COUNT(*) FROM task_events WHERE task_id=? AND receiver_task_id=?`, g.ID, task.ID); n != 0 {
		t.Fatalf("receiver events = %d, want 0", n)
	}
}

func TestDeleteTaskRejectsUnfinishedExecutedTask(t *testing.T) {
	ctx := context.Background()
	svc, store, root, detail := newDeleteTestService(t)
	task, err := store.GetTask(ctx, detail.Task.ID)
	if err != nil {
		t.Fatal(err)
	}
	task.Published = true
	if err := store.UpdateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteTask(ctx, root.ID, task.ID); err == nil {
		t.Fatal("deleted unfinished executed task")
	}
	if _, err := store.GetTask(ctx, task.ID); err != nil {
		t.Fatalf("rejected delete removed task: %v", err)
	}
}

func TestDeleteTaskRejectsRunningFinishedTask(t *testing.T) {
	ctx := context.Background()
	svc, store, root, detail := newDeleteTestService(t)
	if _, err := svc.Complete(ctx, MoveInput{RootID: root.ID, TaskID: detail.Task.ID}); err != nil {
		t.Fatal(err)
	}
	key := root.ID + "/" + detail.Task.ID
	svc.mu.Lock()
	if svc.running == nil {
		svc.running = map[string]bool{}
	}
	svc.running[key] = true
	svc.mu.Unlock()
	if err := svc.DeleteTask(ctx, root.ID, detail.Task.ID); err == nil {
		t.Fatal("deleted task while its worker is still running")
	}
	svc.mu.Lock()
	delete(svc.running, key)
	svc.mu.Unlock()
	if err := svc.DeleteTask(ctx, root.ID, detail.Task.ID); err != nil {
		t.Fatalf("DeleteTask after worker stopped: %v", err)
	}
	if _, err := store.GetTask(ctx, detail.Task.ID); err == nil {
		t.Fatal("task still readable after retry")
	}
}

func TestDeleteTaskRejectsReferencedTask(t *testing.T) {
	ctx := context.Background()
	s, store, g := groupFixture(t)
	upstream := groupTask(t, s, g, "upstream")
	groupTask(t, s, g, "downstream", upstream.Task.ID)
	if err := s.DeleteTask(ctx, g.RootID, upstream.Task.ID); err == nil {
		t.Fatal("deleted task referenced by another task")
	}
	if _, err := store.GetTask(ctx, upstream.Task.ID); err != nil {
		t.Fatalf("rejected delete removed referenced task: %v", err)
	}
}
