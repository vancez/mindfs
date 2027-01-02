package usecase

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	agenttypes "mindfs/server/internal/agent/types"
	rootfs "mindfs/server/internal/fs"
	"mindfs/server/internal/preferences"
	"mindfs/server/internal/session"
	"mindfs/server/internal/testutil"
)

func TestFileOperations(t *testing.T) {
	for _, directory := range []bool{false, true} {
		name := "file"
		if directory {
			name = "directory"
		}
		t.Run(name, func(t *testing.T) {
			root := rootfs.NewRootInfo("test", "test", t.TempDir())
			service := Service{Registry: uploadTestRegistry{root: root}}
			source := filepath.Join(root.RootPath, "source")
			contentPath := source
			if directory {
				if err := os.Mkdir(source, 0700); err != nil {
					t.Fatal(err)
				}
				contentPath = filepath.Join(source, "child")
			}
			if err := os.WriteFile(contentPath, []byte("keep content"), 0600); err != nil {
				t.Fatal(err)
			}
			run := func(path, action, name, destination string) error {
				return service.OperateFile(FileOperationInput{Root: root.ID, Path: path, Action: action, Name: name, Destination: destination})
			}
			if err := run(".", "delete", "", ""); err == nil {
				t.Fatal("root deletion allowed")
			}
			if err := run("../outside", "delete", "", ""); err == nil {
				t.Fatal("traversal allowed")
			}
			if err := run("source", "rename", "../outside", ""); err == nil {
				t.Fatal("invalid name allowed")
			}
			if directory {
				if err := run("source", "move", "", source); err == nil {
					t.Fatal("move into self allowed")
				}
			}
			if err := os.WriteFile(filepath.Join(root.RootPath, "existing"), []byte("existing"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := run("source", "rename", "existing", ""); !errors.Is(err, os.ErrExist) {
				t.Fatalf("conflict: %v", err)
			}
			if err := run("source", "rename", "renamed", ""); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(root.RootPath, "target")
			if err := os.Mkdir(target, 0700); err != nil {
				t.Fatal(err)
			}
			if err := run("renamed", "move", "", target); err != nil {
				t.Fatal(err)
			}
			moved := filepath.Join(target, "renamed")
			if directory {
				moved = filepath.Join(moved, "child")
			}
			if content, err := os.ReadFile(moved); err != nil || string(content) != "keep content" {
				t.Fatalf("content lost: %q %v", content, err)
			}
			if err := run("target/renamed", "delete", "", ""); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(target, "renamed")); !os.IsNotExist(err) {
				t.Fatalf("not deleted: %v", err)
			}
		})
	}
}

func TestFileOperationSymlinkAndExternalMove(t *testing.T) {
	root := rootfs.NewRootInfo("test", "test", t.TempDir())
	service := Service{Registry: uploadTestRegistry{root: root}}
	external := t.TempDir()
	target := filepath.Join(external, "keep")
	if err := os.WriteFile(target, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root.RootPath, "link")); err != nil {
		t.Skip(err)
	}
	if err := service.OperateFile(FileOperationInput{Root: root.ID, Path: "link", Action: "delete"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("deleted link target: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root.RootPath, "move"), []byte("move"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := service.OperateFile(FileOperationInput{Root: root.ID, Path: "move", Action: "move", Destination: external}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(external, "move")); err != nil {
		t.Fatal(err)
	}
}

func TestFileOperationUsesLiteralNames(t *testing.T) {
	root := rootfs.NewRootInfo("test", "test", t.TempDir())
	service := Service{Registry: uploadTestRegistry{root: root}}
	for _, name := range []string{"report", "report#1"} {
		if err := os.WriteFile(filepath.Join(root.RootPath, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := service.OperateFile(FileOperationInput{Root: root.ID, Path: "report#1", Action: "delete"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root.RootPath, "report#1")); !os.IsNotExist(err) {
		t.Fatalf("literal file not deleted: %v", err)
	}
	if content, err := os.ReadFile(filepath.Join(root.RootPath, "report")); err != nil || string(content) != "report" {
		t.Fatalf("unrelated file modified: %q, %v", content, err)
	}
}

func TestSaveUploadedFilesDefaultsToAttachmentDirAndRenamesConflicts(t *testing.T) {
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	service := Service{Registry: uploadTestRegistry{root: root}}

	out, err := service.SaveUploadedFiles(context.Background(), SaveUploadedFilesInput{
		RootID: "mindfs",
		Files: []UploadFile{
			{
				Name:        "demo.txt",
				ContentType: "text/plain; charset=utf-8",
				Reader:      bytes.NewBufferString("first file"),
			},
			{
				Name:        "demo.txt",
				ContentType: "text/plain",
				Reader:      bytes.NewBufferString("second file"),
			},
		},
	})
	if err != nil {
		t.Fatalf("SaveUploadedFiles returned error: %v", err)
	}
	if len(out.Files) != 2 {
		t.Fatalf("expected 2 saved files, got %d", len(out.Files))
	}

	dateDir := time.Now().Format("2006-01-02")
	wantFirst := filepath.ToSlash(filepath.Join(".mindfs", "upload", dateDir, "demo.txt"))
	wantSecond := filepath.ToSlash(filepath.Join(".mindfs", "upload", dateDir, "demo (1).txt"))
	if out.Files[0].Path != wantFirst {
		t.Fatalf("first upload path = %q, want %q", out.Files[0].Path, wantFirst)
	}
	if out.Files[1].Path != wantSecond {
		t.Fatalf("second upload path = %q, want %q", out.Files[1].Path, wantSecond)
	}
	if out.Files[0].Mime != "text/plain" {
		t.Fatalf("first upload mime = %q, want text/plain", out.Files[0].Mime)
	}
	if out.Files[1].Name != "demo (1).txt" {
		t.Fatalf("second upload name = %q, want %q", out.Files[1].Name, "demo (1).txt")
	}

	assertFileContent(t, filepath.Join(rootDir, filepath.FromSlash(wantFirst)), "first file")
	assertFileContent(t, filepath.Join(rootDir, filepath.FromSlash(wantSecond)), "second file")
}

func TestGetGitRelatedFileDiffResolvesTaskWorktreePath(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found")
	}
	rootDir := t.TempDir()
	runUsecaseGit(t, rootDir, "init")
	runUsecaseGit(t, rootDir, "config", "user.email", "test@example.com")
	runUsecaseGit(t, rootDir, "config", "user.name", "Test User")
	mustWriteFile(t, filepath.Join(rootDir, "note.txt"), "base\n")
	runUsecaseGit(t, rootDir, "add", "note.txt")
	runUsecaseGit(t, rootDir, "commit", "-m", "initial")
	runUsecaseGit(t, rootDir, "checkout", "-b", "task-1")
	base := strings.TrimSpace(runUsecaseGit(t, rootDir, "rev-parse", "HEAD"))
	runUsecaseGit(t, rootDir, "checkout", "-")

	worktreeRoot := filepath.Join(rootDir, ".worktree", "task-1")
	runUsecaseGit(t, rootDir, "worktree", "add", worktreeRoot, "task-1")
	mustWriteFile(t, filepath.Join(rootDir, "note.txt"), "main-only\n")
	mustWriteFile(t, filepath.Join(worktreeRoot, "note.txt"), "worktree-only\n")

	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	service := Service{Registry: uploadTestRegistry{root: root}}
	out, err := service.GetGitRelatedFileDiff(context.Background(), GitRelatedFileDiffInput{
		RootID:   root.ID,
		RepoPath: rootDir,
		RepoKind: "git",
		Head:     base,
		Path:     ".worktree/task-1/note.txt",
	})
	if err != nil {
		t.Fatalf("GetGitRelatedFileDiff returned error: %v", err)
	}
	if !strings.Contains(out.Diff.Content, "+worktree-only") {
		t.Fatalf("diff content does not contain worktree change:\n%s", out.Diff.Content)
	}
	if strings.Contains(out.Diff.Content, "main-only") {
		t.Fatalf("diff content used main worktree instead of task worktree:\n%s", out.Diff.Content)
	}

	out, err = service.GetGitRelatedFileDiff(context.Background(), GitRelatedFileDiffInput{
		RootID:   root.ID,
		RepoKind: "git",
		Head:     base,
		Path:     ".worktree/task-1/note.txt",
	})
	if err != nil {
		t.Fatalf("GetGitRelatedFileDiff without repo path returned error: %v", err)
	}
	if !strings.Contains(out.Diff.Content, "+worktree-only") {
		t.Fatalf("diff without repo path does not contain worktree change:\n%s", out.Diff.Content)
	}
	if strings.Contains(out.Diff.Content, "main-only") {
		t.Fatalf("diff without repo path used main worktree instead of task worktree:\n%s", out.Diff.Content)
	}
}

func TestNormalizeSessionRelatedFilesResolvesLegacyTaskWorktreePath(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found")
	}
	rootDir := t.TempDir()
	runUsecaseGit(t, rootDir, "init")
	runUsecaseGit(t, rootDir, "config", "user.email", "test@example.com")
	runUsecaseGit(t, rootDir, "config", "user.name", "Test User")
	mustWriteFile(t, filepath.Join(rootDir, "note.txt"), "base\n")
	runUsecaseGit(t, rootDir, "add", "note.txt")
	runUsecaseGit(t, rootDir, "commit", "-m", "initial")
	runUsecaseGit(t, rootDir, "checkout", "-b", "task-1")
	runUsecaseGit(t, rootDir, "checkout", "-")

	worktreeRoot := filepath.Join(rootDir, ".worktree", "task-1")
	runUsecaseGit(t, rootDir, "worktree", "add", worktreeRoot, "task-1")
	mustWriteFile(t, filepath.Join(worktreeRoot, "note.txt"), "worktree-only\n")

	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	files := normalizeSessionRelatedFiles(context.Background(), root, []session.RelatedFile{{
		RootID:   root.ID,
		RepoPath: rootDir,
		RepoName: root.Name,
		RepoKind: "git",
		Path:     ".worktree/task-1/note.txt",
		Head:     strings.TrimSpace(runUsecaseGit(t, worktreeRoot, "rev-parse", "HEAD")),
	}})
	if len(files) != 1 {
		t.Fatalf("files len = %d, want 1", len(files))
	}
	if !sameUsecaseTestPath(files[0].RepoPath, worktreeRoot) {
		t.Fatalf("RepoPath = %q, want %q", files[0].RepoPath, worktreeRoot)
	}
	if files[0].Path != "note.txt" {
		t.Fatalf("Path = %q, want note.txt", files[0].Path)
	}
}

func TestSvnUsecases(t *testing.T) {
	if _, err := exec.LookPath("svn"); err != nil {
		t.Skip("svn not found")
	}
	if _, err := exec.LookPath("svnadmin"); err != nil {
		t.Skip("svnadmin not found")
	}
	baseDir := t.TempDir()
	repoDir := filepath.Join(baseDir, "repo")
	rootDir := filepath.Join(baseDir, "wc")
	runUsecaseSVNCommand(t, "", "svnadmin", "create", repoDir)
	runUsecaseSVNCommand(t, "", "svn", "--non-interactive", "checkout", "-q", usecaseFileURL(repoDir), rootDir)
	mustWriteFile(t, filepath.Join(rootDir, "note.txt"), "base\n")
	runUsecaseSVNCommand(t, rootDir, "svn", "--non-interactive", "add", "note.txt")
	runUsecaseSVNCommand(t, rootDir, "svn", "--non-interactive", "commit", "-q", "-m", "r1")
	mustWriteFile(t, filepath.Join(rootDir, "note.txt"), "changed\n")

	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	service := Service{Registry: uploadTestRegistry{root: root}}

	status, err := service.GetSvnStatus(context.Background(), SvnStatusInput{RootID: root.ID})
	if err != nil {
		t.Fatalf("GetSvnStatus returned error: %v", err)
	}
	if len(status.Status.Items) != 1 || status.Status.Items[0].Status != "M" {
		t.Fatalf("unexpected status: %+v", status.Status)
	}

	diff, err := service.GetSvnDiff(context.Background(), SvnDiffInput{RootID: root.ID, Path: "note.txt"})
	if err != nil {
		t.Fatalf("GetSvnDiff returned error: %v", err)
	}
	if !strings.Contains(diff.Diff.Content, "-base") || !strings.Contains(diff.Diff.Content, "+changed") {
		t.Fatalf("unexpected diff content:\n%s", diff.Diff.Content)
	}

	related, err := service.GetSvnRelatedFileDiff(context.Background(), SvnRelatedFileDiffInput{
		RootID:   root.ID,
		RepoPath: rootDir,
		Revision: "1",
		Path:     "note.txt",
	})
	if err != nil {
		t.Fatalf("GetSvnRelatedFileDiff returned error: %v", err)
	}
	if related.Diff.Source != "worktree" || related.Diff.Additions != 1 || related.Diff.Deletions != 1 {
		t.Fatalf("unexpected related diff: %+v", related.Diff)
	}

	mustWriteFile(t, filepath.Join(rootDir, "new-note.txt"), "new\n")
	committed, err := service.SvnCommit(context.Background(), SvnActionInput{
		RootID:  root.ID,
		Message: "subject line\n\nbody line",
		Paths:   []string{"note.txt", "new-note.txt"},
	})
	if err != nil {
		t.Fatalf("SvnCommit returned error: %v", err)
	}
	if len(committed.Status.Items) != 0 {
		t.Fatalf("status after SvnCommit is not clean: %+v", committed.Status.Items)
	}

	updated, err := service.SvnUpdate(context.Background(), SvnActionInput{RootID: root.ID})
	if err != nil {
		t.Fatalf("SvnUpdate returned error: %v", err)
	}
	if len(updated.Status.Items) != 0 {
		t.Fatalf("status after SvnUpdate is not clean: %+v", updated.Status.Items)
	}

	mustWriteFile(t, filepath.Join(rootDir, "note.txt"), "discard me\n")
	reverted, err := service.SvnRevert(context.Background(), SvnRevertInput{
		RootID: root.ID,
		Path:   "note.txt",
	})
	if err != nil {
		t.Fatalf("SvnRevert returned error: %v", err)
	}
	if len(reverted.Status.Items) != 0 {
		t.Fatalf("status after SvnRevert is not clean: %+v", reverted.Status.Items)
	}
	content, err := os.ReadFile(filepath.Join(rootDir, "note.txt"))
	if err != nil {
		t.Fatalf("read reverted note.txt: %v", err)
	}
	if string(content) != "changed\n" {
		t.Fatalf("reverted content = %q, want changed\\n", content)
	}
}

func TestGetSvnRelatedFileDiffRejectsSymlinkEscape(t *testing.T) {
	root := rootfs.NewRootInfo("test", "test", t.TempDir())
	outside := t.TempDir()
	link := filepath.Join(root.RootPath, "external")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	service := Service{Registry: uploadTestRegistry{root: root}}

	_, err := service.GetSvnRelatedFileDiff(context.Background(), SvnRelatedFileDiffInput{
		RootID:   root.ID,
		RepoPath: link,
		Revision: "1",
		Path:     "note.txt",
	})
	if err == nil || !strings.Contains(err.Error(), "inside the managed root") {
		t.Fatalf("GetSvnRelatedFileDiff error = %v, want symlink escape rejection", err)
	}
}

func TestGetGitDiffUsesRepoPath(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found")
	}
	rootDir := t.TempDir()
	runUsecaseGit(t, rootDir, "init")
	runUsecaseGit(t, rootDir, "config", "user.email", "test@example.com")
	runUsecaseGit(t, rootDir, "config", "user.name", "Test User")
	mustWriteFile(t, filepath.Join(rootDir, "note.txt"), "base\n")
	runUsecaseGit(t, rootDir, "add", "note.txt")
	runUsecaseGit(t, rootDir, "commit", "-m", "initial")
	runUsecaseGit(t, rootDir, "checkout", "-b", "task-1")
	runUsecaseGit(t, rootDir, "checkout", "-")

	worktreeRoot := filepath.Join(rootDir, ".worktree", "task-1")
	runUsecaseGit(t, rootDir, "worktree", "add", worktreeRoot, "task-1")
	mustWriteFile(t, filepath.Join(rootDir, "note.txt"), "main-only\n")
	mustWriteFile(t, filepath.Join(worktreeRoot, "note.txt"), "worktree-only\n")

	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	service := Service{Registry: uploadTestRegistry{root: root}}
	out, err := service.GetGitDiff(context.Background(), GitDiffInput{
		RootID:   root.ID,
		RepoPath: worktreeRoot,
		Path:     "note.txt",
	})
	if err != nil {
		t.Fatalf("GetGitDiff returned error: %v", err)
	}
	if !strings.Contains(out.Diff.Content, "+worktree-only") {
		t.Fatalf("diff content does not contain worktree change:\n%s", out.Diff.Content)
	}
	if strings.Contains(out.Diff.Content, "main-only") {
		t.Fatalf("diff content used main worktree instead of task worktree:\n%s", out.Diff.Content)
	}
}

func TestSendCommandMessagePersistsFinalToolCallAndSuggestion(t *testing.T) {
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := session.NewManager(root)
	registry := &commandTestRegistry{root: root, manager: manager}
	service := Service{Registry: registry}

	created, err := manager.Create(context.Background(), session.CreateInput{
		Type: session.TypeCommand,
		Name: "Command",
	})
	if err != nil {
		t.Fatalf("create command session: %v", err)
	}

	var sawStart, sawFinal, sawDone bool
	err = service.SendMessage(context.Background(), SendMessageInput{
		RootID:  root.ID,
		Key:     created.Key,
		Content: "printf mindfs-command",
		OnUpdate: func(event agenttypes.Event) {
			if event.Type == agenttypes.EventTypeMessageDone {
				sawDone = true
				return
			}
			toolCall, ok := event.Data.(agenttypes.ToolCall)
			if !ok {
				return
			}
			if toolCall.Meta["source"] != "userShell" {
				return
			}
			switch toolCall.Meta["phase"] {
			case "start":
				sawStart = true
			case "final":
				sawFinal = true
				if toolCall.Status != "success" {
					t.Fatalf("final status = %q meta=%#v content=%#v, want success", toolCall.Status, toolCall.Meta, toolCall.Content)
				}
				if len(toolCall.Content) == 0 || !strings.Contains(toolCall.Content[0].Text, "mindfs-command") {
					t.Fatalf("final content = %#v, want command output", toolCall.Content)
				}
			}
		},
	})
	if err != nil {
		t.Fatalf("SendMessage command returned error: %v", err)
	}
	if !sawStart || !sawFinal || !sawDone {
		t.Fatalf("events sawStart=%v sawFinal=%v sawDone=%v", sawStart, sawFinal, sawDone)
	}

	current, err := manager.Get(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if len(current.Exchanges) != 2 {
		t.Fatalf("exchange count = %d, want 2", len(current.Exchanges))
	}
	aux, err := manager.GetExchangeAux(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatalf("get aux: %v", err)
	}
	if len(aux[2]) != 1 || aux[2][0].ToolCall == nil {
		t.Fatalf("aux[2] = %#v, want final command toolcall", aux[2])
	}

	candidates, err := SearchCommandSuggestions(context.Background(), manager, root.ID, "printf", 10)
	if err != nil {
		t.Fatalf("SearchCommandSuggestions: %v", err)
	}
	if len(candidates) != 1 || candidates[0].Name != "printf mindfs-command" {
		t.Fatalf("candidates = %#v", candidates)
	}
}

func TestSendCommandMessageServesToolCallDuringRunAndPersistsBeforeFinal(t *testing.T) {
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := session.NewManager(root)
	registry := &commandTestRegistry{root: root, manager: manager}
	service := Service{Registry: registry}

	created, err := manager.Create(context.Background(), session.CreateInput{
		Type: session.TypeCommand,
		Name: "Command",
	})
	if err != nil {
		t.Fatalf("create command session: %v", err)
	}

	var sawStart, sawFinal bool
	var callID string
	err = service.SendMessage(context.Background(), SendMessageInput{
		RootID:  root.ID,
		Key:     created.Key,
		Content: "printf first-chunk; sleep 0.25; printf second-chunk",
		OnUpdate: func(event agenttypes.Event) {
			toolCall, ok := event.Data.(agenttypes.ToolCall)
			if !ok || toolCall.Meta["source"] != "userShell" {
				return
			}
			callID = toolCall.CallID
			switch toolCall.Meta["phase"] {
			case "start":
				sawStart = true
				live, getErr := manager.GetFullToolCall(context.Background(), created.Key, toolCall.CallID)
				if getErr != nil {
					t.Errorf("GetFullToolCall on start returned error: %v", getErr)
					return
				}
				if live.Status != "running" {
					t.Errorf("GetFullToolCall on start status = %q, want running", live.Status)
				}
			case "stream":
				live, getErr := manager.GetFullToolCall(context.Background(), created.Key, toolCall.CallID)
				if getErr != nil {
					t.Errorf("GetFullToolCall on stream returned error: %v", getErr)
					return
				}
				if len(live.Content) == 0 || !strings.Contains(live.Content[0].Text, "first-chunk") {
					t.Errorf("GetFullToolCall on stream content = %#v, want accumulated output", live.Content)
				}
			case "final":
				sawFinal = true
				live, getErr := manager.GetFullToolCall(context.Background(), created.Key, toolCall.CallID)
				if getErr != nil {
					t.Errorf("GetFullToolCall on final returned error: %v", getErr)
					return
				}
				if live.Status != "success" {
					t.Errorf("GetFullToolCall on final status = %q, want success", live.Status)
				}
				aux, auxErr := manager.GetExchangeAux(context.Background(), created.Key, 0)
				if auxErr != nil {
					t.Errorf("GetExchangeAux on final returned error: %v", auxErr)
					return
				}
				if len(aux[2]) != 1 || aux[2][0].ToolCall == nil || aux[2][0].ToolCall.CallID != toolCall.CallID {
					t.Errorf("aux[2] on final = %#v, want persisted toolcall before final event", aux[2])
				}
			}
		},
	})
	if err != nil {
		t.Fatalf("SendMessage command returned error: %v", err)
	}
	if !sawStart || !sawFinal || callID == "" {
		t.Fatalf("sawStart=%v sawFinal=%v callID=%q", sawStart, sawFinal, callID)
	}

	persisted, err := manager.GetFullToolCall(context.Background(), created.Key, callID)
	if err != nil {
		t.Fatalf("GetFullToolCall after turn returned error: %v", err)
	}
	if len(persisted.Content) == 0 || !strings.Contains(persisted.Content[0].Text, "first-chunk") || !strings.Contains(persisted.Content[0].Text, "second-chunk") {
		t.Fatalf("persisted content = %#v, want full output", persisted.Content)
	}
}

func TestSearchSessionsMultiRootIncludesRootIDs(t *testing.T) {
	ctx := context.Background()
	rootA := rootfs.NewRootInfo("root-a", "Root A", t.TempDir())
	rootB := rootfs.NewRootInfo("root-b", "Root B", t.TempDir())
	managerA := session.NewManager(rootA)
	managerB := session.NewManager(rootB)
	registry := &multiRootSearchTestRegistry{
		roots:    []rootfs.RootInfo{rootA, rootB},
		managers: map[string]*session.Manager{rootA.ID: managerA, rootB.ID: managerB},
	}
	service := Service{Registry: registry}

	if _, err := managerA.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "needle alpha"}); err != nil {
		t.Fatalf("create root A session: %v", err)
	}
	rootBSession, err := managerB.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "beta"})
	if err != nil {
		t.Fatalf("create root B session: %v", err)
	}
	if err := managerB.AddExchangeForAgent(ctx, rootBSession, "user", "content has needle inside", "codex", "", "", ""); err != nil {
		t.Fatalf("add root B exchange: %v", err)
	}

	out, err := service.SearchSessions(ctx, SearchSessionsInput{
		Query:     "needle",
		Limit:     20,
		MultiRoot: true,
	})
	if err != nil {
		t.Fatalf("SearchSessions returned error: %v", err)
	}
	if len(out.Items) != 2 {
		t.Fatalf("items len = %d, want 2: %#v", len(out.Items), out.Items)
	}
	seen := map[string]bool{}
	for _, item := range out.Items {
		seen[item.RootID] = true
	}
	if !seen[rootA.ID] || !seen[rootB.ID] {
		t.Fatalf("root ids = %#v, want %q and %q", seen, rootA.ID, rootB.ID)
	}
}

