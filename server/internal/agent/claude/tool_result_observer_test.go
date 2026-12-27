package claude

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	types "mindfs/server/internal/agent/types"

	claudeagent "github.com/roasbeef/claude-agent-sdk-go"
)

type chunkedReadCloser struct {
	data      []byte
	offset    int
	chunkSize int
}

func (r *chunkedReadCloser) Read(p []byte) (int, error) {
	if r.offset >= len(r.data) {
		return 0, io.EOF
	}
	limit := len(p)
	if r.chunkSize > 0 && r.chunkSize < limit {
		limit = r.chunkSize
	}
	remaining := len(r.data) - r.offset
	if remaining < limit {
		limit = remaining
	}
	copy(p[:limit], r.data[r.offset:r.offset+limit])
	r.offset += limit
	return limit, nil
}

func (r *chunkedReadCloser) Close() error { return nil }

func TestLineObservingReadCloserHandlesChunksCRLFAndEOF(t *testing.T) {
	payload := strings.Join([]string{
		`{"type":"assistant","id":"1"}` + "\r",
		"",
		`{"type":"user","uuid":"u1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1"}]}}`,
		`{"type":"user","uuid":"u2","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_2"}]}}`,
	}, "\n") // intentionally no trailing newline on final line

	var lines []string
	reader := &lineObservingReadCloser{
		inner: &chunkedReadCloser{
			data:      []byte(payload),
			chunkSize: 7,
		},
		onLine: func(line []byte) {
			lines = append(lines, string(line))
		},
	}

	gotBytes, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("ReadAll error = %v", err)
	}
	if string(gotBytes) != payload {
		t.Fatalf("passthrough bytes altered: got %q, want %q", string(gotBytes), payload)
	}
	if len(lines) != 3 {
		t.Fatalf("observed %d lines, want 3: %#v", len(lines), lines)
	}
	if lines[0] != `{"type":"assistant","id":"1"}` {
		t.Fatalf("line 0 = %q", lines[0])
	}
	if !strings.Contains(lines[1], `"call_1"`) || !strings.Contains(lines[2], `"call_2"`) {
		t.Fatalf("unexpected lines: %#v", lines)
	}
}

func TestSubprocessTransportPreservesOutOfOrderParallelBashToolUseIDs(t *testing.T) {
	ctx := context.Background()
	s := &session{}

	var events []types.Event
	s.onUpdate = func(ev types.Event) {
		events = append(events, ev)
	}

	mockRunner := claudeagent.NewMockSubprocessRunner()
	runner := &observingSubprocessRunner{
		inner:  mockRunner,
		onLine: s.observeRawStdoutLine,
	}
	opts := claudeagent.DefaultOptions()
	transport := claudeagent.NewSubprocessTransportWithRunner(runner, &opts)
	if err := transport.Connect(ctx); err != nil {
		t.Fatalf("transport.Connect() error = %v", err)
	}
	defer transport.Close()

	wireLines := []string{
		`{"type":"assistant","session_id":"sess-1","uuid":"a1","message":{"role":"assistant","content":[{"type":"tool_use","id":"call_00_ccpatch","name":"Bash","input":{"command":"ls -la C:/Users/Vance/Downloads/cc-patch","description":"List contents of cc-patch download directory"}}]}}`,
		`{"type":"assistant","session_id":"sess-1","uuid":"a2","message":{"role":"assistant","content":[{"type":"tool_use","id":"call_01_tweakcc","name":"Bash","input":{"command":"ls D:/tweakcc","description":"List tweakcc project structure"}}]}}`,
		// Second Bash finishes first and emits its tool_result before call_00.
		`{"type":"user","session_id":"sess-1","uuid":"u1","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_01_tweakcc","content":"AGENTS.md\nCHANGELOG.md\n","is_error":false}]},"tool_use_result":{"stdout":"AGENTS.md\nCHANGELOG.md\n","stderr":"","interrupted":false,"isImage":false,"noOutputExpected":false}}`,
		`{"type":"user","session_id":"sess-1","uuid":"u2","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_00_ccpatch","content":"total 165\nPATCHES.md\n","is_error":false}]},"tool_use_result":{"stdout":"total 165\nPATCHES.md\n","stderr":"","interrupted":false,"isImage":false,"noOutputExpected":false}}`,
	}

	go func() {
		for _, line := range wireLines {
			_, _ = mockRunner.StdoutPipe.Write([]byte(line + "\n"))
		}
		_ = mockRunner.StdoutPipe.Close()
	}()

	for msg, err := range transport.ReadMessages(ctx) {
		if err != nil {
			t.Fatalf("ReadMessages error = %v", err)
		}
		switch m := msg.(type) {
		case claudeagent.AssistantMessage:
			s.handleAssistantMessage(m, false)
		case claudeagent.UserMessage:
			s.handleUserMessage(m)
		}
	}

	updatesByID := make(map[string]types.ToolCall)
	for _, ev := range events {
		if ev.Type != types.EventTypeToolUpdate {
			continue
		}
		tc, ok := ev.Data.(types.ToolCall)
		if !ok {
			t.Fatalf("unexpected tool update data: %T", ev.Data)
		}
		updatesByID[tc.CallID] = tc
	}
	if len(updatesByID) != 2 {
		t.Fatalf("got %d tool updates, want 2: %#v", len(updatesByID), updatesByID)
	}
	if got := stringMeta(updatesByID["call_01_tweakcc"].Meta, "output"); got != "AGENTS.md\nCHANGELOG.md" {
		t.Fatalf("call_01_tweakcc output = %q, want tweakcc listing", got)
	}
	if got := stringMeta(updatesByID["call_00_ccpatch"].Meta, "output"); got != "total 165\nPATCHES.md" {
		t.Fatalf("call_00_ccpatch output = %q, want cc-patch listing", got)
	}
}

