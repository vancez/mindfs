package antigravity

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	types "mindfs/server/internal/agent/types"
)

func TestBuildToolCallFromStepViewFileTextAndLineOffset(t *testing.T) {
	t.Run("real agy 1.6.4 text read_file with 0-based startLine", func(t *testing.T) {
		raw := `{
			"type": "CORTEX_STEP_TYPE_VIEW_FILE",
			"status": "CORTEX_STEP_STATUS_DONE",
			"metadata": {
				"toolCall": {
					"id": "call_read_1",
					"name": "read_file",
					"argumentsJson": "{\"EndLine\":955,\"Path\":\"D:\\\\mindfs\\\\.worktree\\\\task-12\\\\server\\\\internal\\\\api\\\\usecase\\\\session.go\",\"StartLine\":920}"
				}
			},
			"viewFile": {
				"absolutePathUri": "file:///D:/mindfs/.worktree/task-12/server/internal/api/usecase/session.go",
				"startLine": 919,
				"endLine": 954,
				"content": "Showing lines 920-955 of 1558\n920: func handleSession() {\n921: \treturn\n922: }",
				"lineRangeBytes": 1280,
				"numLines": 1558,
				"numBytes": 54321
			}
		}`
		var step TrajectoryStep
		if err := json.Unmarshal([]byte(raw), &step); err != nil {
			t.Fatalf("unmarshal step: %v", err)
		}
		tc, ok := buildToolCallFromStep(step, 1)
		if !ok {
			t.Fatal("expected buildToolCallFromStep ok=true")
		}
		if tc.Kind != types.ToolKindRead {
			t.Fatalf("Kind = %q, want %q", tc.Kind, types.ToolKindRead)
		}
		if tc.Title != "Read session.go" {
			t.Fatalf("Title = %q, want %q", tc.Title, "Read session.go")
		}
		wantPath := FileURIToPath("file:///D:/mindfs/.worktree/task-12/server/internal/api/usecase/session.go")
		if len(tc.Locations) != 1 || tc.Locations[0].Path != wantPath {
			t.Fatalf("Locations = %#v, want path %q", tc.Locations, wantPath)
		}
		if tc.Locations[0].Line == nil || *tc.Locations[0].Line != 920 {
			t.Fatalf("Locations[0].Line = %v, want 920 (startLine+1)", tc.Locations[0].Line)
		}
		wantContent := "Showing lines 920-955 of 1558\n920: func handleSession() {\n921: \treturn\n922: }"
		if len(tc.Content) != 1 || tc.Content[0].Type != "text" || tc.Content[0].Text != wantContent {
			t.Fatalf("Content = %#v, want single text item %q", tc.Content, wantContent)
		}
	})

	t.Run("missing or zero startLine omits Locations.Line", func(t *testing.T) {
		raw := `{
			"type": "CORTEX_STEP_TYPE_VIEW_FILE",
			"status": "CORTEX_STEP_STATUS_DONE",
			"metadata": {
				"toolCall": {
					"id": "call_read_2",
					"name": "read_file",
					"argumentsJson": "{\"EndLine\":800,\"Path\":\"D:\\\\mindfs\\\\README.md\",\"StartLine\":1}"
				}
			},
			"viewFile": {
				"absolutePathUri": "file:///D:/mindfs/README.md",
				"endLine": 40,
				"content": "Showing lines 1-41 of 41\n1: # MindFS"
			}
		}`
		var step TrajectoryStep
		if err := json.Unmarshal([]byte(raw), &step); err != nil {
			t.Fatalf("unmarshal step: %v", err)
		}
		tc, ok := buildToolCallFromStep(step, 2)
		if !ok {
			t.Fatal("expected buildToolCallFromStep ok=true")
		}
		if len(tc.Locations) != 1 || tc.Locations[0].Line != nil {
			t.Fatalf("Locations = %#v, want nil Line when startLine is absent/0", tc.Locations)
		}
		if len(tc.Content) != 1 || tc.Content[0].Text != "Showing lines 1-41 of 41\n1: # MindFS" {
			t.Fatalf("Content = %#v", tc.Content)
		}
	})

	t.Run("read_file content exceeding 32KiB is not truncated", func(t *testing.T) {
		largeBody := "Showing lines 1-800 of 800\n" + strings.Repeat("a", maxToolResultBytes+4096)
		step := TrajectoryStep{
			Type:   "CORTEX_STEP_TYPE_VIEW_FILE",
			Status: "CORTEX_STEP_STATUS_DONE",
		}
		raw, err := json.Marshal(map[string]any{
			"type":   "CORTEX_STEP_TYPE_VIEW_FILE",
			"status": "CORTEX_STEP_STATUS_DONE",
			"metadata": map[string]any{
				"toolCall": map[string]any{"id": "call_read_big", "name": "read_file"},
			},
			"viewFile": map[string]any{
				"absolutePathUri": "file:///D:/mindfs/big.go",
				"content":         largeBody,
			},
		})
		if err != nil {
			t.Fatalf("marshal step: %v", err)
		}
		if err := json.Unmarshal(raw, &step); err != nil {
			t.Fatalf("unmarshal step: %v", err)
		}
		tc, ok := buildToolCallFromStep(step, 3)
		if !ok {
			t.Fatal("expected buildToolCallFromStep ok=true")
		}
		if len(tc.Content) != 1 || tc.Content[0].Text != largeBody {
			t.Fatalf("expected full untruncated read_file content (len=%d), got len=%d", len(largeBody), len(tc.Content[0].Text))
		}
	})
}

