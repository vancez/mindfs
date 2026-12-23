package antigravity

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestAntigravityACPHelperProcess is re-executed as the fake `agy acp` binary by
// the managed host lifecycle tests below.
func TestAntigravityACPHelperProcess(t *testing.T) {
	mode := os.Getenv("MINDFS_ANTIGRAVITY_ACP_HELPER")
	if mode == "" {
		return
	}
	reader := bufio.NewReader(os.Stdin)
	readLine := func() string {
		line, _ := reader.ReadString('\n')
		return strings.TrimSpace(line)
	}
	switch mode {
	case "exit-during-init":
		_ = readLine()
		os.Exit(1)
	case "idle-exit", "discover":
		_ = readLine() // initialize
		_, _ = os.Stdout.WriteString(`{"jsonrpc":"2.0","id":1,"result":{}}` + "\n")
		_ = readLine() // session/list
		if mode == "idle-exit" {
			time.Sleep(600 * time.Millisecond)
			os.Exit(1)
		}
		dir := os.Getenv("MINDFS_ANTIGRAVITY_ACP_DIR")
		port, _ := strconv.Atoi(os.Getenv("MINDFS_ANTIGRAVITY_ACP_PORT"))
		payload, _ := json.Marshal(map[string]any{
			"pid":       os.Getpid(),
			"httpPort":  port,
			"lsVersion": "1.6.1",
			"csrfToken": os.Getenv("MINDFS_ANTIGRAVITY_ACP_TOKEN"),
		})
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("cli_%d.json", port)), payload, 0o600); err != nil {
			os.Exit(1)
		}
		for {
			if _, err := reader.ReadString('\n'); err != nil {
				os.Exit(0)
			}
		}
	}
	os.Exit(0)
}

type closeTrackingTree struct {
	managedProcessTree
	closes atomic.Int32
}

func (t *closeTrackingTree) Close() error {
	t.closes.Add(1)
	if t.managedProcessTree == nil {
		return nil
	}
	return t.managedProcessTree.Close()
}

type trackedProcessTrees struct {
	mu    sync.Mutex
	trees []*closeTrackingTree
}

func (t *trackedProcessTrees) install(rt *Runtime) {
	rt.startProcessFn = func(cmd *exec.Cmd) (managedProcessTree, error) {
		tree, err := startManagedProcess(cmd)
		if err != nil {
			return nil, err
		}
		wrapped := &closeTrackingTree{managedProcessTree: tree}
		t.mu.Lock()
		t.trees = append(t.trees, wrapped)
		t.mu.Unlock()
		return wrapped, nil
	}
}

func (t *trackedProcessTrees) last() *closeTrackingTree {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.trees) == 0 {
		return nil
	}
	return t.trees[len(t.trees)-1]
}

func acpHelperArgs() []string {
	return []string{"-test.run=^TestAntigravityACPHelperProcess$", "acp"}
}

func TestManagedACPHostClosesProcessTreeWhenHostExitsDuringInitialize(t *testing.T) {
	tracker := &trackedProcessTrees{}
	rt := NewRuntime(context.Background())
	tracker.install(rt)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := rt.startManagedACPHost(ctx, os.Args[0], OpenOptions{
		Args: acpHelperArgs(),
		Env:  map[string]string{"MINDFS_ANTIGRAVITY_ACP_HELPER": "exit-during-init"},
	}, []string{t.TempDir()})
	if err == nil {
		t.Fatal("expected startManagedACPHost to fail when host exits during initialize")
	}
	if !strings.Contains(err.Error(), "exited during initialize") {
		t.Fatalf("err = %v, want exited during initialize", err)
	}
	tree := tracker.last()
	if tree == nil {
		t.Fatal("managed process tree was not created")
	}
	if got := tree.closes.Load(); got != 1 {
		t.Fatalf("process tree closes = %d, want 1", got)
	}
}

func TestManagedACPHostIgnoresForeignDiscoveryAndClosesProcessOnEarlyExit(t *testing.T) {
	var foreignProbes atomic.Int32
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		foreignProbes.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer foreign.Close()
	parsed, err := url.Parse(foreign.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(parsed.Port())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	discovery, _ := json.Marshal(map[string]any{
		"pid":       os.Getpid(),
		"port":      port,
		"version":   "1.6.1",
		"csrfToken": "foreign-token",
		"mode":      "local",
	})
	if err := os.WriteFile(filepath.Join(dir, cliServerDiscoveryFilename), discovery, 0o600); err != nil {
		t.Fatal(err)
	}

	tracker := &trackedProcessTrees{}
	rt := NewRuntime(context.Background())
	tracker.install(rt)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err = rt.startManagedACPHost(ctx, os.Args[0], OpenOptions{
		Args: acpHelperArgs(),
		Env:  map[string]string{"MINDFS_ANTIGRAVITY_ACP_HELPER": "idle-exit"},
	}, []string{dir})
	if err == nil {
		t.Fatal("expected startManagedACPHost to fail when host exits before becoming ready")
	}
	if !strings.Contains(err.Error(), "exited before becoming ready") {
		t.Fatalf("err = %v, want exited before becoming ready", err)
	}
	if got := foreignProbes.Load(); got != 0 {
		t.Fatalf("foreign discovery probes = %d, want 0", got)
	}
	tree := tracker.last()
	if tree == nil {
		t.Fatal("managed process tree was not created")
	}
	if got := tree.closes.Load(); got != 1 {
		t.Fatalf("process tree closes = %d, want 1", got)
	}
}

func TestManagedACPHostAttachesMatchingDiscoveryWithoutClosingProcess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/GetAuthStatus"):
			_, _ = w.Write([]byte(`{"authResult":{"hasValidAuth":true}}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	parsed, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()

	tracker := &trackedProcessTrees{}
	rt := NewRuntime(context.Background())
	tracker.install(rt)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	inst, err := rt.startManagedACPHost(ctx, os.Args[0], OpenOptions{
		Args:     acpHelperArgs(),
		RootPath: t.TempDir(),
		Env: map[string]string{
			"MINDFS_ANTIGRAVITY_ACP_HELPER": "discover",
			"MINDFS_ANTIGRAVITY_ACP_DIR":    dir,
			"MINDFS_ANTIGRAVITY_ACP_PORT":   parsed.Port(),
			"MINDFS_ANTIGRAVITY_ACP_TOKEN":  "test-token",
		},
	}, []string{dir})
	if err != nil {
		t.Fatalf("startManagedACPHost err: %v", err)
	}
	if inst == nil || inst.client == nil || inst.managed == nil {
		t.Fatalf("incomplete instance: %#v", inst)
	}
	if inst.pid != inst.managed.pid {
		t.Fatalf("instance pid = %d, managed pid = %d", inst.pid, inst.managed.pid)
	}
	tree := tracker.last()
	if tree == nil {
		t.Fatal("managed process tree was not created")
	}
	if got := tree.closes.Load(); got != 0 {
		t.Fatalf("process tree closes = %d, want 0 while attached", got)
	}
	inst.client.CloseIdleConnections()
	inst.managed.close()
	if got := tree.closes.Load(); got != 1 {
		t.Fatalf("process tree closes = %d, want 1 after close", got)
	}
	inst.managed.close()
	if got := tree.closes.Load(); got != 1 {
		t.Fatalf("process tree closes = %d, want 1 after repeated close", got)
	}
}