func TestToolResultUpdateMatchesOutOfOrderWithoutUUID(t *testing.T) {
	s := &session{}
	s.trackPendingToolCall(types.ToolCall{CallID: "exec-1", Status: "running", Kind: types.ToolKindExecute, Meta: map[string]any{"command": "sleep 2"}})
	s.trackPendingToolCall(types.ToolCall{CallID: "exec-2", Status: "running", Kind: types.ToolKindExecute, Meta: map[string]any{"command": "echo FAST"}})

	line1 := `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"exec-2","content":"FAST\n"}]},"tool_use_result":{"stdout":"FAST\n","stderr":""}}`
	line2 := `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"exec-1","content":"SLOW\n"}]},"tool_use_result":{"stdout":"SLOW\n","stderr":""}}`
	s.observeRawStdoutLine([]byte(line1))
	s.observeRawStdoutLine([]byte(line2))

	msg1, err := claudeagent.ParseMessage([]byte(line1))
	if err != nil {
		t.Fatalf("ParseMessage(line1) = %v", err)
	}
	msg2, err := claudeagent.ParseMessage([]byte(line2))
	if err != nil {
		t.Fatalf("ParseMessage(line2) = %v", err)
	}

	first, ok := s.toolResultUpdate(msg1.(claudeagent.UserMessage))
	if !ok {
		t.Fatal("first toolResultUpdate returned ok=false")
	}
	if first.CallID != "exec-2" {
		t.Fatalf("first.CallID = %q, want exec-2", first.CallID)
	}
	if got := stringMeta(first.Meta, "output"); got != "FAST" {
		t.Fatalf("first output = %q, want FAST", got)
	}

	second, ok := s.toolResultUpdate(msg2.(claudeagent.UserMessage))
	if !ok {
		t.Fatal("second toolResultUpdate returned ok=false")
	}
	if second.CallID != "exec-1" {
		t.Fatalf("second.CallID = %q, want exec-1", second.CallID)
	}
	if got := stringMeta(second.Meta, "output"); got != "SLOW" {
		t.Fatalf("second output = %q, want SLOW", got)
	}
}

