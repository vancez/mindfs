package gitview

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/text/encoding/simplifiedchinese"
)

func TestDecodeGitDiffOutputDecodesGB18030Text(t *testing.T) {
	source := "diff --git a/main.go b/main.go\n@@ -1 +1 @@\n-旧内容\n+新内容\n"
	encoded, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte(source))
	if err != nil {
		t.Fatalf("encode GB18030: %v", err)
	}

	got := decodeGitDiffOutput(encoded, ".go")
	if got != source {
		t.Fatalf("decoded diff = %q, want %q", got, source)
	}
}

func TestReadRelatedFileDiffUsesNextCommitAfterBase(t *testing.T) {
	root := initTestRepo(t)
	writeTestFile(t, root, "note.txt", "before\n")
	runTestGit(t, root, "add", "note.txt")
	runTestGit(t, root, "commit", "-m", "initial")
	base := strings.TrimSpace(runTestGit(t, root, "rev-parse", "HEAD"))

	writeTestFile(t, root, "note.txt", "after\n")
	runTestGit(t, root, "add", "note.txt")
	runTestGit(t, root, "commit", "-m", "update")

	diff, err := ReadRelatedFileDiff(context.Background(), root, base, "note.txt")
	if err != nil {
		t.Fatalf("ReadRelatedFileDiff: %v", err)
	}
	if diff.BaseHead != base {
		t.Fatalf("BaseHead = %q, want %q", diff.BaseHead, base)
	}
	if diff.TargetHead == "" {
		t.Fatal("TargetHead is empty")
	}
	if diff.Source != "commit_range" {
		t.Fatalf("Source = %q, want commit_range", diff.Source)
	}
	if !strings.Contains(diff.Content, "-before") || !strings.Contains(diff.Content, "+after") {
		t.Fatalf("diff content does not contain expected change:\n%s", diff.Content)
	}
}

func TestReadRelatedFileDiffUsesWorktreeRoot(t *testing.T) {
	root := initTestRepo(t)
	writeTestFile(t, root, "note.txt", "base\n")
	runTestGit(t, root, "add", "note.txt")
	runTestGit(t, root, "commit", "-m", "initial")
	runTestGit(t, root, "checkout", "-b", "task-1")
	base := strings.TrimSpace(runTestGit(t, root, "rev-parse", "HEAD"))
	runTestGit(t, root, "checkout", "-")

	worktreeRoot := filepath.Join(root, ".worktree", "task-1")
	runTestGit(t, root, "worktree", "add", worktreeRoot, "task-1")
	writeTestFile(t, root, "note.txt", "main-only\n")
	writeTestFile(t, worktreeRoot, "note.txt", "worktree-only\n")

	diff, err := ReadRelatedFileDiff(context.Background(), worktreeRoot, base, "note.txt")
	if err != nil {
		t.Fatalf("ReadRelatedFileDiff: %v", err)
	}
	if diff.Source != "worktree" {
		t.Fatalf("Source = %q, want worktree", diff.Source)
	}
	if !strings.Contains(diff.Content, "+worktree-only") {
		t.Fatalf("diff content does not contain worktree change:\n%s", diff.Content)
	}
	if strings.Contains(diff.Content, "main-only") {
		t.Fatalf("diff content used main worktree instead of task worktree:\n%s", diff.Content)
	}
}

func TestIsInsideWorktreeDetectsSubdirectories(t *testing.T) {
	root := initTestRepo(t)
	writeTestFile(t, root, "note.txt", "base\n")
	runTestGit(t, root, "add", "note.txt")
	runTestGit(t, root, "commit", "-m", "initial")
	runTestGit(t, root, "checkout", "-b", "task-1")
	runTestGit(t, root, "checkout", "-")

	worktreeRoot := filepath.Join(root, ".worktree", "task-1")
	runTestGit(t, root, "worktree", "add", worktreeRoot, "task-1")
	subdir := filepath.Join(worktreeRoot, "src")
	if err := os.MkdirAll(subdir, 0o755); err != nil {
		t.Fatalf("mkdir subdir: %v", err)
	}

	inside, err := IsInsideWorktree(context.Background(), subdir)
	if err != nil {
		t.Fatalf("IsInsideWorktree: %v", err)
	}
	if !inside {
		t.Fatal("IsInsideWorktree returned false for worktree subdir")
	}

	inside, err = IsInsideWorktree(context.Background(), root)
	if err != nil {
		t.Fatalf("IsInsideWorktree main root: %v", err)
	}
	if inside {
		t.Fatal("IsInsideWorktree returned true for main root")
	}
}

