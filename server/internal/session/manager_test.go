package session

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
	rootfs "mindfs/server/internal/fs"
)

func TestManagerUsesSessionDBLink(t *testing.T) {
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := NewManager(root)

	linkedDB := filepath.Join(t.TempDir(), "session-list.db")
	linkFile := filepath.Join(root.MetaDir(), "sessions", "session-list.db.link")
	if err := writeSessionDBLink(linkFile, linkedDB); err != nil {
		t.Fatalf("write link: %v", err)
	}

	if _, err := manager.Create(context.Background(), CreateInput{Type: TypeChat, Name: "Linked"}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root.MetaDir(), "sessions", "session-list.db")); err == nil {
		t.Fatalf("legacy session-list.db should not be created when link exists")
	}
	if _, err := os.Stat(linkedDB); err != nil {
		t.Fatalf("stat linked db: %v", err)
	}
}

func TestManagerExternalCursorSurvivesAgentStateUpdate(t *testing.T) {
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := NewManager(root)
	created, err := manager.Create(context.Background(), CreateInput{Type: TypeChat, Agent: "codex", Name: "Cursor"})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.UpsertAgentBinding(context.Background(), AgentBinding{SessionKey: created.Key, Agent: "codex", AgentSessionID: "external-1"}); err != nil {
		t.Fatal(err)
	}
	cursor := agenttypes.ExternalSessionCursor{SourcePath: "/tmp/session.jsonl", Offset: 1234, ModTimeUnixNano: 5678}
	if err := manager.UpdateExternalSessionCursor(context.Background(), created.Key, "codex", cursor); err != nil {
		t.Fatal(err)
	}
	if err := manager.UpdateAgentState(context.Background(), created, "codex", 3, "external-1"); err != nil {
		t.Fatal(err)
	}
	binding, err := manager.GetAgentBinding(context.Background(), created.Key, "codex")
	if err != nil {
		t.Fatal(err)
	}
	if binding.ExternalCursor() != cursor {
		t.Fatalf("cursor = %#v, want %#v", binding.ExternalCursor(), cursor)
	}
}