func TestToolResultUpdateMatchesOutOfOrderSubagentCallsWithoutToolUseResult(t *testing.T) {
	parentID := "agent-1"
	s := &session{}
	s.trackPendingToolCall(types.ToolCall{CallID: parentID, Status: "running", Kind: types.ToolKindTask})
	s.trackPendingToolCall(types.ToolCall{
		CallID: "sub-1",
		Status: "running",
		Kind:   types.ToolKindExecute,
		Meta:   map[string]any{"command": "cmd1", "parentToolUseId": parentID},
	})
	s.trackPendingToolCall(types.ToolCall{
		CallID: "sub-2",
		Status: "running",
		Kind:   types.ToolKindExecute,
		Meta:   map[string]any{"command": "cmd2", "parentToolUseId": parentID},
	})

	line1 := `{"type":"user","uuid":"su1","parent_tool_use_id":"agent-1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"sub-2","content":"sub2 failed","is_error":true}]}}`
	line2 := `{"type":"user","uuid":"su2","parent_tool_use_id":"agent-1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"sub-1","content":"sub1 ok","is_error":false}]}}`
	s.observeRawStdoutLine([]byte(line1))
	s.observeRawStdoutLine([]byte(line2))

	msg1, _ := claudeagent.ParseMessage([]byte(line1))
	msg2, _ := claudeagent.ParseMessage([]byte(line2))

	first, ok := s.toolResultUpdate(msg1.(claudeagent.UserMessage))
	if !ok {
		t.Fatal("first subagent toolResultUpdate returned ok=false")
	}
	if first.CallID != "sub-2" || first.Status != "failed" {
		t.Fatalf("first = %#v, want sub-2 failed", first)
	}
	if got := stringMeta(first.Meta, "output"); got != "sub2 failed" {
		t.Fatalf("first output = %q, want sub2 failed", got)
	}

	second, ok := s.toolResultUpdate(msg2.(claudeagent.UserMessage))
	if !ok {
		t.Fatal("second subagent toolResultUpdate returned ok=false")
	}
	if second.CallID != "sub-1" || second.Status != "complete" {
		t.Fatalf("second = %#v, want sub-1 complete", second)
	}
	if got := stringMeta(second.Meta, "output"); got != "sub1 ok" {
		t.Fatalf("second output = %q, want sub1 ok", got)
	}
	if !s.hasPendingToolCall(parentID) {
		t.Fatal("parent task call should remain pending")
	}
}

func TestToolResultUpdatesHandlesMultipleToolResultBlocksInOneUserMessage(t *testing.T) {
	s := &session{}
	s.trackPendingToolCall(types.ToolCall{CallID: "call-a", Status: "running", Kind: types.ToolKindExecute})
	s.trackPendingToolCall(types.ToolCall{CallID: "call-b", Status: "running", Kind: types.ToolKindExecute})

	line := `{"type":"user","uuid":"multi-1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call-b","content":"out-b","is_error":false},{"type":"tool_result","tool_use_id":"call-a","content":"out-a","is_error":true}]}}`
	s.observeRawStdoutLine([]byte(line))

	msg, err := claudeagent.ParseMessage([]byte(line))
	if err != nil {
		t.Fatalf("ParseMessage error = %v", err)
	}

	updates := s.toolResultUpdates(msg.(claudeagent.UserMessage))
	if len(updates) != 2 {
		t.Fatalf("got %d updates, want 2: %#v", len(updates), updates)
	}
	if updates[0].CallID != "call-b" || updates[0].Status != "complete" || stringMeta(updates[0].Meta, "output") != "out-b" {
		t.Fatalf("updates[0] = %#v", updates[0])
	}
	if updates[1].CallID != "call-a" || updates[1].Status != "failed" || stringMeta(updates[1].Meta, "output") != "out-a" {
		t.Fatalf("updates[1] = %#v", updates[1])
	}
}