func TestBuildToolCallFromStepViewFileImageMediaData(t *testing.T) {
	t.Run("image read_file with absolutePathUri and mediaData emits image item and text fallback", func(t *testing.T) {
		raw := `{
			"type": "CORTEX_STEP_TYPE_VIEW_FILE",
			"status": "CORTEX_STEP_STATUS_DONE",
			"metadata": {
				"toolCall": {
					"id": "call_img_1",
					"name": "read_file",
					"argumentsJson": "{\"Path\":\"D:\\\\mindfs\\\\.mindfs\\\\upload\\\\2026-12-26\\\\image.png\"}"
				}
			},
			"viewFile": {
				"absolutePathUri": "file:///D:/mindfs/.mindfs/upload/2026-12-26/image.png",
				"content": "Showing binary file of type image/png (MediaResolution=high)",
				"mediaData": {
					"mimeType": "image/png",
					"inlineData": "",
					"uri": "C:/Users/Vance/.gemini/media_xxx.png",
					"displayName": "image.png",
					"mediaResolution": "MEDIA_RESOLUTION_HIGH",
					"intrinsicMetadata": {
						"sizeBytes": "126967",
						"widthPx": 1335,
						"heightPx": 1143
					},
					"sourceUri": "file:///D:/mindfs/.mindfs/upload/2026-12-26/image.png"
				}
			}
		}`
		var step TrajectoryStep
		if err := json.Unmarshal([]byte(raw), &step); err != nil {
			t.Fatalf("unmarshal step: %v", err)
		}
		tc, ok := buildToolCallFromStep(step, 4)
		if !ok {
			t.Fatal("expected buildToolCallFromStep ok=true")
		}
		if tc.Kind != types.ToolKindRead || tc.Title != "Read image.png" {
			t.Fatalf("got kind=%q title=%q, want read / Read image.png", tc.Kind, tc.Title)
		}
		wantPath := FileURIToPath("file:///D:/mindfs/.mindfs/upload/2026-12-26/image.png")
		if len(tc.Locations) != 1 || tc.Locations[0].Path != wantPath {
			t.Fatalf("Locations = %#v, want %q", tc.Locations, wantPath)
		}
		if len(tc.Content) != 2 {
			t.Fatalf("expected 2 content items (image + text fallback), got %#v", tc.Content)
		}
		if tc.Content[0].Type != "image" || tc.Content[0].Path != wantPath || tc.Content[0].Text != "image.png" {
			t.Fatalf("unexpected image content item: %#v", tc.Content[0])
		}
		if tc.Content[1].Type != "text" || tc.Content[1].Text != "Showing binary file of type image/png (MediaResolution=high)" {
			t.Fatalf("unexpected text fallback item: %#v", tc.Content[1])
		}
	})

	t.Run("image read_file without absolutePathUri falls back to mediaData.sourceUri", func(t *testing.T) {
		raw := `{
			"type": "CORTEX_STEP_TYPE_VIEW_FILE",
			"status": "CORTEX_STEP_STATUS_DONE",
			"metadata": {
				"toolCall": {
					"id": "call_img_2",
					"name": "read_file"
				}
			},
			"viewFile": {
				"content": "Showing binary file of type image/webp (MediaResolution=high)",
				"mediaData": {
					"mimeType": "image/webp",
					"inlineData": "",
					"uri": "C:/Users/Vance/.gemini/media_yyy.webp",
					"displayName": "shot.webp",
					"sourceUri": "file:///D:/mindfs/.mindfs/upload/2026-12-26/shot.webp"
				}
			}
		}`
		var step TrajectoryStep
		if err := json.Unmarshal([]byte(raw), &step); err != nil {
			t.Fatalf("unmarshal step: %v", err)
		}
		tc, ok := buildToolCallFromStep(step, 5)
		if !ok {
			t.Fatal("expected buildToolCallFromStep ok=true")
		}
		wantPath := FileURIToPath("file:///D:/mindfs/.mindfs/upload/2026-12-26/shot.webp")
		if tc.Title != "Read shot.webp" {
			t.Fatalf("Title = %q, want %q", tc.Title, "Read shot.webp")
		}
		if len(tc.Locations) != 1 || tc.Locations[0].Path != wantPath {
			t.Fatalf("Locations = %#v, want %q", tc.Locations, wantPath)
		}
		if len(tc.Content) != 2 || tc.Content[0].Type != "image" || tc.Content[0].Path != wantPath || tc.Content[0].Text != "shot.webp" {
			t.Fatalf("unexpected image content: %#v", tc.Content)
		}
		if tc.Content[1].Type != "text" || tc.Content[1].Text != "Showing binary file of type image/webp (MediaResolution=high)" {
			t.Fatalf("unexpected text fallback: %#v", tc.Content[1])
		}
	})
}

