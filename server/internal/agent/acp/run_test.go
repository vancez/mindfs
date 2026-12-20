package acp

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestRunCommandHelper(t *testing.T) {
	if os.Getenv("MINDFS_ACP_RUN_COMMAND_HELPER") != "1" {
		return
	}
	fmt.Fprint(os.Stdout, os.Getenv("MINDFS_ACP_RUN_COMMAND_STDOUT"))
	fmt.Fprint(os.Stderr, os.Getenv("MINDFS_ACP_RUN_COMMAND_STDERR"))
	os.Exit(0)
}

func TestRunCommandCapturesOutputAndEnv(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	stdout, stderr, err := RunCommand(ctx, exe, []string{"-test.run=^TestRunCommandHelper$"}, map[string]string{
		"MINDFS_ACP_RUN_COMMAND_HELPER": "1",
		"MINDFS_ACP_RUN_COMMAND_STDOUT": `{"ok":true}`,
		"MINDFS_ACP_RUN_COMMAND_STDERR": "diag",
	})
	if err != nil {
		t.Fatalf("RunCommand failed: %v (stderr=%q)", err, string(stderr))
	}
	if !strings.Contains(string(stdout), `{"ok":true}`) {
		t.Fatalf("stdout = %q, want substring %q", string(stdout), `{"ok":true}`)
	}
	if !strings.Contains(string(stderr), "diag") {
		t.Fatalf("stderr = %q, want substring %q", string(stderr), "diag")
	}
}