func TestToolResultUpdateDoesNotStealPendingCallWhenExplicitToolUseIDAlreadySettled(t *testing.T) {
	s := &session{}
	s.trackPendingToolCall(types.ToolCall{CallID: "exec-live", Status: "running", Kind: types.ToolKindExecute})

	line := `{"type":"user","uuid":"stale-1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"exec-stale","content":"stale"}]},"tool_use_result":{"stdout":"stale","stderr":""}}`
	s.observeRawStdoutLine([]byte(line))

	msg, err := claudeagent.ParseMessage([]byte(line))
	if err != nil {
		t.Fatalf("ParseMessage error = %v", err)
	}

	if update, ok := s.toolResultUpdate(msg.(claudeagent.UserMessage)); ok {
		t.Fatalf("expected ok=false for already-settled tool_use_id, got %#v", update)
	}
	if !s.hasPendingToolCall("exec-live") {
		t.Fatal("exec-live should still be pending")
	}
}

func TestToolResultUpdateHonorsBlockIsErrorWithStructuredPayload(t *testing.T) {
	s := &session{}
	s.trackPendingToolCall(types.ToolCall{CallID: "exec-err", Status: "running", Kind: types.ToolKindExecute})

	line := `{"type":"user","uuid":"err-1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"exec-err","content":"command failed","is_error":true}]},"tool_use_result":{"stdout":"","stderr":"boom\n","interrupted":false}}`
	s.observeRawStdoutLine([]byte(line))

	msg, err := claudeagent.ParseMessage([]byte(line))
	if err != nil {
		t.Fatalf("ParseMessage error = %v", err)
	}

	update, ok := s.toolResultUpdate(msg.(claudeagent.UserMessage))
	if !ok {
		t.Fatal("toolResultUpdate returned ok=false")
	}
	if update.CallID != "exec-err" || update.Status != "failed" {
		t.Fatalf("update = %#v, want exec-err failed", update)
	}
}

type fakePIDRunner struct {
	*claudeagent.MockSubprocessRunner
	pid int
}

func (f *fakePIDRunner) ProcessID() int { return f.pid }

func TestObservingSubprocessRunnerForwardsProcessID(t *testing.T) {
	inner := &fakePIDRunner{
		MockSubprocessRunner: claudeagent.NewMockSubprocessRunner(),
		pid:                  4242,
	}
	runner := &observingSubprocessRunner{inner: inner}
	opts := claudeagent.DefaultOptions()
	transport := claudeagent.NewSubprocessTransportWithRunner(runner, &opts)
	if got := transport.ProcessID(); got != 4242 {
		t.Fatalf("transport.ProcessID() = %d, want 4242", got)
	}
}

func TestExtractRawUserToolResultsIgnoresNonArrayAndNonUserLines(t *testing.T) {
	cases := []string{
		`{"type":"assistant","message":{"content":[{"type":"text","text":"mentions tool_result"}]}}`,
		`{"type":"user","uuid":"u-str","message":{"role":"user","content":"plain string mentioning tool_result"}}`,
		`{"type":"user","uuid":"u-text","message":{"role":"user","content":[{"type":"text","text":"mentions tool_result"}]}}`,
		`not json tool_result`,
	}
	for _, line := range cases {
		if entry, ok := extractRawUserToolResults([]byte(line)); ok {
			t.Fatalf("extractRawUserToolResults(%s) = %#v, want false", line, entry)
		}
	}

	// Verify content array preserves raw JSON payload.
	rawArray := `{"type":"user","uuid":"u-arr","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_arr","content":[{"type":"text","text":"hello"}]}]}}`
	entry, ok := extractRawUserToolResults([]byte(rawArray))
	if !ok || entry.UUID != "u-arr" || len(entry.Blocks) != 1 || entry.Blocks[0].ToolUseID != "call_arr" {
		t.Fatalf("unexpected entry: ok=%v entry=%#v", ok, entry)
	}
	var blocks []map[string]any
	if err := json.Unmarshal(entry.Blocks[0].Content, &blocks); err != nil || len(blocks) != 1 || blocks[0]["text"] != "hello" {
		t.Fatalf("unexpected block content: %s (err=%v)", string(entry.Blocks[0].Content), err)
	}
}
