package api

import (
	"testing"

	agenttypes "mindfs/server/internal/agent/types"
)

func TestStreamHubTracksAndListsBackgroundTaskSessions(t *testing.T) {
	hub := NewStreamHub(nil)
	tasks := []agenttypes.BackgroundTask{
		{
			TaskID:      "bwfhrst2a",
			ToolUseID:   "call-1",
			TaskType:    "local_bash",
			Description: "Wait for song",
		},
	}

	if changed := hub.SetSessionBackgroundTasks("root-1", "sess-1", tasks); !changed {
		t.Fatal("expected first update to report changed=true")
	}
	if changed := hub.SetSessionBackgroundTasks("root-1", "sess-1", tasks); changed {
		t.Fatal("expected duplicate update to report changed=false")
	}

	got := hub.SessionBackgroundTasks("sess-1")
	if len(got) != 1 || got[0].TaskID != "bwfhrst2a" || got[0].Description != "Wait for song" {
		t.Fatalf("SessionBackgroundTasks = %#v", got)
	}
	listed := hub.ListBackgroundTaskSessions()
	if len(listed) != 1 || listed[0].RootID != "root-1" || listed[0].SessionKey != "sess-1" {
		t.Fatalf("ListBackgroundTaskSessions = %#v", listed)
	}

	// Clearing pending reply must not clear active background tasks.
	hub.SetPendingReply("root-1", "sess-1", "Title")
	hub.ClearSessionPending("sess-1")
	if len(hub.SessionBackgroundTasks("sess-1")) != 1 {
		t.Fatal("ClearSessionPending should not drop active background tasks")
	}

	if changed := hub.SetSessionBackgroundTasks("root-1", "sess-1", nil); !changed {
		t.Fatal("expected clearing background tasks to report changed=true")
	}
	if len(hub.SessionBackgroundTasks("sess-1")) != 0 || len(hub.ListBackgroundTaskSessions()) != 0 {
		t.Fatal("expected background tasks to be empty after clear")
	}
}

func TestStreamHubEnsurePendingReplyTransitionsOnce(t *testing.T) {
	hub := NewStreamHub(nil)
	if !hub.EnsurePendingReply("root-1", "child-1", "Subagent") {
		t.Fatal("expected idle -> active transition to return true")
	}
	if !hub.SessionPending("child-1") {
		t.Fatal("expected SessionPending to be true")
	}
	if hub.EnsurePendingReply("root-1", "child-1", "") {
		t.Fatal("expected repeated EnsurePendingReply while active to return false")
	}
	hub.ClearSessionPending("child-1")
	if hub.SessionPending("child-1") {
		t.Fatal("expected SessionPending to be false after clear")
	}
	if !hub.EnsurePendingReply("root-1", "child-1", "") {
		t.Fatal("expected idle -> active transition after clear to return true")
	}
}