func TestReadRelatedFileDiffRejectsHeadOutsideCurrentHistory(t *testing.T) {
	root := initTestRepo(t)
	writeTestFile(t, root, "note.txt", "main\n")
	runTestGit(t, root, "add", "note.txt")
	runTestGit(t, root, "commit", "-m", "initial")
	mainBranch := strings.TrimSpace(runTestGit(t, root, "branch", "--show-current"))
	runTestGit(t, root, "checkout", "-b", "other")
	writeTestFile(t, root, "note.txt", "other\n")
	runTestGit(t, root, "commit", "-am", "other update")
	otherHead := strings.TrimSpace(runTestGit(t, root, "rev-parse", "HEAD"))
	runTestGit(t, root, "checkout", mainBranch)

	_, err := ReadRelatedFileDiff(context.Background(), root, otherHead, "note.txt")
	if err == nil {
		t.Fatal("ReadRelatedFileDiff succeeded for head outside current history")
	}
	if !strings.Contains(err.Error(), "记录的提交不存在或不在当前分支历史中") {
		t.Fatalf("error = %v", err)
	}
}

func TestInspectStatusReportsWorktreeMTime(t *testing.T) {
	root := initTestRepo(t)
	writeTestFile(t, root, "login.ts", "before\n")
	runTestGit(t, root, "add", "login.ts")
	runTestGit(t, root, "commit", "-m", "initial")
	writeTestFile(t, root, "login.ts", "after\n")

	status, err := InspectStatus(context.Background(), root)
	if err != nil {
		t.Fatalf("InspectStatus: %v", err)
	}
	if len(status.Items) != 1 {
		t.Fatalf("items = %+v", status.Items)
	}
	first := status.Items[0]
	if first.MTime <= 0 {
		t.Fatalf("MTime = %d, want a positive worktree mtime", first.MTime)
	}

	// Re-editing a file usually keeps the same +1/-0 stats; the mtime must
	// still advance so clients do not reuse the previous content's diff.
	later := time.Now().Add(2 * time.Second)
	target := filepath.Join(root, "login.ts")
	if err := os.Chtimes(target, later, later); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	status, err = InspectStatus(context.Background(), root)
	if err != nil {
		t.Fatalf("InspectStatus after touch: %v", err)
	}
	if status.Items[0].MTime <= first.MTime {
		t.Fatalf("MTime did not advance: %d -> %d", first.MTime, status.Items[0].MTime)
	}
	if status.Items[0].Additions != first.Additions || status.Items[0].Deletions != first.Deletions {
		t.Fatalf("stats changed unexpectedly: %+v vs %+v", first, status.Items[0])
	}
}

func TestCommitAllowsMultilineMessage(t *testing.T) {
	root := initTestRepo(t)
	writeTestFile(t, root, "note.txt", "base\n")
	runTestGit(t, root, "add", "note.txt")
	result, err := Commit(context.Background(), root, "subject line\n\nbody line")
	if err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if len(result.Status.Items) != 0 {
		t.Fatalf("status after commit is not clean: %+v", result.Status.Items)
	}
	message := runTestGit(t, root, "log", "-1", "--pretty=%B")
	if !strings.Contains(message, "subject line") || !strings.Contains(message, "body line") {
		t.Fatalf("multiline commit message was not preserved:\n%s", message)
	}
}