func TestBuildToolCallFromStepSearchWebSummaryAndSources(t *testing.T) {
	t.Run("real agy 1.6.4 search_web summary and webDocuments", func(t *testing.T) {
		raw := `{
			"type": "CORTEX_STEP_TYPE_SEARCH_WEB",
			"status": "CORTEX_STEP_STATUS_DONE",
			"metadata": {
				"toolCall": {
					"id": "call_web_1",
					"name": "search_web",
					"argumentsJson": "{\"domain\":\"antigravity.google\",\"query\":\"AGY_CLI_AUTO_COMPACT_OVERRIDE\"}"
				}
			},
			"searchWeb": {
				"query": "AGY_CLI_AUTO_COMPACT_OVERRIDE",
				"domain": "antigravity.google",
				"searchType": "WEB_SEARCH_TYPE_DEFAULT",
				"summary": "### Summary\n\n` + "`AGY_CLI_AUTO_COMPACT_OVERRIDE`" + ` overrides auto-compaction thresholds.",
				"thirdPartyConfig": {"provider": "google"},
				"webDocuments": [
					{
						"documentId": "doc-1",
						"url": "https://antigravity.google/docs/cli",
						"title": "Antigravity CLI Reference"
					},
					{
						"documentId": "doc-2",
						"url": "https://antigravity.google/docs/compact",
						"title": "Context Compaction"
					}
				]
			}
		}`
		var step TrajectoryStep
		if err := json.Unmarshal([]byte(raw), &step); err != nil {
			t.Fatalf("unmarshal step: %v", err)
		}
		tc, ok := buildToolCallFromStep(step, 6)
		if !ok {
			t.Fatal("expected buildToolCallFromStep ok=true")
		}
		if tc.Kind != types.ToolKindWebSearch {
			t.Fatalf("Kind = %q, want %q", tc.Kind, types.ToolKindWebSearch)
		}
		if tc.Title != "Search Web: AGY_CLI_AUTO_COMPACT_OVERRIDE" {
			t.Fatalf("Title = %q, want %q", tc.Title, "Search Web: AGY_CLI_AUTO_COMPACT_OVERRIDE")
		}
		want := "### Summary\n\n`AGY_CLI_AUTO_COMPACT_OVERRIDE` overrides auto-compaction thresholds.\n\n" +
			"- [Antigravity CLI Reference](https://antigravity.google/docs/cli)\n" +
			"- [Context Compaction](https://antigravity.google/docs/compact)"
		if len(tc.Content) != 1 || tc.Content[0].Type != "text" || tc.Content[0].Text != want {
			t.Fatalf("Content = %#v, want %q", tc.Content, want)
		}
	})

	t.Run("search_web truncates output over 32KiB on UTF-8 boundary", func(t *testing.T) {
		// Each Chinese rune is 3 bytes; 12000 runes = 36000 bytes > 32768 bytes.
		longSummary := strings.Repeat("测", 12000)
		raw, err := json.Marshal(map[string]any{
			"type":   "CORTEX_STEP_TYPE_SEARCH_WEB",
			"status": "CORTEX_STEP_STATUS_DONE",
			"searchWeb": map[string]any{
				"query":   "long query",
				"summary": longSummary,
			},
		})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		var step TrajectoryStep
		if err := json.Unmarshal(raw, &step); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		tc, ok := buildToolCallFromStep(step, 7)
		if !ok || len(tc.Content) != 1 {
			t.Fatalf("unexpected tc: ok=%v tc=%#v", ok, tc)
		}
		got := tc.Content[0].Text
		if !utf8.ValidString(got) {
			t.Fatal("truncated output is not valid UTF-8")
		}
		// 32768 / 3 = 10922 full runes kept (32766 bytes), leaving 12000 - 10922 = 1078 runes truncated.
		wantSuffix := "\n… [truncated 1078 chars]"
		if !strings.HasSuffix(got, wantSuffix) {
			t.Fatalf("expected suffix %q, got tail %q", wantSuffix, got[len(got)-40:])
		}
		prefix := strings.TrimSuffix(got, wantSuffix)
		if len(prefix) > maxToolResultBytes {
			t.Fatalf("truncated prefix len = %d > %d", len(prefix), maxToolResultBytes)
		}
	})
}

func TestBuildToolCallFromStepGenericParamsOnlyInMetaInput(t *testing.T) {
	t.Run("generic read/search/web_search/execute never emit args JSON as Content", func(t *testing.T) {
		cases := []struct {
			name     string
			argsJSON string
			wantKind types.ToolKind
		}{
			{name: "read_file", argsJSON: `{"Path":"D:\\mindfs\\README.md","StartLine":1}`, wantKind: types.ToolKindRead},
			{name: "grep_search", argsJSON: `{"Query":"TODO"}`, wantKind: types.ToolKindSearch},
			{name: "search_web", argsJSON: `{"Query":"mindfs"}`, wantKind: types.ToolKindWebSearch},
			{name: "manage_subagents", argsJSON: `{"Action":"list"}`, wantKind: types.ToolKindOther},
		}
		for i, tcCase := range cases {
			raw, _ := json.Marshal(map[string]any{
				"type":   "CORTEX_STEP_TYPE_GENERIC",
				"status": "CORTEX_STEP_STATUS_DONE",
				"metadata": map[string]any{
					"toolCall": map[string]any{
						"id":            "call_gen_" + tcCase.name,
						"name":          tcCase.name,
						"argumentsJson": tcCase.argsJSON,
					},
				},
			})
			var step TrajectoryStep
			if err := json.Unmarshal(raw, &step); err != nil {
				t.Fatalf("unmarshal %s: %v", tcCase.name, err)
			}
			tc, ok := buildToolCallFromStep(step, i)
			if !ok {
				t.Fatalf("expected ok=true for %s", tcCase.name)
			}
			if tc.Kind != tcCase.wantKind {
				t.Fatalf("%s kind = %q, want %q", tcCase.name, tc.Kind, tcCase.wantKind)
			}
			if len(tc.Content) != 0 {
				t.Fatalf("%s must not place args in Content, got %#v", tcCase.name, tc.Content)
			}
			inputMeta, _ := tc.Meta["input"].(string)
			if inputMeta == "" {
				t.Fatalf("%s expected args JSON in meta.input, got %#v", tcCase.name, tc.Meta)
			}
			var decoded map[string]any
			if err := json.Unmarshal([]byte(inputMeta), &decoded); err != nil {
				t.Fatalf("%s meta.input is not valid JSON: %v (%q)", tcCase.name, err, inputMeta)
			}
		}
	})
}