func TestManagerRecordRelatedWorktreeDoesNotOverwriteExisting(t *testing.T) {
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := NewManager(root)

	created, err := manager.Create(context.Background(), CreateInput{Type: TypeChat, Name: "Worktree"})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	firstPath := filepath.Join(rootDir, "..", "mindfs-worktree-a")
	secondPath := filepath.Join(rootDir, "..", "mindfs-worktree-b")
	if added, err := manager.RecordRelatedWorktree(context.Background(), created.Key, root.ID, firstPath, "feature/a", "abc123"); err != nil {
		t.Fatalf("record first worktree: %v", err)
	} else if !added {
		t.Fatal("record first worktree added = false, want true")
	}
	if added, err := manager.RecordRelatedWorktree(context.Background(), created.Key, root.ID, secondPath, "feature/b", "def456"); err != nil {
		t.Fatalf("record second worktree: %v", err)
	} else if added {
		t.Fatal("record second worktree added = true, want false")
	}

	current, err := manager.Get(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if current.RelatedWorktree == nil {
		t.Fatal("RelatedWorktree is nil")
	}
	if current.RelatedWorktree.Path != filepath.Clean(firstPath) {
		t.Fatalf("RelatedWorktree.Path = %q, want %q", current.RelatedWorktree.Path, filepath.Clean(firstPath))
	}
	if current.RelatedWorktree.Branch != "feature/a" {
		t.Fatalf("RelatedWorktree.Branch = %q, want feature/a", current.RelatedWorktree.Branch)
	}
}

func TestManagerRecordRelatedWorktreeAdvancesSessionUpdatedAt(t *testing.T) {
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	clock := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	manager := NewManager(root, WithClock(func() time.Time { return clock }))

	created, err := manager.Create(context.Background(), CreateInput{Type: TypeChat, Name: "Reused worktree"})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	createdUpdatedAt := created.UpdatedAt
	clock = clock.Add(time.Minute)
	wtPath := filepath.Join(rootDir, ".worktree", "reused-01")
	if added, err := manager.RecordRelatedWorktree(context.Background(), created.Key, root.ID, wtPath, "feat/reused", "abc12345"); err != nil {
		t.Fatalf("record related worktree: %v", err)
	} else if !added {
		t.Fatal("record related worktree added = false, want true")
	}

	current, err := manager.Get(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if !current.UpdatedAt.After(createdUpdatedAt) {
		t.Fatalf("session UpdatedAt = %s, want after %s so incremental reloads pick up the worktree badge", current.UpdatedAt, createdUpdatedAt)
	}
	if current.RelatedWorktree == nil || !current.RelatedWorktree.UpdatedAt.Equal(current.UpdatedAt) {
		t.Fatalf("RelatedWorktree = %+v, want UpdatedAt %s", current.RelatedWorktree, current.UpdatedAt)
	}

	incremental, err := manager.List(context.Background(), ListOptions{AfterTime: createdUpdatedAt})
	if err != nil {
		t.Fatalf("list after created time: %v", err)
	}
	found := false
	for _, item := range incremental {
		if item.Key != created.Key {
			continue
		}
		found = true
		if item.RelatedWorktree == nil || item.RelatedWorktree.Path != filepath.Clean(wtPath) {
			t.Fatalf("incremental worktree = %+v, want path %q", item.RelatedWorktree, filepath.Clean(wtPath))
		}
	}
	if !found {
		t.Fatal("incremental list after created.UpdatedAt did not include the session with the new related worktree")
	}
}

func TestManagerSearchIncludesRelatedWorktree(t *testing.T) {
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := NewManager(root)

	created, err := manager.Create(context.Background(), CreateInput{
		Type:   TypeChat,
		Source: "worktree",
		TaskID: "task-9",
		Name:   "Search worktree badge",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	wtPath := filepath.Join(rootDir, ".worktree", "session-1221-01")
	if _, err := manager.RecordRelatedWorktree(context.Background(), created.Key, root.ID, wtPath, "feat/worktree-badge", "abc12345"); err != nil {
		t.Fatalf("record related worktree: %v", err)
	}

	hits, err := manager.Search(context.Background(), SearchOptions{Query: "worktree badge", Limit: 10})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("hits len = %d, want 1", len(hits))
	}
	if hits[0].Source != "worktree" || hits[0].TaskID != "task-9" {
		t.Fatalf("hit metadata = (source=%q, task_id=%q), want (worktree, task-9)", hits[0].Source, hits[0].TaskID)
	}
	if hits[0].RelatedWorktree == nil {
		t.Fatal("hit.RelatedWorktree is nil")
	}
	if hits[0].RelatedWorktree.Path != filepath.Clean(wtPath) || hits[0].RelatedWorktree.Branch != "feat/worktree-badge" {
		t.Fatalf("hit.RelatedWorktree = %+v, want path=%q branch=feat/worktree-badge", hits[0].RelatedWorktree, filepath.Clean(wtPath))
	}
	if hits[0].RelatedWorktree.Current == nil || *hits[0].RelatedWorktree.Current {
		t.Fatalf("hit.RelatedWorktree.Current = %v, want false for linked worktree", hits[0].RelatedWorktree.Current)
	}

	mainSession, err := manager.Create(context.Background(), CreateInput{
		Type: TypeChat,
		Name: "Main root session",
	})
	if err != nil {
		t.Fatalf("create main session: %v", err)
	}
	if _, err := manager.RecordRelatedWorktree(context.Background(), mainSession.Key, root.ID, rootDir, "main", "def45678"); err != nil {
		t.Fatalf("record main related worktree: %v", err)
	}
	gotMain, err := manager.Get(context.Background(), mainSession.Key, 0)
	if err != nil {
		t.Fatalf("get main session: %v", err)
	}
	if gotMain.RelatedWorktree == nil || gotMain.RelatedWorktree.Current == nil || !*gotMain.RelatedWorktree.Current {
		t.Fatalf("main RelatedWorktree.Current = %#v, want true", gotMain.RelatedWorktree)
	}
}

func TestManagerRelatedFilesAreScopedByRepoHeadAndPath(t *testing.T) {
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := NewManager(root)

	created, err := manager.Create(context.Background(), CreateInput{Type: TypeChat, Name: "Related repos"})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	repoA := filepath.Join(rootDir, "repo-a")
	repoB := filepath.Join(rootDir, "repo-b")
	for _, repo := range []string{repoA, repoB} {
		if err := manager.RecordOutputFileInRepo(context.Background(), created.Key, root.ID, "git", repo, filepath.Base(repo), "src/main.go", "abc123"); err != nil {
			t.Fatalf("record related file %s: %v", repo, err)
		}
	}
	if err := manager.RecordOutputFileInRepo(context.Background(), created.Key, root.ID, "git", repoA, filepath.Base(repoA), "src/main.go", "abc123"); err != nil {
		t.Fatalf("record duplicate related file: %v", err)
	}

	current, err := manager.Get(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if len(current.RelatedFiles) != 2 {
		t.Fatalf("related files len = %d, want 2: %#v", len(current.RelatedFiles), current.RelatedFiles)
	}

	if err := manager.RemoveRelatedFileAtHead(context.Background(), created.Key, "src/main.go", "abc123", repoA, "git"); err != nil {
		t.Fatalf("remove related file: %v", err)
	}
	current, err = manager.Get(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatalf("get after remove: %v", err)
	}
	if len(current.RelatedFiles) != 1 {
		t.Fatalf("related files len after remove = %d, want 1: %#v", len(current.RelatedFiles), current.RelatedFiles)
	}
	if current.RelatedFiles[0].RepoPath != filepath.Clean(repoB) {
		t.Fatalf("remaining repo = %q, want %q", current.RelatedFiles[0].RepoPath, filepath.Clean(repoB))
	}
}

func TestManagerRecordsSubSessionRelatedFileOnParent(t *testing.T) {
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := NewManager(root)

	parent, err := manager.Create(context.Background(), CreateInput{Type: TypeChat, Name: "Parent"})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}
	child, err := manager.Create(context.Background(), CreateInput{
		Type:             TypeChat,
		ParentSessionKey: parent.Key,
		Name:             "Child",
	})
	if err != nil {
		t.Fatalf("create child: %v", err)
	}
	repo := filepath.Join(rootDir, "repo")
	if err := manager.RecordOutputFileInRepo(context.Background(), child.Key, root.ID, "git", repo, filepath.Base(repo), "src/main.go", "abc123"); err != nil {
		t.Fatalf("record child related file: %v", err)
	}
	if err := manager.RecordOutputFileInRepo(context.Background(), child.Key, root.ID, "git", repo, filepath.Base(repo), "src/main.go", "abc123"); err != nil {
		t.Fatalf("record duplicate child related file: %v", err)
	}

	loadedChild, err := manager.Get(context.Background(), child.Key, 0)
	if err != nil {
		t.Fatalf("get child: %v", err)
	}
	loadedParent, err := manager.Get(context.Background(), parent.Key, 0)
	if err != nil {
		t.Fatalf("get parent: %v", err)
	}
	for label, sess := range map[string]*Session{"child": loadedChild, "parent": loadedParent} {
		if len(sess.RelatedFiles) != 1 {
			t.Fatalf("%s related files len = %d, want 1: %#v", label, len(sess.RelatedFiles), sess.RelatedFiles)
		}
		file := sess.RelatedFiles[0]
		if file.Path != "src/main.go" || file.Head != "abc123" || file.RepoPath != filepath.Clean(repo) || file.RepoKind != "git" {
			t.Fatalf("%s related file = %#v", label, file)
		}
	}
}

func TestManagerFallsBackToUserDataSessionDBOnSQLitePanic(t *testing.T) {
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("panic-root", "panic-root", rootDir)
	manager := NewManager(root)

	originalOpen := openSQLiteDB
	originalConfigDir := mindFSConfigDir
	defer func() {
		openSQLiteDB = originalOpen
		mindFSConfigDir = originalConfigDir
	}()
	configDir := t.TempDir()
	mindFSConfigDir = func() (string, error) {
		return configDir, nil
	}

	var opened []string
	openSQLiteDB = func(path string) (*sql.DB, error) {
		opened = append(opened, path)
		if strings.Contains(path, rootDir) {
			panic("sqlite legacy panic")
		}
		return originalOpen(path)
	}

	if _, err := manager.Create(context.Background(), CreateInput{Type: TypeChat, Name: "Fallback"}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	if len(opened) < 2 {
		t.Fatalf("opened paths = %#v, want legacy then fallback", opened)
	}
	linkFile := filepath.Join(root.MetaDir(), "sessions", "session-list.db.link")
	payload, err := root.ReadMetaFile("sessions/session-list.db.link")
	if err != nil {
		t.Fatalf("read link: %v", err)
	}
	linked := strings.TrimSpace(string(payload))
	if linked == "" || strings.Contains(linked, rootDir) {
		t.Fatalf("link target = %q, want user-data path", linked)
	}
	if got, ok, err := readSessionDBLink(linkFile); err != nil || !ok || got != linked {
		t.Fatalf("readSessionDBLink = %q, %v, %v; want %q, true, nil", got, ok, err, linked)
	}
}

func TestManagerPersistsParentSessionMetadata(t *testing.T) {
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := NewManager(root)

	created, err := manager.Create(context.Background(), CreateInput{
		Type:             TypeChat,
		ParentSessionKey: "parent-session",
		ParentToolCallID: "tool-call-1",
		Agent:            "codex",
		Model:            "gpt-test",
		Name:             "Subagent",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	loaded, err := manager.Get(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if loaded.ParentSessionKey != "parent-session" {
		t.Fatalf("ParentSessionKey = %q", loaded.ParentSessionKey)
	}
	if loaded.ParentToolCallID != "tool-call-1" {
		t.Fatalf("ParentToolCallID = %q", loaded.ParentToolCallID)
	}
}

func TestManagerPersistsPinnedAtWithoutChangingUpdatedAt(t *testing.T) {
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	now := time.Date(2026, 7, 30, 10, 0, 0, 0, time.UTC)
	manager := NewManager(root, WithClock(func() time.Time { return now }))

	created, err := manager.Create(context.Background(), CreateInput{Type: TypeChat, Name: "Pinned"})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	originalUpdatedAt := created.UpdatedAt

	pinnedAt := now.Add(5 * time.Minute)
	manager.now = func() time.Time { return pinnedAt }
	pinned, err := manager.SetPinned(context.Background(), created.Key, true)
	if err != nil {
		t.Fatalf("pin session: %v", err)
	}
	if pinned.PinnedAt == nil || !pinned.PinnedAt.Equal(pinnedAt) {
		t.Fatalf("PinnedAt = %v, want %v", pinned.PinnedAt, pinnedAt)
	}
	if !pinned.UpdatedAt.Equal(originalUpdatedAt) {
		t.Fatalf("UpdatedAt changed on pin: got %v, want %v", pinned.UpdatedAt, originalUpdatedAt)
	}

	manager.sessions = map[string]*Session{}
	loaded, err := manager.Get(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	if loaded.PinnedAt == nil || !loaded.PinnedAt.Equal(pinnedAt) {
		t.Fatalf("reloaded PinnedAt = %v, want %v", loaded.PinnedAt, pinnedAt)
	}

	clearedAt := now.Add(10 * time.Minute)
	manager.now = func() time.Time { return clearedAt }
	cleared, err := manager.SetPinned(context.Background(), created.Key, false)
	if err != nil {
		t.Fatalf("unpin session: %v", err)
	}
	if cleared.PinnedAt != nil {
		t.Fatalf("PinnedAt after unpin = %v, want nil", cleared.PinnedAt)
	}
	if !cleared.UpdatedAt.Equal(originalUpdatedAt) {
		t.Fatalf("UpdatedAt changed on unpin: got %v, want %v", cleared.UpdatedAt, originalUpdatedAt)
	}
}

func TestManagerPersistsExchangeModelDisplayName(t *testing.T) {
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := NewManager(root)

	created, err := manager.Create(context.Background(), CreateInput{
		Type:  TypeChat,
		Agent: "claude",
		Model: "opus",
		Name:  "Chat",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	ctx := WithExchangeModelDisplayName(context.Background(), "glm-4.7")
	if err := manager.AddExchangeForAgent(ctx, created, "agent", "reply", "claude", "", "", ""); err != nil {
		t.Fatalf("add exchange: %v", err)
	}

	loaded, err := manager.Get(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if len(loaded.Exchanges) != 1 {
		t.Fatalf("exchange count = %d, want 1", len(loaded.Exchanges))
	}
	if got := loaded.Exchanges[0].Model; got != "opus" {
		t.Fatalf("exchange model = %q, want runtime id", got)
	}
	if got := loaded.Exchanges[0].ModelDisplayName; got != "glm-4.7" {
		t.Fatalf("exchange model display name = %q, want snapshot", got)
	}
}

func TestManagerPersistsExchangeTokenUsage(t *testing.T) {
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := NewManager(root)
	created, err := manager.Create(context.Background(), CreateInput{
		Type: TypeChat, Agent: "codex", Model: "gpt-test", Name: "Chat",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	cacheRead := 8_000
	usage := &agenttypes.TokenUsage{
		InputTokens: 10_000, OutputTokens: 1_200, CacheReadTokens: &cacheRead,
	}
	ctx := WithExchangeTokenUsage(context.Background(), usage)
	if err := manager.AddExchangeForAgent(ctx, created, "agent", "reply", "codex", "", "", ""); err != nil {
		t.Fatalf("add exchange: %v", err)
	}

	loaded, err := manager.Get(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	got := loaded.Exchanges[0].TokenUsage
	if got == nil || got.InputTokens != 10_000 || got.OutputTokens != 1_200 {
		t.Fatalf("token usage = %#v", got)
	}
	if got.CacheReadTokens == nil || *got.CacheReadTokens != 8_000 {
		t.Fatalf("cache read = %#v", got.CacheReadTokens)
	}
}

func TestManagerPersistsLastContextWindow(t *testing.T) {
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := NewManager(root)

	created, err := manager.Create(context.Background(), CreateInput{
		Type:  TypeChat,
		Agent: "codex",
		Model: "gpt-test",
		Name:  "Chat",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	want := agenttypes.ContextWindow{
		TotalTokens:        12345,
		ModelContextWindow: 200000,
	}
	if err := manager.UpdateLastContextWindow(context.Background(), created, want); err != nil {
		t.Fatalf("update context window: %v", err)
	}
	manager.sessions = map[string]*Session{}

	loaded, err := manager.Get(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if loaded.LastContextWindow != want {
		t.Fatalf("LastContextWindow = %#v, want %#v", loaded.LastContextWindow, want)
	}
}

func TestManagerPersistsUsedOnlyLastContextWindow(t *testing.T) {
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := NewManager(root)

	created, err := manager.Create(context.Background(), CreateInput{
		Type:  TypeChat,
		Agent: "claude",
		Name:  "subagent",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	want := agenttypes.ContextWindow{TotalTokens: 777}
	if err := manager.UpdateLastContextWindow(context.Background(), created, want); err != nil {
		t.Fatalf("update context window: %v", err)
	}
	if err := manager.UpdateLastContextWindow(context.Background(), created, agenttypes.ContextWindow{}); err != nil {
		t.Fatalf("empty context window should be ignored: %v", err)
	}
	manager.sessions = map[string]*Session{}

	loaded, err := manager.Get(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if loaded.LastContextWindow != want {
		t.Fatalf("LastContextWindow = %#v, want %#v", loaded.LastContextWindow, want)
	}
}

func TestManagerPersistsLastContextBreakdown(t *testing.T) {
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := NewManager(root)

	created, err := manager.Create(context.Background(), CreateInput{
		Type:  TypeChat,
		Agent: "claude",
		Name:  "breakdown",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	want := agenttypes.ContextWindow{
		TotalTokens:        195200,
		ModelContextWindow: 512000,
		Breakdown: &agenttypes.ContextBreakdown{
			TotalTokens:          195200,
			ModelContextWindow:   512000,
			AutoCompactThreshold: 460000,
			Categories: []agenttypes.ContextBreakdownCategory{
				{
					Key:    "system_prompt",
					Tokens: 3142,
					Items: []agenttypes.ContextBreakdownItem{
						{Name: "artifacts", Tokens: 1177},
					},
				},
				{
					Key:    "tool_results",
					Tokens: 130800,
				},
			},
		},
	}
	if err := manager.UpdateLastContextWindow(context.Background(), created, want); err != nil {
		t.Fatalf("update context window with breakdown: %v", err)
	}
	// Redundant totals-only update must preserve the persisted breakdown.
	if err := manager.UpdateLastContextWindow(context.Background(), created, agenttypes.ContextWindow{
		TotalTokens:        195200,
		ModelContextWindow: 512000,
	}); err != nil {
		t.Fatalf("update matching context window without breakdown: %v", err)
	}
	manager.sessions = map[string]*Session{}

	loaded, err := manager.Get(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if !loaded.LastContextWindow.Equal(want) {
		t.Fatalf("LastContextWindow = %#v, want %#v", loaded.LastContextWindow, want)
	}

	// Post-reply totals-only increment (e.g. Antigravity StreamAgentStateUpdates
	// adding final output tokens) must preserve the persisted breakdown.
	if err := manager.UpdateLastContextWindow(context.Background(), created, agenttypes.ContextWindow{
		TotalTokens:        196800,
		ModelContextWindow: 512000,
	}); err != nil {
		t.Fatalf("update growing context window without breakdown: %v", err)
	}
	manager.sessions = map[string]*Session{}
	loaded, err = manager.Get(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatalf("get session after increment: %v", err)
	}
	if loaded.LastContextWindow.TotalTokens != 196800 {
		t.Fatalf("TotalTokens = %d, want 196800", loaded.LastContextWindow.TotalTokens)
	}
	if !loaded.LastContextWindow.Breakdown.Equal(want.Breakdown) {
		t.Fatalf("Breakdown after increment = %#v, want preserved %#v", loaded.LastContextWindow.Breakdown, want.Breakdown)
	}

	// Minor estimator dip (<20%, e.g. StreamAgentStateUpdates slightly below
	// chatStartMetadata or ephemeral notice removed) must also preserve breakdown.
	if err := manager.UpdateLastContextWindow(context.Background(), created, agenttypes.ContextWindow{
		TotalTokens:        195900,
		ModelContextWindow: 512000,
	}); err != nil {
		t.Fatalf("update slightly lower context window without breakdown: %v", err)
	}
	manager.sessions = map[string]*Session{}
	loaded, err = manager.Get(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatalf("get session after minor dip: %v", err)
	}
	if loaded.LastContextWindow.TotalTokens != 195900 || !loaded.LastContextWindow.Breakdown.Equal(want.Breakdown) {
		t.Fatalf("expected breakdown preserved on minor dip, got %#v", loaded.LastContextWindow)
	}

	// Compaction drop (TotalTokens decreases >20% without breakdown) must clear stale breakdown.
	if err := manager.UpdateLastContextWindow(context.Background(), created, agenttypes.ContextWindow{
		TotalTokens:        42000,
		ModelContextWindow: 512000,
	}); err != nil {
		t.Fatalf("update compacted context window without breakdown: %v", err)
	}
	manager.sessions = map[string]*Session{}
	loaded, err = manager.Get(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatalf("get session after compaction: %v", err)
	}
	if loaded.LastContextWindow.TotalTokens != 42000 || loaded.LastContextWindow.Breakdown != nil {
		t.Fatalf("expected stale breakdown cleared after compaction, got %#v", loaded.LastContextWindow)
	}
}

func TestManagerStoresFullToolCallAndReturnsCompactedAux(t *testing.T) {
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := NewManager(root)

	created, err := manager.Create(context.Background(), CreateInput{
		Type: TypeChat,
		Name: "Chat",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	content := "full search output"
	err = manager.AddExchangeAux(context.Background(), created.Key, ExchangeAux{
		Seq:  2,
		Line: 1,
		ToolCall: &agenttypes.ToolCall{
			CallID:  "call-1",
			Title:   "search",
			Status:  "complete",
			Kind:    agenttypes.ToolKindSearch,
			Content: []agenttypes.ToolCallContentItem{{Type: "text", Text: content}},
			Meta:    map[string]any{"output": content, "query": "full"},
		},
	})
	if err != nil {
		t.Fatalf("add aux: %v", err)
	}

	aux, err := manager.GetExchangeAux(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatalf("get aux: %v", err)
	}
	if len(aux[2]) != 1 || aux[2][0].ToolCall == nil {
		t.Fatalf("aux[2] = %#v, want compacted toolcall", aux[2])
	}
	if len(aux[2][0].ToolCall.Content) != 0 {
		t.Fatalf("compacted content = %#v, want empty", aux[2][0].ToolCall.Content)
	}
	if output, ok := aux[2][0].ToolCall.Meta["output"]; ok {
		t.Fatalf("compacted meta output = %#v, want omitted", output)
	}
	if aux[2][0].ToolCall.Meta["query"] != "full" {
		t.Fatalf("compacted meta = %#v, want non-output keys preserved", aux[2][0].ToolCall.Meta)
	}

	toolCall, err := manager.GetFullToolCall(context.Background(), created.Key, "call-1")
	if err != nil {
		t.Fatalf("get full toolcall: %v", err)
	}
	if len(toolCall.Content) != 1 || !strings.Contains(toolCall.Content[0].Text, content) {
		t.Fatalf("full content = %#v, want %q", toolCall.Content, content)
	}
	if toolCall.Meta["output"] != content {
		t.Fatalf("full meta output = %#v, want %q", toolCall.Meta["output"], content)
	}
}

func TestManagerStoresPlanAndCompactAux(t *testing.T) {
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := NewManager(root)

	created, err := manager.Create(context.Background(), CreateInput{
		Type: TypeChat,
		Name: "Chat",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	if err := manager.AddExchangeAux(context.Background(), created.Key, ExchangeAux{
		Seq:  2,
		Line: 0,
		Plan: &agenttypes.PlanUpdate{
			ID:      "plan-1",
			Content: "- inspect\n- patch",
		},
	}); err != nil {
		t.Fatalf("add plan aux: %v", err)
	}
	if err := manager.AddExchangeAux(context.Background(), created.Key, ExchangeAux{
		Seq:  2,
		Line: 0,
		Compact: &agenttypes.CompactNotice{
			ID:     "compact-1",
			Status: "complete",
		},
	}); err != nil {
		t.Fatalf("add compact aux: %v", err)
	}

	aux, err := manager.GetExchangeAux(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatalf("get aux: %v", err)
	}
	if len(aux[2]) != 2 {
		t.Fatalf("aux[2] length = %d, want 2: %#v", len(aux[2]), aux[2])
	}
	if aux[2][0].Plan == nil || aux[2][0].Plan.Content != "- inspect\n- patch" {
		t.Fatalf("plan aux = %#v", aux[2][0])
	}
	if aux[2][1].Compact == nil || aux[2][1].Compact.Status != "complete" {
		t.Fatalf("compact aux = %#v", aux[2][1])
	}
}

func TestManagerStoresTodoAux(t *testing.T) {
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := NewManager(root)

	created, err := manager.Create(context.Background(), CreateInput{
		Type: TypeChat,
		Name: "Chat",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	if err := manager.AddExchangeAux(context.Background(), created.Key, ExchangeAux{
		Seq:  2,
		Line: 0,
		Todo: &agenttypes.TodoUpdate{
			Items: []agenttypes.TodoItem{{Content: "persist todos", Status: "in_progress"}},
		},
	}); err != nil {
		t.Fatalf("add todo aux: %v", err)
	}

	aux, err := manager.GetExchangeAux(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatalf("get aux: %v", err)
	}
	if len(aux[2]) != 1 || aux[2][0].Todo == nil {
		t.Fatalf("aux[2] = %#v, want todo aux", aux[2])
	}
	if got := aux[2][0].Todo.Items[0].Content; got != "persist todos" {
		t.Fatalf("todo content = %q, want persist todos", got)
	}
}

func TestManagerStoresTaskListAux(t *testing.T) {
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := NewManager(root)

	created, err := manager.Create(context.Background(), CreateInput{
		Type: TypeChat,
		Name: "Chat",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	if err := manager.AddExchangeAux(context.Background(), created.Key, ExchangeAux{
		Seq:  2,
		Line: 0,
		Tasks: &agenttypes.TaskListUpdate{
			Items: []agenttypes.TaskItem{{ID: "7", Subject: "persist tasks", Status: "running"}},
		},
	}); err != nil {
		t.Fatalf("add tasks aux: %v", err)
	}

	aux, err := manager.GetExchangeAux(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatalf("get aux: %v", err)
	}
	if len(aux[2]) != 1 || aux[2][0].Tasks == nil {
		t.Fatalf("aux[2] = %#v, want tasks aux", aux[2])
	}
	if got := aux[2][0].Tasks.Items[0].Subject; got != "persist tasks" {
		t.Fatalf("task subject = %q, want persist tasks", got)
	}
}

func TestManagerGetFullToolCallReadsPendingAuxBeforeDisk(t *testing.T) {
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := NewManager(root)

	created, err := manager.Create(context.Background(), CreateInput{
		Type: TypeChat,
		Name: "Chat",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	callID := "call-pending"
	if err := manager.UpsertPendingExchangeAux(context.Background(), created.Key, ExchangeAux{
		Seq:  2,
		Line: 1,
		ToolCall: &agenttypes.ToolCall{
			CallID:  callID,
			Title:   "git diff",
			Status:  "running",
			Kind:    agenttypes.ToolKindExecute,
			Content: []agenttypes.ToolCallContentItem{{Type: "text", Text: "running output"}},
		},
	}); err != nil {
		t.Fatalf("upsert pending start: %v", err)
	}
	if err := manager.UpsertPendingExchangeAux(context.Background(), created.Key, ExchangeAux{
		Seq:  2,
		Line: 1,
		ToolCall: &agenttypes.ToolCall{
			CallID:  callID,
			Status:  "complete",
			Content: []agenttypes.ToolCallContentItem{{Type: "text", Text: "final diff output"}},
			Meta:    map[string]any{"outputBytes": 17},
		},
	}); err != nil {
		t.Fatalf("upsert pending final: %v", err)
	}

	toolCall, err := manager.GetFullToolCall(context.Background(), created.Key, callID)
	if err != nil {
		t.Fatalf("get pending full toolcall: %v", err)
	}
	if toolCall.Status != "complete" {
		t.Fatalf("status = %q, want complete", toolCall.Status)
	}
	if toolCall.Title != "git diff" {
		t.Fatalf("title = %q, want git diff", toolCall.Title)
	}
	if len(toolCall.Content) != 1 || toolCall.Content[0].Text != "final diff output" {
		t.Fatalf("content = %#v, want final diff output", toolCall.Content)
	}

	manager.ClearPendingExchangeAux(context.Background(), created.Key)
	if _, err := manager.GetFullToolCall(context.Background(), created.Key, callID); err == nil {
		t.Fatal("GetFullToolCall after clear returned nil error, want not found")
	}
}

func TestManagerMarkPendingAskUserAnsweredMergesAnswers(t *testing.T) {
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := NewManager(root)

	created, err := manager.Create(context.Background(), CreateInput{
		Type: TypeChat,
		Name: "Chat",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	callID := "ask-1"
	questions := []agenttypes.AskUserQuestionItem{{Question: "Pick one"}}
	if err := manager.UpsertPendingExchangeAux(context.Background(), created.Key, ExchangeAux{
		Seq:  2,
		Line: 0,
		ToolCall: &agenttypes.ToolCall{
			CallID: callID,
			Title:  "ask user",
			Status: "running",
			Kind:   agenttypes.ToolKindAskUser,
			Meta: map[string]any{
				"toolUseId": callID,
				"questions": questions,
			},
		},
	}); err != nil {
		t.Fatalf("upsert pending ask user: %v", err)
	}

	answeredAt := time.Date(2026, 6, 22, 1, 2, 3, 0, time.UTC)
	if err := manager.MarkPendingAskUserAnswered(context.Background(), created.Key, callID, map[string]string{
		"q_0": "Yes",
	}, answeredAt); err != nil {
		t.Fatalf("mark answered: %v", err)
	}

	toolCall, err := manager.GetFullToolCall(context.Background(), created.Key, callID)
	if err != nil {
		t.Fatalf("get full toolcall: %v", err)
	}
	if toolCall.Status != "complete" {
		t.Fatalf("status = %q, want complete", toolCall.Status)
	}
	if toolCall.Meta["questions"] == nil {
		t.Fatalf("questions were not preserved: %#v", toolCall.Meta)
	}
	answers, ok := toolCall.Meta["answers"].(map[string]string)
	if !ok || answers["q_0"] != "Yes" {
		t.Fatalf("answers = %#v, want q_0=Yes", toolCall.Meta["answers"])
	}
	if toolCall.Meta["answeredAt"] != answeredAt.Format(time.RFC3339Nano) {
		t.Fatalf("answeredAt = %#v, want %s", toolCall.Meta["answeredAt"], answeredAt.Format(time.RFC3339Nano))
	}
}

func TestManagerMarkPendingAskUserAnsweredPersistsToolCallUpdate(t *testing.T) {
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := NewManager(root)
	created, err := manager.Create(context.Background(), CreateInput{Type: TypeChat, Name: "Chat"})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	callID := "async-ask-1"
	toolCall := agenttypes.ToolCall{
		CallID:  callID,
		Title:   "Choose a destination?",
		Status:  "running",
		Kind:    agenttypes.ToolKindAskUser,
		RawType: "request_user_input_async",
		Meta: map[string]any{
			"toolUseId": callID,
			"async":     true,
			"questions": []agenttypes.AskUserQuestionItem{{Question: "Choose a destination?"}},
		},
	}
	if err := manager.AddExchangeAux(context.Background(), created.Key, ExchangeAux{
		Seq:      1,
		Line:     0,
		ToolCall: &toolCall,
	}); err != nil {
		t.Fatalf("add ask user aux: %v", err)
	}
	if err := manager.MarkPendingAskUserAnswered(context.Background(), created.Key, callID, map[string]string{
		"q_0": "The coast",
	}, time.Time{}); err != nil {
		t.Fatalf("mark answered: %v", err)
	}

	items, err := manager.GetExchangeAux(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatalf("get exchange aux after reload: %v", err)
	}
	if len(items[1]) != 1 || items[1][0].ToolCall == nil {
		t.Fatalf("persisted aux = %#v, want one tool call", items[1])
	}
	persisted := items[1][0].ToolCall
	if persisted.Status != "complete" {
		t.Fatalf("persisted status = %q, want complete", persisted.Status)
	}
	answers, ok := persisted.Meta["answers"].(map[string]any)
	if !ok || answers["q_0"] != "The coast" {
		t.Fatalf("persisted answers = %#v", persisted.Meta["answers"])
	}
}

func TestManagerPersistsExchangeSelection(t *testing.T) {
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := NewManager(root)
	created, err := manager.Create(context.Background(), CreateInput{Type: TypeChat, Name: "Selection"})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	selection := &ExchangeSelection{
		Items: []ExchangeSelectionItem{
			{
				FilePath:  "web/src/App.tsx",
				StartLine: 10,
				EndLine:   12,
				LineRanges: []ExchangeSelectionRange{
					{StartLine: 10, EndLine: 12},
					{StartLine: 20, EndLine: 20},
				},
				Text: "const x = 1",
			},
		},
	}
	ctx := WithExchangeSelection(context.Background(), selection)
	if err := manager.AddExchangeForAgentAt(ctx, created, "user", "look at this", "codex", "", "", "", time.Now()); err != nil {
		t.Fatalf("add exchange: %v", err)
	}
	if err := manager.AddExchangeForAgent(context.Background(), created, "agent", "sure", "codex", "", "", ""); err != nil {
		t.Fatalf("add agent exchange: %v", err)
	}

	reloaded := NewManager(root)
	current, err := reloaded.Get(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatalf("get reloaded session: %v", err)
	}
	if len(current.Exchanges) != 2 {
		t.Fatalf("exchanges = %d, want 2", len(current.Exchanges))
	}
	got := current.Exchanges[0].Selection
	if got == nil || len(got.Items) != 1 {
		t.Fatalf("reloaded user exchange selection = %#v, want 1 item", got)
	}
	item := got.Items[0]
	if item.FilePath != "web/src/App.tsx" || item.StartLine != 10 || item.EndLine != 12 || item.Text != "const x = 1" {
		t.Fatalf("reloaded selection = %#v", item)
	}
	if len(item.LineRanges) != 2 || item.LineRanges[1].StartLine != 20 || item.LineRanges[1].EndLine != 20 {
		t.Fatalf("reloaded selection ranges = %#v", item.LineRanges)
	}
	if current.Exchanges[1].Selection != nil {
		t.Fatalf("agent exchange selection = %#v, want nil", current.Exchanges[1].Selection)
	}
}

func TestManagerListSourceTypeSkipsUnmatchedTranscriptsAndSnapshotsAreRaceSafe(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	writer := NewManager(root)

	parent, err := writer.Create(ctx, CreateInput{Type: TypeChat, Name: "Parent"})
	if err != nil {
		t.Fatal(err)
	}
	forkChild, err := writer.Create(ctx, CreateInput{
		Type:             TypeChat,
		ParentSessionKey: parent.Key,
		Source:           `{"type":"fork","session_key":"` + parent.Key + `"}`,
		Name:             "Fork",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.AddExchangeForAgent(ctx, forkChild, "user", "fork msg", "claude", "", "", ""); err != nil {
		t.Fatal(err)
	}
	subChild, err := writer.Create(ctx, CreateInput{
		Type:             TypeChat,
		ParentSessionKey: parent.Key,
		ParentToolCallID: "tool-1",
		Name:             "Sub",
	})
	if err != nil {
		t.Fatal(err)
	}
	btw1, err := writer.Create(ctx, CreateInput{
		Type:             TypeChat,
		ParentSessionKey: parent.Key,
		Source:           `{"type":"btw","session_key":"` + parent.Key + `"}`,
		Name:             "/btw one",
	})
	if err != nil {
		t.Fatal(err)
	}
	btw2, err := writer.Create(ctx, CreateInput{
		Type:             TypeChat,
		ParentSessionKey: parent.Key,
		Source:           `{"type":"btw","session_key":"` + parent.Key + `"}`,
		Name:             "/btw two",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Fresh manager has empty in-memory session cache.
	reader := NewManager(root)
	matched, err := reader.ListSnapshots(ctx, ListOptions{
		ParentSessionKey: parent.Key,
		SourceType:       "btw",
		Limit:            1,
	})
	if err != nil {
		t.Fatalf("ListSnapshots err: %v", err)
	}
	if len(matched) != 1 || (matched[0].Key != btw1.Key && matched[0].Key != btw2.Key) {
		t.Fatalf("unexpected matched btw page: %+v", matched)
	}
	reader.mu.Lock()
	_, loadedFork := reader.sessions[forkChild.Key]
	_, loadedSub := reader.sessions[subChild.Key]
	cachedCount := len(reader.sessions)
	reader.mu.Unlock()
	if loadedFork || loadedSub || cachedCount != 1 {
		t.Fatalf("expected only the matched page session loaded in cache (cached=%d, fork=%v, sub=%v)", cachedCount, loadedFork, loadedSub)
	}

	count, err := reader.Count(ctx, ListOptions{ParentSessionKey: parent.Key, SourceType: "btw"})
	if err != nil {
		t.Fatalf("Count err: %v", err)
	}
	if count != 2 {
		t.Fatalf("Count(source_type=btw) = %d, want 2", count)
	}

	// Concurrent GetSnapshot / ListSnapshots while writer appends exchanges must be race-free.
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 20; i++ {
			_ = writer.AddExchangeForAgent(ctx, parent, "user", "concurrent q", "claude", "", "", "")
			_ = writer.AddExchangeForAgent(ctx, parent, "agent", "concurrent a", "claude", "", "", "")
		}
	}()
	for i := 0; i < 20; i++ {
		snap, err := writer.GetSnapshot(ctx, parent.Key, 0)
		if err != nil {
			t.Fatalf("GetSnapshot err: %v", err)
		}
		for _, ex := range snap.Exchanges {
			_ = ex.Content
		}
	}
	<-done
}

func TestManagerDetachWithSource(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	m := NewManager(root)

	parent, err := m.Create(ctx, CreateInput{Type: TypeChat, Name: "Parent"})
	if err != nil {
		t.Fatal(err)
	}
	child, err := m.Create(ctx, CreateInput{
		Type:             TypeChat,
		ParentSessionKey: parent.Key,
		Source:           `{"type":"btw","session_key":"` + parent.Key + `"}`,
		Name:             "/btw detach me",
	})
	if err != nil {
		t.Fatal(err)
	}
	detached, err := m.DetachWithSource(ctx, child.Key, `{"type":"btw_detached","session_key":"`+parent.Key+`"}`)
	if err != nil {
		t.Fatalf("DetachWithSource err: %v", err)
	}
	if detached.ParentSessionKey != "" || ParseSourceType(detached.Source) != "btw_detached" {
		t.Fatalf("unexpected detached session: %+v", detached)
	}
	reloaded, err := NewManager(root).Get(ctx, child.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.ParentSessionKey != "" || ParseSourceType(reloaded.Source) != "btw_detached" {
		t.Fatalf("reloaded detached session mismatch: %+v", reloaded)
	}
}

func TestManagerDetachChildrenRewritesBTWSourceAndPreservesForkSource(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	m := NewManager(root)

	parent, err := m.Create(ctx, CreateInput{Type: TypeChat, Name: "Parent"})
	if err != nil {
		t.Fatal(err)
	}
	btwChild, err := m.Create(ctx, CreateInput{
		Type:             TypeChat,
		ParentSessionKey: parent.Key,
		Source:           `{"type":"btw","session_key":"` + parent.Key + `","mode":"planning","effort":"high"}`,
		Name:             "/btw keep me",
	})
	if err != nil {
		t.Fatal(err)
	}
	forkChild, err := m.Create(ctx, CreateInput{
		Type:             TypeChat,
		ParentSessionKey: parent.Key,
		Source:           `{"type":"fork","session_key":"` + parent.Key + `","seq":2}`,
		Name:             "Fork child",
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := m.DetachChildren(ctx, parent.Key); err != nil {
		t.Fatalf("DetachChildren err: %v", err)
	}

	// Verify both in-memory cache and fresh SQLite reload.
	for _, mgr := range []*Manager{m, NewManager(root)} {
		gotBTW, err := mgr.GetSnapshot(ctx, btwChild.Key, 0)
		if err != nil {
			t.Fatalf("get btw child: %v", err)
		}
		if gotBTW.ParentSessionKey != "" || ParseSourceType(gotBTW.Source) != "btw_detached" {
			t.Fatalf("expected detached btw child with btw_detached source, got parent=%q source=%q", gotBTW.ParentSessionKey, gotBTW.Source)
		}
		gotFork, err := mgr.GetSnapshot(ctx, forkChild.Key, 0)
		if err != nil {
			t.Fatalf("get fork child: %v", err)
		}
		if gotFork.ParentSessionKey != "" || ParseSourceType(gotFork.Source) != "fork" {
			t.Fatalf("expected detached fork child to preserve fork source, got parent=%q source=%q", gotFork.ParentSessionKey, gotFork.Source)
		}
	}
}

func TestManagerGetSnapshotWithAuxAtomic(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	m := NewManager(root)

	s, err := m.Create(ctx, CreateInput{Type: TypeChat, Agent: "claude", Name: "Tool-only turn"})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.AddExchangeForAgent(ctx, s, "user", "run tool", "claude", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := m.AddExchangeForAgent(ctx, s, "agent", "", "claude", "", "", ""); err != nil {
		t.Fatal(err)
	}
	agentSeq := s.Exchanges[len(s.Exchanges)-1].Seq
	if err := m.AddExchangeAux(ctx, s.Key, ExchangeAux{Seq: agentSeq, Thought: "checking files"}); err != nil {
		t.Fatal(err)
	}

	snap, auxBySeq, err := m.GetSnapshotWithAux(ctx, s.Key, 0)
	if err != nil {
		t.Fatalf("GetSnapshotWithAux err: %v", err)
	}
	if len(snap.Exchanges) != 2 {
		t.Fatalf("snap exchanges = %d, want 2", len(snap.Exchanges))
	}
	if len(auxBySeq[agentSeq]) != 1 || auxBySeq[agentSeq][0].Thought != "checking files" {
		t.Fatalf("unexpected auxBySeq: %+v", auxBySeq)
	}
}

func TestManagerShutdownPreventsReopeningDB(t *testing.T) {
	ctx := context.Background()
	rootDir := filepath.Join(t.TempDir(), "project")
	if err := os.Mkdir(rootDir, 0o755); err != nil {
		t.Fatalf("mkdir root: %v", err)
	}
	root := rootfs.NewRootInfo("project", "project", rootDir)
	m := NewManager(root)

	if _, err := m.Create(ctx, CreateInput{Type: TypeChat, Name: "Initial"}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := m.Shutdown(); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	if _, err := m.Count(ctx, ListOptions{}); !errors.Is(err, ErrManagerClosed) {
		t.Fatalf("Count after Shutdown err = %v, want ErrManagerClosed", err)
	}
	if _, err := m.List(ctx, ListOptions{}); !errors.Is(err, ErrManagerClosed) {
		t.Fatalf("List after Shutdown err = %v, want ErrManagerClosed", err)
	}
	if _, err := m.Create(ctx, CreateInput{Type: TypeChat, Name: "AfterShutdown"}); !errors.Is(err, ErrManagerClosed) {
		t.Fatalf("Create after Shutdown err = %v, want ErrManagerClosed", err)
	}

	// On Windows, removing the directory fails if Shutdown or subsequent calls left session-list.db open.
	if err := os.RemoveAll(rootDir); err != nil {
		t.Fatalf("remove project dir after Shutdown: %v", err)
	}
}
