package acp

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

const internalUsageCommandsWait = 2500 * time.Millisecond

type internalQuotaState struct {
	opMu         sync.Mutex
	mu           sync.Mutex
	sessionID    acp.SessionId
	cmdReady     chan struct{}
	cmdReceived  bool
	hasUsageCmd  bool
	collector    *strings.Builder
}

func (p *Process) isExited() bool {
	if p == nil || p.waitCh == nil {
		return true
	}
	select {
	case <-p.waitCh:
		return true
	default:
		return false
	}
}

func (p *Process) handleInternalQuotaUpdate(sessionID string, update acp.SessionUpdate) bool {
	if p == nil || sessionID == "" {
		return false
	}
	q := &p.internalQuota
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.sessionID == "" || string(q.sessionID) != sessionID {
		return false
	}
	if update.AvailableCommandsUpdate != nil {
		q.hasUsageCmd = commandsContainName(update.AvailableCommandsUpdate.AvailableCommands, "usage")
		q.cmdReceived = true
		if q.cmdReady != nil {
			close(q.cmdReady)
			q.cmdReady = nil
		}
	}
	if update.AgentMessageChunk != nil && update.AgentMessageChunk.Content.Text != nil && q.collector != nil {
		q.collector.WriteString(update.AgentMessageChunk.Content.Text.Text)
	}
	return true
}

func commandsContainName(commands []acp.AvailableCommand, name string) bool {
	for _, cmd := range commands {
		if strings.EqualFold(strings.TrimSpace(cmd.Name), name) {
			return true
		}
	}
	return false
}

func (p *Process) processHasUsageCommand() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return commandsContainName(p.commands, "usage")
}

// RunInternalUsageCommand sends "/usage" on a dedicated, isolated ACP session
// owned by this Process so quota queries reuse the already-running ACP server
// without creating user-visible sessions, disturbing active turns, or spawning
// a separate CLI process.
//
// It returns (output, true, nil) when the ACP server advertises and handles
// "/usage", or ("", false, nil) when "/usage" is not advertised (avoiding
// sending "/usage" as a normal LLM prompt).
func (p *Process) RunInternalUsageCommand(ctx context.Context, cwd string) (string, bool, error) {
	if p == nil || p.conn == nil {
		return "", false, errors.New("acp process not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	q := &p.internalQuota
	q.opMu.Lock()
	defer q.opMu.Unlock()

	sid, hasUsage, err := p.ensureInternalQuotaSession(ctx, cwd)
	if err != nil {
		return "", false, err
	}
	if !hasUsage {
		return "", false, nil
	}

	var buf strings.Builder
	q.mu.Lock()
	q.collector = &buf
	q.mu.Unlock()
	defer func() {
		q.mu.Lock()
		if q.collector == &buf {
			q.collector = nil
		}
		q.mu.Unlock()
	}()

	_, err = p.conn.Prompt(ctx, acp.PromptRequest{
		SessionId: sid,
		Prompt: []acp.ContentBlock{
			acp.TextBlock("/usage"),
		},
	})
	if err != nil {
		// Reset the cached internal session ID so the next attempt can recreate it.
		q.mu.Lock()
		if q.sessionID == sid {
			q.sessionID = ""
			q.cmdReceived = false
			q.hasUsageCmd = false
			if q.cmdReady != nil {
				close(q.cmdReady)
				q.cmdReady = nil
			}
		}
		q.mu.Unlock()
		return "", false, err
	}
	return buf.String(), true, nil
}

func (p *Process) ensureInternalQuotaSession(ctx context.Context, cwd string) (acp.SessionId, bool, error) {
	q := &p.internalQuota
	q.mu.Lock()
	if q.sessionID != "" {
		sid := q.sessionID
		hasUsage := q.hasUsageCmd || p.processHasUsageCommand()
		q.mu.Unlock()
		return sid, hasUsage, nil
	}
	q.mu.Unlock()

	if strings.TrimSpace(cwd) == "" {
		cwd = os.TempDir()
	}
	resp, err := p.conn.NewSession(ctx, acp.NewSessionRequest{
		Cwd:        cwd,
		McpServers: []acp.McpServer{},
	})
	if err != nil {
		return "", false, err
	}

	sid := resp.SessionId
	p.mu.Lock()
	pending := p.takePendingCommandsLocked(string(sid))
	knownUsage := commandsContainName(p.commands, "usage")
	p.mu.Unlock()

	var waitCh chan struct{}
	q.mu.Lock()
	q.sessionID = sid
	if len(pending) > 0 {
		q.hasUsageCmd = commandsContainName(pending, "usage")
		q.cmdReceived = true
		q.cmdReady = nil
	} else if knownUsage {
		q.hasUsageCmd = true
		q.cmdReceived = true
		q.cmdReady = nil
	} else {
		q.hasUsageCmd = false
		q.cmdReceived = false
		waitCh = make(chan struct{})
		q.cmdReady = waitCh
	}
	q.mu.Unlock()

	if waitCh != nil {
		timer := time.NewTimer(internalUsageCommandsWait)
		select {
		case <-waitCh:
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return "", false, ctx.Err()
		}
		timer.Stop()
	}

	q.mu.Lock()
	hasUsage := q.hasUsageCmd || p.processHasUsageCommand()
	q.mu.Unlock()
	return sid, hasUsage, nil
}