func TestSearchSessionsMultiRootAppliesGlobalLimit(t *testing.T) {
	ctx := context.Background()
	rootA := rootfs.NewRootInfo("root-a", "Root A", t.TempDir())
	rootB := rootfs.NewRootInfo("root-b", "Root B", t.TempDir())
	managerA := session.NewManager(rootA)
	managerB := session.NewManager(rootB)
	registry := &multiRootSearchTestRegistry{
		roots:    []rootfs.RootInfo{rootA, rootB},
		managers: map[string]*session.Manager{rootA.ID: managerA, rootB.ID: managerB},
	}
	service := Service{Registry: registry}

	if _, err := managerA.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "needle alpha"}); err != nil {
		t.Fatalf("create root A session: %v", err)
	}
	if _, err := managerB.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "needle beta"}); err != nil {
		t.Fatalf("create root B session: %v", err)
	}

	out, err := service.SearchSessions(ctx, SearchSessionsInput{
		Query:     "needle",
		Limit:     1,
		MultiRoot: true,
	})
	if err != nil {
		t.Fatalf("SearchSessions returned error: %v", err)
	}
	if len(out.Items) != 1 {
		t.Fatalf("items len = %d, want 1: %#v", len(out.Items), out.Items)
	}
	if out.Items[0].RootID == "" {
		t.Fatal("first item root id is empty")
	}
}

func TestListSessionsReturnsPinnedSnapshotWithAfterTime(t *testing.T) {
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	now := time.Date(2026, 7, 30, 10, 0, 0, 0, time.UTC)
	manager := session.NewManager(root, session.WithClock(func() time.Time { return now }))
	registry := &commandTestRegistry{root: root, manager: manager}
	service := Service{Registry: registry}

	oldPinned, err := manager.Create(context.Background(), session.CreateInput{Type: session.TypeChat, Name: "Pinned old"})
	if err != nil {
		t.Fatalf("create pinned session: %v", err)
	}
	now = now.Add(1 * time.Minute)
	pinned, err := manager.SetPinned(context.Background(), oldPinned.Key, true)
	if err != nil {
		t.Fatalf("pin session: %v", err)
	}
	afterTime := pinned.UpdatedAt.Add(30 * time.Second)

	now = afterTime.Add(1 * time.Minute)
	fresh, err := manager.Create(context.Background(), session.CreateInput{Type: session.TypeChat, Name: "Fresh"})
	if err != nil {
		t.Fatalf("create fresh session: %v", err)
	}

	out, err := service.ListSessions(context.Background(), ListSessionsInput{
		RootID:    root.ID,
		AfterTime: afterTime,
		Limit:     50,
	})
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if len(out.Sessions) != 1 || out.Sessions[0].Key != fresh.Key {
		t.Fatalf("Sessions = %v, want only fresh %s", usecaseSessionKeys(out.Sessions), fresh.Key)
	}
	if len(out.PinnedSessions) != 1 || out.PinnedSessions[0].Key != oldPinned.Key {
		t.Fatalf("PinnedSessions = %v, want %s", usecaseSessionKeys(out.PinnedSessions), oldPinned.Key)
	}
	if len(out.PinnedKeys) != 1 || out.PinnedKeys[0] != oldPinned.Key {
		t.Fatalf("PinnedKeys = %#v, want [%s]", out.PinnedKeys, oldPinned.Key)
	}
}

func usecaseSessionKeys(items []*session.Session) []string {
	keys := make([]string, 0, len(items))
	for _, item := range items {
		if item != nil {
			keys = append(keys, item.Key)
		}
	}
	return keys
}

func TestSendCommandMessagePersistsCancelledSuggestion(t *testing.T) {
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := session.NewManager(root)
	registry := &commandTestRegistry{root: root, manager: manager}
	service := Service{Registry: registry}

	created, err := manager.Create(context.Background(), session.CreateInput{
		Type: session.TypeCommand,
		Name: "Command",
	})
	if err != nil {
		t.Fatalf("create command session: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	var sawStart, sawCancelled bool
	err = service.SendMessage(ctx, SendMessageInput{
		RootID:  root.ID,
		Key:     created.Key,
		Content: "sleep 10",
		OnUpdate: func(event agenttypes.Event) {
			toolCall, ok := event.Data.(agenttypes.ToolCall)
			if !ok || toolCall.Meta["source"] != "userShell" {
				return
			}
			switch toolCall.Meta["phase"] {
			case "start":
				if !sawStart {
					sawStart = true
					cancel()
				}
			case "final":
				if toolCall.Status == "cancelled" {
					sawCancelled = true
				}
			}
		},
	})
	if err != nil {
		t.Fatalf("SendMessage command returned error: %v", err)
	}
	if !sawStart || !sawCancelled {
		t.Fatalf("events sawStart=%v sawCancelled=%v", sawStart, sawCancelled)
	}

	candidates, err := SearchCommandSuggestions(context.Background(), manager, root.ID, "sleep", 10)
	if err != nil {
		t.Fatalf("SearchCommandSuggestions: %v", err)
	}
	if len(candidates) != 1 || candidates[0].Name != "sleep 10" {
		t.Fatalf("candidates = %#v", candidates)
	}
}

func TestDeleteSessionDeletesSubSessionTree(t *testing.T) {
	ctx := context.Background()
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := session.NewManager(root)
	registry := &commandTestRegistry{root: root, manager: manager}
	service := Service{Registry: registry}

	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "parent"})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}
	child, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, ParentSessionKey: parent.Key, Name: "child"})
	if err != nil {
		t.Fatalf("create child: %v", err)
	}
	grandchild, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, ParentSessionKey: child.Key, Name: "grandchild"})
	if err != nil {
		t.Fatalf("create grandchild: %v", err)
	}
	sibling, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "sibling"})
	if err != nil {
		t.Fatalf("create sibling: %v", err)
	}

	if _, err := service.DeleteSession(ctx, DeleteSessionInput{RootID: root.ID, Key: parent.Key}); err != nil {
		t.Fatalf("delete parent: %v", err)
	}
	for _, deleted := range []*session.Session{parent, child, grandchild} {
		if _, err := manager.Get(ctx, deleted.Key, 0); err == nil {
			t.Fatalf("session %s still exists", deleted.Key)
		}
	}
	if _, err := manager.Get(ctx, sibling.Key, 0); err != nil {
		t.Fatalf("sibling should remain: %v", err)
	}
}

func TestDeleteSessionKeepsChildrenAsIndependentSessions(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := session.NewManager(root)
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "parent"})
	if err != nil {
		t.Fatal(err)
	}
	child, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, ParentSessionKey: parent.Key, ParentToolCallID: "tool", Source: `{"type":"fork"}`, Name: "child"})
	if err != nil {
		t.Fatal(err)
	}
	grandchild, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, ParentSessionKey: child.Key, Name: "grandchild"})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.AddExchangeForAgent(ctx, child, "user", "keep this history", "codex", "", "", ""); err != nil {
		t.Fatal(err)
	}
	registry := &sessionCleanupRegistry{commandTestRegistry: &commandTestRegistry{root: root, manager: manager}}
	registry.cleanup = func(_ context.Context, _ string, keys []string) ([]string, error) {
		if len(keys) != 1 || keys[0] != parent.Key {
			t.Fatalf("cleanup keys: %v", keys)
		}
		return []string{child.Key}, nil
	}
	service := Service{Registry: registry}
	if _, err := service.DeleteSession(ctx, DeleteSessionInput{RootID: root.ID, Key: parent.Key, KeepChildren: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Get(ctx, parent.Key, 0); err == nil {
		t.Fatal("parent still exists")
	}
	// Verify both the live manager and persisted metadata, including later writes.
	if _, err := manager.Rename(ctx, child.Key, "kept child"); err != nil {
		t.Fatal(err)
	}
	for _, reader := range []*session.Manager{manager, session.NewManager(root)} {
		kept, err := reader.Get(ctx, child.Key, 0)
		if err != nil {
			t.Fatal(err)
		}
		if kept.ParentSessionKey != "" || kept.ParentToolCallID != "" || kept.Source != child.Source || len(kept.Exchanges) != 1 {
			t.Fatalf("incorrect retained child: %+v", kept)
		}
		nested, err := reader.Get(ctx, grandchild.Key, 0)
		if err != nil || nested.ParentSessionKey != child.Key {
			t.Fatalf("grandchild hierarchy lost: %+v %v", nested, err)
		}
	}
}

func TestSubSessionSyntheticDonePersistsPartialResponse(t *testing.T) {
	ctx := context.Background()
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := session.NewManager(root)
	child, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "codex", Name: "child"})
	if err != nil {
		t.Fatalf("create child: %v", err)
	}
	runtime := &fakeUsecaseAgentSession{id: "sub-thread"}
	var sawDone bool
	markDone := attachBackgroundSessionUpdates(ctx, subagentSessionInput{
		RootID:      root.ID,
		Agent:       "codex",
		Mode:        "default",
		Effort:      "medium",
		FastService: "off",
		Manager:     manager,
		OnUpdate: func(sessionKey string, update agenttypes.Event) {
			if sessionKey == child.Key && update.Type == agenttypes.EventTypeMessageDone {
				sawDone = true
			}
		},
	}, child, runtime)

	runtime.emit(agenttypes.Event{Type: agenttypes.EventTypeMessageChunk, Data: agenttypes.MessageChunk{Content: "partial response"}})
	markDone()

	loaded, err := manager.Get(ctx, child.Key, 0)
	if err != nil {
		t.Fatalf("get child: %v", err)
	}
	if len(loaded.Exchanges) != 1 {
		t.Fatalf("exchanges = %d, want 1", len(loaded.Exchanges))
	}
	if loaded.Exchanges[0].Content != "partial response" {
		t.Fatalf("content = %q", loaded.Exchanges[0].Content)
	}
	if !sawDone {
		t.Fatalf("synthetic done was not emitted")
	}
}

func TestAttachBackgroundSessionUpdatesGroupsThoughtAcrossProgress(t *testing.T) {
	ctx := context.Background()
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := session.NewManager(root)
	child, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "child"})
	if err != nil {
		t.Fatalf("create child: %v", err)
	}
	runtime := &fakeUsecaseAgentSession{id: "sub-thread"}
	markDone := attachBackgroundSessionUpdates(ctx, subagentSessionInput{
		RootID:      root.ID,
		Agent:       "claude",
		Mode:        "default",
		Effort:      "medium",
		FastService: "off",
		Manager:     manager,
	}, child, runtime)

	runtime.emit(agenttypes.Event{Type: agenttypes.EventTypeThoughtChunk, Data: agenttypes.ThoughtChunk{Content: "first "}})
	// Task progress heartbeats are not visible transcript boundaries.
	runtime.emit(agenttypes.Event{Type: agenttypes.EventTypeToolUpdate, Data: agenttypes.ToolCall{
		CallID:  "task-1",
		Status:  "running",
		Kind:    agenttypes.ToolKindTask,
		RawType: "claude_task",
		Meta:    map[string]any{"subtype": "task_progress"},
	}})
	runtime.emit(agenttypes.Event{Type: agenttypes.EventTypeThoughtChunk, Data: agenttypes.ThoughtChunk{Content: "second"}})
	// A new tool card is a real boundary.
	runtime.emit(agenttypes.Event{Type: agenttypes.EventTypeToolCall, Data: agenttypes.ToolCall{
		CallID:  "tool-2",
		Title:   "Read",
		Status:  "running",
		Kind:    agenttypes.ToolKindRead,
		RawType: "tool_use",
	}})
	runtime.emit(agenttypes.Event{Type: agenttypes.EventTypeThoughtChunk, Data: agenttypes.ThoughtChunk{Content: "third"}})
	markDone()

	aux, err := manager.GetExchangeAux(ctx, child.Key, 0)
	if err != nil {
		t.Fatalf("get aux: %v", err)
	}
	thoughts := make([]string, 0, 2)
	for _, items := range aux {
		for _, item := range items {
			if strings.TrimSpace(item.Thought) != "" {
				thoughts = append(thoughts, item.Thought)
			}
		}
	}
	if len(thoughts) != 2 {
		t.Fatalf("thought blocks = %#v, want 2", thoughts)
	}
	if thoughts[0] != "first second" || thoughts[1] != "third" {
		t.Fatalf("thought blocks = %#v, want grouped across progress updates", thoughts)
	}
}

func TestClaudeSubagentRouterRoutesThoughtChunkToChild(t *testing.T) {
	ctx := context.Background()
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := session.NewManager(root)
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "parent"})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}

	var created *session.Session
	router := newClaudeSubagentRouter(subagentSessionInput{
		RootID:  root.ID,
		Parent:  parent,
		Agent:   "claude",
		Manager: manager,
		OnCreated: func(child *session.Session) {
			created = child
		},
	})
	if consumed := router.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeThoughtChunk,
		Data: agenttypes.ThoughtChunk{Content: "child thought", ParentToolUseID: "tool-1"},
	}); !consumed {
		t.Fatal("subagent thought chunk was not consumed")
	}
	if created == nil {
		t.Fatal("child session was not created from thought chunk")
	}
	if consumed := router.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageDone,
		Data: agenttypes.MessageDone{ParentToolUseID: "tool-1"},
	}); !consumed {
		t.Fatal("subagent done was not consumed")
	}

	aux, err := manager.GetExchangeAux(ctx, created.Key, 0)
	if err != nil {
		t.Fatalf("get child aux: %v", err)
	}
	found := false
	for _, items := range aux {
		for _, item := range items {
			if item.Thought == "child thought" {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("child thought aux = %#v", aux)
	}
}

func TestClaudeSubagentRouterCreatesChildSessionAndRoutesChunks(t *testing.T) {
	ctx := context.Background()
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := session.NewManager(root)
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "parent"})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}

	var created *session.Session
	var sawDone bool
	router := newClaudeSubagentRouter(subagentSessionInput{
		RootID:  root.ID,
		Parent:  parent,
		Agent:   "claude",
		Model:   "sonnet",
		Mode:    "default",
		Effort:  "medium",
		Manager: manager,
		OnCreated: func(child *session.Session) {
			created = child
		},
		OnUpdate: func(sessionKey string, update agenttypes.Event) {
			if created != nil && sessionKey == created.Key && update.Type == agenttypes.EventTypeMessageDone {
				sawDone = true
			}
		},
	})

	parentTask := agenttypes.ToolCall{
		CallID:  "tool-1",
		Title:   "Review changes",
		Status:  "running",
		Kind:    agenttypes.ToolKindTask,
		RawType: "claude_task",
		Meta: map[string]any{
			"parentToolUseId": "tool-1",
			"taskId":          "task-1",
			"taskDescription": "Review changes",
		},
	}
	if consumed := router.Handle(ctx, agenttypes.Event{Type: agenttypes.EventTypeToolCall, Data: parentTask}); consumed {
		t.Fatalf("parent task lifecycle should not be consumed")
	}
	if created != nil {
		t.Fatalf("parent task lifecycle should not create child")
	}

	if consumed := router.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageChunk,
		Data: agenttypes.MessageChunk{
			Content:         "child response",
			ParentToolUseID: "tool-1",
			TaskID:          "task-1",
		},
	}); !consumed {
		t.Fatalf("subagent chunk was not consumed")
	}
	if created == nil {
		t.Fatalf("child session was not created")
	}
	if created.ParentSessionKey != parent.Key || created.ParentToolCallID != "tool-1" {
		t.Fatalf("created child parent fields = %#v", created)
	}
	if consumed := router.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageDone,
		Data: agenttypes.MessageDone{ParentToolUseID: "tool-1", TaskID: "task-1"},
	}); !consumed {
		t.Fatalf("subagent done was not consumed")
	}

	loaded, err := manager.Get(ctx, created.Key, 0)
	if err != nil {
		t.Fatalf("get child: %v", err)
	}
	if len(loaded.Exchanges) != 1 || loaded.Exchanges[0].Content != "child response" {
		t.Fatalf("child exchanges = %#v", loaded.Exchanges)
	}
	if !sawDone {
		t.Fatalf("sub session done update was not emitted")
	}
}

func TestClaudeSubagentRouterSeedsPromptAsUserExchange(t *testing.T) {
	ctx := context.Background()
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := session.NewManager(root)
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "parent"})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}

	var created *session.Session
	router := newClaudeSubagentRouter(subagentSessionInput{
		RootID:  root.ID,
		Parent:  parent,
		Agent:   "claude",
		Mode:    "default",
		Effort:  "medium",
		Manager: manager,
		OnCreated: func(child *session.Session) {
			created = child
		},
	})

	parentTask := agenttypes.ToolCall{
		CallID:  "tool-1",
		Title:   "Review changes",
		Status:  "running",
		Kind:    agenttypes.ToolKindTask,
		RawType: "tool_use",
		Meta: map[string]any{
			"prompt":      "Review the staged diff and report issues.",
			"description": "Review changes",
		},
	}
	if consumed := router.Handle(ctx, agenttypes.Event{Type: agenttypes.EventTypeToolCall, Data: parentTask}); consumed {
		t.Fatal("parent task call should not be consumed")
	}
	if created != nil {
		t.Fatal("parent task call should not create child")
	}

	if consumed := router.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageChunk,
		Data: agenttypes.MessageChunk{Content: "child response", ParentToolUseID: "tool-1"},
	}); !consumed {
		t.Fatal("subagent chunk was not consumed")
	}
	if created == nil {
		t.Fatal("child session was not created")
	}
	if consumed := router.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageDone,
		Data: agenttypes.MessageDone{ParentToolUseID: "tool-1"},
	}); !consumed {
		t.Fatal("subagent done was not consumed")
	}

	loaded, err := manager.Get(ctx, created.Key, 0)
	if err != nil {
		t.Fatalf("get child: %v", err)
	}
	if len(loaded.Exchanges) != 2 {
		t.Fatalf("child exchanges = %#v, want user + agent", loaded.Exchanges)
	}
	if loaded.Exchanges[0].Role != "user" || loaded.Exchanges[0].Content != "Review the staged diff and report issues." {
		t.Fatalf("seeded user exchange = %#v", loaded.Exchanges[0])
	}
	if loaded.Exchanges[1].Role != "agent" || loaded.Exchanges[1].Content != "child response" {
		t.Fatalf("agent exchange = %#v", loaded.Exchanges[1])
	}
}

func TestClaudeSubagentRouterDoesNotCreateChildFromTaskIDOnly(t *testing.T) {
	ctx := context.Background()
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := session.NewManager(root)
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "parent"})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}

	var createdCount int
	router := newClaudeSubagentRouter(subagentSessionInput{
		RootID:  root.ID,
		Parent:  parent,
		Agent:   "claude",
		Manager: manager,
		OnCreated: func(*session.Session) {
			createdCount++
		},
	})

	taskOnly := agenttypes.ToolCall{
		CallID:  "task-opaque-id",
		Title:   "Task progress",
		Status:  "running",
		Kind:    agenttypes.ToolKindTask,
		RawType: "claude_task",
		Meta: map[string]any{
			"taskId": "task-opaque-id",
		},
	}
	if consumed := router.Handle(ctx, agenttypes.Event{Type: agenttypes.EventTypeToolUpdate, Data: taskOnly}); consumed {
		t.Fatalf("task lifecycle should stay on parent")
	}
	if createdCount != 0 {
		t.Fatalf("createdCount = %d, want 0", createdCount)
	}

	if consumed := router.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageChunk,
		Data: agenttypes.MessageChunk{Content: "orphan task text", TaskID: "task-opaque-id"},
	}); consumed {
		t.Fatalf("task-id-only chunk should not create child")
	}
	if createdCount != 0 {
		t.Fatalf("createdCount after task chunk = %d, want 0", createdCount)
	}

	if consumed := router.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageChunk,
		Data: agenttypes.MessageChunk{
			Content:         "subagent text",
			ParentToolUseID: "call_e365874817b34ca79e665ee9",
			TaskID:          "task-opaque-id",
		},
	}); !consumed {
		t.Fatalf("parent-tool-use chunk should create child")
	}
	if createdCount != 1 {
		t.Fatalf("createdCount after parent chunk = %d, want 1", createdCount)
	}
}