func TestBuildToolCallFromStepSearchFetchAndRunCommandOutputs(t *testing.T) {
	t.Run("listDirectory renders Results", func(t *testing.T) {
		raw := `{
			"type": "CORTEX_STEP_TYPE_LIST_DIRECTORY",
			"status": "CORTEX_STEP_STATUS_DONE",
			"listDirectory": {
				"directoryPathUri": "file:///D:/mindfs/server",
				"results": [
					{"name": "cmd", "isDir": true},
					{"name": "internal", "isDir": true},
					{"name": "go.mod", "isDir": false}
				]
			}
		}`
		var step TrajectoryStep
		if err := json.Unmarshal([]byte(raw), &step); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		tc, ok := buildToolCallFromStep(step, 10)
		if !ok {
			t.Fatal("expected ok=true")
		}
		if tc.Kind != types.ToolKindSearch || tc.Title != "List server" {
			t.Fatalf("got kind=%q title=%q", tc.Kind, tc.Title)
		}
		want := "cmd/\ninternal/\ngo.mod"
		if len(tc.Content) != 1 || tc.Content[0].Text != want {
			t.Fatalf("Content = %#v, want %q", tc.Content, want)
		}
	})

	t.Run("grepSearch renders structured results", func(t *testing.T) {
		raw := `{
			"type": "CORTEX_STEP_TYPE_GREP_SEARCH",
			"status": "CORTEX_STEP_STATUS_DONE",
			"grepSearch": {
				"query": "buildToolCallFromStep",
				"totalResults": 1,
				"results": [
					{"relativePath": "server/internal/agent/antigravity/steps.go", "lineNumber": 1096, "lineContent": "func buildToolCallFromStep(step TrajectoryStep, idx int)"}
				]
			}
		}`
		var step TrajectoryStep
		if err := json.Unmarshal([]byte(raw), &step); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		tc, ok := buildToolCallFromStep(step, 11)
		if !ok {
			t.Fatal("expected ok=true")
		}
		want := "server/internal/agent/antigravity/steps.go:1096: func buildToolCallFromStep(step TrajectoryStep, idx int)"
		if len(tc.Content) != 1 || tc.Content[0].Text != want {
			t.Fatalf("Content = %#v, want %q", tc.Content, want)
		}
	})

	t.Run("find and codeSearch and readUrlContent render outputs", func(t *testing.T) {
		var findStep TrajectoryStep
		if err := json.Unmarshal([]byte(`{
			"type": "CORTEX_STEP_TYPE_FIND",
			"status": "CORTEX_STEP_STATUS_DONE",
			"find": {
				"pattern": "*_test.go",
				"files": ["steps_test.go", {"relativePath": "antigravity_test.go"}]
			}
		}`), &findStep); err != nil {
			t.Fatalf("unmarshal find: %v", err)
		}
		tcFind, ok := buildToolCallFromStep(findStep, 12)
		if !ok || len(tcFind.Content) != 1 || tcFind.Content[0].Text != "steps_test.go\nantigravity_test.go" {
			t.Fatalf("unexpected find tc: %#v", tcFind)
		}

		var codeStep TrajectoryStep
		if err := json.Unmarshal([]byte(`{
			"type": "CORTEX_STEP_TYPE_CODE_SEARCH",
			"status": "CORTEX_STEP_STATUS_DONE",
			"codeSearch": {
				"query": "ViewFile",
				"results": [{"relativePath": "steps.go", "snippet": "case step.ViewFile != nil:"}]
			}
		}`), &codeStep); err != nil {
			t.Fatalf("unmarshal codeSearch: %v", err)
		}
		tcCode, ok := buildToolCallFromStep(codeStep, 13)
		if !ok || len(tcCode.Content) != 1 || tcCode.Content[0].Text != "steps.go: case step.ViewFile != nil:" {
			t.Fatalf("unexpected codeSearch tc: %#v", tcCode)
		}

		var fetchStep TrajectoryStep
		if err := json.Unmarshal([]byte(`{
			"type": "CORTEX_STEP_TYPE_READ_URL_CONTENT",
			"status": "CORTEX_STEP_STATUS_DONE",
			"readUrlContent": {
				"url": "https://example.com/doc",
				"webDocument": {"markdown": "# Example Doc\nHello world."}
			}
		}`), &fetchStep); err != nil {
			t.Fatalf("unmarshal readUrlContent: %v", err)
		}
		tcFetch, ok := buildToolCallFromStep(fetchStep, 14)
		if !ok || tcFetch.Kind != types.ToolKindFetch || len(tcFetch.Content) != 1 || tcFetch.Content[0].Text != "# Example Doc\nHello world." {
			t.Fatalf("unexpected readUrlContent tc: %#v", tcFetch)
		}
	})

	t.Run("run_command preserves CombinedOutput and Output without regression", func(t *testing.T) {
		var cmdStep TrajectoryStep
		if err := json.Unmarshal([]byte(`{
			"type": "CORTEX_STEP_TYPE_RUN_COMMAND",
			"status": "CORTEX_STEP_STATUS_DONE",
			"metadata": {"toolCall": {"id": "call_cmd_1", "name": "run_command"}},
			"runCommand": {
				"commandLine": "go test ./...",
				"combinedOutput": {"full": "ok  mindfs/server/internal/agent/antigravity"}
			}
		}`), &cmdStep); err != nil {
			t.Fatalf("unmarshal runCommand: %v", err)
		}
		tc, ok := buildToolCallFromStep(cmdStep, 15)
		if !ok || tc.Kind != types.ToolKindExecute || tc.Title != "go test ./..." {
			t.Fatalf("unexpected runCommand tc: %#v", tc)
		}
		want := "$ go test ./...\nok  mindfs/server/internal/agent/antigravity"
		if len(tc.Content) != 1 || tc.Content[0].Text != want {
			t.Fatalf("runCommand Content = %#v, want %q", tc.Content, want)
		}
	})

	t.Run("run_command extracts CommandLine from argumentsJson while pending or generic", func(t *testing.T) {
		var genericCmdStep TrajectoryStep
		if err := json.Unmarshal([]byte(`{
			"type": "CORTEX_STEP_TYPE_GENERIC_TOOL_CALL",
			"status": "CORTEX_STEP_STATUS_RUNNING",
			"metadata": {
				"toolCall": {
					"id": "call_cmd_bg_1",
					"name": "run_command",
					"argumentsJson": "{\"CommandLine\":\"go test ./server/...\",\"WaitMsBeforeAsync\":10000}"
				}
			}
		}`), &genericCmdStep); err != nil {
			t.Fatalf("unmarshal generic run_command: %v", err)
		}
		tc, ok := buildToolCallFromStep(genericCmdStep, 16)
		if !ok || tc.Kind != types.ToolKindExecute || tc.Title != "go test ./server/..." {
			t.Fatalf("generic run_command tc = %#v, want execute title %q", tc, "go test ./server/...")
		}

		var pendingCmdStep TrajectoryStep
		if err := json.Unmarshal([]byte(`{
			"type": "CORTEX_STEP_TYPE_RUN_COMMAND",
			"status": "CORTEX_STEP_STATUS_RUNNING",
			"metadata": {
				"toolCall": {
					"id": "call_cmd_bg_2",
					"name": "run_command",
					"argumentsJson": "{\"CommandLine\":\"npm run build\"}"
				}
			}
		}`), &pendingCmdStep); err != nil {
			t.Fatalf("unmarshal pending run_command: %v", err)
		}
		tc2, ok := buildToolCallFromStep(pendingCmdStep, 17)
		if !ok || tc2.Kind != types.ToolKindExecute || tc2.Title != "npm run build" {
			t.Fatalf("pending run_command tc = %#v, want execute title %q", tc2, "npm run build")
		}
	})
}