func TestListCommitFilesAndDiffForMergeAndRootCommits(t *testing.T) {
	root := initTestRepo(t)
	writeTestFile(t, root, "shared.txt", "base\n")
	writeTestFile(t, root, "removed.txt", "to be removed\n")
	runTestGit(t, root, "add", ".")
	runTestGit(t, root, "commit", "-m", "initial")
	rootCommit := strings.TrimSpace(runTestGit(t, root, "rev-parse", "HEAD"))
	mainBranch := strings.TrimSpace(runTestGit(t, root, "branch", "--show-current"))

	// Root commit should still list all added files and return diffs.
	rootFiles, err := ListCommitFiles(context.Background(), root, rootCommit)
	if err != nil {
		t.Fatalf("ListCommitFiles(root): %v", err)
	}
	if len(rootFiles.Items) != 2 {
		t.Fatalf("root files = %+v, want 2 files", rootFiles.Items)
	}
	rootDiff, err := ReadCommitDiff(context.Background(), root, rootCommit, "shared.txt")
	if err != nil {
		t.Fatalf("ReadCommitDiff(root): %v", err)
	}
	if !strings.Contains(rootDiff.Content, "+base") {
		t.Fatalf("root diff missing content:\n%s", rootDiff.Content)
	}

	// Create a side branch with added, modified, and deleted files.
	runTestGit(t, root, "checkout", "-b", "feature")
	writeTestFile(t, root, "shared.txt", "base\nfrom feature\n")
	writeTestFile(t, root, "added.txt", "new file\nsecond line\n")
	if err := os.Remove(filepath.Join(root, "removed.txt")); err != nil {
		t.Fatalf("remove removed.txt: %v", err)
	}
	runTestGit(t, root, "add", "-A")
	runTestGit(t, root, "commit", "-m", "feature changes")

	// Advance main independently so the merge creates a true two-parent merge commit.
	runTestGit(t, root, "checkout", mainBranch)
	writeTestFile(t, root, "main-only.txt", "main work\n")
	runTestGit(t, root, "add", "main-only.txt")
	runTestGit(t, root, "commit", "-m", "main work")

	runTestGit(t, root, "merge", "--no-ff", "feature", "-m", "merge feature")
	mergeCommit := strings.TrimSpace(runTestGit(t, root, "rev-parse", "HEAD"))

	files, err := ListCommitFiles(context.Background(), root, mergeCommit)
	if err != nil {
		t.Fatalf("ListCommitFiles(merge): %v", err)
	}
	byPath := make(map[string]StatusItem, len(files.Items))
	for _, item := range files.Items {
		byPath[item.Path] = item
	}
	// Only changes relative to parent 1 (main) should be shown; main-only.txt was already on main.
	if _, exists := byPath["main-only.txt"]; exists {
		t.Fatalf("merge files should not include parent-1-only file: %+v", files.Items)
	}
	if got, ok := byPath["added.txt"]; !ok || got.Status != "A" || got.Additions != 2 || got.Deletions != 0 {
		t.Fatalf("added.txt = %+v, want A +2/-0", got)
	}
	if got, ok := byPath["shared.txt"]; !ok || got.Status != "M" || got.Additions != 1 || got.Deletions != 0 {
		t.Fatalf("shared.txt = %+v, want M +1/-0", got)
	}
	if got, ok := byPath["removed.txt"]; !ok || got.Status != "D" || got.Additions != 0 || got.Deletions != 1 {
		t.Fatalf("removed.txt = %+v, want D +0/-1", got)
	}
	if len(files.Items) != 3 {
		t.Fatalf("merge files count = %d (%+v), want 3", len(files.Items), files.Items)
	}

	diff, err := ReadCommitDiff(context.Background(), root, mergeCommit, "shared.txt")
	if err != nil {
		t.Fatalf("ReadCommitDiff(merge, shared.txt): %v", err)
	}
	if !strings.Contains(diff.Content, "+from feature") {
		t.Fatalf("merge diff for shared.txt missing content:\n%s", diff.Content)
	}
	addedDiff, err := ReadCommitDiff(context.Background(), root, mergeCommit, "added.txt")
	if err != nil {
		t.Fatalf("ReadCommitDiff(merge, added.txt): %v", err)
	}
	if !strings.Contains(addedDiff.Content, "+new file") {
		t.Fatalf("merge diff for added.txt missing content:\n%s", addedDiff.Content)
	}
}

