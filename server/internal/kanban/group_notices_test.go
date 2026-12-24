package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// waitingGroupTask drives one managed execution that exits without a delivery,
// leaving an execution_waiting notice in the group inbox.
func waitingGroupTask(t *testing.T, s *Service, store *TaskStore, g TaskGroup) TaskDetail {
	t.Helper()
	ctx := context.Background()
	d := groupTask(t, s, g, "implement")
	d.Task.Published = true
	d.Task.Status = StatusRunning
	d.Task.SchedulerAdmitted = true
	if err := store.UpdateTask(ctx, d.Task); err != nil {
		t.Fatal(err)
	}
	s.Runner = &orchestrationRunner{run: func(AgentStageExecution) error { return nil }}
	s.running = map[string]bool{g.RootID + "/" + d.Task.ID: true}
	if err := s.executeTask(ctx, g.RootID, d.Task.ID); err != nil {
		t.Fatal(err)
	}
	s.Runner = nil
	current, err := store.GetTask(ctx, d.Task.ID)
	if err != nil || current.Status != StatusWaitingUser {
		t.Fatalf("task did not wait after execution: %+v err=%v", current, err)
	}
	return d
}

func TestResumedWaitingTaskSupersedesGroupNotice(t *testing.T) {
	ctx := context.Background()
	s, store, g := groupFixture(t)
	task := waitingGroupTask(t, s, store, g)
	notices, err := store.Inbox(ctx, g.ID)
	if err != nil || len(notices) != 1 || notices[0].Type != "execution_waiting" || notices[0].ReceiverTaskID != g.ID {
		t.Fatalf("missing execution_waiting notice: %+v err=%v", notices, err)
	}
	// Parent resumes the task with a message; the waiting notice no longer
	// describes the task and must not stay queued for late delivery.
	if _, err := s.ManagedAction(ctx, g.RootID, task.Task.ID, "to-task", ManagedInput{Message: "finish the remaining checks"}); err != nil {
		t.Fatal(err)
	}
	if notices, err = store.Inbox(ctx, g.ID); err != nil || len(notices) != 0 {
		t.Fatalf("stale waiting notice survived resume: %+v err=%v", notices, err)
	}
	s.Runner = &orchestrationRunner{run: func(AgentStageExecution) error {
		_, err := s.ManagedAction(ctx, g.RootID, task.Task.ID, "from-task", ManagedInput{Completed: true, Message: "done"})
		return err
	}}
	if err := s.executeTaskMessages(ctx, g.RootID, task.Task.ID); err != nil {
		t.Fatal(err)
	}
	s.Runner = nil
	current, err := store.GetTask(ctx, task.Task.ID)
	if err != nil || current.Status != StatusSuccess {
		t.Fatalf("resumed task did not complete: %+v err=%v", current, err)
	}
	if notices, err = store.Inbox(ctx, g.ID); err != nil || len(notices) != 0 {
		t.Fatalf("stale waiting notice remained after completion: %+v err=%v", notices, err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE task_groups SET published=1,status='paused' WHERE id=?`, g.ID); err != nil {
		t.Fatal(err)
	}
	s.Runner = &groupTestRunner{busy: true}
	s.opMu.Lock()
	err = s.refreshGroups(ctx, store)
	s.opMu.Unlock()
	s.Runner = nil
	if err != nil {
		t.Fatal(err)
	}
	graph, err := s.GroupGraph(ctx, g.RootID, g.ID)
	if err != nil || len(graph.Messages) != 0 {
		t.Fatalf("scheduler still sees a stale notice: %+v err=%v", graph.Messages, err)
	}
	if _, err := s.GroupAction(ctx, g.RootID, g.ID, "complete", ManagedInput{PlanVersion: &graph.Group.PlanVersion, Message: "accepted"}); err != nil {
		t.Fatalf("stale notice blocked group completion: %v", err)
	}
	final, err := store.getGroup(ctx, g.ID)
	if err != nil || final.Status != "success" {
		t.Fatalf("group did not complete: %+v err=%v", final, err)
	}
}

func TestUnresumedWaitingTaskDeliversNoticeOnce(t *testing.T) {
	ctx := context.Background()
	s, store, g := groupFixture(t)
	waitingGroupTask(t, s, store, g)
	notices, err := store.Inbox(ctx, g.ID)
	if err != nil || len(notices) != 1 || notices[0].Type != "execution_waiting" {
		t.Fatalf("missing execution_waiting notice: %+v err=%v", notices, err)
	}
	// A scheduler tick while the parent is busy keeps the single pending notice.
	s.Runner = &groupTestRunner{busy: true}
	s.opMu.Lock()
	err = s.refreshGroups(ctx, store)
	s.opMu.Unlock()
	s.Runner = nil
	if err != nil {
		t.Fatal(err)
	}
	if notices, err = store.Inbox(ctx, g.ID); err != nil || len(notices) != 1 || notices[0].Type != "execution_waiting" {
		t.Fatalf("waiting notice changed while task still waits: %+v err=%v", notices, err)
	}
	delivered := make(chan string, 2)
	s.Runner = &groupTestRunner{turn: func(_ TaskGroup, prompt string) error {
		delivered <- prompt
		return nil
	}}
	s.opMu.Lock()
	err = s.refreshGroups(ctx, store)
	s.opMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	select {
	case prompt := <-delivered:
		if !strings.Contains(prompt, "执行已结束") {
			t.Fatalf("waiting notice content missing: %q", prompt)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("waiting notice not delivered to parent")
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		inbox, inboxErr := store.Inbox(ctx, g.ID)
		group, groupErr := store.getGroup(ctx, g.ID)
		if inboxErr == nil && groupErr == nil && len(inbox) == 0 && group.Status == "active" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("delivery did not finish: inbox=%+v group=%+v err=%v/%v", inbox, group, inboxErr, groupErr)
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.opMu.Lock()
	err = s.refreshGroups(ctx, store)
	s.opMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	select {
	case prompt := <-delivered:
		t.Fatalf("waiting notice delivered twice: %q", prompt)
	default:
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE task_groups SET published=1 WHERE id=?`, g.ID); err != nil {
		t.Fatal(err)
	}
	graph, err := s.GroupGraph(ctx, g.RootID, g.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.GroupAction(ctx, g.RootID, g.ID, "complete", ManagedInput{PlanVersion: &graph.Group.PlanVersion, Message: "premature"}); err == nil {
		t.Fatal("group completed while task was still waiting")
	}
}

func TestFollowupOutcomeReplacesGroupNotice(t *testing.T) {
	for _, tc := range []struct {
		name       string
		runErr     error
		wantType   string
		wantStatus string
	}{
		{"waiting again", nil, "execution_waiting", StatusWaitingUser},
		{"failure", errors.New("boom"), "execution_fail", StatusFail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s, store, g := groupFixture(t)
			task := waitingGroupTask(t, s, store, g)
			old, err := store.Inbox(ctx, g.ID)
			if err != nil || len(old) != 1 || old[0].Type != "execution_waiting" {
				t.Fatalf("missing initial waiting notice: %+v err=%v", old, err)
			}
			oldID := old[0].ID
			if _, err := s.ManagedAction(ctx, g.RootID, task.Task.ID, "to-task", ManagedInput{Message: "continue"}); err != nil {
				t.Fatal(err)
			}
			if notices, err := store.Inbox(ctx, g.ID); err != nil || len(notices) != 0 {
				t.Fatalf("stale notice survived resume: %+v err=%v", notices, err)
			}
			s.Runner = &orchestrationRunner{run: func(AgentStageExecution) error { return tc.runErr }}
			if err := s.executeTaskMessages(ctx, g.RootID, task.Task.ID); err != nil {
				t.Fatal(err)
			}
			s.Runner = nil
			current, err := store.GetTask(ctx, task.Task.ID)
			if err != nil || current.Status != tc.wantStatus {
				t.Fatalf("follow-up status=%s want=%s err=%v", current.Status, tc.wantStatus, err)
			}
			inbox, err := store.Inbox(ctx, g.ID)
			if err != nil || len(inbox) != 1 || inbox[0].Type != tc.wantType || inbox[0].ID == oldID {
				t.Fatalf("follow-up must produce a new notice: %+v err=%v", inbox, err)
			}
		})
	}
}

func TestStageAdvanceSupersedesConfirmationNotice(t *testing.T) {
	ctx := context.Background()
	s, store, g := groupFixture(t)
	tmpl, err := s.Templates.GetTaskTemplate(groupTemplateID(t, s))
	if err != nil {
		t.Fatal(err)
	}
	tmpl.Stages = append(tmpl.Stages, TaskTemplateStage{Position: 2, Snapshot: StageTemplate{Name: "Next", Role: RoleAgent, Agent: "codex"}})
	if _, err := s.Templates.SaveTaskTemplate(tmpl); err != nil {
		t.Fatal(err)
	}
	task := groupTask(t, s, g, "implement")
	task.Task.Published = true
	task.Task.Status = StatusRunning
	task.Task.SchedulerAdmitted = true
	if err := store.UpdateTask(ctx, task.Task); err != nil {
		t.Fatal(err)
	}
	s.Runner = &orchestrationRunner{run: func(AgentStageExecution) error {
		_, err := s.ManagedAction(ctx, g.RootID, task.Task.ID, "from-task", ManagedInput{Completed: true, Message: "stage verified"})
		return err
	}}
	s.running = map[string]bool{g.RootID + "/" + task.Task.ID: true}
	if err := s.executeTask(ctx, g.RootID, task.Task.ID); err != nil {
		t.Fatal(err)
	}
	s.Runner = nil
	notices, err := store.Inbox(ctx, g.ID)
	if err != nil || len(notices) != 1 || notices[0].Type != "stage_confirmation_required" {
		t.Fatalf("missing stage confirmation notice: %+v err=%v", notices, err)
	}
	if _, err := s.Next(ctx, MoveInput{RootID: g.RootID, TaskID: task.Task.ID}); err != nil {
		t.Fatal(err)
	}
	if notices, err = store.Inbox(ctx, g.ID); err != nil || len(notices) != 0 {
		t.Fatalf("stale confirmation notice remained after advancing stage: %+v err=%v", notices, err)
	}
}

func TestCancelledWaitingTaskSupersedesGroupNotice(t *testing.T) {
	ctx := context.Background()
	s, store, g := groupFixture(t)
	task := waitingGroupTask(t, s, store, g)
	if _, err := s.ManagedAction(ctx, g.RootID, task.Task.ID, "cancel", ManagedInput{Message: "stop"}); err != nil {
		t.Fatal(err)
	}
	current, err := store.GetTask(ctx, task.Task.ID)
	if err != nil || current.Status != StatusCancelled {
		t.Fatalf("task not cancelled: %+v err=%v", current, err)
	}
	if notices, err := store.Inbox(ctx, g.ID); err != nil || len(notices) != 0 {
		t.Fatalf("stale waiting notice remained after cancel: %+v err=%v", notices, err)
	}
}