func TestClaudeSubagentRouterIgnoresToolProgressUpdateWithoutChild(t *testing.T) {
	ctx := context.Background()
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := session.NewManager(root)
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "parent"})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}

	var createdCount int
	router := newClaudeSubagentRouter(subagentSessionInput{
		RootID:  root.ID,
		Parent:  parent,
		Agent:   "claude",
		Manager: manager,
		OnCreated: func(*session.Session) {
			createdCount++
		},
	})

	heartbeat := agenttypes.ToolCall{
		CallID: "call_00_AT1DtZL8sY6waNB01TLv1120-heartbeat-0",
		Title:  "Bash",
		Status: "running",
		Kind:   agenttypes.ToolKindExecute,
		Meta:   map[string]any{"parentToolUseId": "call_00_AT1DtZL8sY6waNB01TLv1120"},
	}
	if consumed := router.Handle(ctx, agenttypes.Event{Type: agenttypes.EventTypeToolUpdate, Data: heartbeat}); consumed {
		t.Fatal("tool progress heartbeat should not be routed to a subagent")
	}
	if createdCount != 0 {
		t.Fatalf("createdCount = %d, want 0", createdCount)
	}
}

func TestClaudeSubagentRouterRoutesTaskNotificationSummaryAndKeepsParentUpdate(t *testing.T) {
	ctx := context.Background()
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := session.NewManager(root)
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "parent"})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}

	var created *session.Session
	var sawDone bool
	router := newClaudeSubagentRouter(subagentSessionInput{
		RootID:  root.ID,
		Parent:  parent,
		Agent:   "claude",
		Manager: manager,
		OnCreated: func(child *session.Session) {
			created = child
		},
		OnUpdate: func(sessionKey string, update agenttypes.Event) {
			if created != nil && sessionKey == created.Key && update.Type == agenttypes.EventTypeMessageDone {
				sawDone = true
			}
		},
	})

	if consumed := router.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageChunk,
		Data: agenttypes.MessageChunk{
			Content:         "working",
			ParentToolUseID: "tool-1",
			TaskID:          "task-1",
		},
	}); !consumed {
		t.Fatalf("subagent chunk was not consumed")
	}

	notification := agenttypes.ToolCall{
		CallID:  "tool-1",
		Title:   "done: printed hi",
		Status:  "complete",
		Kind:    agenttypes.ToolKindTask,
		RawType: "claude_task",
		Meta: map[string]any{
			"parentToolUseId": "tool-1",
			"taskId":          "task-1",
			"subtype":         "task_notification",
			"summary":         "done: printed hi",
		},
	}
	if consumed := router.Handle(ctx, agenttypes.Event{Type: agenttypes.EventTypeToolUpdate, Data: notification}); consumed {
		t.Fatalf("terminal task update should still be visible on parent")
	}

	loaded, err := manager.Get(ctx, created.Key, 0)
	if err != nil {
		t.Fatalf("get child: %v", err)
	}
	if len(loaded.Exchanges) != 1 || loaded.Exchanges[0].Content != "workingdone: printed hi" {
		t.Fatalf("child exchanges = %#v", loaded.Exchanges)
	}
	if !sawDone {
		t.Fatalf("sub session done update was not emitted")
	}
}

func TestClaudeSubagentTerminalSummaryNotDuplicatedAfterStreamedFinalText(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := session.NewManager(root)
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "parent"})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}

	var created *session.Session
	router := newClaudeSubagentRouter(subagentSessionInput{
		RootID:  root.ID,
		Parent:  parent,
		Agent:   "claude",
		Manager: manager,
		OnCreated: func(child *session.Session) {
			created = child
		},
	})

	if consumed := router.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageChunk,
		Data: agenttypes.MessageChunk{
			Content:         "B woke up",
			ParentToolUseID: "tool-1",
			TaskID:          "task-1",
		},
	}); !consumed {
		t.Fatal("subagent chunk was not consumed")
	}

	notification := agenttypes.ToolCall{
		CallID:  "tool-1",
		Title:   "B woke up",
		Status:  "complete",
		Kind:    agenttypes.ToolKindTask,
		RawType: "claude_task",
		Meta: map[string]any{
			"parentToolUseId": "tool-1",
			"taskId":          "task-1",
			"subtype":         "task_notification",
			"summary":         "B woke up",
		},
	}
	if consumed := router.Handle(ctx, agenttypes.Event{Type: agenttypes.EventTypeToolUpdate, Data: notification}); consumed {
		t.Fatal("terminal task update should still be visible on parent")
	}

	loaded, err := manager.Get(ctx, created.Key, 0)
	if err != nil {
		t.Fatalf("get child: %v", err)
	}
	if len(loaded.Exchanges) != 1 || loaded.Exchanges[0].Content != "B woke up" {
		t.Fatalf("child exchanges = %#v, want single streamed final text without duplicated summary", loaded.Exchanges)
	}
}

func testSubagentContextUpdate(parentToolUseID string, used, output int) agenttypes.Event {
	cacheRead := 600
	cacheWrite := 0
	return agenttypes.Event{
		Type: agenttypes.EventTypeContextUpdate,
		Data: agenttypes.ContextUpdate{
			ContextWindow: agenttypes.ContextWindow{TotalTokens: used},
			TokenUsage: &agenttypes.TokenUsage{
				InputTokens:      used,
				OutputTokens:     output,
				CacheReadTokens:  &cacheRead,
				CacheWriteTokens: &cacheWrite,
			},
			ParentToolUseID: parentToolUseID,
		},
	}
}

func testParentTaskCall(callID, prompt string) agenttypes.ToolCall {
	return agenttypes.ToolCall{
		CallID:  callID,
		Title:   "Do work",
		Status:  "running",
		Kind:    agenttypes.ToolKindTask,
		RawType: "tool_use",
		Meta:    map[string]any{"prompt": prompt},
	}
}

func TestClaudeSubagentRouterBuffersContextUpdateUntilChildExists(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := session.NewManager(root)
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "parent"})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}

	var created *session.Session
	var childEvents []agenttypes.Event
	router := newClaudeSubagentRouter(subagentSessionInput{
		RootID:  root.ID,
		Parent:  parent,
		Agent:   "claude",
		Manager: manager,
		OnCreated: func(child *session.Session) {
			created = child
		},
		OnUpdate: func(sessionKey string, update agenttypes.Event) {
			if created != nil && sessionKey == created.Key {
				childEvents = append(childEvents, update)
			}
		},
	})

	if consumed := router.Handle(ctx, agenttypes.Event{Type: agenttypes.EventTypeToolCall, Data: testParentTaskCall("tool-1", "do it")}); consumed {
		t.Fatal("parent task call should not be consumed")
	}
	if consumed := router.Handle(ctx, testSubagentContextUpdate("tool-1", 500, 40)); !consumed {
		t.Fatal("context update should be consumed")
	}
	if created != nil {
		t.Fatal("context update alone must not create a child")
	}
	if len(childEvents) != 0 {
		t.Fatalf("child events before creation = %#v", childEvents)
	}

	if consumed := router.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageChunk,
		Data: agenttypes.MessageChunk{Content: "working", ParentToolUseID: "tool-1"},
	}); !consumed {
		t.Fatal("subagent chunk was not consumed")
	}
	if created == nil {
		t.Fatal("child session was not created")
	}
	if len(childEvents) != 2 {
		t.Fatalf("child events = %#v, want buffered context + chunk", childEvents)
	}
	if childEvents[0].Type != agenttypes.EventTypeContextUpdate || childEvents[1].Type != agenttypes.EventTypeMessageChunk {
		t.Fatalf("child events = %#v", childEvents)
	}
}

func TestClaudeSubagentRouterPersistsContextAndTokenUsage(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := session.NewManager(root)
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "parent"})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}

	var created *session.Session
	var done *agenttypes.MessageDone
	router := newClaudeSubagentRouter(subagentSessionInput{
		RootID:  root.ID,
		Parent:  parent,
		Agent:   "claude",
		Manager: manager,
		OnCreated: func(child *session.Session) {
			created = child
		},
		OnUpdate: func(sessionKey string, update agenttypes.Event) {
			if update.Type != agenttypes.EventTypeMessageDone {
				return
			}
			if data, ok := update.Data.(agenttypes.MessageDone); ok {
				copy := data
				done = &copy
			}
		},
	})

	if consumed := router.Handle(ctx, agenttypes.Event{Type: agenttypes.EventTypeToolCall, Data: testParentTaskCall("tool-1", "do it")}); consumed {
		t.Fatal("parent task call should not be consumed")
	}
	if consumed := router.Handle(ctx, testSubagentContextUpdate("tool-1", 777, 33)); !consumed {
		t.Fatal("context update should be consumed")
	}
	if consumed := router.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageChunk,
		Data: agenttypes.MessageChunk{Content: "working", ParentToolUseID: "tool-1"},
	}); !consumed {
		t.Fatal("subagent chunk was not consumed")
	}

	notification := agenttypes.ToolCall{
		CallID:  "tool-1",
		Title:   "done",
		Status:  "complete",
		Kind:    agenttypes.ToolKindTask,
		RawType: "claude_task",
		Meta: map[string]any{
			"parentToolUseId": "tool-1",
			"subtype":         "task_notification",
			"summary":         "done",
		},
	}
	if consumed := router.Handle(ctx, agenttypes.Event{Type: agenttypes.EventTypeToolUpdate, Data: notification}); consumed {
		t.Fatal("terminal task update should still be visible on parent")
	}

	loaded, err := manager.Get(ctx, created.Key, 0)
	if err != nil {
		t.Fatalf("get child: %v", err)
	}
	if len(loaded.Exchanges) != 2 {
		t.Fatalf("child exchanges = %#v, want user + agent", loaded.Exchanges)
	}
	if loaded.Exchanges[0].Role != "user" || loaded.Exchanges[0].Content != "do it" {
		t.Fatalf("seeded user exchange = %#v", loaded.Exchanges[0])
	}
	agentExchange := loaded.Exchanges[1]
	if agentExchange.Role != "agent" || agentExchange.Content != "workingdone" {
		t.Fatalf("agent exchange = %#v", agentExchange)
	}
	if agentExchange.TokenUsage == nil || agentExchange.TokenUsage.InputTokens != 777 || agentExchange.TokenUsage.OutputTokens != 33 {
		t.Fatalf("agent token usage = %#v", agentExchange.TokenUsage)
	}
	if agentExchange.TokenUsage.CacheReadTokens == nil || *agentExchange.TokenUsage.CacheReadTokens != 600 {
		t.Fatalf("agent cache read = %#v", agentExchange.TokenUsage.CacheReadTokens)
	}
	wantContext := agenttypes.ContextWindow{TotalTokens: 777}
	if loaded.LastContextWindow != wantContext {
		t.Fatalf("LastContextWindow = %#v, want %#v", loaded.LastContextWindow, wantContext)
	}
	if done == nil || done.TokenUsage == nil || done.TokenUsage.OutputTokens != 33 || done.ContextWindow.TotalTokens != 777 {
		t.Fatalf("done event = %#v", done)
	}
}

func TestClaudeSubagentRouterFinishAllPersistsUsage(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := session.NewManager(root)
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "parent"})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}

	var created *session.Session
	var done *agenttypes.MessageDone
	router := newClaudeSubagentRouter(subagentSessionInput{
		RootID:  root.ID,
		Parent:  parent,
		Agent:   "claude",
		Manager: manager,
		OnCreated: func(child *session.Session) {
			created = child
		},
		OnUpdate: func(sessionKey string, update agenttypes.Event) {
			if update.Type != agenttypes.EventTypeMessageDone {
				return
			}
			if data, ok := update.Data.(agenttypes.MessageDone); ok {
				copy := data
				done = &copy
			}
		},
	})

	if consumed := router.Handle(ctx, agenttypes.Event{Type: agenttypes.EventTypeToolCall, Data: testParentTaskCall("tool-1", "do it")}); consumed {
		t.Fatal("parent task call should not be consumed")
	}
	if consumed := router.Handle(ctx, testSubagentContextUpdate("tool-1", 900, 12)); !consumed {
		t.Fatal("context update should be consumed")
	}
	if consumed := router.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageChunk,
		Data: agenttypes.MessageChunk{Content: "working", ParentToolUseID: "tool-1"},
	}); !consumed {
		t.Fatal("subagent chunk was not consumed")
	}
	router.FinishAll()

	loaded, err := manager.Get(ctx, created.Key, 0)
	if err != nil {
		t.Fatalf("get child: %v", err)
	}
	if len(loaded.Exchanges) != 2 {
		t.Fatalf("child exchanges = %#v, want user + agent", loaded.Exchanges)
	}
	if loaded.Exchanges[1].TokenUsage == nil || loaded.Exchanges[1].TokenUsage.OutputTokens != 12 {
		t.Fatalf("agent token usage = %#v", loaded.Exchanges[1].TokenUsage)
	}
	if loaded.LastContextWindow.TotalTokens != 900 {
		t.Fatalf("LastContextWindow = %#v", loaded.LastContextWindow)
	}
	if done == nil || done.ContextWindow.TotalTokens != 900 || done.TokenUsage == nil || done.TokenUsage.OutputTokens != 12 {
		t.Fatalf("finish done event = %#v", done)
	}

	// A late child update is consumed, not leaked to the parent, and does not
	// persist a second exchange.
	if consumed := router.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageDone,
		Data: agenttypes.MessageDone{ParentToolUseID: "tool-1"},
	}); !consumed {
		t.Fatal("late child done should be consumed")
	}
	loaded, err = manager.Get(ctx, created.Key, 0)
	if err != nil {
		t.Fatalf("get child: %v", err)
	}
	if len(loaded.Exchanges) != 2 {
		t.Fatalf("late done added an exchange: %#v", loaded.Exchanges)
	}
}

func TestDedupeExchangeAuxBufferMergesDuplicateToolCalls(t *testing.T) {
	items := []session.ExchangeAux{
		{
			Seq:  1,
			Line: 0,
			ToolCall: &agenttypes.ToolCall{
				CallID:  "call-1",
				Title:   "Print hi",
				Status:  "running",
				Kind:    agenttypes.ToolKindTask,
				RawType: "tool_use",
				Content: []agenttypes.ToolCallContentItem{{Type: "text", Text: "prompt body"}},
				Meta:    map[string]any{"prompt": "prompt body"},
			},
		},
		{
			Seq:  1,
			Line: 0,
			ToolCall: &agenttypes.ToolCall{
				CallID:  "call-1",
				Status:  "running",
				Kind:    agenttypes.ToolKindTask,
				RawType: "claude_task",
				Meta:    map[string]any{"lastToolName": "Bash"},
			},
		},
	}

	got := dedupeExchangeAuxBuffer(items)
	if len(got) != 1 || got[0].ToolCall == nil {
		t.Fatalf("deduped items = %#v, want one toolcall", got)
	}
	toolCall := got[0].ToolCall
	if toolCall.Title != "Print hi" || toolCall.RawType != "claude_task" {
		t.Fatalf("toolCall latest fields = %#v", toolCall)
	}
	if len(toolCall.Content) != 1 || toolCall.Content[0].Text != "prompt body" {
		t.Fatalf("toolCall content = %#v, want original prompt body", toolCall.Content)
	}
	if toolCall.Meta["prompt"] != "prompt body" || toolCall.Meta["lastToolName"] != "Bash" {
		t.Fatalf("toolCall meta = %#v", toolCall.Meta)
	}
}

func TestDedupeExchangeAuxBufferKeepsToolCallsAtInvocationPosition(t *testing.T) {
	items := []session.ExchangeAux{
		{Seq: 1, ToolCall: &agenttypes.ToolCall{CallID: "call-a", Title: "Pull log A", Status: "running", Kind: agenttypes.ToolKindExecute}},
		{Seq: 1, ToolCall: &agenttypes.ToolCall{CallID: "call-b", Title: "Pull log B", Status: "running", Kind: agenttypes.ToolKindExecute}},
		{Seq: 1, Thought: "All failed with exit code1"},
		{Seq: 1, ToolCall: &agenttypes.ToolCall{
			CallID:  "call-b",
			Status:  "complete",
			Kind:    agenttypes.ToolKindExecute,
			Content: []agenttypes.ToolCallContentItem{{Type: "text", Text: "B output"}},
		}},
		{Seq: 1, ToolCall: &agenttypes.ToolCall{
			CallID:  "call-a",
			Status:  "complete",
			Kind:    agenttypes.ToolKindExecute,
			Content: []agenttypes.ToolCallContentItem{{Type: "text", Text: "A output"}},
		}},
	}

	got := dedupeExchangeAuxBuffer(items)
	if len(got) != 3 {
		t.Fatalf("deduped items = %#v, want two tool calls followed by the thought", got)
	}
	if got[0].ToolCall == nil || got[0].ToolCall.CallID != "call-a" ||
		got[0].ToolCall.Status != "complete" || len(got[0].ToolCall.Content) != 1 ||
		got[0].ToolCall.Content[0].Text != "A output" {
		t.Fatalf("first item = %#v, want completed call-a at its invocation slot", got[0].ToolCall)
	}
	if got[1].ToolCall == nil || got[1].ToolCall.CallID != "call-b" ||
		got[1].ToolCall.Status != "complete" || len(got[1].ToolCall.Content) != 1 ||
		got[1].ToolCall.Content[0].Text != "B output" {
		t.Fatalf("second item = %#v, want completed call-b at its invocation slot", got[1].ToolCall)
	}
	if got[2].Thought != "All failed with exit code1" {
		t.Fatalf("third item = %#v, want the thought that followed the calls", got[2])
	}
}

func TestDedupeExchangeAuxBufferMergesTaskCreateAndUpdateByCallID(t *testing.T) {
	items := []session.ExchangeAux{
		{
			Seq:  1,
			Line: 0,
			ToolCall: &agenttypes.ToolCall{
				CallID: "claude-task-list:7",
				Title:  "检查 git 状态",
				Status: "running",
				Kind:   agenttypes.ToolKindTask,
				Meta: map[string]any{
					"toolUseId": "call-create-1",
					"taskId":    "7",
					"taskTool":  "TaskCreate",
				},
			},
		},
		{
			Seq:  1,
			Line: 0,
			ToolCall: &agenttypes.ToolCall{
				CallID: "claude-task-list:7",
				Status: "complete",
				Kind:   agenttypes.ToolKindTask,
				Meta: map[string]any{
					"toolUseId":   "call-update-1",
					"taskId":      "7",
					"taskStatus":  "complete",
					"taskTool":    "TaskUpdate",
					"updatedOnly": true,
				},
			},
		},
	}

	got := dedupeExchangeAuxBuffer(items)
	if len(got) != 1 || got[0].ToolCall == nil {
		t.Fatalf("deduped items = %#v, want one toolcall", got)
	}
	if got[0].ToolCall.CallID != "claude-task-list:7" {
		t.Fatalf("callID = %q, want real task call id", got[0].ToolCall.CallID)
	}
	if got[0].ToolCall.Title != "检查 git 状态" {
		t.Fatalf("title = %q, want original create title", got[0].ToolCall.Title)
	}
	if got[0].ToolCall.Status != "complete" {
		t.Fatalf("status = %q, want latest task status", got[0].ToolCall.Status)
	}
	if got[0].ToolCall.Meta["taskId"] != "7" || got[0].ToolCall.Meta["taskTool"] != "TaskCreate" || got[0].ToolCall.Meta["updatedOnly"] != true {
		t.Fatalf("meta = %#v, want merged task metadata", got[0].ToolCall.Meta)
	}
}

func TestDedupeExchangeAuxBufferKeepsLatestTodoState(t *testing.T) {
	items := []session.ExchangeAux{
		{
			Seq:  1,
			Line: 0,
			ToolCall: &agenttypes.ToolCall{
				CallID: "todo-call-1",
				Title:  "todos",
				Status: "running",
				Kind:   agenttypes.ToolKindTodo,
				Content: []agenttypes.ToolCallContentItem{{
					Type: "text",
					Text: "- [ ] first",
				}},
			},
		},
		{
			Seq:  1,
			Line: 0,
			ToolCall: &agenttypes.ToolCall{
				CallID: "todo-call-2",
				Title:  "todos",
				Status: "running",
				Kind:   agenttypes.ToolKindTodo,
				Content: []agenttypes.ToolCallContentItem{{
					Type: "text",
					Text: "- [x] first\n- [ ] second",
				}},
			},
		},
		{
			Seq:  1,
			Line: 0,
			Todo: &agenttypes.TodoUpdate{
				Items: []agenttypes.TodoItem{{Content: "codex final", Status: "completed"}},
			},
		},
	}

	got := dedupeExchangeAuxBuffer(items)
	if len(got) != 1 || got[0].Todo == nil {
		t.Fatalf("deduped items = %#v, want latest codex todo", got)
	}
	if got[0].Todo.Items[0].Content != "codex final" {
		t.Fatalf("todo = %#v, want latest state", got[0].Todo)
	}
}

func TestDedupeExchangeAuxBufferMergesDuplicateTodoToolCallBeforeKeepingLatest(t *testing.T) {
	items := []session.ExchangeAux{
		{
			Seq:  1,
			Line: 0,
			ToolCall: &agenttypes.ToolCall{
				CallID: "todo-call-1",
				Title:  "todos",
				Status: "running",
				Kind:   agenttypes.ToolKindTodo,
				Content: []agenttypes.ToolCallContentItem{{
					Type: "text",
					Text: "- [ ] first",
				}},
			},
		},
		{
			Seq:  1,
			Line: 0,
			ToolCall: &agenttypes.ToolCall{
				CallID: "todo-call-1",
				Status: "complete",
				Kind:   agenttypes.ToolKindTodo,
			},
		},
	}

	got := dedupeExchangeAuxBuffer(items)
	if len(got) != 1 || got[0].ToolCall == nil {
		t.Fatalf("deduped items = %#v, want one todo toolcall", got)
	}
	if got[0].ToolCall.Status != "complete" {
		t.Fatalf("status = %q, want complete", got[0].ToolCall.Status)
	}
	if len(got[0].ToolCall.Content) != 1 || got[0].ToolCall.Content[0].Text != "- [ ] first" {
		t.Fatalf("content = %#v, want merged original content", got[0].ToolCall.Content)
	}
}

func TestShouldPersistToolCallAuxSkipsClaudeTaskProgress(t *testing.T) {
	if shouldPersistToolCallAux(agenttypes.ToolCall{
		CallID:  "call-1",
		Kind:    agenttypes.ToolKindTask,
		RawType: "claude_task",
		Meta:    map[string]any{"subtype": "task_progress"},
	}) {
		t.Fatalf("claude task progress should not persist")
	}
	if !shouldPersistToolCallAux(agenttypes.ToolCall{
		CallID:  "call-1",
		Kind:    agenttypes.ToolKindTask,
		RawType: "claude_task",
		Meta:    map[string]any{"subtype": "task_started"},
	}) {
		t.Fatalf("claude task start should persist")
	}
}

