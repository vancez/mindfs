package main

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestNormalizeTaskRootFirstArgs(t *testing.T) {
	for _, flag := range []string{"-to-session", "--to-session"} {
		got := normalizeTaskRootFirstArgs([]string{"root", flag, "123"})
		if !reflect.DeepEqual(got, []string{flag, "123", "root"}) {
			t.Fatalf("session args = %v", got)
		}
	}
	got := normalizeTaskRootFirstArgs([]string{"mindfs", "-task", "12", "-next"})
	want := []string{"-task", "12", "-next", "mindfs"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("args = %#v, want %#v", got, want)
	}
}

func TestNormalizeTaskGroupRootFirstArgs(t *testing.T) {
	for _, flag := range []string{"-to-task", "--to-task", "-to-task=id", "-from-task", "--from-task=id", "-task-group", "--task-group", "-task-group=id", "--task-group=id", "-task-groups", "--task-groups", "-task-group-create", "--task-group-create"} {
		args := []string{"root-id", flag}
		want := []string{flag, "root-id"}
		if got := normalizeTaskRootFirstArgs(args); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: got %v, want %v", flag, got, want)
		}
	}
	for _, flag := range []string{"-task-templates", "-agents", "-orchestration"} {
		args := []string{flag}
		if got := normalizeTaskRootFirstArgs(args); !reflect.DeepEqual(got, args) {
			t.Fatalf("global flag changed: %v", got)
		}
	}
}

func TestShouldOpenBrowser(t *testing.T) {
	tests := []struct {
		name           string
		noBrowser      bool
		internalLaunch bool
		want           bool
	}{
		{name: "default", want: true},
		{name: "no-browser", noBrowser: true, want: false},
		{name: "internal autostart", internalLaunch: true, want: false},
		{name: "both", noBrowser: true, internalLaunch: true, want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := shouldOpenBrowser(test.noBrowser, test.internalLaunch); got != test.want {
				t.Fatalf("shouldOpenBrowser(%v, %v) = %v, want %v", test.noBrowser, test.internalLaunch, got, test.want)
			}
		})
	}
}

func TestWaitForForegroundAppExitWaitsForCleanupAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	errCh := make(chan error, 1)
	want := errors.New("cleanup complete")
	done := make(chan error, 1)
	go func() {
		done <- waitForForegroundAppExit(ctx, errCh)
	}()

	select {
	case <-done:
		t.Fatal("returned before app cleanup completed")
	case <-time.After(20 * time.Millisecond):
	}
	errCh <- want
	select {
	case got := <-done:
		if !errors.Is(got, want) {
			t.Fatalf("wait error = %v, want %v", got, want)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for app cleanup result")
	}
}

func TestRestoreDefaultSignalsAfterCancellationCallsStop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	restoreDefaultSignalsAfterCancellation(ctx, func() { close(stopped) })

	cancel()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("signal notifications were not stopped after cancellation")
	}
}

func TestApplyStartupConfigRemoteAgents(t *testing.T) {
	trueVal := true
	var (
		addr         = "127.0.0.1:7331"
		noRelayer    = false
		e2ee         = false
		webPush      = true
		noBrowser    = false
		foreground   = false
		bindRelay    = false
		tlsFlag      = false
		cert         = ""
		key          = ""
		agentConfig  = ""
		remoteAgents = false
		notifyScript = ""
		gzipStatic   = false
	)

	applyStartupConfig(
		startupConfig{RemoteAgentsFlag: &trueVal, GzipStaticFlag: &trueVal},
		map[string]bool{},
		&addr, &noRelayer, &e2ee, &webPush, &noBrowser, &foreground, &bindRelay, &tlsFlag, &cert, &key, &agentConfig, &remoteAgents, &notifyScript, &gzipStatic,
	)
	if !remoteAgents {
		t.Fatal("expected remote-agents from startup config to be applied")
	}
	if !gzipStatic {
		t.Fatal("expected gzip-static from startup config to be applied")
	}

	remoteAgents = false
	gzipStatic = false
	applyStartupConfig(
		startupConfig{RemoteAgentsFlag: &trueVal, GzipStaticFlag: &trueVal},
		map[string]bool{"remote-agents": true, "gzip-static": true},
		&addr, &noRelayer, &e2ee, &webPush, &noBrowser, &foreground, &bindRelay, &tlsFlag, &cert, &key, &agentConfig, &remoteAgents, &notifyScript, &gzipStatic,
	)
	if remoteAgents {
		t.Fatal("explicit remote-agents flag should override startup config")
	}
	if gzipStatic {
		t.Fatal("explicit gzip-static flag should override startup config")
	}
}

func TestWaitForServerOrErrorReturnsEarlyOnStartFailure(t *testing.T) {
	errCh := make(chan error, 1)
	want := errors.New("listen tcp 0.0.0.0:7331: bind: address already in use")
	errCh <- want

	start := time.Now()
	err := waitForServerOrError("127.0.0.1:1", false, 5*time.Second, errCh)
	if !errors.Is(err, want) {
		t.Fatalf("err = %v, want wrapped %v", err, want)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("waitForServerOrError took %v, expected immediate return on errCh", elapsed)
	}
}
