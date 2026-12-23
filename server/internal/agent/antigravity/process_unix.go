//go:build !windows

package antigravity

import (
	"os"
	"os/exec"
	"syscall"
	"time"
)

type unixProcessTree struct {
	proc     *os.Process
	waitDone <-chan struct{}
}

func configureManagedCommand(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func startManagedProcess(cmd *exec.Cmd) (managedProcessTree, error) {
	if cmd.SysProcAttr == nil {
		configureManagedCommand(cmd)
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &unixProcessTree{proc: cmd.Process}, nil
}

func (t *unixProcessTree) Close() error {
	if t == nil || t.proc == nil {
		return nil
	}
	pid := t.proc.Pid
	if pid <= 0 {
		return nil
	}
	if err := syscall.Kill(-pid, syscall.SIGTERM); err != nil {
		_ = t.proc.Signal(syscall.SIGTERM)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !isPIDAlive(pid) {
			return nil
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil {
		_ = t.proc.Kill()
	}
	return nil
}

func isPIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}