func TestSendCommandMessageUsesLongShellPerSession(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("windows long-shell behavior is covered by cross-compile checks")
	}
	rootDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(rootDir, "nested"), 0o755); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := session.NewManager(root)
	registry := &commandTestRegistry{root: root, manager: manager}
	service := Service{Registry: registry}

	first, err := manager.Create(context.Background(), session.CreateInput{
		Type: session.TypeCommand,
		Name: "Command A",
	})
	if err != nil {
		t.Fatalf("create first command session: %v", err)
	}
	second, err := manager.Create(context.Background(), session.CreateInput{
		Type: session.TypeCommand,
		Name: "Command B",
	})
	if err != nil {
		t.Fatalf("create second command session: %v", err)
	}

	if _, err := sendCommandAndFinal(t, service, root.ID, first.Key, "cd nested"); err != nil {
		t.Fatalf("cd nested: %v", err)
	}
	firstPWD, err := sendCommandAndFinal(t, service, root.ID, first.Key, "pwd")
	if err != nil {
		t.Fatalf("first pwd: %v", err)
	}
	if !strings.Contains(firstPWD, "nested") {
		t.Fatalf("first session pwd = %q, want nested", firstPWD)
	}
	secondPWD, err := sendCommandAndFinal(t, service, root.ID, second.Key, "pwd")
	if err != nil {
		t.Fatalf("second pwd: %v", err)
	}
	if strings.Contains(secondPWD, "nested") {
		t.Fatalf("second session pwd = %q, should not inherit first session cwd", secondPWD)
	}
}

func sendCommandAndFinal(t *testing.T, service Service, rootID, sessionKey, command string) (string, error) {
	t.Helper()
	var final string
	err := service.SendMessage(context.Background(), SendMessageInput{
		RootID:  rootID,
		Key:     sessionKey,
		Content: command,
		OnUpdate: func(event agenttypes.Event) {
			toolCall, ok := event.Data.(agenttypes.ToolCall)
			if !ok || toolCall.Meta["source"] != "userShell" || toolCall.Meta["phase"] != "final" {
				return
			}
			if len(toolCall.Content) > 0 {
				final = toolCall.Content[0].Text
			}
		},
	})
	return final, err
}

func TestSearchCommandCandidatesMergesMindFSAndShellHistory(t *testing.T) {
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := session.NewManager(root)
	if err := UpsertCommandSuggestion(manager, CommandSuggestion{
		Command:      "git status",
		Cwd:          ".",
		Shell:        "zsh",
		RootID:       root.ID,
		LastExitCode: 0,
		LastUsedAt:   time.Now(),
	}); err != nil {
		t.Fatalf("UpsertCommandSuggestion: %v", err)
	}

	historyFile := filepath.Join(rootDir, "zsh_history")
	if err := os.WriteFile(historyFile, []byte(": 1710000000:0;git status\n: 1710000001:0;git stash\n"), 0o644); err != nil {
		t.Fatalf("write zsh history: %v", err)
	}
	t.Setenv("HISTFILE", historyFile)

	candidates, err := SearchCommandCandidates(context.Background(), manager, root.ID, "git st", 10, ShellHistorySpec{Command: "zsh"})
	if err != nil {
		t.Fatalf("SearchCommandCandidates: %v", err)
	}
	if len(candidates) != 2 {
		t.Fatalf("candidates = %#v, want 2", candidates)
	}
	if candidates[0].Name != "git status" || candidates[1].Name != "git stash" {
		t.Fatalf("candidates = %#v", candidates)
	}
}

func TestSearchCommandCandidatesCleansMindFSControlHistory(t *testing.T) {
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := session.NewManager(root)
	historyFile := filepath.Join(rootDir, "zsh_history")
	history := strings.Join([]string{
		": 1710000000:0;command printf '\\n%s\\n' '__MINDFS_CMD_START_abc__'",
		": 1710000001:0;eval 'git status' </dev/null",
		": 1710000002:0;__mindfs_status=$?",
		": 1710000003:0;command printf '\\n%s%s\\n' '__MINDFS_CMD_END_abc__:' \"$__mindfs_status\"",
		": 1710000004:0;eval 'printf '\\''x y'\\''' </dev/null",
		": 1710000005:0;git stash",
	}, "\n") + "\n"
	if err := os.WriteFile(historyFile, []byte(history), 0o644); err != nil {
		t.Fatalf("write zsh history: %v", err)
	}
	t.Setenv("HISTFILE", historyFile)

	candidates, err := SearchCommandCandidates(context.Background(), manager, root.ID, "", 10, ShellHistorySpec{Command: "zsh"})
	if err != nil {
		t.Fatalf("SearchCommandCandidates: %v", err)
	}
	names := make([]string, 0, len(candidates))
	for _, item := range candidates {
		names = append(names, item.Name)
	}
	want := []string{"git stash", "printf 'x y'", "git status"}
	if strings.Join(names, "\n") != strings.Join(want, "\n") {
		t.Fatalf("candidate names = %#v, want %#v", names, want)
	}
}

func TestSaveUploadedFilesUsesExplicitDir(t *testing.T) {
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	service := Service{Registry: uploadTestRegistry{root: root}}

	out, err := service.SaveUploadedFiles(context.Background(), SaveUploadedFilesInput{
		RootID: "mindfs",
		Dir:    "design",
		Files: []UploadFile{
			{
				Name:        "spec.pdf",
				ContentType: "application/pdf",
				Reader:      bytes.NewBufferString("pdf-bytes"),
			},
		},
	})
	if err != nil {
		t.Fatalf("SaveUploadedFiles returned error: %v", err)
	}
	if len(out.Files) != 1 {
		t.Fatalf("expected 1 saved file, got %d", len(out.Files))
	}
	if out.Files[0].Path != "design/spec.pdf" {
		t.Fatalf("saved path = %q, want %q", out.Files[0].Path, "design/spec.pdf")
	}
	assertFileContent(t, filepath.Join(rootDir, "design", "spec.pdf"), "pdf-bytes")
}

func TestFileCandidateProviderSearch(t *testing.T) {
	rootDir := t.TempDir()
	mustWriteFile(t, filepath.Join(rootDir, "design", "18-view-plugin.md"), "a")
	mustWriteFile(t, filepath.Join(rootDir, "design", "14-json-render-refactoring.md"), "a")
	mustWriteFile(t, filepath.Join(rootDir, "node_modules", "pkg", "index.js"), "a")
	mustWriteFile(t, filepath.Join(rootDir, ".git", "config"), "a")
	mustWriteFile(t, filepath.Join(rootDir, ".mindfs", "state.json"), "a")
	mustWriteFile(t, filepath.Join(rootDir, ".DS_Store"), "a")
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)

	provider := NewFileCandidateProvider()
	items, err := provider.Search(context.Background(), root, "", "design")
	if err != nil {
		t.Fatalf("Search returned error: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 items, got %d: %#v", len(items), items)
	}
	if items[0].Name != "design/18-view-plugin.md" {
		t.Fatalf("expected shorter matching path first, got %q", items[0].Name)
	}
	for _, item := range items {
		switch item.Name {
		case "node_modules/pkg/index.js", ".git/config", ".mindfs/state.json", ".DS_Store":
			t.Fatalf("unexpected filtered path in results: %q", item.Name)
		}
	}
}

func TestFileCandidateProviderFuzzySearch(t *testing.T) {
	rootDir := t.TempDir()
	mustWriteFile(t, filepath.Join(rootDir, "acb.txt"), "a")
	mustWriteFile(t, filepath.Join(rootDir, "ab.txt"), "a")
	mustWriteFile(t, filepath.Join(rootDir, "web", "src", "components", "ActionBar.tsx"), "a")
	mustWriteFile(t, filepath.Join(rootDir, "server", "internal", "alpha_misc", "zbeta.go"), "a")
	mustWriteFile(t, filepath.Join(rootDir, "docs", "readme.md"), "a")
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)

	provider := NewFileCandidateProvider()
	items, err := provider.Search(context.Background(), root, "", "ab")
	if err != nil {
		t.Fatalf("Search(ab) returned error: %v", err)
	}
	names := make([]string, 0, len(items))
	for _, item := range items {
		names = append(names, item.Name)
	}
	if len(names) != 4 {
		t.Fatalf("expected 4 fuzzy matches for ab, got %v", names)
	}
	if names[0] != "ab.txt" {
		t.Fatalf("expected exact prefix ab.txt first, got %v", names)
	}
	// ActionBar.tsx has basename + CamelCase boundary match, so it must outrank scattered zbeta.go.
	actionBarIdx, zbetaIdx, acbIdx := -1, -1, -1
	for i, name := range names {
		switch name {
		case "web/src/components/ActionBar.tsx":
			actionBarIdx = i
		case "server/internal/alpha_misc/zbeta.go":
			zbetaIdx = i
		case "acb.txt":
			acbIdx = i
		}
	}
	if acbIdx < 0 || actionBarIdx < 0 || zbetaIdx < 0 {
		t.Fatalf("expected acb.txt, ActionBar.tsx, and zbeta.go in results, got %v", names)
	}
	if actionBarIdx > zbetaIdx {
		t.Fatalf("expected ActionBar.tsx to rank ahead of scattered zbeta.go, got %v", names)
	}

	// Space-separated multi-term fzf query.
	multiItems, err := provider.Search(context.Background(), root, "", "web ab")
	if err != nil {
		t.Fatalf("Search(web ab) returned error: %v", err)
	}
	if len(multiItems) != 1 || multiItems[0].Name != "web/src/components/ActionBar.tsx" {
		t.Fatalf("expected only ActionBar.tsx for 'web ab', got %#v", multiItems)
	}

	// Order matters: "ba" must not match "acb.txt".
	baItems, err := provider.Search(context.Background(), root, "", "ba")
	if err != nil {
		t.Fatalf("Search(ba) returned error: %v", err)
	}
	for _, item := range baItems {
		if item.Name == "acb.txt" {
			t.Fatalf("expected 'ba' not to match acb.txt, got %#v", baItems)
		}
	}

	// SearchWithLimit honors higher limit for project file search.
	for i := 0; i < 15; i++ {
		mustWriteFile(t, filepath.Join(rootDir, "batch", "qitem_"+string(rune('a'+i))+".txt"), "x")
	}
	limitedItems, err := provider.SearchWithLimit(context.Background(), root, "", "qitem", 50)
	if err != nil {
		t.Fatalf("SearchWithLimit returned error: %v", err)
	}
	if len(limitedItems) != 15 {
		t.Fatalf("expected 15 items with limit=50, got %d", len(limitedItems))
	}

	// buildUserPrompt formats multiple non-contiguous line ranges cleanly.
	prompt := buildUserPrompt("check these", ClientContext{
		CurrentRoot: "mindfs",
		Selection: &Selection{
			Items: []SelectionItem{
				{
					FilePath: "web/src/App.tsx",
					LineRanges: []SelectionLineRange{
						{StartLine: 3, EndLine: 5},
						{StartLine: 12, EndLine: 12},
					},
					Text: "[L3-5]\nfoo\n\n[L12]\nbar",
				},
			},
		},
	})
	if !strings.Contains(prompt, "line ranges: 3-5, 12") {
		t.Fatalf("expected formatted line ranges in prompt, got:\n%s", prompt)
	}
}

func TestRenameManagedDirRenamesDirectoryAndRegistry(t *testing.T) {
	parent := t.TempDir()
	oldPath := filepath.Join(parent, "old-root")
	if err := os.Mkdir(oldPath, 0o755); err != nil {
		t.Fatal(err)
	}
	root := rootfs.NewRootInfo("old-root", "old-root", oldPath)
	registry := &renameManagedDirTestRegistry{root: root}
	service := Service{Registry: registry}

	out, err := service.RenameManagedDir(context.Background(), RenameManagedDirInput{
		RootID: "old-root",
		Name:   "new-root",
	})
	if err != nil {
		t.Fatalf("RenameManagedDir returned error: %v", err)
	}
	if out.OldRootID != "old-root" {
		t.Fatalf("OldRootID = %q, want old-root", out.OldRootID)
	}
	if out.Dir.ID != "new-root" {
		t.Fatalf("renamed ID = %q, want new-root", out.Dir.ID)
	}
	if out.Dir.RootPath != filepath.Join(parent, "new-root") {
		t.Fatalf("renamed path = %q", out.Dir.RootPath)
	}
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatalf("old path still exists or stat failed unexpectedly: %v", err)
	}
	if info, err := os.Stat(out.Dir.RootPath); err != nil || !info.IsDir() {
		t.Fatalf("new path was not created as directory: %v", err)
	}
	if !registry.releaseRootResourcesCalled {
		t.Fatal("expected root resources to be released before rename")
	}
}

func TestRenameManagedDirRollsBackDirectoryWhenRegistryFails(t *testing.T) {
	parent := t.TempDir()
	oldPath := filepath.Join(parent, "old-root")
	if err := os.Mkdir(oldPath, 0o755); err != nil {
		t.Fatal(err)
	}
	root := rootfs.NewRootInfo("old-root", "old-root", oldPath)
	registry := &renameManagedDirTestRegistry{
		root:      root,
		renameErr: errors.New("save failed"),
	}
	service := Service{Registry: registry}

	_, err := service.RenameManagedDir(context.Background(), RenameManagedDirInput{
		RootID: "old-root",
		Name:   "new-root",
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if info, statErr := os.Stat(oldPath); statErr != nil || !info.IsDir() {
		t.Fatalf("old path was not restored: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(parent, "new-root")); !os.IsNotExist(statErr) {
		t.Fatalf("new path still exists or stat failed unexpectedly: %v", statErr)
	}
}

func TestSkillCandidateProviderSearch(t *testing.T) {
	homeDir := t.TempDir()
	testutil.IsolateUserDirs(t, homeDir)
	rootDir := t.TempDir()
	mustWriteFile(t, filepath.Join(homeDir, ".codex", "skills", "status", "SKILL.md"), "---\nname: status\ndescription: Home status skill\n---\n")
	mustWriteFile(t, filepath.Join(homeDir, ".agents", "skills", "review", "SKILL.md"), "---\nname: review\ndescription: Shared review skill\n---\n")
	mustWriteFile(t, filepath.Join(rootDir, ".codex", "skills", "status", "SKILL.md"), "---\nname: status\ndescription: Root status skill\n---\n")
	mustWriteFile(t, filepath.Join(rootDir, ".agents", "skills", "trellis-start", "SKILL.md"), "---\nname: trellis-start\ndescription: Start Trellis\n---\n")
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)

	provider := NewSkillCandidateProvider()
	items, err := provider.Search(context.Background(), root, "codex", "")
	if err != nil {
		t.Fatalf("Search returned error: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("expected 3 unique items, got %d: %#v", len(items), items)
	}
	if items[0].Name != "review" && items[0].Name != "status" && items[0].Name != "trellis-start" {
		t.Fatalf("unexpected first item: %#v", items[0])
	}
	descriptionByName := make(map[string]string, len(items))
	for _, item := range items {
		descriptionByName[item.Name] = item.Description
	}
	if got := descriptionByName["status"]; got != "Home status skill" {
		t.Fatalf("expected first scanned status skill to win, got %q", got)
	}
	if got := descriptionByName["review"]; got != "Shared review skill" {
		t.Fatalf("unexpected review description: %q", got)
	}
	if got := descriptionByName["trellis-start"]; got != "Start Trellis" {
		t.Fatalf("unexpected trellis-start description: %q", got)
	}
}

func TestSkillCandidateProviderSearchClaudeIncludesProjectAgentsSkills(t *testing.T) {
	homeDir := t.TempDir()
	testutil.IsolateUserDirs(t, homeDir)
	rootDir := t.TempDir()
	mustWriteFile(t, filepath.Join(homeDir, ".claude", "skills", "home-skill", "SKILL.md"), "---\nname: home-skill\ndescription: Home skill\n---\n")
	mustWriteFile(t, filepath.Join(rootDir, ".claude", "skills", "project-skill", "SKILL.md"), "---\nname: project-skill\ndescription: Project skill\n---\n")
	mustWriteFile(t, filepath.Join(homeDir, ".agents", "skills", "agents-home", "SKILL.md"), "---\nname: agents-home\ndescription: Shared home skill\n---\n")
	mustWriteFile(t, filepath.Join(rootDir, ".agents", "skills", "agents-project", "SKILL.md"), "---\nname: agents-project\ndescription: Shared project skill\n---\n")
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)

	provider := NewSkillCandidateProvider()
	items, err := provider.Search(context.Background(), root, "claude", "")
	if err != nil {
		t.Fatalf("Search returned error: %v", err)
	}
	descriptionByName := make(map[string]string, len(items))
	for _, item := range items {
		descriptionByName[item.Name] = item.Description
	}
	want := map[string]string{
		"home-skill":     "Home skill",
		"project-skill":  "Project skill",
		"agents-home":    "Shared home skill",
		"agents-project": "Shared project skill",
	}
	for name, description := range want {
		if got := descriptionByName[name]; got != description {
			t.Fatalf("skill %q description = %q, want %q; items=%#v", name, got, description, items)
		}
	}
}

func TestSkillCandidateProviderSearchIncludesCodexPluginCacheSkills(t *testing.T) {
	homeDir := t.TempDir()
	testutil.IsolateUserDirs(t, homeDir)
	rootDir := t.TempDir()
	mustWriteFile(t, filepath.Join(homeDir, ".codex", "plugins", "cache", "openai-primary-runtime", "documents", "26.1.0", "skills", "documents", "SKILL.md"), "---\nname: documents\ndescription: Old documents skill\n---\n")
	mustWriteFile(t, filepath.Join(homeDir, ".codex", "plugins", "cache", "openai-primary-runtime", "documents", "26.10.0", "skills", "documents", "SKILL.md"), "---\nname: documents\ndescription: Current documents skill\n---\n")
	mustWriteFile(t, filepath.Join(homeDir, ".codex", "plugins", "cache", "openai-curated-remote", "product-design", "0.1.47", "skills", "audit", "SKILL.md"), "---\nname: audit\ndescription: Audit product flows\n---\n")
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)

	provider := NewSkillCandidateProvider()
	items, err := provider.Search(context.Background(), root, "codex", "")
	if err != nil {
		t.Fatalf("Search returned error: %v", err)
	}
	descriptionByName := make(map[string]string, len(items))
	for _, item := range items {
		descriptionByName[item.Name] = item.Description
	}
	if got := descriptionByName["documents"]; got != "Current documents skill" {
		t.Fatalf("documents description = %q, want Current documents skill; items=%#v", got, items)
	}
	if got := descriptionByName["audit"]; got != "Audit product flows" {
		t.Fatalf("audit description = %q, want Audit product flows; items=%#v", got, items)
	}
}

func TestSkillCandidateProviderSearchFollowsSymlinkedSkillDir(t *testing.T) {
	homeDir := t.TempDir()
	testutil.IsolateUserDirs(t, homeDir)
	rootDir := t.TempDir()
	ssotDir := t.TempDir()
	targetDir := filepath.Join(ssotDir, "linked")
	mustWriteFile(t, filepath.Join(targetDir, "SKILL.md"), "---\nname: linked\ndescription: Linked skill\n---\n")
	skillsDir := filepath.Join(homeDir, ".codex", "skills")
	if err := os.MkdirAll(skillsDir, 0o755); err != nil {
		t.Fatalf("mkdir skills dir: %v", err)
	}
	if err := os.Symlink(targetDir, filepath.Join(skillsDir, "linked")); err != nil {
		t.Skipf("symlink not available: %v", err)
	}
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)

	provider := NewSkillCandidateProvider()
	items, err := provider.Search(context.Background(), root, "codex", "linked")
	if err != nil {
		t.Fatalf("Search returned error: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("expected 1 linked skill, got %d: %#v", len(items), items)
	}
	if items[0].Name != "linked" {
		t.Fatalf("skill name = %q, want linked", items[0].Name)
	}
	if items[0].Description != "Linked skill" {
		t.Fatalf("skill description = %q, want Linked skill", items[0].Description)
	}
}

func TestSkillCandidateProviderSearchExpandsNamespacedSkillBundle(t *testing.T) {
	homeDir := t.TempDir()
	testutil.IsolateUserDirs(t, homeDir)
	rootDir := t.TempDir()
	ssotDir := t.TempDir()
	targetDir := filepath.Join(ssotDir, "aegis-skills")
	mustWriteFile(t, filepath.Join(targetDir, "brainstorming", "SKILL.md"), "---\nname: brainstorming\ndescription: Aegis brainstorm\n---\n")
	mustWriteFile(t, filepath.Join(targetDir, "using-aegis", "SKILL.md"), "---\nname: using-aegis\ndescription: Aegis router\n---\n")
	skillsDir := filepath.Join(homeDir, ".agents", "skills")
	if err := os.MkdirAll(skillsDir, 0o755); err != nil {
		t.Fatalf("mkdir skills dir: %v", err)
	}
	if err := os.Symlink(targetDir, filepath.Join(skillsDir, "aegis")); err != nil {
		t.Skipf("symlink not available: %v", err)
	}
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)

	provider := NewSkillCandidateProvider()
	items, err := provider.Search(context.Background(), root, "codex", "aegis")
	if err != nil {
		t.Fatalf("Search returned error: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 namespaced skills, got %d: %#v", len(items), items)
	}
	descriptionByName := make(map[string]string, len(items))
	for _, item := range items {
		descriptionByName[item.Name] = item.Description
	}
	if _, ok := descriptionByName["aegis"]; ok {
		t.Fatalf("did not expect bare namespace item: %#v", items)
	}
	if got := descriptionByName["aegis:brainstorming"]; got != "Aegis brainstorm" {
		t.Fatalf("unexpected aegis:brainstorming description: %q", got)
	}
	if got := descriptionByName["aegis:using-aegis"]; got != "Aegis router" {
		t.Fatalf("unexpected aegis:using-aegis description: %q", got)
	}
}