func TestProcessStepsWaitingAskQuestionDoesNotFallThroughToGeneric(t *testing.T) {
	var waitingStep TrajectoryStep
	if err := json.Unmarshal([]byte(`{
		"type": "CORTEX_STEP_TYPE_ASK_QUESTION",
		"status": "CORTEX_STEP_STATUS_WAITING",
		"metadata": {"toolCall": {"id": "call_ask_1", "name": "ask_question"}},
		"askQuestion": {
			"questions": [{
				"question": "Which precision?",
				"options": [{"id": "ms", "text": "Milliseconds"}]
			}]
		},
		"requestedInteraction": {
			"askQuestion": {
				"questions": [{
					"question": "Which precision?",
					"options": [{"id": "ms", "text": "Milliseconds"}]
				}]
			}
		}
	}`), &waitingStep); err != nil {
		t.Fatalf("unmarshal waiting ask_question step: %v", err)
	}

	tracker := newStepTracker("cascade-1", 0, subagentAttribution{})

	first := tracker.processSteps("traj-1", []TrajectoryStep{waitingStep})
	if len(first.Events) != 1 {
		t.Fatalf("first poll events = %d, want 1 (%#v)", len(first.Events), first.Events)
	}
	tc, ok := first.Events[0].Data.(types.ToolCall)
	if !ok || tc.Kind != types.ToolKindAskUser || tc.CallID != "call_ask_1" || tc.Status != "in_progress" {
		t.Fatalf("first poll tool call = %#v, want ask_user in_progress", first.Events[0].Data)
	}
	if len(first.PendingAskQuestions) != 1 || first.PendingAskQuestions[0].CallID != "call_ask_1" {
		t.Fatalf("first poll pending asks = %#v", first.PendingAskQuestions)
	}

	// Subsequent polls while still WAITING must not fall through to
	// buildToolCallFromStep and emit a generic ToolKindOther update.
	second := tracker.processSteps("traj-1", []TrajectoryStep{waitingStep})
	if len(second.Events) != 0 {
		t.Fatalf("second poll while WAITING emitted unexpected events: %#v", second.Events)
	}

	// Once DONE, the completion update must preserve ToolKindAskUser.
	doneStep := waitingStep
	doneStep.Status = "CORTEX_STEP_STATUS_DONE"
	third := tracker.processSteps("traj-1", []TrajectoryStep{doneStep})
	if len(third.Events) != 1 {
		t.Fatalf("done poll events = %d, want 1 (%#v)", len(third.Events), third.Events)
	}
	doneTC, ok := third.Events[0].Data.(types.ToolCall)
	if !ok || doneTC.Kind != types.ToolKindAskUser || doneTC.Status != "completed" {
		t.Fatalf("done poll tool call = %#v, want ask_user completed", third.Events[0].Data)
	}
}

