package claude

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"

	claudeagent "github.com/roasbeef/claude-agent-sdk-go"
)

const (
	// Matches claudeagent.SubprocessTransport's scanner line limit.
	maxObservedStdoutLineBytes   = 10 * 1024 * 1024
	maxObservedStdoutBufferKeep  = 64 * 1024
	maxQueuedObservedToolResults = 1024
)

// rawUserToolResultBlock captures the fields that claude-agent-sdk-go's
// UserContentBlock omits when unmarshaling Claude CLI "user" messages:
// tool_use_id, is_error, and the block's own content payload.
type rawUserToolResultBlock struct {
	Type      string          `json:"type"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
	Content   json.RawMessage `json:"content"`
}

type observedUserToolResults struct {
	UUID   string
	Blocks []rawUserToolResultBlock
}

// newObservingSubprocessTransport constructs the SDK's standard subprocess
// transport with a runner that inspects raw CLI stdout lines before the SDK's
// UserMessage unmarshaler drops tool_result.tool_use_id.
func newObservingSubprocessTransport(
	optionList []claudeagent.Option,
	onLine func([]byte),
) (*claudeagent.SubprocessTransport, error) {
	resolved := claudeagent.DefaultOptions()
	for _, opt := range optionList {
		if opt != nil {
			opt(&resolved)
		}
	}
	cliPath, err := claudeagent.DiscoverCLIPath(&resolved)
	if err != nil {
		return nil, err
	}
	runner := &observingSubprocessRunner{
		inner:  claudeagent.NewLocalSubprocessRunner(cliPath),
		onLine: onLine,
	}
	transport := claudeagent.NewSubprocessTransportWithRunner(runner, &resolved)
	if resolved.Stderr != nil {
		transport.SetStderrLogger(&lineCallbackWriter{callback: resolved.Stderr})
	}
	return transport, nil
}

type observingSubprocessRunner struct {
	inner  claudeagent.SubprocessRunner
	onLine func([]byte)
}

func (r *observingSubprocessRunner) Start(
	ctx context.Context,
	args []string,
	env []string,
	cwd string,
) (io.WriteCloser, io.ReadCloser, io.ReadCloser, error) {
	stdin, stdout, stderr, err := r.inner.Start(ctx, args, env, cwd)
	if err != nil {
		return nil, nil, nil, err
	}
	if r.onLine != nil && stdout != nil {
		stdout = &lineObservingReadCloser{
			inner:  stdout,
			onLine: r.onLine,
		}
	}
	return stdin, stdout, stderr, nil
}

func (r *observingSubprocessRunner) Wait() error {
	return r.inner.Wait()
}

func (r *observingSubprocessRunner) Kill() error {
	return r.inner.Kill()
}

func (r *observingSubprocessRunner) IsAlive() bool {
	return r.inner.IsAlive()
}

func (r *observingSubprocessRunner) ProcessID() int {
	if r == nil || r.inner == nil {
		return 0
	}
	provider, ok := r.inner.(interface{ ProcessID() int })
	if !ok {
		return 0
	}
	return provider.ProcessID()
}

// lineObservingReadCloser tees complete newline-delimited lines from stdout
// synchronously inside Read so each line's tool_result metadata is recorded
// before SubprocessTransport parses and delivers the corresponding Message.
type lineObservingReadCloser struct {
	inner     io.ReadCloser
	onLine    func([]byte)
	pending   []byte
	oversized bool
}

func (r *lineObservingReadCloser) Read(p []byte) (int, error) {
	n, err := r.inner.Read(p)
	if n > 0 {
		r.consumeChunk(p[:n])
	}
	if err == io.EOF && len(r.pending) > 0 && !r.oversized {
		r.emitLine(r.pending)
		r.resetPending()
	}
	return n, err
}

func (r *lineObservingReadCloser) Close() error {
	return r.inner.Close()
}

func (r *lineObservingReadCloser) consumeChunk(chunk []byte) {
	for len(chunk) > 0 {
		newlineIdx := bytes.IndexByte(chunk, '\n')
		if newlineIdx < 0 {
			r.appendPending(chunk)
			return
		}
		segment := chunk[:newlineIdx]
		chunk = chunk[newlineIdx+1:]
		if r.oversized {
			r.oversized = false
			r.resetPending()
			continue
		}
		if len(r.pending) == 0 {
			if len(segment) <= maxObservedStdoutLineBytes {
				r.emitLine(segment)
			}
			continue
		}
		if len(r.pending)+len(segment) <= maxObservedStdoutLineBytes {
			r.pending = append(r.pending, segment...)
			r.emitLine(r.pending)
		}
		r.resetPending()
	}
}

func (r *lineObservingReadCloser) appendPending(segment []byte) {
	if r.oversized {
		return
	}
	if len(r.pending)+len(segment) > maxObservedStdoutLineBytes {
		r.oversized = true
		r.pending = nil
		return
	}
	r.pending = append(r.pending, segment...)
}

func (r *lineObservingReadCloser) emitLine(line []byte) {
	line = bytes.TrimSuffix(line, []byte("\r"))
	if len(line) == 0 {
		return
	}
	r.onLine(line)
}

func (r *lineObservingReadCloser) resetPending() {
	if cap(r.pending) > maxObservedStdoutBufferKeep {
		r.pending = nil
		return
	}
	r.pending = r.pending[:0]
}

var toolResultMarker = []byte("tool_result")

func extractRawUserToolResults(line []byte) (observedUserToolResults, bool) {
	if !bytes.Contains(line, toolResultMarker) {
		return observedUserToolResults{}, false
	}
	var env struct {
		Type    string `json:"type"`
		UUID    string `json:"uuid"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(line, &env); err != nil {
		return observedUserToolResults{}, false
	}
	if strings.TrimSpace(env.Type) != "user" {
		return observedUserToolResults{}, false
	}
	contentBytes := bytes.TrimSpace(env.Message.Content)
	if len(contentBytes) == 0 || contentBytes[0] != '[' {
		return observedUserToolResults{}, false
	}
	var allBlocks []rawUserToolResultBlock
	if err := json.Unmarshal(contentBytes, &allBlocks); err != nil {
		return observedUserToolResults{}, false
	}
	blocks := make([]rawUserToolResultBlock, 0, len(allBlocks))
	for _, block := range allBlocks {
		if !strings.EqualFold(strings.TrimSpace(block.Type), "tool_result") {
			continue
		}
		block.ToolUseID = strings.TrimSpace(block.ToolUseID)
		blocks = append(blocks, block)
	}
	if len(blocks) == 0 {
		return observedUserToolResults{}, false
	}
	return observedUserToolResults{
		UUID:   strings.TrimSpace(env.UUID),
		Blocks: blocks,
	}, true
}

func decodeRawJSONValue(raw json.RawMessage) (any, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, false
	}
	var value any
	if err := json.Unmarshal(trimmed, &value); err != nil || value == nil {
		return nil, false
	}
	return value, true
}

type lineCallbackWriter struct {
	callback func(string)
}

func (w *lineCallbackWriter) Write(p []byte) (int, error) {
	if w.callback == nil {
		return len(p), nil
	}
	scanner := bufio.NewScanner(bytes.NewReader(p))
	for scanner.Scan() {
		w.callback(scanner.Text())
	}
	return len(p), nil
}