func TestSkillCandidateProviderSearchMatchesNamespacedChildName(t *testing.T) {
	homeDir := t.TempDir()
	testutil.IsolateUserDirs(t, homeDir)
	rootDir := t.TempDir()
	mustWriteFile(t, filepath.Join(homeDir, ".agents", "skills", "aegis", "brainstorming", "SKILL.md"), "---\nname: brainstorming\ndescription: Aegis brainstorm\n---\n")
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)

	provider := NewSkillCandidateProvider()
	items, err := provider.Search(context.Background(), root, "codex", "brain")
	if err != nil {
		t.Fatalf("Search returned error: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("expected 1 namespaced skill, got %d: %#v", len(items), items)
	}
	if items[0].Name != "aegis:brainstorming" {
		t.Fatalf("skill name = %q, want aegis:brainstorming", items[0].Name)
	}
}

func TestSkillCandidateProviderSearchSkipsNonDirectoryScanPath(t *testing.T) {
	homeDir := t.TempDir()
	testutil.IsolateUserDirs(t, homeDir)
	rootDir := t.TempDir()
	mustWriteFile(t, filepath.Join(homeDir, ".codex"), "not a directory")
	mustWriteFile(t, filepath.Join(homeDir, ".agents", "skills", "review", "SKILL.md"), "---\nname: review\ndescription: Shared review skill\n---\n")
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)

	provider := NewSkillCandidateProvider()
	items, err := provider.Search(context.Background(), root, "codex", "")
	if err != nil {
		t.Fatalf("Search returned error: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("expected 1 skill, got %d: %#v", len(items), items)
	}
	if items[0].Name != "review" {
		t.Fatalf("skill name = %q, want review", items[0].Name)
	}
}

func TestListLocalDirsDefaultsEmptyPathToHome(t *testing.T) {
	homeDir := t.TempDir()
	testutil.IsolateUserDirs(t, homeDir)
	mustWriteFile(t, filepath.Join(homeDir, "project-a", "README.md"), "a")
	if err := os.MkdirAll(filepath.Join(homeDir, "project-b"), 0o755); err != nil {
		t.Fatalf("mkdir project-b: %v", err)
	}

	service := Service{Registry: uploadTestRegistry{}}
	out, err := service.ListLocalDirs(context.Background(), ListLocalDirsInput{})
	if err != nil {
		t.Fatalf("ListLocalDirs returned error: %v", err)
	}
	if out.Path != homeDir {
		t.Fatalf("path = %q, want %q", out.Path, homeDir)
	}
	names := make([]string, 0, len(out.Items))
	for _, item := range out.Items {
		names = append(names, item.Name)
	}
	if strings.Join(names, ",") != "project-a,project-b" {
		t.Fatalf("items = %q, want project-a,project-b", strings.Join(names, ","))
	}
}

func TestCommandCandidatesFromStatus(t *testing.T) {
	provider := NewSlashCommandCandidateProvider(func(agentName string) (agent.Status, bool) {
		if agentName != "claude" {
			return agent.Status{}, false
		}
		return agent.Status{
			Name: "claude",
			Commands: []agenttypes.CommandInfo{
				{Name: "review", Description: "Review current changes"},
				{Name: "memory", Description: "Manage memory"},
			},
		}, true
	})
	items, err := provider.Search(context.Background(), rootfs.RootInfo{}, "claude", "re")
	if err != nil {
		t.Fatalf("Search returned error: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("expected 1 command candidate, got %d: %#v", len(items), items)
	}
	if items[0].Type != CandidateTypeSlashCommand {
		t.Fatalf("expected slash command candidate, got %#v", items[0])
	}
	if items[0].Name != "review" {
		t.Fatalf("expected review command, got %#v", items[0])
	}
}

func TestCodexSlashCandidatesIncludeTransientCommands(t *testing.T) {
	provider := NewSlashCommandCandidateProvider(func(agentName string) (agent.Status, bool) {
		return agent.Status{Name: agentName}, true
	})
	items, err := provider.Search(context.Background(), rootfs.RootInfo{}, "codex", "lo")
	if err != nil {
		t.Fatalf("Search returned error: %v", err)
	}
	if len(items) != 1 || items[0].Name != "login" {
		t.Fatalf("items = %#v, want login", items)
	}
}

func TestSlashCommandCandidateProviderPrefersSessionCommands(t *testing.T) {
	statusCalls := 0
	provider := NewSlashCommandCandidateProvider(
		func(agentName string) (agent.Status, bool) {
			statusCalls++
			return agent.Status{
				Name: "claude",
				Commands: []agenttypes.CommandInfo{
					{Name: "status-only", Description: "From probe status"},
				},
			}, true
		},
		func(ctx context.Context, rootID, sessionKey, agentName string) ([]agenttypes.CommandInfo, bool) {
			if rootID != "root-1" || agentName != "claude" {
				t.Fatalf("unexpected session lookup root=%q agent=%q", rootID, agentName)
			}
			if sessionKey != "sess-1" {
				return nil, false
			}
			return []agenttypes.CommandInfo{
				{Name: "project-skill", Description: "Project skill"},
			}, true
		},
	)
	root := rootfs.NewRootInfo("root-1", "root-1", t.TempDir())

	items, err := provider.SearchWithSession(context.Background(), root, "claude", "sess-1", "project")
	if err != nil {
		t.Fatalf("SearchWithSession returned error: %v", err)
	}
	if len(items) != 1 || items[0].Name != "project-skill" || items[0].Type != CandidateTypeSlashCommand {
		t.Fatalf("items = %#v, want project-skill slash command", items)
	}
	if statusCalls != 0 {
		t.Fatalf("status fallback called %d times, want 0", statusCalls)
	}

	fallbackItems, err := provider.SearchWithSession(context.Background(), root, "claude", "sess-without-runtime", "status")
	if err != nil {
		t.Fatalf("SearchWithSession fallback returned error: %v", err)
	}
	if len(fallbackItems) != 1 || fallbackItems[0].Name != "status-only" {
		t.Fatalf("fallback items = %#v, want status-only", fallbackItems)
	}
	if statusCalls != 1 {
		t.Fatalf("status fallback called %d times, want 1", statusCalls)
	}
}

func TestMergeCandidateItemsPreferSlash(t *testing.T) {
	items := mergeCandidateItemsPreferSlash([]CandidateItem{
		{Type: CandidateTypeSlashCommand, Name: "review", Description: "Slash review"},
	}, []CandidateItem{
		{Type: CandidateTypeSkill, Name: "review", Description: "Skill review"},
		{Type: CandidateTypeSkill, Name: "refactor", Description: "Skill refactor"},
	}, "")
	if len(items) != 2 {
		t.Fatalf("expected 2 unique candidates, got %d: %#v", len(items), items)
	}
	if items[0].Type != CandidateTypeSkill || items[0].Name != "refactor" {
		t.Fatalf("expected refactor first in lexicographical order, got %#v", items[0])
	}
	if items[1].Type != CandidateTypeSlashCommand || items[1].Name != "review" {
		t.Fatalf("expected slash command to win dedupe for review, got %#v", items[1])
	}
}

func TestSortAndLimitSlashSkillCandidates(t *testing.T) {
	// Empty query: alphabetical order regardless of length, and up to maxSlashCandidateItems (100).
	slashItems := make([]CandidateItem, 0, 20)
	for i := 0; i < 15; i++ {
		slashItems = append(slashItems, CandidateItem{
			Type: CandidateTypeSlashCommand,
			Name: "z" + strconv.Itoa(i),
		})
	}
	skillItems := []CandidateItem{
		{Type: CandidateTypeSkill, Name: "frontend-design"},
		{Type: CandidateTypeSkill, Name: "acemusic"},
		{Type: CandidateTypeSkill, Name: "brainstorming"},
	}
	emptyQueryMerged := mergeCandidateItemsPreferSlash(slashItems, skillItems, "")
	if len(emptyQueryMerged) != 18 {
		t.Fatalf("expected all 18 merged items without 10-item truncation, got %d", len(emptyQueryMerged))
	}
	if emptyQueryMerged[0].Name != "acemusic" || emptyQueryMerged[1].Name != "brainstorming" || emptyQueryMerged[2].Name != "frontend-design" {
		t.Fatalf("unexpected empty-query alphabetical order: %#v", emptyQueryMerged[:3])
	}

	// Non-empty query: match quality first (exact > exact child > prefix > segment prefix > substring), then alphabetical.
	queryItems := []CandidateItem{
		{Type: CandidateTypeSkill, Name: "mybrain"},
		{Type: CandidateTypeSkill, Name: "aegis:brainstorming"},
		{Type: CandidateTypeSkill, Name: "brainstorming"},
		{Type: CandidateTypeSkill, Name: "aegis:brain"},
		{Type: CandidateTypeSlashCommand, Name: "brain"},
		{Type: CandidateTypeSkill, Name: "brain-alpha"},
		{Type: CandidateTypeSkill, Name: "use-brain-tool"},
	}
	sortCandidateItems(queryItems, "brain")
	gotNames := make([]string, len(queryItems))
	for i, item := range queryItems {
		gotNames[i] = item.Name
	}
	wantNames := []string{
		"brain",               // exact
		"aegis:brain",         // exact child after ':'
		"brain-alpha",         // prefix (alphabetical before brainstorming)
		"brainstorming",       // prefix
		"aegis:brainstorming", // segment prefix (alphabetical before use-brain-tool)
		"use-brain-tool",      // segment prefix
		"mybrain",             // substring
	}
	if strings.Join(gotNames, ",") != strings.Join(wantNames, ",") {
		t.Fatalf("query sort order = %v, want %v", gotNames, wantNames)
	}

	// Cap at maxSlashCandidateItems (100) and report accurate total/truncated metadata.
	many := make([]CandidateItem, 0, maxSlashCandidateItems+25)
	for i := 0; i < maxSlashCandidateItems+25; i++ {
		many = append(many, CandidateItem{
			Type: CandidateTypeSkill,
			Name: "skill-" + strconv.Itoa(1000+i),
		})
	}
	capped, total, truncated := mergeCandidateItemsPreferSlashWithMeta(nil, many, "")
	if len(capped) != maxSlashCandidateItems {
		t.Fatalf("capped len = %d, want %d", len(capped), maxSlashCandidateItems)
	}
	if total != maxSlashCandidateItems+25 || !truncated {
		t.Fatalf("total=%d truncated=%v, want total=%d truncated=true", total, truncated, maxSlashCandidateItems+25)
	}
}

func TestSearchCandidatesReportsAccurateMetaWhenTruncated(t *testing.T) {
	homeDir := t.TempDir()
	testutil.IsolateUserDirs(t, homeDir)
	rootDir := t.TempDir()
	for i := 0; i < 65; i++ {
		name := "skill-" + strconv.Itoa(100+i)
		mustWriteFile(t, filepath.Join(rootDir, ".claude", "skills", name, "SKILL.md"), "---\nname: "+name+"\ndescription: Skill\n---\n")
	}
	for i := 0; i < 15; i++ {
		mustWriteFile(t, filepath.Join(rootDir, "file-"+strconv.Itoa(10+i)+".txt"), "x")
	}

	commands := make([]agenttypes.CommandInfo, 0, 50)
	for i := 0; i < 50; i++ {
		commands = append(commands, agenttypes.CommandInfo{
			Name:        "cmd-" + strconv.Itoa(100+i),
			Description: "Command",
		})
	}

	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	registry := NewCandidateRegistry()
	registry.Register(NewFileCandidateProvider())
	registry.Register(NewSkillCandidateProvider())
	registry.Register(NewSlashCommandCandidateProvider(func(agentName string) (agent.Status, bool) {
		return agent.Status{Name: agentName, Commands: commands}, true
	}))

	service := Service{
		Registry: candidateTestRegistry{root: root, candidates: registry},
	}

	// 65 skills + 50 commands + 1 built-in plan = 116 total -> capped at 100, truncated = true.
	skillOut, err := service.SearchCandidates(context.Background(), SearchCandidatesInput{
		RootID: "mindfs",
		Type:   CandidateTypeSkill,
		Agent:  "claude",
	})
	if err != nil {
		t.Fatalf("SearchCandidates(skill) returned error: %v", err)
	}
	if len(skillOut.Items) != maxSlashCandidateItems {
		t.Fatalf("skill items = %d, want %d", len(skillOut.Items), maxSlashCandidateItems)
	}
	if skillOut.Total != 116 || !skillOut.Truncated {
		t.Fatalf("skill meta = (total=%d, truncated=%v), want (116, true)", skillOut.Total, skillOut.Truncated)
	}

	// 15 files -> default cap 10, truncated = true.
	fileOut, err := service.SearchCandidates(context.Background(), SearchCandidatesInput{
		RootID: "mindfs",
		Type:   CandidateTypeFile,
	})
	if err != nil {
		t.Fatalf("SearchCandidates(file) returned error: %v", err)
	}
	if len(fileOut.Items) != maxCandidateItems {
		t.Fatalf("file items = %d, want %d", len(fileOut.Items), maxCandidateItems)
	}
	if fileOut.Total != 15 || !fileOut.Truncated {
		t.Fatalf("file meta = (total=%d, truncated=%v), want (15, true)", fileOut.Total, fileOut.Truncated)
	}
}

type candidateTestRegistry struct {
	uploadTestRegistry
	root       rootfs.RootInfo
	candidates *CandidateRegistry
}

func (r candidateTestRegistry) GetRoot(id string) (rootfs.RootInfo, error) {
	if id != r.root.ID {
		return rootfs.RootInfo{}, errors.New("root not found")
	}
	return r.root, nil
}

func (r candidateTestRegistry) GetCandidateRegistry() *CandidateRegistry {
	return r.candidates
}

func TestPromptStoreAppendMovesExistingToLatestAndLimits(t *testing.T) {
	store := &PromptStore{filePath: filepath.Join(t.TempDir(), "prompts.json")}
	for i := 0; i < maxPromptItems; i++ {
		if _, err := store.Append("prompt-" + strconv.Itoa(i)); err != nil {
			t.Fatalf("Append(%d) returned error: %v", i, err)
		}
	}
	items, err := store.Append("prompt-10")
	if err != nil {
		t.Fatalf("Append(existing) returned error: %v", err)
	}
	if len(items) != maxPromptItems {
		t.Fatalf("expected %d prompts after move, got %d", maxPromptItems, len(items))
	}
	if items[len(items)-1] != "prompt-10" {
		t.Fatalf("expected moved prompt at end, got %q", items[len(items)-1])
	}
	items, err = store.Append("prompt-new")
	if err != nil {
		t.Fatalf("Append(new) returned error: %v", err)
	}
	if len(items) != maxPromptItems {
		t.Fatalf("expected %d prompts after limit, got %d", maxPromptItems, len(items))
	}
	for _, item := range items {
		if item == "prompt-0" {
			t.Fatalf("expected oldest prompt to be trimmed, got %#v", items)
		}
	}
	if items[len(items)-1] != "prompt-new" {
		t.Fatalf("expected newest prompt at end, got %q", items[len(items)-1])
	}
}

func TestPromptCandidateProviderSearchReturnsNewestFirst(t *testing.T) {
	store := &PromptStore{filePath: filepath.Join(t.TempDir(), "prompts.json")}
	for _, item := range []string{"first prompt", "second prompt", "another"} {
		if _, err := store.Append(item); err != nil {
			t.Fatalf("Append(%q) returned error: %v", item, err)
		}
	}
	provider := NewPromptCandidateProvider(store)
	items, err := provider.Search(context.Background(), rootfs.RootInfo{}, "", "prompt")
	if err != nil {
		t.Fatalf("Search returned error: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 prompt matches, got %d: %#v", len(items), items)
	}
	if items[0].Type != CandidateTypePrompt || items[0].Name != "second prompt" {
		t.Fatalf("expected newest prompt first, got %#v", items[0])
	}
	if items[1].Name != "first prompt" {
		t.Fatalf("expected older prompt second, got %#v", items[1])
	}
}

func TestPromptStoreDeleteRemovesOnlyMatchingPrompt(t *testing.T) {
	store := &PromptStore{filePath: filepath.Join(t.TempDir(), "prompts.json")}
	for _, item := range []string{"first prompt", "second prompt", "third prompt"} {
		if _, err := store.Append(item); err != nil {
			t.Fatalf("Append(%q) returned error: %v", item, err)
		}
	}
	items, err := store.Delete(" second prompt ")
	if err != nil {
		t.Fatalf("Delete returned error: %v", err)
	}
	if want := []string{"first prompt", "third prompt"}; !slices.Equal(items, want) {
		t.Fatalf("Delete items = %#v, want %#v", items, want)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("Load returned error: %v", err)
	}
	if !slices.Equal(items, loaded) {
		t.Fatalf("persisted items = %#v, want %#v", loaded, items)
	}
}

func TestSwitchReadHintPathUsesRuntimeRoot(t *testing.T) {
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := session.NewManager(root)
	created, err := manager.Create(context.Background(), session.CreateInput{
		Type: session.TypeChat,
		Name: "Task",
	})
	if err != nil {
		t.Fatalf("Create session: %v", err)
	}

	basePath := switchReadHintPath(manager, created.Key, rootDir)
	if !strings.HasPrefix(basePath, ".mindfs/") {
		t.Fatalf("base path = %q, want .mindfs relative path", basePath)
	}

	worktreeRoot := filepath.Join(rootDir, ".worktree", "task-1")
	worktreePath := switchReadHintPath(manager, created.Key, worktreeRoot)
	if !strings.HasPrefix(worktreePath, "../../.mindfs/") {
		t.Fatalf("worktree path = %q, want path relative to worktree cwd", worktreePath)
	}
}

func TestRelatedFileRecordPathUsesRuntimeRoot(t *testing.T) {
	rootDir := filepath.Clean("/project/mindfs")
	worktreeRoot := filepath.Join(rootDir, ".worktree", "task-55")

	got := relatedFileRecordPath(rootDir, worktreeRoot, "test.json")
	want := filepath.Join(worktreeRoot, "test.json")
	if got != want {
		t.Fatalf("relatedFileRecordPath relative = %q, want %q", got, want)
	}

	got = relatedFileRecordPath(rootDir, worktreeRoot, ".worktree/task-55/test.json")
	want = filepath.Join(rootDir, ".worktree", "task-55", "test.json")
	if got != want {
		t.Fatalf("relatedFileRecordPath worktree rel = %q, want %q", got, want)
	}
}

func TestBuildUserPromptSelectionOnly(t *testing.T) {
	got := buildUserPrompt("hello", ClientContext{})
	if strings.Contains(got, "[USER_SELECTION]") {
		t.Fatalf("did not expect user selection block without selection: %q", got)
	}

	got = buildUserPrompt("hello", ClientContext{
		Selection: &Selection{
			Items: []SelectionItem{{FilePath: "design/README.md"}},
		},
	})
	if !strings.Contains(got, "[USER_SELECTION]\nfile: design/README.md") {
		t.Fatalf("expected file-only user selection block, got %q", got)
	}

	got = buildUserPrompt("hello", ClientContext{
		Selection: &Selection{
			Items: []SelectionItem{{
				FilePath:  "design/README.md",
				StartLine: 1,
				EndLine:   3,
				Text:      "abc",
			}},
		},
	})
	if !strings.Contains(got, "[USER_SELECTION]\nfile: design/README.md") {
		t.Fatalf("expected user selection block, got %q", got)
	}
}

func TestExchangeSelectionFrom(t *testing.T) {
	if got := ExchangeSelectionFrom(nil); got != nil {
		t.Fatalf("nil selection = %#v, want nil", got)
	}
	if got := ExchangeSelectionFrom(&Selection{}); got != nil {
		t.Fatalf("empty selection = %#v, want nil", got)
	}
	longText := strings.Repeat("字", maxExchangeSelectionTextRunes+5)
	got := ExchangeSelectionFrom(&Selection{
		Items: []SelectionItem{
			{
				FilePath:   " design/README.md ",
				StartLine:  2,
				EndLine:    4,
				LineRanges: []SelectionLineRange{{StartLine: 2, EndLine: 4}},
				Text:       longText,
			},
		},
	})
	if got == nil || len(got.Items) != 1 {
		t.Fatalf("selection = %#v, want 1 persisted item", got)
	}
	item := got.Items[0]
	if item.FilePath != "design/README.md" {
		t.Fatalf("FilePath = %q, want trimmed path", item.FilePath)
	}
	if len(item.LineRanges) != 1 || item.LineRanges[0].StartLine != 2 || item.LineRanges[0].EndLine != 4 {
		t.Fatalf("LineRanges = %#v", item.LineRanges)
	}
	if runes := []rune(item.Text); len(runes) != maxExchangeSelectionTextRunes {
		t.Fatalf("text runes = %d, want %d", len(runes), maxExchangeSelectionTextRunes)
	}
}

func TestMultiFileSelectionPromptAndPersistence(t *testing.T) {
	multi := &Selection{
		Items: []SelectionItem{
			{
				FilePath:  " src/App.tsx ",
				StartLine: 10,
				EndLine:   15,
				Text:      "first snippet",
			},
			{
				FilePath: "src/components/GitDiffViewer.tsx",
				LineRanges: []SelectionLineRange{
					{StartLine: 20, EndLine: 22},
					{StartLine: 40, EndLine: 40},
				},
				Text: "second snippet",
			},
		},
	}

	got := ExchangeSelectionFrom(multi)
	if got == nil || len(got.Items) != 2 {
		t.Fatalf("ExchangeSelectionFrom multi = %#v, want 2 items", got)
	}
	if got.Items[0].FilePath != "src/App.tsx" || got.Items[1].FilePath != "src/components/GitDiffViewer.tsx" {
		t.Fatalf("unexpected persisted items: %#v", got.Items)
	}

	filtered := ExchangeSelectionFrom(&Selection{
		Items: []SelectionItem{
			{FilePath: "only.ts", StartLine: 5, EndLine: 5},
			{},
		},
	})
	if filtered == nil || len(filtered.Items) != 1 || filtered.Items[0].FilePath != "only.ts" {
		t.Fatalf("empty items should be filtered out, got %#v", filtered)
	}

	prompt := buildUserPrompt("compare these", ClientContext{Selection: multi})
	want := strings.Join([]string{
		"compare these",
		"[USER_SELECTION]",
		"file:  src/App.tsx ",
		"line range: 10-15",
		"selected text: first snippet",
		"",
		"file: src/components/GitDiffViewer.tsx",
		"line ranges: 20-22, 40",
		"selected text: second snippet",
	}, "\n")
	if prompt != want {
		t.Fatalf("buildUserPrompt multi mismatch:\ngot:\n%s\n\nwant:\n%s", prompt, want)
	}
}

func TestBuildPromptAddsReplyTipsOnlyWhenUserMessageFallbackIsRequested(t *testing.T) {
	service := &Service{}

	initial := service.BuildPrompt(BuildPromptInput{
		Message:                       "hello",
		IsInitial:                     true,
		IncludeReplyTipsInUserMessage: true,
	})
	if initial != "hello\n\n"+replyTips {
		t.Fatalf("initial prompt does not put the user message before reply tips: %q", initial)
	}

	followup := service.BuildPrompt(BuildPromptInput{
		Message: "hello again",
	})
	if strings.Contains(followup, "[REPLY_TIPS]") {
		t.Fatalf("follow-up prompt unexpectedly contains reply tips: %q", followup)
	}

	native := service.BuildPrompt(BuildPromptInput{
		Message:   "hello",
		IsInitial: true,
	})
	if native != "hello" {
		t.Fatalf("native-instruction prompt changed the user message: %q", native)
	}

	plugin := service.BuildPrompt(BuildPromptInput{
		Message:   "build a plugin",
		IsInitial: true,
		ClientContext: ClientContext{
			PluginCatalog: "plugin catalog",
		},
	})
	if strings.Contains(plugin, "[REPLY_TIPS]") {
		t.Fatalf("plugin prompt unexpectedly contains reply tips: %q", plugin)
	}
}

func TestSessionNameScore(t *testing.T) {
	testCases := []struct {
		name    string
		message string
		want    int
	}{
		{name: "empty", message: "", want: 0},
		{name: "chinese", message: "请帮我排查会话列表刷新问题", want: 13},
		{name: "english token counts once", message: "abcdefghijkl", want: 1},
		{name: "mixed", message: "修复 session list refresh", want: 5},
		{name: "punctuation ignored", message: "fix, bug!", want: 2},
		{name: "digits join token", message: "fix v2 api", want: 3},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sessionNameScore(tc.message); got != tc.want {
				t.Fatalf("sessionNameScore(%q) = %d, want %d", tc.message, got, tc.want)
			}
		})
	}
}