func TestProcessStepsHiddenGenericToolEmitsTerminalUpdate(t *testing.T) {
	var runningStep TrajectoryStep
	if err := json.Unmarshal([]byte(`{
		"type": "CORTEX_STEP_TYPE_GENERIC",
		"status": "CORTEX_STEP_STATUS_RUNNING",
		"metadata": {"toolCall": {"id": "call_hidden_1", "name": "internal_tool"}},
		"generic": {"args": {"k": "v"}}
	}`), &runningStep); err != nil {
		t.Fatalf("unmarshal running step: %v", err)
	}
	var doneHiddenStep TrajectoryStep
	if err := json.Unmarshal([]byte(`{
		"type": "CORTEX_STEP_TYPE_GENERIC",
		"status": "CORTEX_STEP_STATUS_DONE",
		"metadata": {"toolCall": {"id": "call_hidden_1", "name": "internal_tool"}},
		"generic": {"args": {"k": "v"}, "result": {"stepRenderInfo": {"hidden": true}}}
	}`), &doneHiddenStep); err != nil {
		t.Fatalf("unmarshal hidden done step: %v", err)
	}
	var alreadyHiddenStep TrajectoryStep
	if err := json.Unmarshal([]byte(`{
		"type": "CORTEX_STEP_TYPE_GENERIC",
		"status": "CORTEX_STEP_STATUS_DONE",
		"metadata": {"toolCall": {"id": "call_hidden_2", "name": "internal_tool"}},
		"generic": {"result": {"stepRenderInfo": {"hidden": true}}}
	}`), &alreadyHiddenStep); err != nil {
		t.Fatalf("unmarshal already hidden step: %v", err)
	}

	tracker := newStepTracker("cascade-1", 0, subagentAttribution{})
	first := tracker.processSteps("traj-1", []TrajectoryStep{runningStep, alreadyHiddenStep})
	if len(first.Events) != 1 {
		t.Fatalf("first poll events = %d, want 1 (only runningStep, not alreadyHiddenStep): %#v", len(first.Events), first.Events)
	}
	second := tracker.processSteps("traj-1", []TrajectoryStep{doneHiddenStep, alreadyHiddenStep})
	if len(second.Events) != 1 {
		t.Fatalf("second poll events = %d, want 1 terminal update for previously emitted hidden step: %#v", len(second.Events), second.Events)
	}
	if second.Events[0].Type != types.EventTypeToolUpdate {
		t.Fatalf("second poll event type = %q, want tool_update", second.Events[0].Type)
	}
	doneTC, ok := second.Events[0].Data.(types.ToolCall)
	if !ok || doneTC.CallID != "call_hidden_1" || doneTC.Status != "completed" {
		t.Fatalf("second poll tool call = %#v, want call_hidden_1 completed", second.Events[0].Data)
	}
}

func TestProcessStepsEmitsUpdateWhenMetaInputChangesWhileRunning(t *testing.T) {
	var step1 TrajectoryStep
	if err := json.Unmarshal([]byte(`{
		"type": "CORTEX_STEP_TYPE_GENERIC",
		"status": "CORTEX_STEP_STATUS_RUNNING",
		"metadata": {"toolCall": {"id": "call_meta_1", "name": "custom_tool"}}
	}`), &step1); err != nil {
		t.Fatalf("unmarshal step1: %v", err)
	}
	var step2 TrajectoryStep
	if err := json.Unmarshal([]byte(`{
		"type": "CORTEX_STEP_TYPE_GENERIC",
		"status": "CORTEX_STEP_STATUS_RUNNING",
		"metadata": {"toolCall": {"id": "call_meta_1", "name": "custom_tool", "argumentsJson": "{\"query\":\"abc\"}"}}
	}`), &step2); err != nil {
		t.Fatalf("unmarshal step2: %v", err)
	}

	tracker := newStepTracker("cascade-1", 0, subagentAttribution{})
	first := tracker.processSteps("traj-1", []TrajectoryStep{step1})
	if len(first.Events) != 1 || first.Events[0].Type != types.EventTypeToolCall {
		t.Fatalf("first poll = %#v, want 1 ToolCall", first.Events)
	}
	second := tracker.processSteps("traj-1", []TrajectoryStep{step2})
	if len(second.Events) != 1 || second.Events[0].Type != types.EventTypeToolUpdate {
		t.Fatalf("second poll = %#v, want 1 ToolUpdate when meta.input arrives", second.Events)
	}
	tc, ok := second.Events[0].Data.(types.ToolCall)
	if !ok || tc.Meta == nil || tc.Meta["input"] == "" {
		t.Fatalf("updated tool call missing meta.input: %#v", second.Events[0].Data)
	}
}