func TestListHistoryAfterCommitSupportsIncrementalAndDecrementalSync(t *testing.T) {
	root := initTestRepo(t)
	commitFile := func(name, content, msg string) string {
		writeTestFile(t, root, name, content)
		runTestGit(t, root, "add", name)
		runTestGit(t, root, "commit", "-m", msg)
		return strings.TrimSpace(runTestGit(t, root, "rev-parse", "HEAD"))
	}

	c1 := commitFile("a.txt", "1\n", "commit 1")
	c2 := commitFile("a.txt", "2\n", "commit 2")
	c3 := commitFile("a.txt", "3\n", "commit 3")

	// 1. No-op when HEAD == afterCommit.
	noop, err := ListHistory(context.Background(), root, 10, "", c3)
	if err != nil {
		t.Fatalf("ListHistory(noop): %v", err)
	}
	if noop.CommitMissing || noop.HeadCommit != c3 || len(noop.Items) != 0 || len(noop.RemovedCommits) != 0 {
		t.Fatalf("noop = %+v, want head=%s empty delta", noop, c3)
	}

	// 2. Incremental addition: c3 -> c4 -> c5.
	c4 := commitFile("a.txt", "4\n", "commit 4")
	c5 := commitFile("a.txt", "5\n", "commit 5")
	added, err := ListHistory(context.Background(), root, 10, "", c3)
	if err != nil {
		t.Fatalf("ListHistory(added): %v", err)
	}
	if added.CommitMissing || added.HeadCommit != c5 || len(added.RemovedCommits) != 0 {
		t.Fatalf("added = %+v, want head=%s no removed", added, c5)
	}
	if len(added.Items) != 2 || added.Items[0].Hash != c5 || added.Items[1].Hash != c4 {
		t.Fatalf("added items = %+v, want [%s, %s]", added.Items, c5, c4)
	}

	// 3. Decremental rollback: git reset --hard c2 (c5/c4/c3 still exist as dangling objects).
	runTestGit(t, root, "reset", "--hard", c2)
	rolledBack, err := ListHistory(context.Background(), root, 10, "", c5)
	if err != nil {
		t.Fatalf("ListHistory(rollback): %v", err)
	}
	if rolledBack.CommitMissing || rolledBack.HeadCommit != c2 || len(rolledBack.Items) != 0 {
		t.Fatalf("rolledBack = %+v, want head=%s no added", rolledBack, c2)
	}
	if len(rolledBack.RemovedCommits) != 3 || rolledBack.RemovedCommits[0] != c5 || rolledBack.RemovedCommits[1] != c4 || rolledBack.RemovedCommits[2] != c3 {
		t.Fatalf("removed = %v, want [%s %s %s]", rolledBack.RemovedCommits, c5, c4, c3)
	}

	// 4. Amend (simultaneous add + remove): c2 -> c2'.
	writeTestFile(t, root, "a.txt", "2-amended\n")
	runTestGit(t, root, "add", "a.txt")
	runTestGit(t, root, "commit", "--amend", "-m", "commit 2 amended")
	c2Amended := strings.TrimSpace(runTestGit(t, root, "rev-parse", "HEAD"))
	amended, err := ListHistory(context.Background(), root, 10, "", c2)
	if err != nil {
		t.Fatalf("ListHistory(amend): %v", err)
	}
	if amended.CommitMissing || amended.HeadCommit != c2Amended {
		t.Fatalf("amended = %+v, want head=%s", amended, c2Amended)
	}
	if len(amended.Items) != 1 || amended.Items[0].Hash != c2Amended {
		t.Fatalf("amended items = %+v, want [%s]", amended.Items, c2Amended)
	}
	if len(amended.RemovedCommits) != 1 || amended.RemovedCommits[0] != c2 {
		t.Fatalf("amended removed = %v, want [%s]", amended.RemovedCommits, c2)
	}

	// 5. Overflow (> limit) falls back to CommitMissing=true.
	runTestGit(t, root, "reset", "--hard", c1)
	overflow, err := ListHistory(context.Background(), root, 2, "", c5)
	if err != nil {
		t.Fatalf("ListHistory(overflow): %v", err)
	}
	if !overflow.CommitMissing || overflow.HeadCommit != c1 {
		t.Fatalf("overflow = %+v, want CommitMissing=true head=%s", overflow, c1)
	}
}

func initTestRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found")
	}
	root := t.TempDir()
	runTestGit(t, root, "init")
	runTestGit(t, root, "config", "user.email", "test@example.com")
	runTestGit(t, root, "config", "user.name", "Test User")
	return root
}

func writeTestFile(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func runTestGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out)
}