func TestNormalizeSessionNameCandidateOnlyCleans(t *testing.T) {
	input := "  \"这是 一个 很长 的 标题 candidate with trailing punctuation!!!\"  "
	want := "这是 一个 很长 的 标题 candidate with trailing punctuation"
	if got := normalizeSessionNameCandidate(input); got != want {
		t.Fatalf("normalizeSessionNameCandidate(%q) = %q, want %q", input, got, want)
	}
}

func TestSessionNameRunnerRealAgent(t *testing.T) {
	if os.Getenv("MINDFS_RUN_REAL_AGENT") != "1" {
		t.Skip("set MINDFS_RUN_REAL_AGENT=1 to run real agent interaction test")
	}

	cfg, err := agent.LoadConfig("")
	if err != nil {
		t.Skipf("LoadConfig failed: %v", err)
	}

	agentName, ok := selectRunnableAgent(cfg)
	if !ok {
		t.Skip("no runnable configured agent found (set MINDFS_IT_AGENT_NAME)")
	}

	pool := agent.NewPool(cfg)
	defer pool.CloseAll()

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	got, err := sessionNameRunner(ctx, pool, t.TempDir(), SuggestSessionNameInput{
		SessionKey:   "real-it-" + time.Now().UTC().Format("20060102-150405"),
		Agent:        agentName,
		FirstMessage: "Please help me investigate why the session list does not refresh immediately after a new session is created.",
	})
	if err != nil {
		t.Fatalf("sessionNameRunner returned error: %v", err)
	}
	if strings.TrimSpace(got) == "" {
		t.Fatal("sessionNameRunner returned empty title")
	}
	if strings.Contains(got, "\n") {
		t.Fatalf("sessionNameRunner returned multi-line title: %q", got)
	}
}

func TestSessionNameRunnerSkipsWithoutAgentOrPool(t *testing.T) {
	testCases := []struct {
		name  string
		input SuggestSessionNameInput
	}{
		{
			name: "missing agent",
			input: SuggestSessionNameInput{
				SessionKey:   "s-1",
				FirstMessage: "hello world session title",
			},
		},
		{
			name: "missing pool",
			input: SuggestSessionNameInput{
				SessionKey:   "s-1",
				Agent:        "codex",
				FirstMessage: "hello world session title",
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := sessionNameRunner(context.Background(), nil, "/tmp/root", tc.input)
			if err != nil || got != "" {
				t.Fatalf("sessionNameRunner = (%q, %v), want empty nil", got, err)
			}
		})
	}
}

func TestAssistantAuxLineBeforeFollowingText(t *testing.T) {
	for _, tc := range []struct {
		before string
		line   int
	}{
		{"", 0},
		{"\n\n", 0},
		{"说明", 1},
		{"说明\n", 1},
		{"说明\n\n", 1},
		{"第一行\n第二行\n", 2},
		{"第一行\n\n第二行\n\n", 3},
	} {
		before := tc.before
		t.Run(fmt.Sprintf("prefix_%q", before), func(t *testing.T) {
			line := currentAssistantLine(before)
			if line != tc.line {
				t.Fatalf("aux line = %d, want %d", line, tc.line)
			}
			content := appendResponseChunk(before, string(agenttypes.EventTypeToolCall), "工具后的回复\n后续内容")
			if before == "" || strings.HasSuffix(before, "\n") {
				if content != before+"工具后的回复\n后续内容" {
					t.Fatalf("response whitespace changed: %q", content)
				}
			}
			// Match the history viewer's line-based split around an auxiliary event.
			lines := strings.Split(content, "\n")
			preceding := strings.Join(lines[:line], "\n")
			following := strings.Join(lines[line:], "\n")
			if strings.TrimRight(preceding, "\n") != strings.TrimRight(before, "\n") {
				t.Fatalf("text before tool = %q, want %q", preceding, before)
			}
			if strings.TrimLeft(following, "\n") != "工具后的回复\n后续内容" {
				t.Fatalf("text after tool = %q", following)
			}
		})
	}
}

func TestAppendResponseChunk(t *testing.T) {
	testCases := []struct {
		name     string
		current  string
		lastType string
		chunk    string
		want     string
	}{
		{
			name:     "plain message append",
			current:  "Hello",
			lastType: string(agenttypes.EventTypeMessageChunk),
			chunk:    " world",
			want:     "Hello world",
		},
		{
			name:     "insert separator after thought",
			current:  "First paragraph.",
			lastType: string(agenttypes.EventTypeThoughtChunk),
			chunk:    "Second paragraph.",
			want:     "First paragraph.\n\nSecond paragraph.",
		},
		{
			name:     "insert separator after tool call update",
			current:  "Result summary.",
			lastType: string(agenttypes.EventTypeToolUpdate),
			chunk:    "Follow-up details.",
			want:     "Result summary.\n\nFollow-up details.",
		},
		{
			name:     "keep existing trailing newline",
			current:  "Result summary.\n",
			lastType: string(agenttypes.EventTypeToolCall),
			chunk:    "Follow-up details.",
			want:     "Result summary.\nFollow-up details.",
		},
		{
			name:     "no prefix on empty response",
			current:  "",
			lastType: string(agenttypes.EventTypeToolCall),
			chunk:    "Fresh text.",
			want:     "Fresh text.",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := appendResponseChunk(tc.current, tc.lastType, tc.chunk); got != tc.want {
				t.Fatalf("appendResponseChunk(%q, %q, %q) = %q, want %q", tc.current, tc.lastType, tc.chunk, got, tc.want)
			}
		})
	}
}

func TestIsResponseParagraphBoundary(t *testing.T) {
	foldedPriorTool := agenttypes.Event{
		Type: agenttypes.EventTypeToolUpdate,
		Data: agenttypes.ToolCall{CallID: "bg-prev", Status: "complete", Title: "npm build"},
	}
	if isResponseParagraphBoundary(foldedPriorTool, true, false) {
		t.Fatal("folded tool update from a prior turn must not split streaming response text")
	}

	inProgressSeenTool := agenttypes.Event{
		Type: agenttypes.EventTypeToolUpdate,
		Data: agenttypes.ToolCall{CallID: "bg-cur", Status: "running", Title: "npm build"},
	}
	if isResponseParagraphBoundary(inProgressSeenTool, false, true) {
		t.Fatal("in-progress update for an already-seen tool must not split streaming response text")
	}

	heartbeatUpdate := agenttypes.Event{
		Type: agenttypes.EventTypeToolUpdate,
		Data: agenttypes.ToolCall{
			CallID:  "hb-1",
			Status:  "running",
			RawType: "claude_task",
			Meta:    map[string]any{"subtype": "task_progress"},
		},
	}
	if isResponseParagraphBoundary(heartbeatUpdate, false, false) {
		t.Fatal("non-persisted heartbeat tool update must not split streaming response text")
	}

	completedSeenTool := agenttypes.Event{
		Type: agenttypes.EventTypeToolUpdate,
		Data: agenttypes.ToolCall{CallID: "call-1", Status: "complete", Title: "go test"},
	}
	if isResponseParagraphBoundary(completedSeenTool, false, true) {
		t.Fatal("completion update for an already-seen background tool arriving mid-stream must not split streaming response text")
	}

	firstSeenToolUpdate := agenttypes.Event{
		Type: agenttypes.EventTypeToolUpdate,
		Data: agenttypes.ToolCall{CallID: "call-new", Status: "running", Title: "read_file"},
	}
	if !isResponseParagraphBoundary(firstSeenToolUpdate, false, false) {
		t.Fatal("first visible tool update should remain a paragraph boundary")
	}

	if isResponseParagraphBoundary(agenttypes.Event{Type: agenttypes.EventTypeThoughtChunk, Data: agenttypes.ThoughtChunk{Content: ""}}, false, false) {
		t.Fatal("empty thought chunk must not split streaming response text")
	}
	if isResponseParagraphBoundary(agenttypes.Event{Type: agenttypes.EventTypePlanUpdate, Data: agenttypes.PlanUpdate{Content: "   "}}, false, false) {
		t.Fatal("empty plan update must not split streaming response text")
	}
	if isResponseParagraphBoundary(agenttypes.Event{Type: agenttypes.EventTypeTodoUpdate, Data: agenttypes.TodoUpdate{}}, false, false) {
		t.Fatal("empty todo update must not split streaming response text")
	}
	if isResponseParagraphBoundary(agenttypes.Event{Type: agenttypes.EventTypeTaskUpdate, Data: agenttypes.TaskListUpdate{}}, false, false) {
		t.Fatal("empty task update must not split streaming response text")
	}
	compactBackfill := agenttypes.Event{
		Type: agenttypes.EventTypeCompact,
		Data: agenttypes.CompactNotice{ID: "checkpoint-387", Status: "completed", PostTokens: 27183},
	}
	if isResponseParagraphBoundary(compactBackfill, false, true) {
		t.Fatal("backfill compact update for an already-seen compact ID must not split streaming response text")
	}
	if !isResponseParagraphBoundary(compactBackfill, false, false) {
		t.Fatal("first compact notice should remain a paragraph boundary")
	}
	if !needsResponseParagraphSeparator("First sentence.", string(agenttypes.EventTypeTaskUpdate)) {
		t.Fatal("task_update boundary between two message chunks should emit paragraph separator")
	}
	if needsResponseParagraphSeparator("First sentence.\n", string(agenttypes.EventTypeTaskUpdate)) {
		t.Fatal("trailing newline should not emit a duplicate paragraph separator")
	}
}

func TestSendMessageUserTimestampUsesInputWhenPresent(t *testing.T) {
	fallback := time.Date(2026, 7, 29, 10, 0, 30, 0, time.UTC)
	actual := time.Date(2026, 7, 29, 10, 0, 0, int(123*time.Millisecond), time.FixedZone("CST", 8*60*60))

	got := sendMessageUserTimestamp(SendMessageInput{UserTimestamp: actual}, fallback)

	if !got.Equal(actual.UTC()) {
		t.Fatalf("sendMessageUserTimestamp = %s, want %s", got.Format(time.RFC3339Nano), actual.UTC().Format(time.RFC3339Nano))
	}
}

func TestSendMessageUserTimestampFallsBackToStartTime(t *testing.T) {
	fallback := time.Date(2026, 7, 29, 10, 0, 30, 0, time.UTC)

	got := sendMessageUserTimestamp(SendMessageInput{}, fallback)

	if !got.Equal(fallback) {
		t.Fatalf("sendMessageUserTimestamp = %s, want fallback %s", got.Format(time.RFC3339Nano), fallback.Format(time.RFC3339Nano))
	}
}

func TestIsNonRecoverableAgentError(t *testing.T) {
	testCases := []struct {
		err  error
		want bool
	}{
		{nil, false},
		{errors.New("codex turn failed: exceeded retry limit, last status: 429 Too Many Requests"), true},
		{errors.New("remote compaction failed while compact_remote retried"), true},
		{errors.New("usageLimitExceeded"), true},
		{errors.New("responseTooManyFailedAttempts"), true},
		{errors.New("temporary websocket EOF"), false},
		{context.Canceled, false},
	}

	for _, tc := range testCases {
		if got := isNonRecoverableAgentError(tc.err); got != tc.want {
			t.Fatalf("isNonRecoverableAgentError(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

func TestGetSessionContextWindowFallsBackToPersistedValue(t *testing.T) {
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := session.NewManager(root)
	current, err := manager.Create(context.Background(), session.CreateInput{
		Type:  session.TypeChat,
		Agent: "codex",
		Name:  "chat",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	want := agenttypes.ContextWindow{
		TotalTokens:        321,
		ModelContextWindow: 200000,
	}
	if err := manager.UpdateLastContextWindow(context.Background(), current, want); err != nil {
		t.Fatalf("update context window: %v", err)
	}

	service := Service{Registry: &commandTestRegistry{root: root, manager: manager}}
	got, err := service.GetSessionContextWindow(context.Background(), GetSessionContextWindowInput{
		RootID: root.ID,
		Key:    current.Key,
	})
	if err != nil {
		t.Fatalf("get context window: %v", err)
	}
	if got != want {
		t.Fatalf("context window = %#v, want %#v", got, want)
	}
}

func TestRecoverAgentTurnStopsOnNonRecoverableError(t *testing.T) {
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := session.NewManager(root)
	current, err := manager.Create(context.Background(), session.CreateInput{
		Type:  session.TypeChat,
		Agent: "codex",
		Name:  "chat",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	service := Service{}
	runtime := &fakeUsecaseAgentSession{id: "codex-thread"}
	var sent []string
	gotSess, err := service.recoverAgentTurn(context.Background(), SendRecoveryInput{
		RootID:            root.ID,
		SessionKey:        current.Key,
		Manager:           manager,
		Current:           current,
		AgentName:         "codex",
		CurrentSession:    runtime,
		Prompt:            "original prompt",
		SawAssistantChunk: true,
		SendWithAttachment: func(_ agenttypes.Session, content string) error {
			sent = append(sent, content)
			return errors.New("codex turn failed: exceeded retry limit, last status: 429 Too Many Requests")
		},
	})
	if err == nil {
		t.Fatal("recoverAgentTurn returned nil error")
	}
	if gotSess != nil {
		t.Fatalf("recoverAgentTurn returned session %#v, want nil", gotSess)
	}
	if len(sent) != 1 || sent[0] != "continue" {
		t.Fatalf("sent = %#v, want one continue recovery attempt", sent)
	}
}

func TestCancelRuntimeAfterNonRecoverableErrorClosesSession(t *testing.T) {
	runtime := &fakeUsecaseAgentSession{id: "codex-thread"}

	cancelRuntimeAfterNonRecoverableError(runtime, nil, "codex", errors.New("429 Too Many Requests"))

	if runtime.cancelCalls != 1 {
		t.Fatalf("cancel calls = %d, want 1", runtime.cancelCalls)
	}
	if runtime.closeCalls != 1 {
		t.Fatalf("close calls = %d, want 1", runtime.closeCalls)
	}
}

func assertFileContent(t *testing.T, path string, want string) {
	t.Helper()
	payload, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%q): %v", path, err)
	}
	if string(payload) != want {
		t.Fatalf("file content = %q, want %q", string(payload), want)
	}
}

func mustWriteFile(t *testing.T, path string, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll(%q): %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile(%q): %v", path, err)
	}
}

func runUsecaseGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s returned error: %v\n%s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out)
}

func runUsecaseSVNCommand(t *testing.T, dir, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s returned error: %v\n%s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out)
}

func usecaseFileURL(path string) string {
	slashed := filepath.ToSlash(path)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	return "file://" + slashed
}

func sameUsecaseTestPath(left, right string) bool {
	left = filepath.Clean(left)
	right = filepath.Clean(right)
	if resolved, err := filepath.EvalSymlinks(left); err == nil {
		left = filepath.Clean(resolved)
	}
	if resolved, err := filepath.EvalSymlinks(right); err == nil {
		right = filepath.Clean(resolved)
	}
	return left == right
}

func selectRunnableAgent(cfg agent.Config) (string, bool) {
	want := strings.TrimSpace(os.Getenv("MINDFS_IT_AGENT_NAME"))
	if want != "" {
		def, ok := cfg.GetAgent(want)
		if !ok {
			return "", false
		}
		if _, err := exec.LookPath(def.Command); err != nil {
			return "", false
		}
		return want, true
	}

	for _, name := range []string{"codex", "claude", "gemini"} {
		def, ok := cfg.GetAgent(name)
		if !ok {
			continue
		}
		if _, err := exec.LookPath(def.Command); err != nil {
			continue
		}
		return name, true
	}
	return "", false
}

type uploadTestRegistry struct {
	root rootfs.RootInfo
}

func (r uploadTestRegistry) GetRoot(rootID string) (rootfs.RootInfo, error) {
	if rootID != r.root.ID {
		return rootfs.RootInfo{}, errors.New("root not found")
	}
	return r.root, nil
}

func (uploadTestRegistry) GetSessionManager(string) (*session.Manager, error) {
	return nil, nil
}

func (uploadTestRegistry) UpsertRoot(string) (rootfs.RootInfo, error) {
	return rootfs.RootInfo{}, nil
}

func (uploadTestRegistry) RemoveRoot(string) (rootfs.RootInfo, error) {
	return rootfs.RootInfo{}, nil
}

func (uploadTestRegistry) RenameRoot(string, string, string) (rootfs.RootInfo, error) {
	return rootfs.RootInfo{}, nil
}

func (uploadTestRegistry) ListRoots() []rootfs.RootInfo {
	return nil
}

func (uploadTestRegistry) GetAgentPool() *agent.Pool {
	return nil
}

func (uploadTestRegistry) GetPreferences() *preferences.Store {
	return nil
}

func (uploadTestRegistry) GetExternalSessionImporter(string) (agenttypes.ExternalSessionImporter, error) {
	return nil, errors.New("not implemented")
}

func (uploadTestRegistry) GetProber() *agent.Prober {
	return nil
}

func (uploadTestRegistry) GetCandidateRegistry() *CandidateRegistry {
	return nil
}

func (uploadTestRegistry) GetFileWatcher(string, *session.Manager) (*rootfs.SharedFileWatcher, error) {
	return nil, nil
}

func (uploadTestRegistry) ReleaseFileWatcher(string, string) {}

type fakeUsecaseAgentSession struct {
	id          string
	cancelCalls int
	closeCalls  int
	onUpdate    func(agenttypes.Event)
}

func (s *fakeUsecaseAgentSession) SendMessage(context.Context, string) error { return nil }

func (s *fakeUsecaseAgentSession) AnswerQuestion(context.Context, agenttypes.AskUserAnswer) error {
	return nil
}

func (s *fakeUsecaseAgentSession) CurrentModel() string { return "" }

func (s *fakeUsecaseAgentSession) SetModel(context.Context, string) error { return nil }

func (s *fakeUsecaseAgentSession) ListModels(context.Context) (agenttypes.ModelList, error) {
	return agenttypes.ModelList{}, nil
}

func (s *fakeUsecaseAgentSession) SetMode(context.Context, string) error { return nil }

func (s *fakeUsecaseAgentSession) SetPlanMode(context.Context, bool) error { return nil }

func (s *fakeUsecaseAgentSession) ListModes(context.Context) (agenttypes.ModeList, error) {
	return agenttypes.ModeList{}, nil
}

func (s *fakeUsecaseAgentSession) ListCommands(context.Context) (agenttypes.CommandList, error) {
	return agenttypes.CommandList{}, nil
}

func (s *fakeUsecaseAgentSession) CancelCurrentTurn() error {
	s.cancelCalls++
	return nil
}

func (s *fakeUsecaseAgentSession) OnUpdate(onUpdate func(agenttypes.Event)) {
	s.onUpdate = onUpdate
}

func (s *fakeUsecaseAgentSession) SessionID() string { return s.id }

func (s *fakeUsecaseAgentSession) ContextWindow(context.Context) (agenttypes.ContextWindow, error) {
	return agenttypes.ContextWindow{}, nil
}

func (s *fakeUsecaseAgentSession) Close() error {
	s.closeCalls++
	return nil
}

func (s *fakeUsecaseAgentSession) emit(event agenttypes.Event) {
	if s.onUpdate != nil {
		s.onUpdate(event)
	}
}

func TestCancelSessionTurnCancelsTransientActiveTurn(t *testing.T) {
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := session.NewManager(root)
	service := Service{Registry: &commandTestRegistry{root: root, manager: manager}}
	sessionKey := "transient-login-test"
	turnCtx, cancel := context.WithCancel(context.Background())
	fakeSession := &fakeUsecaseAgentSession{}
	registerActiveTurn(root.ID, sessionKey, cancel)
	setActiveTurnSession(root.ID, sessionKey, fakeSession)
	defer unregisterActiveTurn(root.ID, sessionKey)

	if err := service.CancelSessionTurn(context.Background(), CancelSessionTurnInput{
		RootID: root.ID,
		Key:    sessionKey,
	}); err != nil {
		t.Fatalf("CancelSessionTurn returned error: %v", err)
	}
	if turnCtx.Err() == nil {
		t.Fatal("expected transient turn context to be canceled")
	}
	if fakeSession.cancelCalls != 1 {
		t.Fatalf("CancelCurrentTurn calls = %d, want 1", fakeSession.cancelCalls)
	}
}

type commandTestRegistry struct {
	root    rootfs.RootInfo
	manager *session.Manager
}

func (r *commandTestRegistry) GetRoot(rootID string) (rootfs.RootInfo, error) {
	if rootID != r.root.ID {
		return rootfs.RootInfo{}, errors.New("root not found")
	}
	return r.root, nil
}

func (r *commandTestRegistry) GetSessionManager(string) (*session.Manager, error) {
	return r.manager, nil
}

func (r *commandTestRegistry) UpsertRoot(string) (rootfs.RootInfo, error) {
	return rootfs.RootInfo{}, nil
}

func (r *commandTestRegistry) RemoveRoot(string) (rootfs.RootInfo, error) {
	return rootfs.RootInfo{}, nil
}

func (r *commandTestRegistry) RenameRoot(string, string, string) (rootfs.RootInfo, error) {
	return rootfs.RootInfo{}, nil
}

func (r *commandTestRegistry) ListRoots() []rootfs.RootInfo {
	return []rootfs.RootInfo{r.root}
}

func (r *commandTestRegistry) GetAgentPool() *agent.Pool {
	return nil
}

func (r *commandTestRegistry) GetPreferences() *preferences.Store {
	return nil
}

func (r *commandTestRegistry) GetExternalSessionImporter(string) (agenttypes.ExternalSessionImporter, error) {
	return nil, errors.New("not implemented")
}

func (r *commandTestRegistry) GetProber() *agent.Prober {
	return nil
}

func (r *commandTestRegistry) GetCandidateRegistry() *CandidateRegistry {
	return NewCandidateRegistry()
}

func (r *commandTestRegistry) GetFileWatcher(string, *session.Manager) (*rootfs.SharedFileWatcher, error) {
	return nil, nil
}

func (r *commandTestRegistry) ReleaseFileWatcher(string, string) {}

type multiRootSearchTestRegistry struct {
	roots    []rootfs.RootInfo
	managers map[string]*session.Manager
}

func (r *multiRootSearchTestRegistry) GetRoot(rootID string) (rootfs.RootInfo, error) {
	for _, root := range r.roots {
		if root.ID == rootID {
			return root, nil
		}
	}
	return rootfs.RootInfo{}, errors.New("root not found")
}

func (r *multiRootSearchTestRegistry) GetSessionManager(rootID string) (*session.Manager, error) {
	manager := r.managers[rootID]
	if manager == nil {
		return nil, errors.New("session manager not found")
	}
	return manager, nil
}

func (r *multiRootSearchTestRegistry) UpsertRoot(string) (rootfs.RootInfo, error) {
	return rootfs.RootInfo{}, nil
}

func (r *multiRootSearchTestRegistry) RemoveRoot(string) (rootfs.RootInfo, error) {
	return rootfs.RootInfo{}, nil
}

func (r *multiRootSearchTestRegistry) RenameRoot(string, string, string) (rootfs.RootInfo, error) {
	return rootfs.RootInfo{}, nil
}

func (r *multiRootSearchTestRegistry) ListRoots() []rootfs.RootInfo {
	return append([]rootfs.RootInfo(nil), r.roots...)
}

func (r *multiRootSearchTestRegistry) GetAgentPool() *agent.Pool {
	return nil
}

func (r *multiRootSearchTestRegistry) GetPreferences() *preferences.Store {
	return nil
}

func (r *multiRootSearchTestRegistry) GetExternalSessionImporter(string) (agenttypes.ExternalSessionImporter, error) {
	return nil, errors.New("not implemented")
}

func (r *multiRootSearchTestRegistry) GetProber() *agent.Prober {
	return nil
}

func (r *multiRootSearchTestRegistry) GetCandidateRegistry() *CandidateRegistry {
	return nil
}

func (r *multiRootSearchTestRegistry) GetFileWatcher(string, *session.Manager) (*rootfs.SharedFileWatcher, error) {
	return nil, nil
}

func (r *multiRootSearchTestRegistry) ReleaseFileWatcher(string, string) {}

type renameManagedDirTestRegistry struct {
	root                       rootfs.RootInfo
	others                     []rootfs.RootInfo
	renameErr                  error
	releaseRootResourcesCalled bool
}

func (r *renameManagedDirTestRegistry) GetRoot(rootID string) (rootfs.RootInfo, error) {
	if rootID != r.root.ID {
		return rootfs.RootInfo{}, errors.New("root not found")
	}
	return r.root, nil
}

func (*renameManagedDirTestRegistry) GetSessionManager(string) (*session.Manager, error) {
	return nil, nil
}

func (*renameManagedDirTestRegistry) UpsertRoot(string) (rootfs.RootInfo, error) {
	return rootfs.RootInfo{}, nil
}

func (*renameManagedDirTestRegistry) RemoveRoot(string) (rootfs.RootInfo, error) {
	return rootfs.RootInfo{}, nil
}

func (r *renameManagedDirTestRegistry) RenameRoot(rootID, name, rootPath string) (rootfs.RootInfo, error) {
	if r.renameErr != nil {
		return rootfs.RootInfo{}, r.renameErr
	}
	if rootID != r.root.ID {
		return rootfs.RootInfo{}, errors.New("root not found")
	}
	r.root.ID = name
	r.root.Name = name
	r.root.RootPath = filepath.Clean(rootPath)
	return r.root, nil
}

func (r *renameManagedDirTestRegistry) ReleaseRootResources(string) {
	r.releaseRootResourcesCalled = true
}

func (r *renameManagedDirTestRegistry) ListRoots() []rootfs.RootInfo {
	roots := []rootfs.RootInfo{r.root}
	roots = append(roots, r.others...)
	return roots
}

func (*renameManagedDirTestRegistry) GetAgentPool() *agent.Pool {
	return nil
}

func (*renameManagedDirTestRegistry) GetPreferences() *preferences.Store {
	return nil
}

func (*renameManagedDirTestRegistry) GetExternalSessionImporter(string) (agenttypes.ExternalSessionImporter, error) {
	return nil, errors.New("not implemented")
}

func (*renameManagedDirTestRegistry) GetProber() *agent.Prober {
	return nil
}

func (*renameManagedDirTestRegistry) GetCandidateRegistry() *CandidateRegistry {
	return nil
}

func (*renameManagedDirTestRegistry) GetFileWatcher(string, *session.Manager) (*rootfs.SharedFileWatcher, error) {
	return nil, nil
}

func (*renameManagedDirTestRegistry) ReleaseFileWatcher(string, string) {}

type sessionCleanupRegistry struct {
	*commandTestRegistry
	cleanup func(context.Context, string, []string) ([]string, error)
}

func (r *sessionCleanupRegistry) DeleteSessionTaskGroups(ctx context.Context, root string, keys []string) ([]string, error) {
	return r.cleanup(ctx, root, keys)
}

func TestDeleteSessionCleansTaskGroupsBeforeDeletingSessions(t *testing.T) {
	for _, fails := range []bool{false, true} {
		name := "success"
		if fails {
			name = "cleanup failure"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			root := rootfs.NewRootInfo("root", "root", t.TempDir())
			manager := session.NewManager(root)
			parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "parent"})
			if err != nil {
				t.Fatal(err)
			}
			execution, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "execution"})
			if err != nil {
				t.Fatal(err)
			}
			child, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, ParentSessionKey: execution.Key, Name: "nested"})
			if err != nil {
				t.Fatal(err)
			}
			called := false
			registry := &sessionCleanupRegistry{commandTestRegistry: &commandTestRegistry{root: root, manager: manager}}
			registry.cleanup = func(_ context.Context, id string, keys []string) ([]string, error) {
				called = true
				if id != root.ID || len(keys) != 1 || keys[0] != parent.Key {
					t.Fatalf("wrong cleanup target: %s %v", id, keys)
				}
				if _, err := manager.Get(ctx, parent.Key, 0); err != nil {
					t.Fatal("parent deleted before cleanup", err)
				}
				if fails {
					return nil, errors.New("could not stop execution")
				}
				return []string{execution.Key}, nil
			}
			svc := Service{Registry: registry}
			_, err = svc.DeleteSession(ctx, DeleteSessionInput{RootID: root.ID, Key: parent.Key})
			if !called || (err != nil) != fails {
				t.Fatalf("called=%v err=%v", called, err)
			}
			for _, key := range []string{parent.Key, execution.Key, child.Key} {
				_, err := manager.Get(ctx, key, 0)
				if (err == nil) != fails {
					t.Fatalf("incorrect session retention %s: %v", key, err)
				}
			}
		})
	}
}