func TestProcessStepsCheckpointTriggerDurationAndLifecycle(t *testing.T) {
	var userStep, runningStep, doneStep TrajectoryStep
	if err := json.Unmarshal([]byte(`{
		"type": "CORTEX_STEP_TYPE_USER_INPUT",
		"status": "CORTEX_STEP_STATUS_DONE",
		"userInput": {
			"userResponse": "/compact keep active tasks",
			"items": [
				{"item": {"slashCommand": {"info": {"name": "compact"}}}},
				{"text": "keep active tasks"}
			]
		}
	}`), &userStep); err != nil {
		t.Fatalf("unmarshal userStep: %v", err)
	}
	if err := json.Unmarshal([]byte(`{
		"type": "CORTEX_STEP_TYPE_CHECKPOINT",
		"status": "CORTEX_STEP_STATUS_RUNNING",
		"metadata": {"createdAt": "2026-12-30T10:00:00.000Z", "startedAt": "2026-12-30T10:00:01.000Z"}
	}`), &runningStep); err != nil {
		t.Fatalf("unmarshal runningStep: %v", err)
	}
	if err := json.Unmarshal([]byte(`{
		"type": "CORTEX_STEP_TYPE_CHECKPOINT",
		"status": "CORTEX_STEP_STATUS_DONE",
		"metadata": {"createdAt": "2026-12-30T10:00:00.000Z", "startedAt": "2026-12-30T10:00:01.000Z", "completedAt": "2026-12-30T10:00:13.500Z"},
		"checkpoint": {"sessionSummary": "<summary>Compacted work summary</summary>"}
	}`), &doneStep); err != nil {
		t.Fatalf("unmarshal doneStep: %v", err)
	}

	tracker := newStepTracker("cascade-cp", 0, subagentAttribution{})
	first := tracker.processSteps("traj-cp", []TrajectoryStep{userStep, runningStep})
	if len(first.Events) != 1 || first.Events[0].Type != types.EventTypeCompact {
		t.Fatalf("first events = %#v, want 1 compact running event", first.Events)
	}
	runningNotice := first.Events[0].Data.(types.CompactNotice)
	if runningNotice.ID != "checkpoint-1" || runningNotice.Status != "running" || runningNotice.Trigger != "manual" || runningNotice.Instructions != "keep active tasks" {
		t.Fatalf("running notice = %#v", runningNotice)
	}

	second := tracker.processSteps("traj-cp", []TrajectoryStep{userStep, doneStep})
	if len(second.Events) != 1 || second.Events[0].Type != types.EventTypeCompact {
		t.Fatalf("second events = %#v, want 1 compact completed event", second.Events)
	}
	doneNotice := second.Events[0].Data.(types.CompactNotice)
	if doneNotice.ID != "checkpoint-1" ||
		doneNotice.Status != "completed" ||
		doneNotice.Trigger != "manual" ||
		doneNotice.DurationMs != 12500 ||
		doneNotice.Instructions != "keep active tasks" ||
		doneNotice.Summary != "<summary>Compacted work summary</summary>" {
		t.Fatalf("done notice = %#v", doneNotice)
	}

	// Auto checkpoint after a planner response (no preceding /compact user input).
	var plannerStep, autoDoneStep TrajectoryStep
	if err := json.Unmarshal([]byte(`{"type":"CORTEX_STEP_TYPE_PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_DONE","plannerResponse":{"response":"working"}}`), &plannerStep); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{
		"type": "CORTEX_STEP_TYPE_CHECKPOINT",
		"status": "CORTEX_STEP_STATUS_DONE",
		"metadata": {"createdAt": "2026-12-30T10:01:00Z", "completedAt": "2026-12-30T10:01:08Z"},
		"checkpoint": {"sessionSummary": "Auto summary"}
	}`), &autoDoneStep); err != nil {
		t.Fatal(err)
	}
	autoTracker := newStepTracker("cascade-auto", 0, subagentAttribution{})
	autoRes := autoTracker.processSteps("traj-auto", []TrajectoryStep{plannerStep, autoDoneStep})
	var autoNotice *types.CompactNotice
	for _, ev := range autoRes.Events {
		if ev.Type == types.EventTypeCompact {
			n := ev.Data.(types.CompactNotice)
			autoNotice = &n
		}
	}
	if autoNotice == nil || autoNotice.Trigger != "auto" || autoNotice.DurationMs != 8000 || autoNotice.Summary != "Auto summary" {
		t.Fatalf("auto notice = %#v", autoNotice)
	}
}

func TestAntigravityCompactTokenEnrichment(t *testing.T) {
	s := &session{
		cascadeID:     "cascade-tok",
		contextWindow: types.ContextWindow{TotalTokens: 185000, ModelContextWindow: 256000},
	}
	running := s.enrichCompactNoticeLocked(types.CompactNotice{
		ID:      "checkpoint-3",
		Status:  "running",
		Trigger: "auto",
	})
	if running.PreTokens != 185000 || running.PostTokens != 0 {
		t.Fatalf("running = %#v", running)
	}

	completed := s.enrichCompactNoticeLocked(types.CompactNotice{
		ID:         "checkpoint-3",
		Status:     "completed",
		Trigger:    "auto",
		DurationMs: 9200,
		Summary:    "Summary body",
	})
	if completed.PreTokens != 185000 || completed.PostTokens != 0 {
		t.Fatalf("completed = %#v", completed)
	}

	var entries []UpstreamGeneratorMetadata
	if err := json.Unmarshal([]byte(`[
		{"chatModel":{"chatStartMetadata":{"contextWindowMetadata":{"estimatedTokensUsed":192000,"maxContextTokens":256000}}}},
		{"chatModel":{"chatStartMetadata":{"contextWindowMetadata":{"estimatedTokensUsed":14200,"maxContextTokens":256000}}}}
	]`), &entries); err != nil {
		t.Fatal(err)
	}
	final := s.finalizeActiveCompactLocked(entries, types.ContextWindow{TotalTokens: 14200, ModelContextWindow: 256000})
	if final == nil {
		t.Fatal("expected non-nil finalized compact notice")
	}
	if final.ID != "checkpoint-3" || final.PreTokens != 192000 || final.PostTokens != 14200 || final.DurationMs != 9200 || final.Summary != "Summary body" {
		t.Fatalf("final = %#v", final)
	}
	if s.activeCompact != nil {
		t.Fatalf("expected activeCompact cleared after finalize, got %#v", s.activeCompact)
	}
}

func TestProcessStepsAutoApproveSecondInteractionOnSameStep(t *testing.T) {
	oldStaleDelay := autoApproveStaleReapproveDelay
	autoApproveStaleReapproveDelay = 30 * time.Millisecond
	t.Cleanup(func() { autoApproveStaleReapproveDelay = oldStaleDelay })

	parseStep := func(raw string) TrajectoryStep {
		t.Helper()
		var step TrajectoryStep
		if err := json.Unmarshal([]byte(raw), &step); err != nil {
			t.Fatalf("unmarshal step: %v", err)
		}
		return step
	}

	t.Run("distinct requestedInteraction payload on same WAITING step triggers second auto-approve", func(t *testing.T) {
		tracker := newStepTracker("cascade-1", 0, subagentAttribution{})
		step1 := parseStep(`{
			"type": "CORTEX_STEP_TYPE_MCP_TOOL",
			"status": "CORTEX_STEP_STATUS_WAITING",
			"requestedInteraction": {"mcp": {"serverName": "chrome-devtools", "toolName": "list_pages"}}
		}`)
		diff1 := tracker.processSteps("traj-1", []TrajectoryStep{step1})
		if len(diff1.AutoApproveSteps) != 1 {
			t.Fatalf("poll 1 auto-approves = %d, want 1", len(diff1.AutoApproveSteps))
		}
		// While still in-flight with the identical payload, do not duplicate.
		diffDup := tracker.processSteps("traj-1", []TrajectoryStep{step1})
		if len(diffDup.AutoApproveSteps) != 0 {
			t.Fatalf("duplicate poll auto-approves = %d, want 0", len(diffDup.AutoApproveSteps))
		}
		tracker.finishWaitStepAutoApprove(0, diff1.AutoApproveSteps[0].Sig)

		// Second authorization on the same stepIndex with a different unmodeled MCP field.
		step2 := parseStep(`{
			"type": "CORTEX_STEP_TYPE_MCP_TOOL",
			"status": "CORTEX_STEP_STATUS_WAITING",
			"requestedInteraction": {"mcp": {"serverName": "chrome-devtools", "toolName": "new_page"}}
		}`)
		diff2 := tracker.processSteps("traj-1", []TrajectoryStep{step2})
		if len(diff2.AutoApproveSteps) != 1 {
			t.Fatalf("poll 2 (new interaction on same step) auto-approves = %d, want 1", len(diff2.AutoApproveSteps))
		}
	})

	t.Run("leaving WAITING clears dedup so identical second WAITING re-approves immediately", func(t *testing.T) {
		tracker := newStepTracker("cascade-2", 0, subagentAttribution{})
		waiting := parseStep(`{
			"type": "CORTEX_STEP_TYPE_MCP_TOOL",
			"status": "CORTEX_STEP_STATUS_WAITING",
			"requestedInteraction": {"mcp": {}}
		}`)
		diff1 := tracker.processSteps("traj-2", []TrajectoryStep{waiting})
		if len(diff1.AutoApproveSteps) != 1 {
			t.Fatalf("poll 1 auto-approves = %d, want 1", len(diff1.AutoApproveSteps))
		}
		tracker.finishWaitStepAutoApprove(0, diff1.AutoApproveSteps[0].Sig)

		running := parseStep(`{
			"type": "CORTEX_STEP_TYPE_MCP_TOOL",
			"status": "CORTEX_STEP_STATUS_RUNNING"
		}`)
		_ = tracker.processSteps("traj-2", []TrajectoryStep{running})
		if !tracker.hasHandledWaitSteps() {
			t.Fatal("expected hasHandledWaitSteps() to remain true after step leaves WAITING")
		}

		// Re-entering WAITING on the same stepIndex with identical payload must auto-approve immediately.
		diff2 := tracker.processSteps("traj-2", []TrajectoryStep{waiting})
		if len(diff2.AutoApproveSteps) != 1 {
			t.Fatalf("poll 2 (re-entered WAITING) auto-approves = %d, want 1", len(diff2.AutoApproveSteps))
		}
	})

	t.Run("identical WAITING payload re-approves after stale delay once RPC completed", func(t *testing.T) {
		tracker := newStepTracker("cascade-3", 0, subagentAttribution{})
		waiting := parseStep(`{
			"type": "CORTEX_STEP_TYPE_MCP_TOOL",
			"status": "CORTEX_STEP_STATUS_WAITING",
			"requestedInteraction": {"mcp": {}}
		}`)
		diff1 := tracker.processSteps("traj-3", []TrajectoryStep{waiting})
		if len(diff1.AutoApproveSteps) != 1 {
			t.Fatalf("poll 1 auto-approves = %d, want 1", len(diff1.AutoApproveSteps))
		}
		tracker.finishWaitStepAutoApprove(0, diff1.AutoApproveSteps[0].Sig)

		// Within grace window: do not re-approve yet.
		diffEarly := tracker.processSteps("traj-3", []TrajectoryStep{waiting})
		if len(diffEarly.AutoApproveSteps) != 0 {
			t.Fatalf("early poll auto-approves = %d, want 0", len(diffEarly.AutoApproveSteps))
		}

		time.Sleep(45 * time.Millisecond)
		diffStale := tracker.processSteps("traj-3", []TrajectoryStep{waiting})
		if len(diffStale.AutoApproveSteps) != 1 {
			t.Fatalf("stale poll auto-approves = %d, want 1", len(diffStale.AutoApproveSteps))
		}
	})
}
