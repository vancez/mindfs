package acp

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
)

const maxRunCommandOutputBytes = 1 << 20

type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.limit <= 0 {
		return len(p), nil
	}
	remaining := b.limit - b.buf.Len()
	if remaining > 0 {
		if len(p) > remaining {
			_, _ = b.buf.Write(p[:remaining])
		} else {
			_, _ = b.buf.Write(p)
		}
	}
	return len(p), nil
}

// RunCommand executes a short-lived CLI command using the same platform
// process settings as ACP agent sessions: on Windows it suppresses console
// window creation (CREATE_NO_WINDOW + HideWindow) and binds the process tree
// to a kill-on-close Job Object; on Unix it isolates the process group.
func RunCommand(ctx context.Context, command string, args []string, env map[string]string) ([]byte, []byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.CommandContext(ctx, command, args...)
	configureProcessCommand(cmd, env)

	stdout := &limitedBuffer{limit: maxRunCommandOutputBytes}
	stderr := &limitedBuffer{limit: maxRunCommandOutputBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	tree, err := startProcessCommand(cmd)
	if err != nil {
		return nil, nil, err
	}

	waitErr := cmd.Wait()
	closeErr := tree.Close()
	if waitErr != nil {
		return stdout.buf.Bytes(), stderr.buf.Bytes(), waitErr
	}
	if closeErr != nil && !errors.Is(closeErr, context.Canceled) {
		return stdout.buf.Bytes(), stderr.buf.Bytes(), closeErr
	}
	return stdout.buf.Bytes(), stderr.buf.Bytes(), nil
}