func TestBuildPromptAddsMindFSContextOnlyToInitialMessage(t *testing.T) {
	root := rootfs.NewRootInfo("root", "root", t.TempDir())
	manager := session.NewManager(root)
	service := &Service{}
	for _, taskID := range []string{"", "task-test"} {
		for _, initial := range []bool{true, false} {
			prompt := service.BuildPrompt(BuildPromptInput{Message: "Task instructions", IsInitial: initial, Manager: manager, Session: &session.Session{Key: "session-test", TaskID: taskID}})
			if strings.Count(prompt, "MindFS context:") != map[bool]int{true: 1, false: 0}[initial] {
				t.Fatalf("wrong context count for task=%q initial=%v: %s", taskID, initial, prompt)
			}
			if initial && !strings.Contains(prompt, "root_id=root session_key=session-test") {
				t.Fatalf("missing session identity: %s", prompt)
			}
			if strings.Contains(prompt, "task_id=") != (initial && taskID != "") {
				t.Fatalf("wrong task identity for task=%q initial=%v: %s", taskID, initial, prompt)
			}
			if initial && taskID != "" && !strings.Contains(prompt, "task_id="+taskID) {
				t.Fatalf("missing task identity: %s", prompt)
			}
			if initial && !strings.Contains(prompt, "do not write code in this main session") {
				t.Fatalf("missing main session delegation rule: %s", prompt)
			}
		}
	}
}

func TestSvnRelatedFileDiffRejectsRepoPathOutsideRoot(t *testing.T) {
	base := t.TempDir()
	rootDir := filepath.Join(base, "root")
	outsideDir := filepath.Join(base, "outside")
	if err := os.MkdirAll(rootDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	root := rootfs.NewRootInfo("root", "svn-root", rootDir)
	service := Service{Registry: uploadTestRegistry{root: root}}
	_, err := service.GetSvnRelatedFileDiff(context.Background(), SvnRelatedFileDiffInput{
		RootID:   root.ID,
		RepoPath: outsideDir,
		Path:     "file.txt",
	})
	if err == nil || !strings.Contains(err.Error(), "inside the managed root") {
		t.Fatalf("GetSvnRelatedFileDiff error = %v, want outside-root rejection", err)
	}
}

func TestClaudeSubagentRouterReusesSameChildAcrossParentTurns(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := session.NewManager(root)
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "parent"})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}

	var created []*session.Session
	newRouter := func() *claudeSubagentRouter {
		return newClaudeSubagentRouter(subagentSessionInput{
			RootID:  root.ID,
			Parent:  parent,
			Agent:   "claude",
			Model:   "sonnet",
			Mode:    "default",
			Effort:  "medium",
			Manager: manager,
			OnCreated: func(child *session.Session) {
				created = append(created, child)
			},
		})
	}

	// Parent Turn 1: spawn subagent a63264b651f528ea9 via call_00.
	r1 := newRouter()
	r1.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeToolCall,
		Data: agenttypes.ToolCall{
			CallID:  "call_00",
			Title:   "Check MCP lifecycle",
			Status:  "running",
			Kind:    agenttypes.ToolKindTask,
			RawType: "tool_use",
			Meta:    map[string]any{"prompt": "First question"},
		},
	})
	r1.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeToolCall,
		Data: agenttypes.ToolCall{
			CallID:  "call_00",
			Title:   "Check MCP lifecycle",
			Status:  "running",
			Kind:    agenttypes.ToolKindTask,
			RawType: "claude_task",
			Meta: map[string]any{
				"parentToolUseId": "call_00",
				"taskId":          "a63264b651f528ea9",
				"taskDescription": "Check MCP lifecycle",
			},
		},
	})
	// Chunk arrives without TaskID; router resolves taskId via call_00 mapping.
	if !r1.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageChunk,
		Data: agenttypes.MessageChunk{Content: "First answer", ParentToolUseID: "call_00"},
	}) {
		t.Fatal("turn 1 subagent chunk not consumed")
	}
	r1.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageDone,
		Data: agenttypes.MessageDone{ParentToolUseID: "call_00", TaskID: "a63264b651f528ea9"},
	})
	r1.FinishAll()

	if len(created) != 1 {
		t.Fatalf("created after turn 1 = %d, want 1", len(created))
	}

	// Parent Turn 2: fresh router, SendMessage reuses a63264b651f528ea9 via call_02.
	r2 := newRouter()
	if consumed := r2.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeToolCall,
		Data: agenttypes.ToolCall{
			CallID:  "call_02",
			Title:   "SendMessage",
			Status:  "running",
			Kind:    agenttypes.ToolKindOther,
			RawType: "tool_use",
			Meta: map[string]any{
				"taskId": "a63264b651f528ea9",
				"prompt": "Follow-up question",
			},
		},
	}); consumed {
		t.Fatal("parent SendMessage tool call should stay on parent")
	}
	if !r2.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageChunk,
		Data: agenttypes.MessageChunk{Content: "Second answer", ParentToolUseID: "call_02"},
	}) {
		t.Fatal("turn 2 resumed subagent chunk not consumed")
	}
	r2.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageDone,
		Data: agenttypes.MessageDone{ParentToolUseID: "call_02"},
	})
	r2.FinishAll()

	if len(created) != 1 {
		t.Fatalf("created after turn 2 reuse = %d, want 1 (must reuse same child session)", len(created))
	}
	loaded, err := manager.Get(ctx, created[0].Key, 0)
	if err != nil {
		t.Fatalf("get child: %v", err)
	}
	if len(loaded.Exchanges) != 4 {
		t.Fatalf("child exchanges len = %d (%#v), want 4 (user1, agent1, user2, agent2)", len(loaded.Exchanges), loaded.Exchanges)
	}
	if loaded.Exchanges[0].Role != "user" || loaded.Exchanges[0].Content != "First question" ||
		loaded.Exchanges[1].Role != "agent" || loaded.Exchanges[1].Content != "First answer" ||
		loaded.Exchanges[2].Role != "user" || loaded.Exchanges[2].Content != "Follow-up question" ||
		loaded.Exchanges[3].Role != "agent" || loaded.Exchanges[3].Content != "Second answer" {
		t.Fatalf("unexpected child exchanges: %#v", loaded.Exchanges)
	}
}

func TestClaudeSubagentRouterReopensSameChildWithinSameTurn(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := session.NewManager(root)
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "parent"})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}

	var created []*session.Session
	r := newClaudeSubagentRouter(subagentSessionInput{
		RootID:    root.ID,
		Parent:    parent,
		Agent:     "claude",
		Manager:   manager,
		OnCreated: func(child *session.Session) { created = append(created, child) },
	})

	r.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeToolCall,
		Data: agenttypes.ToolCall{
			CallID:  "call_1",
			Kind:    agenttypes.ToolKindTask,
			RawType: "tool_use",
			Meta:    map[string]any{"prompt": "Prompt 1", "taskId": "agent-same"},
		},
	})
	r.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageChunk,
		Data: agenttypes.MessageChunk{Content: "Reply 1", ParentToolUseID: "call_1", TaskID: "agent-same"},
	})
	r.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageDone,
		Data: agenttypes.MessageDone{ParentToolUseID: "call_1", TaskID: "agent-same"},
	})

	// Second invocation in the same parent turn reuses agent-same under call_2.
	r.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeToolCall,
		Data: agenttypes.ToolCall{
			CallID:  "call_2",
			Title:   "SendMessage",
			Kind:    agenttypes.ToolKindOther,
			RawType: "tool_use",
			Meta:    map[string]any{"prompt": "Prompt 2", "taskId": "agent-same"},
		},
	})
	r.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageChunk,
		Data: agenttypes.MessageChunk{Content: "Reply 2", ParentToolUseID: "call_2", TaskID: "agent-same"},
	})
	r.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageDone,
		Data: agenttypes.MessageDone{ParentToolUseID: "call_2", TaskID: "agent-same"},
	})
	r.FinishAll()

	if len(created) != 1 {
		t.Fatalf("created = %d, want 1", len(created))
	}
	loaded, err := manager.Get(ctx, created[0].Key, 0)
	if err != nil {
		t.Fatalf("get child: %v", err)
	}
	if len(loaded.Exchanges) != 4 {
		t.Fatalf("child exchanges = %#v, want 4", loaded.Exchanges)
	}
	if loaded.Exchanges[2].Content != "Prompt 2" || loaded.Exchanges[3].Content != "Reply 2" {
		t.Fatalf("unexpected reopened turn exchanges: %#v", loaded.Exchanges)
	}
}

func TestClaudeSubagentRouterSeedsReusePromptWhileChildOpen(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := session.NewManager(root)
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "parent"})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}

	var created []*session.Session
	r := newClaudeSubagentRouter(subagentSessionInput{
		RootID:    root.ID,
		Parent:    parent,
		Agent:     "claude",
		Manager:   manager,
		OnCreated: func(child *session.Session) { created = append(created, child) },
	})

	// Parent spawns the subagent and the child starts streaming a tool call,
	// but has not finished its first turn yet.
	r.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeToolCall,
		Data: agenttypes.ToolCall{
			CallID:  "call_1",
			Title:   "Sleep",
			Kind:    agenttypes.ToolKindTask,
			RawType: "claude_task",
			Meta: map[string]any{
				"parentToolUseId": "call_1",
				"taskId":          "agent-open",
				"taskDescription": "Sleep",
				"prompt":          "First prompt",
			},
		},
	})
	r.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeToolCall,
		Data: agenttypes.ToolCall{
			CallID:  "child-call-1",
			Title:   "sleep 20",
			Status:  "running",
			Kind:    agenttypes.ToolKindExecute,
			RawType: "tool_use",
			Meta: map[string]any{
				"parentToolUseId": "call_1",
				"taskId":          "agent-open",
				"subagentType":    "general-purpose",
				"taskDescription": "Sleep",
			},
		},
	})

	// SendMessage reuses the still-open subagent; the reused prompt must be
	// seeded as a user exchange even though the child stream never restarts.
	if consumed := r.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeToolCall,
		Data: agenttypes.ToolCall{
			CallID:  "call_2",
			Title:   "SendMessage",
			Status:  "completed",
			Kind:    agenttypes.ToolKindOther,
			RawType: "tool_use",
			Meta: map[string]any{
				"taskId": "agent-open",
				"prompt": "Follow-up prompt",
			},
		},
	}); consumed {
		t.Fatal("parent SendMessage tool call should stay on parent")
	}

	r.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageChunk,
		Data: agenttypes.MessageChunk{Content: "Done", ParentToolUseID: "call_1", TaskID: "agent-open"},
	})
	r.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageDone,
		Data: agenttypes.MessageDone{ParentToolUseID: "call_1", TaskID: "agent-open"},
	})
	r.FinishAll()

	if len(created) != 1 {
		t.Fatalf("created = %d, want 1", len(created))
	}
	loaded, err := manager.Get(ctx, created[0].Key, 0)
	if err != nil {
		t.Fatalf("get child: %v", err)
	}
	if len(loaded.Exchanges) != 3 {
		t.Fatalf("child exchanges = %#v, want 3 (user1, user2, agent)", loaded.Exchanges)
	}
	if loaded.Exchanges[0].Role != "user" || loaded.Exchanges[0].Content != "First prompt" ||
		loaded.Exchanges[1].Role != "user" || loaded.Exchanges[1].Content != "Follow-up prompt" ||
		loaded.Exchanges[2].Role != "agent" || loaded.Exchanges[2].Content != "Done" {
		t.Fatalf("unexpected child exchanges: %#v", loaded.Exchanges)
	}
	auxBySeq, err := manager.GetExchangeAux(ctx, created[0].Key, 0)
	if err != nil {
		t.Fatalf("get child aux: %v", err)
	}
	agentSeq := loaded.Exchanges[2].Seq
	foundToolCall := false
	for seq, items := range auxBySeq {
		for _, item := range items {
			if item.ToolCall == nil || item.ToolCall.CallID != "child-call-1" {
				continue
			}
			foundToolCall = true
			if seq != agentSeq {
				t.Fatalf("child tool call aux seq = %d, want agent seq %d", seq, agentSeq)
			}
		}
	}
	if !foundToolCall {
		t.Fatalf("child tool call aux missing: %#v", auxBySeq)
	}
}

