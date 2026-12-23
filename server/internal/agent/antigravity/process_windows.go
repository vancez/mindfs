//go:build windows

package antigravity

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

type windowsProcessTree struct {
	mu  sync.Mutex
	job windows.Handle
}

func configureManagedCommand(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windowsAntigravityProcessCreationFlags(),
	}
}

func startManagedProcess(cmd *exec.Cmd) (managedProcessTree, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("create antigravity job: %w", err)
	}
	tree := &windowsProcessTree{job: job}
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		return nil, errors.Join(fmt.Errorf("configure antigravity job: %w", err), windows.CloseHandle(job))
	}

	tree.mu.Lock()
	if cmd.SysProcAttr == nil {
		configureManagedCommand(cmd)
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED
	err = cmd.Start()
	if err == nil {
		err = assignAndResumeWindowsProcess(job, cmd.Process.Pid)
	}
	tree.mu.Unlock()
	if err != nil {
		var killErr, waitErr error
		if cmd.Process != nil {
			killErr = cmd.Process.Kill()
			if errors.Is(killErr, os.ErrProcessDone) {
				killErr = nil
			}
		}
		tree.mu.Lock()
		closeErr := windows.CloseHandle(job)
		if closeErr == nil {
			tree.job = 0
		}
		tree.mu.Unlock()
		if cmd.Process != nil {
			waitErr = cmd.Wait()
		}
		return nil, errors.Join(err, killErr, closeErr, waitErr)
	}
	return tree, nil
}

func assignAndResumeWindowsProcess(job windows.Handle, pid int) error {
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return fmt.Errorf("open suspended antigravity process: %w", err)
	}
	defer windows.CloseHandle(proc)
	if err := windows.AssignProcessToJobObject(job, proc); err != nil {
		return fmt.Errorf("assign antigravity process to job: %w", err)
	}
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return fmt.Errorf("snapshot antigravity threads: %w", err)
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	for err = windows.Thread32First(snapshot, &entry); err == nil; err = windows.Thread32Next(snapshot, &entry) {
		if entry.OwnerProcessID != uint32(pid) {
			continue
		}
		thread, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
		if err != nil {
			return fmt.Errorf("open suspended antigravity thread: %w", err)
		}
		defer windows.CloseHandle(thread)
		if _, err := windows.ResumeThread(thread); err != nil {
			return fmt.Errorf("resume antigravity thread: %w", err)
		}
		return nil
	}
	return fmt.Errorf("find suspended antigravity thread for pid %d: %w", pid, err)
}

func (t *windowsProcessTree) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.job == 0 {
		return nil
	}
	_ = windows.TerminateJobObject(t.job, 1)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		active, err := activeWindowsJobProcesses(t.job)
		if err != nil || active == 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	err := windows.CloseHandle(t.job)
	t.job = 0
	return err
}

func activeWindowsJobProcesses(job windows.Handle) (uint32, error) {
	var info struct {
		TotalUserTime             int64
		TotalKernelTime           int64
		ThisPeriodTotalUserTime   int64
		ThisPeriodTotalKernelTime int64
		TotalPageFaultCount       uint32
		TotalProcesses            uint32
		ActiveProcesses           uint32
		TotalTerminatedProcesses  uint32
	}
	err := windows.QueryInformationJobObject(job, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil)
	return info.ActiveProcesses, err
}

func isPIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(handle)
	state, err := windows.WaitForSingleObject(handle, 0)
	if err != nil {
		return false
	}
	return state == uint32(windows.WAIT_TIMEOUT)
}