func TestClaudeSubagentRouterRoutesChildToolUpdatesAcrossParentTurns(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := session.NewManager(root)
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "parent"})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}

	var created []*session.Session
	newRouter := func() *claudeSubagentRouter {
		return newClaudeSubagentRouter(subagentSessionInput{
			RootID:    root.ID,
			Parent:    parent,
			Agent:     "claude",
			Manager:   manager,
			OnCreated: func(child *session.Session) { created = append(created, child) },
		})
	}

	r1 := newRouter()
	r1.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeToolCall,
		Data: agenttypes.ToolCall{
			CallID:  "call_1",
			Title:   "Sleep agent A",
			Kind:    agenttypes.ToolKindTask,
			RawType: "claude_task",
			Meta: map[string]any{
				"parentToolUseId": "call_1",
				"taskId":          "agent-A",
				"taskDescription": "Sleep agent A",
				"prompt":          "Use Bash sleep 60",
			},
		},
	})
	childMeta := map[string]any{
		"parentToolUseId": "call_1",
		"taskId":          "agent-A",
		"subagentType":    "general-purpose",
		"taskDescription": "Sleep agent A",
	}
	r1.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeToolCall,
		Data: agenttypes.ToolCall{
			CallID: "call-wait60",
			Title:  "Wait 60 seconds",
			Status: "running",
			Kind:   agenttypes.ToolKindExecute,
			Meta:   childMeta,
		},
	})
	if consumed := r1.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeToolCall,
		Data: agenttypes.ToolCall{
			CallID: "call_2",
			Title:  "SendMessage",
			Status: "completed",
			Kind:   agenttypes.ToolKindOther,
			Meta: map[string]any{
				"taskId": "agent-A",
				"prompt": "Sleep again 30",
			},
		},
	}); consumed {
		t.Fatal("parent SendMessage tool call should stay on parent")
	}

	// A later parent turn creates a fresh router with an empty in-memory child
	// map. The running child's completion update must still reach the child
	// session instead of leaking into the parent exchange.
	r2 := newRouter()
	if consumed := r2.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeToolUpdate,
		Data: agenttypes.ToolCall{
			CallID: "call-wait60",
			Title:  "Wait 60 seconds",
			Status: "completed",
			Kind:   agenttypes.ToolKindExecute,
			Meta:   childMeta,
		},
	}); !consumed {
		t.Fatal("child tool update on fresh router was not routed to the child")
	}
	if consumed := r2.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeToolCall,
		Data: agenttypes.ToolCall{
			CallID: "call-wait30",
			Title:  "Wait 30 seconds",
			Status: "running",
			Kind:   agenttypes.ToolKindExecute,
			Meta:   childMeta,
		},
	}); !consumed {
		t.Fatal("second child tool call was not routed to the child")
	}
	if consumed := r2.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeToolUpdate,
		Data: agenttypes.ToolCall{
			CallID: "call-wait30",
			Title:  "Wait 30 seconds",
			Status: "completed",
			Kind:   agenttypes.ToolKindExecute,
			Meta:   childMeta,
		},
	}); !consumed {
		t.Fatal("second child tool update was not routed to the child")
	}
	r2.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageChunk,
		Data: agenttypes.MessageChunk{Content: "A done sleeping again", ParentToolUseID: "call_1", TaskID: "agent-A"},
	})
	r2.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageDone,
		Data: agenttypes.MessageDone{ParentToolUseID: "call_1", TaskID: "agent-A"},
	})
	r2.FinishAll()

	if len(created) != 1 {
		t.Fatalf("created = %d, want 1", len(created))
	}
	loaded, err := manager.Get(ctx, created[0].Key, 0)
	if err != nil {
		t.Fatalf("get child: %v", err)
	}
	if len(loaded.Exchanges) != 3 {
		t.Fatalf("child exchanges = %#v, want 3 (user1, user2, agent)", loaded.Exchanges)
	}
	if loaded.Exchanges[0].Content != "Use Bash sleep 60" ||
		loaded.Exchanges[1].Content != "Sleep again 30" ||
		loaded.Exchanges[2].Content != "A done sleeping again" {
		t.Fatalf("unexpected child exchanges: %#v", loaded.Exchanges)
	}
	auxBySeq, err := manager.GetExchangeAux(ctx, created[0].Key, 0)
	if err != nil {
		t.Fatalf("get child aux: %v", err)
	}
	agentSeq := loaded.Exchanges[2].Seq
	statuses := map[string]string{}
	for seq, items := range auxBySeq {
		for _, item := range items {
			if item.ToolCall == nil {
				continue
			}
			if seq != agentSeq {
				t.Fatalf("child tool call %s aux seq = %d, want agent seq %d", item.ToolCall.CallID, seq, agentSeq)
			}
			statuses[item.ToolCall.CallID] = item.ToolCall.Status
		}
	}
	if len(statuses) != 2 || statuses["call-wait60"] != "completed" || statuses["call-wait30"] != "completed" {
		t.Fatalf("child tool calls = %#v, want both wait60 and wait30 completed", statuses)
	}
}

func TestFoldPersistedToolUpdateUpdatesExistingAuxCard(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := session.NewManager(root)
	created, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "antigravity", Name: "root"})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := manager.AddExchangeAux(ctx, created.Key, session.ExchangeAux{
		Seq: 2,
		ToolCall: &agenttypes.ToolCall{
			CallID:  "call-bg-1",
			Title:   "run_command",
			Status:  "in_progress",
			Kind:    agenttypes.ToolKindExecute,
			RawType: "run_command",
		},
	}); err != nil {
		t.Fatalf("add aux: %v", err)
	}
	updated := agenttypes.ToolCall{
		CallID:  "call-bg-1",
		Title:   "Start-Sleep -Seconds 60",
		Status:  "cancelled",
		Kind:    agenttypes.ToolKindExecute,
		RawType: "run_command",
	}
	if merged, ok := foldPersistedToolUpdate(ctx, manager, created.Key, updated); !ok || merged.Status != "cancelled" || merged.Title != "Start-Sleep -Seconds 60" {
		t.Fatalf("expected persisted card to be folded, got ok=%v merged=%#v", ok, merged)
	}
	if _, ok := foldPersistedToolUpdate(ctx, manager, created.Key, agenttypes.ToolCall{CallID: "call-unknown", Status: "complete"}); ok {
		t.Fatal("unknown call id must not report folded")
	}
	auxBySeq, err := manager.GetExchangeAux(ctx, created.Key, 0)
	if err != nil {
		t.Fatalf("get aux: %v", err)
	}
	items := auxBySeq[2]
	if len(items) != 1 || items[0].ToolCall == nil {
		t.Fatalf("aux[2] = %#v", items)
	}
	if items[0].ToolCall.Status != "cancelled" || items[0].ToolCall.Title != "Start-Sleep -Seconds 60" {
		t.Fatalf("folded tool call = %#v", items[0].ToolCall)
	}
}

func TestAttachBackgroundSessionUpdatesPersistsMultipleTurns(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := session.NewManager(root)
	child, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "codex", Name: "sub"})
	if err != nil {
		t.Fatalf("create child: %v", err)
	}

	rt := &syntheticAgentSession{id: "codex-thread-1"}
	markDone := attachBackgroundSessionUpdates(ctx, subagentSessionInput{
		RootID:  root.ID,
		Agent:   "codex",
		Manager: manager,
	}, child, rt)

	rt.emit(agenttypes.Event{Type: agenttypes.EventTypeMessageChunk, Data: agenttypes.MessageChunk{Content: "Turn 1 reply"}})
	rt.emit(agenttypes.Event{Type: agenttypes.EventTypeMessageDone, Data: agenttypes.MessageDone{}})

	rt.emit(agenttypes.Event{Type: agenttypes.EventTypeMessageChunk, Data: agenttypes.MessageChunk{Content: "Turn 2 reply"}})
	rt.emit(agenttypes.Event{Type: agenttypes.EventTypeMessageDone, Data: agenttypes.MessageDone{}})
	markDone()

	loaded, err := manager.Get(ctx, child.Key, 0)
	if err != nil {
		t.Fatalf("get child: %v", err)
	}
	if len(loaded.Exchanges) != 2 {
		t.Fatalf("len(Exchanges) = %d (%#v), want 2", len(loaded.Exchanges), loaded.Exchanges)
	}
	if loaded.Exchanges[0].Content != "Turn 1 reply" || loaded.Exchanges[1].Content != "Turn 2 reply" {
		t.Fatalf("unexpected exchanges: %#v", loaded.Exchanges)
	}
}

func TestAttachBackgroundSessionUpdatesSerializesConcurrentStreamEvents(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := session.NewManager(root)
	child, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "concurrent child"})
	if err != nil {
		t.Fatalf("create child: %v", err)
	}

	rt := &syntheticAgentSession{id: "claude-thread-concurrent"}
	var callbacksMu sync.Mutex
	callbacks := 0
	markDone := attachBackgroundSessionUpdates(ctx, subagentSessionInput{
		RootID:  root.ID,
		Agent:   "claude",
		Manager: manager,
		OnUpdate: func(_ string, _ agenttypes.Event) {
			callbacksMu.Lock()
			callbacks++
			callbacksMu.Unlock()
		},
	}, child, rt)

	const workers = 6
	const perWorker = 20
	start := make(chan struct{})
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			<-start
			for i := 0; i < perWorker; i++ {
				marker := fmt.Sprintf("m%d-%d|", w, i)
				if w%2 == 0 {
					rt.emit(agenttypes.Event{Type: agenttypes.EventTypeMessageChunk, Data: agenttypes.MessageChunk{Content: marker}})
				} else {
					rt.emit(agenttypes.Event{Type: agenttypes.EventTypeThoughtChunk, Data: agenttypes.ThoughtChunk{Content: marker}})
				}
			}
		}(w)
	}
	close(start)
	wg.Wait()
	markDone()

	loaded, err := manager.Get(ctx, child.Key, 0)
	if err != nil {
		t.Fatalf("get child: %v", err)
	}
	if len(loaded.Exchanges) != 1 {
		t.Fatalf("expected single exchange, got %d: %#v", len(loaded.Exchanges), loaded.Exchanges)
	}
	content := loaded.Exchanges[0].Content
	auxBySeq, err := manager.GetExchangeAux(ctx, child.Key, 0)
	if err != nil {
		t.Fatalf("get aux: %v", err)
	}
	var thoughts strings.Builder
	for _, seq := range []int{1} {
		for _, item := range auxBySeq[seq] {
			thoughts.WriteString(item.Thought)
		}
	}
	for w := 0; w < workers; w++ {
		for i := 0; i < perWorker; i++ {
			marker := fmt.Sprintf("m%d-%d|", w, i)
			haystack := content
			if w%2 != 0 {
				haystack = thoughts.String()
			}
			if !strings.Contains(haystack, marker) {
				t.Fatalf("missing marker %q in persisted output (w=%d i=%d)", marker, w, i)
			}
		}
	}
	callbacksMu.Lock()
	callbackTotal := callbacks
	callbacksMu.Unlock()
	if callbackTotal == 0 {
		t.Fatal("expected stream callbacks to be delivered")
	}
}

func TestAttachBackgroundSessionUpdatesFinishDoesNotBlockOnPendingEmit(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := session.NewManager(root)
	child, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "blocking emit child"})
	if err != nil {
		t.Fatalf("create child: %v", err)
	}

	rt := &syntheticAgentSession{id: "claude-thread-blocking"}
	emitEntered := make(chan struct{})
	releaseEmit := make(chan struct{})
	var mu sync.Mutex
	blockedFirst := false
	doneEvents := 0
	delivered := make([]string, 0, 4)
	markDone := attachBackgroundSessionUpdates(ctx, subagentSessionInput{
		RootID:  root.ID,
		Agent:   "claude",
		Manager: manager,
		OnUpdate: func(_ string, update agenttypes.Event) {
			mu.Lock()
			switch update.Type {
			case agenttypes.EventTypeMessageChunk:
				if chunk, ok := update.Data.(agenttypes.MessageChunk); ok {
					delivered = append(delivered, chunk.Content)
				}
			case agenttypes.EventTypeMessageDone:
				doneEvents++
			}
			shouldBlock := false
			if update.Type == agenttypes.EventTypeMessageChunk && !blockedFirst {
				blockedFirst = true
				shouldBlock = true
			}
			mu.Unlock()
			if shouldBlock {
				close(emitEntered)
				<-releaseEmit
			}
		},
	}, child, rt)

	emitADone := make(chan struct{})
	go func() {
		rt.emit(agenttypes.Event{Type: agenttypes.EventTypeMessageChunk, Data: agenttypes.MessageChunk{Content: "A"}})
		close(emitADone)
	}()
	select {
	case <-emitEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("first chunk emit was not delivered")
	}

	// The state lock must not be held across the blocked client emit: another
	// stream event and the terminal finish must still proceed.
	rt.emit(agenttypes.Event{Type: agenttypes.EventTypeMessageChunk, Data: agenttypes.MessageChunk{Content: "B"}})
	finishDone := make(chan struct{})
	go func() {
		markDone()
		close(finishDone)
	}()
	select {
	case <-finishDone:
	case <-time.After(2 * time.Second):
		t.Fatal("markDone blocked on an in-flight client emit")
	}

	// Late events after the terminal finish are dropped atomically.
	rt.emit(agenttypes.Event{Type: agenttypes.EventTypeMessageChunk, Data: agenttypes.MessageChunk{Content: "C"}})
	close(releaseEmit)
	select {
	case <-emitADone:
	case <-time.After(2 * time.Second):
		t.Fatal("first chunk emit did not return")
	}

	loaded, err := manager.Get(ctx, child.Key, 0)
	if err != nil {
		t.Fatalf("get child: %v", err)
	}
	if len(loaded.Exchanges) != 1 || loaded.Exchanges[0].Content != "AB" {
		t.Fatalf("exchanges = %#v, want single AB exchange", loaded.Exchanges)
	}
	mu.Lock()
	doneTotal := doneEvents
	deliveredCopy := append([]string(nil), delivered...)
	mu.Unlock()
	if doneTotal != 1 {
		t.Fatalf("doneEvents = %d, want 1", doneTotal)
	}
	if strings.Join(deliveredCopy, "") != "AB" {
		t.Fatalf("delivered chunks = %#v, want A and B only", deliveredCopy)
	}
}

func TestAttachBackgroundSessionUpdatesConcurrentFinishMatchesDeliveredEvents(t *testing.T) {
	for iteration := 0; iteration < 5; iteration++ {
		ctx := context.Background()
		root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
		manager := session.NewManager(root)
		child, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "race child"})
		if err != nil {
			t.Fatalf("create child: %v", err)
		}
		rt := &syntheticAgentSession{id: fmt.Sprintf("claude-thread-race-%d", iteration)}
		var mu sync.Mutex
		deliveredChunks := map[string]bool{}
		deliveredThoughts := map[string]bool{}
		markDone := attachBackgroundSessionUpdates(ctx, subagentSessionInput{
			RootID:  root.ID,
			Agent:   "claude",
			Manager: manager,
			OnUpdate: func(_ string, update agenttypes.Event) {
				mu.Lock()
				defer mu.Unlock()
				switch update.Type {
				case agenttypes.EventTypeMessageChunk:
					if chunk, ok := update.Data.(agenttypes.MessageChunk); ok && strings.HasPrefix(chunk.Content, "chunk-") {
						deliveredChunks[chunk.Content] = true
					}
				case agenttypes.EventTypeThoughtChunk:
					if chunk, ok := update.Data.(agenttypes.ThoughtChunk); ok && strings.HasPrefix(chunk.Content, "thought-") {
						deliveredThoughts[chunk.Content] = true
					}
				}
			},
		}, child, rt)

		start := make(chan struct{})
		var wg sync.WaitGroup
		for w := 0; w < 4; w++ {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				<-start
				for i := 0; i < 10; i++ {
					if (w+i)%2 == 0 {
						rt.emit(agenttypes.Event{
							Type: agenttypes.EventTypeMessageChunk,
							Data: agenttypes.MessageChunk{Content: fmt.Sprintf("chunk-%d-%d|", w, i)},
						})
					} else {
						rt.emit(agenttypes.Event{
							Type: agenttypes.EventTypeThoughtChunk,
							Data: agenttypes.ThoughtChunk{Content: fmt.Sprintf("thought-%d-%d|", w, i)},
						})
					}
				}
			}(w)
		}
		close(start)
		finishDone := make(chan struct{})
		go func() {
			markDone()
			close(finishDone)
		}()
		wg.Wait()
		select {
		case <-finishDone:
		case <-time.After(5 * time.Second):
			t.Fatalf("iteration %d: finish did not complete", iteration)
		}

		loaded, err := manager.Get(ctx, child.Key, 0)
		if err != nil {
			t.Fatalf("iteration %d: get child: %v", iteration, err)
		}
		var persistedText strings.Builder
		for _, exchange := range loaded.Exchanges {
			persistedText.WriteString(exchange.Content)
		}
		auxBySeq, err := manager.GetExchangeAux(ctx, child.Key, 0)
		if err != nil {
			t.Fatalf("iteration %d: get aux: %v", iteration, err)
		}
		var persistedThoughts strings.Builder
		for _, items := range auxBySeq {
			for _, item := range items {
				persistedThoughts.WriteString(item.Thought)
			}
		}
		mu.Lock()
		chunks := make([]string, 0, len(deliveredChunks))
		for marker := range deliveredChunks {
			chunks = append(chunks, marker)
		}
		thoughts := make([]string, 0, len(deliveredThoughts))
		for marker := range deliveredThoughts {
			thoughts = append(thoughts, marker)
		}
		mu.Unlock()
		for _, marker := range chunks {
			if !strings.Contains(persistedText.String(), marker) {
				t.Fatalf("iteration %d: delivered chunk %q missing from persisted %q", iteration, marker, persistedText.String())
			}
		}
		for _, marker := range thoughts {
			if !strings.Contains(persistedThoughts.String(), marker) {
				t.Fatalf("iteration %d: delivered thought %q missing from persisted %q", iteration, marker, persistedThoughts.String())
			}
		}
	}
}

func TestNormalizeAgentUpdatePathsPreservesDirectResourceURLs(t *testing.T) {
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("test", "test", rootDir)

	absImagePath := filepath.Join(rootDir, "images", "shot.png")
	dataURL := "data:image/png;base64,AAA//BBB"
	upperDataURL := "DATA:image/png;base64,CCC//DDD"
	httpsURL := "https://example.com/a.png"
	httpURL := "HTTP://example.com/b.png"
	blobURL := "blob:https://example.com/550e8400-e29b-41d4-a716-446655440000"
	upperBlobURL := "BLOB:https://example.com/1234"

	ev := agenttypes.Event{
		Type: agenttypes.EventTypeToolUpdate,
		Data: agenttypes.ToolCall{
			CallID: "call-img",
			Kind:   agenttypes.ToolKindRead,
			Status: "complete",
			Locations: []agenttypes.ToolCallLocation{
				{Path: absImagePath},
			},
			Content: []agenttypes.ToolCallContentItem{
				{Type: "image", Path: dataURL, Text: "image"},
				{Type: "image", Path: upperDataURL, Text: "image"},
				{Type: "image", Path: httpsURL, Text: "image"},
				{Type: "image", Path: httpURL, Text: "image"},
				{Type: "image", Path: blobURL, Text: "image"},
				{Type: "image", Path: upperBlobURL, Text: "image"},
				{Type: "image", Path: absImagePath, Text: "shot.png"},
				{Type: "diff", Path: "./sub/doc.txt", NewText: "hello"},
			},
			Meta: map[string]any{
				"filePath": absImagePath,
				"path":     "./sub/doc.txt",
			},
		},
	}

	normalized := normalizeAgentUpdatePaths(root, ev)
	toolCall, ok := normalized.Data.(agenttypes.ToolCall)
	if !ok {
		t.Fatalf("normalized.Data = %T, want ToolCall", normalized.Data)
	}

	wantPaths := []string{
		dataURL,
		upperDataURL,
		httpsURL,
		httpURL,
		blobURL,
		upperBlobURL,
		"images/shot.png",
		"sub/doc.txt",
	}
	if len(toolCall.Content) != len(wantPaths) {
		t.Fatalf("len(toolCall.Content) = %d, want %d", len(toolCall.Content), len(wantPaths))
	}
	for i, want := range wantPaths {
		if got := toolCall.Content[i].Path; got != want {
			t.Fatalf("Content[%d].Path = %q, want %q", i, got, want)
		}
	}
	if got := toolCall.Locations[0].Path; got != "images/shot.png" {
		t.Fatalf("Locations[0].Path = %q, want %q", got, "images/shot.png")
	}
	if got := toolCall.Meta["filePath"]; got != "images/shot.png" {
		t.Fatalf("Meta[filePath] = %#v, want %q", got, "images/shot.png")
	}
	if got := toolCall.Meta["path"]; got != "sub/doc.txt" {
		t.Fatalf("Meta[path] = %#v, want %q", got, "sub/doc.txt")
	}
}

func TestClaudeSubagentRouterPersistsThinkingChunksAndIgnoresEmptyThought(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("root", "Root", t.TempDir())
	manager := session.NewManager(root)
	parent, err := manager.Create(ctx, session.CreateInput{
		Type:  session.TypeChat,
		Agent: "claude",
		Name:  "Parent",
	})
	if err != nil {
		t.Fatal(err)
	}
	var created []*session.Session
	var subEvents []agenttypes.Event
	router := newClaudeSubagentRouter(subagentSessionInput{
		RootID:    root.ID,
		Parent:    parent,
		Agent:     "claude",
		Model:     "claude-sonnet",
		Manager:   manager,
		OnCreated: func(child *session.Session) { created = append(created, child) },
		OnUpdate:  func(_ string, ev agenttypes.Event) { subEvents = append(subEvents, ev) },
	})

	router.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeToolCall,
		Data: agenttypes.ToolCall{
			CallID:  "call_think_0",
			Title:   "Agent",
			Status:  "running",
			Kind:    agenttypes.ToolKindTask,
			RawType: "tool_use",
			Meta:    map[string]any{"prompt": "Solve 17*23"},
		},
	})
	// Blank thinking chunk must be consumed without materializing a ghost child.
	if !router.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeThoughtChunk,
		Data: agenttypes.ThoughtChunk{Content: "   ", ParentToolUseID: "call_think_0"},
	}) {
		t.Fatal("empty subagent thought chunk not consumed")
	}
	if len(created) != 0 {
		t.Fatalf("created after blank thought = %d, want 0", len(created))
	}

	if !router.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeThoughtChunk,
		Data: agenttypes.ThoughtChunk{Content: "17*20=340 and 17*3=51.", ParentToolUseID: "call_think_0"},
	}) {
		t.Fatal("subagent thought chunk not consumed")
	}
	if !router.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageChunk,
		Data: agenttypes.MessageChunk{Content: "391", ParentToolUseID: "call_think_0"},
	}) {
		t.Fatal("subagent text chunk not consumed")
	}
	router.Handle(ctx, agenttypes.Event{
		Type: agenttypes.EventTypeMessageDone,
		Data: agenttypes.MessageDone{ParentToolUseID: "call_think_0"},
	})
	router.FinishAll()

	if len(created) != 1 {
		t.Fatalf("created = %d, want 1", len(created))
	}
	sawLiveThought := false
	for _, ev := range subEvents {
		if ev.Type == agenttypes.EventTypeThoughtChunk {
			if chunk, ok := ev.Data.(agenttypes.ThoughtChunk); ok && chunk.Content == "17*20=340 and 17*3=51." && chunk.ID != "" {
				sawLiveThought = true
			}
		}
	}
	if !sawLiveThought {
		t.Fatalf("missing live subagent thought chunk in events: %#v", subEvents)
	}
	loaded, err := manager.Get(ctx, created[0].Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Exchanges) != 2 || loaded.Exchanges[1].Content != "391" {
		t.Fatalf("child exchanges = %#v", loaded.Exchanges)
	}
	auxBySeq, err := manager.GetExchangeAux(ctx, created[0].Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	auxItems := auxBySeq[loaded.Exchanges[1].Seq]
	if len(auxItems) != 1 || auxItems[0].Thought != "17*20=340 and 17*3=51." || auxItems[0].ThoughtID == "" {
		t.Fatalf("persisted child aux = %#v, want thought", auxItems)
	}
}
